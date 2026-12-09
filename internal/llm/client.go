package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Client talks to one OpenAI-compatible provider.
type Client struct {
	BaseURL string
	APIKey  string
	Headers map[string]string
	HTTP    *http.Client
	// Idle is how long a request may go without a single byte from the
	// provider before it is given up (default 3 minutes).
	Idle time.Duration
}

// ErrStalled is returned when a provider accepted a request and then went
// silent. The request can be tried again.
var ErrStalled = errors.New("the provider stopped sending: no data for too long")

// idleReader resets a timer on every read that brings data.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.timer.Reset(i.idle)
	}
	return n, err
}

// NewClient builds a client. timeout bounds a whole request including streaming.
func NewClient(baseURL, apiKey string, headers map[string]string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Headers: headers,
		HTTP:    &http.Client{Timeout: timeout},
	}
}

// Warm opens (and keeps alive) a connection to the provider by listing its
// models, so the first real request skips DNS, TCP and TLS setup. Errors are
// ignored: it is only an optimisation.
func (c *Client) Warm(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/models", nil)
	if err != nil {
		return
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
}

// Chat sends a streaming chat completion and assembles the full answer.
// onDelta, if not nil, receives text as it arrives.
func (c *Client) Chat(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
	req.Stream = true
	req.StreamOptions = &StreamOptions{IncludeUsage: true}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	// A stream that is open but silent would otherwise hold a run until the
	// whole-request timeout, several times over with retries.
	idle := c.Idle
	if idle <= 0 {
		idle = 3 * time.Minute
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stalled atomic.Bool
	timer := time.AfterFunc(idle, func() { stalled.Store(true); cancel() })
	defer timer.Stop()
	fail := func(err error) error {
		if stalled.Load() {
			return ErrStalled
		}
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("User-Agent", "kite-agent")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for k, v := range c.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return nil, fail(err)
	}
	defer resp.Body.Close()
	timer.Reset(idle)
	stream := &idleReader{r: resp.Body, timer: timer, idle: idle}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(stream, 8192))
		return nil, &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		// Some servers ignore stream=true.
		whole, err := decodeWhole(stream, onDelta)
		return whole, fail(err)
	}
	out, err := decodeStream(stream, onDelta)
	if err != nil {
		return nil, fail(err)
	}
	if out.Usage.TotalTokens == 0 {
		out.Usage = Usage{
			PromptTokens:     EstimateMessages(req.Messages),
			CompletionTokens: EstimateTokens(out.Message.Content) + EstimateMessages([]Message{{ToolCalls: out.Message.ToolCalls}}),
			Estimated:        true,
		}
		out.Usage.TotalTokens = out.Usage.PromptTokens + out.Usage.CompletionTokens
	}
	return out, nil
}

type streamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *rawUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func decodeStream(r io.Reader, onDelta func(Delta)) (*Response, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var content, reasoning strings.Builder
	type partial struct {
		id, typ, name string
		args          strings.Builder
	}
	calls := map[int]*partial{}
	out := &Response{}
	gotDone := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			gotDone = true
			break
		}
		var ch streamChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return nil, fmt.Errorf("bad stream chunk: %w", err)
		}
		if ch.Error != nil {
			return nil, &APIError{Status: 500, Body: ch.Error.Message}
		}
		if ch.Model != "" {
			out.Model = ch.Model
		}
		if ch.Usage != nil {
			out.Usage = ch.Usage.normalize()
		}
		for _, choice := range ch.Choices {
			d := choice.Delta
			r := d.ReasoningContent
			if r == "" {
				r = d.Reasoning
			}
			if d.Content != "" || r != "" {
				content.WriteString(d.Content)
				reasoning.WriteString(r)
				if onDelta != nil {
					onDelta(Delta{Content: d.Content, Reasoning: r})
				}
			}
			for _, tc := range d.ToolCalls {
				p := calls[tc.Index]
				if p == nil {
					p = &partial{}
					calls[tc.Index] = p
				}
				if tc.ID != "" {
					p.id = tc.ID
				}
				if tc.Type != "" {
					p.typ = tc.Type
				}
				if tc.Function.Name != "" {
					p.name += tc.Function.Name
				}
				p.args.WriteString(tc.Function.Arguments)
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				out.FinishReason = *choice.FinishReason
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("stream interrupted: %w", err)
	}
	if !gotDone && out.FinishReason == "" && content.Len() == 0 && len(calls) == 0 {
		return nil, errors.New("stream ended without data")
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	msg := Message{Role: "assistant", Content: content.String(), Reasoning: reasoning.String()}
	for n, i := range idx {
		p := calls[i]
		id := p.id
		if id == "" {
			id = fmt.Sprintf("call_%d", n)
		}
		args := p.args.String()
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		msg.ToolCalls = append(msg.ToolCalls, ToolCall{ID: id, Type: "function", Function: FunctionCall{Name: p.name, Arguments: args}})
	}
	out.Message = msg
	return out, nil
}

func decodeWhole(r io.Reader, onDelta func(Delta)) (*Response, error) {
	var body struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          string     `json:"content"`
				ReasoningContent string     `json:"reasoning_content"`
				ToolCalls        []ToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *rawUsage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 32<<20)).Decode(&body); err != nil {
		return nil, err
	}
	if len(body.Choices) == 0 {
		return nil, errors.New("provider returned no choices")
	}
	ch := body.Choices[0]
	out := &Response{Model: body.Model, FinishReason: ch.FinishReason}
	out.Message = Message{Role: "assistant", Content: ch.Message.Content, Reasoning: ch.Message.ReasoningContent, ToolCalls: ch.Message.ToolCalls}
	for i := range out.Message.ToolCalls {
		if out.Message.ToolCalls[i].Type == "" {
			out.Message.ToolCalls[i].Type = "function"
		}
	}
	if body.Usage != nil {
		out.Usage = body.Usage.normalize()
	}
	if onDelta != nil && ch.Message.Content != "" {
		onDelta(Delta{Content: ch.Message.Content})
	}
	return out, nil
}

// Retryable reports whether err is worth retrying (rate limit, server or network error).
func Retryable(err error) bool {
	if err == nil || Unreachable(err) {
		return false
	}
	var api *APIError
	if errors.As(err, &api) {
		return api.Retryable()
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	return true // network errors, timeouts, broken streams
}

// Unreachable reports that the provider could not be connected to at all
// (nothing listens there, or the host does not resolve). Retrying the same
// provider right away is pointless; the caller should fail over.
func Unreachable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dns.IsNotFound
	}
	return false
}
