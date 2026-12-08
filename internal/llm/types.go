// Package llm is a minimal, streaming client for OpenAI-compatible chat APIs
// (DeepSeek, Qwen/DashScope, GLM/Z.ai, Kimi/Moonshot, OpenRouter, Ollama, vLLM, ...).
package llm

import (
	"encoding/json"
	"fmt"
)

// Message is a chat message.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
	// Reasoning holds model "thinking" text when a provider returns it. It is kept
	// for display and logs but not sent back to the provider.
	Reasoning string `json:"-"`
}

// ToolCall is a function call requested by the model.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names the function and carries JSON arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolDef describes a tool to the model.
type ToolDef struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

// FunctionDef is the JSON-schema description of a tool.
type FunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Request is a chat completion request.
type Request struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Tools       []ToolDef `json:"tools,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Stream      bool      `json:"stream"`
	// StreamOptions asks for usage in the final chunk.
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
}

// StreamOptions configures streaming.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// Usage is token accounting for one call.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// CachedTokens is the part of PromptTokens served from the provider's prompt cache.
	CachedTokens int `json:"cached_tokens"`
	// Estimated is true when the provider did not report usage and Kite estimated it.
	Estimated bool `json:"estimated,omitempty"`
}

// rawUsage covers the different ways providers report cache hits.
type rawUsage struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	TotalTokens           int `json:"total_tokens"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"` // DeepSeek
	CachedTokensTop       int `json:"cached_tokens"`           // Kimi
	PromptTokensDetails   *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"` // OpenAI style (Qwen, GLM, OpenRouter)
}

func (r rawUsage) normalize() Usage {
	u := Usage{PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, TotalTokens: r.TotalTokens}
	switch {
	case r.PromptCacheHitTokens > 0:
		u.CachedTokens = r.PromptCacheHitTokens
	case r.PromptTokensDetails != nil && r.PromptTokensDetails.CachedTokens > 0:
		u.CachedTokens = r.PromptTokensDetails.CachedTokens
	case r.CachedTokensTop > 0:
		u.CachedTokens = r.CachedTokensTop
	}
	if u.CachedTokens > u.PromptTokens {
		u.CachedTokens = u.PromptTokens
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	return u
}

// Response is a completed (possibly streamed) model answer.
type Response struct {
	Message      Message
	FinishReason string
	Usage        Usage
	Model        string
}

// Delta is a streamed fragment.
type Delta struct {
	Content   string
	Reasoning string
}

// APIError is a non-2xx answer from a provider.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := e.Body
	if len(body) > 500 {
		body = body[:500] + "…"
	}
	return fmt.Sprintf("provider returned HTTP %d: %s", e.Status, body)
}

// Retryable reports whether the same request may succeed later.
func (e *APIError) Retryable() bool {
	return e.Status == 408 || e.Status == 409 || e.Status == 429 || e.Status >= 500
}

// EstimateTokens is a rough token estimate (about 4 characters per token).
func EstimateTokens(s string) int { return (len(s) + 3) / 4 }

// EstimateMessages estimates tokens of a conversation.
func EstimateMessages(msgs []Message) int {
	n := 0
	for _, m := range msgs {
		n += 4 + EstimateTokens(m.Content)
		for _, tc := range m.ToolCalls {
			n += EstimateTokens(tc.Function.Name) + EstimateTokens(tc.Function.Arguments)
		}
	}
	return n
}
