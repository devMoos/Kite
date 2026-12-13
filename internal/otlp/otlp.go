// Package otlp sends traces of runs to an OpenTelemetry collector.
//
// It speaks OTLP over HTTP with the JSON encoding, which needs nothing
// outside the standard library. A run is one trace: a root span for the run,
// and below it a span for each model call, each tool call, each subagent and
// each verification. The spans are built from the events a run emits.
//
// Spans carry names, ids, counts, costs and outcomes. They never carry the
// task, a prompt, an answer, a command line, a path or the output of a tool:
// a collector is often run by someone else, and none of that is needed to
// see where the time and the money went.
package otlp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
)

const (
	maxWaiting = 4096 // finished spans kept while the collector does not answer
	maxRuns    = 1024 // runs followed at once
	sendEvery  = 5 * time.Second
)

// span kinds and status codes of the OpenTelemetry trace model
const (
	kindInternal = 1
	kindClient   = 3
	statusOK     = 1
	statusError  = 2
)

type span struct {
	trace, id, parent string
	name              string
	kind              int
	start, end        time.Time
	attrs             []attr
	failed            bool
	message           string
}

type attr struct {
	key string
	val any
}

// run is one trace being built.
type run struct {
	root *span
	open map[string]*span // tool calls and subagents that have not ended
}

// Exporter turns events into spans and sends them.
type Exporter struct {
	to      string
	headers func() (map[string]string, error)
	service string
	version string
	hc      *http.Client

	mu      sync.Mutex
	runs    map[string]*run
	waiting []*span
	dropped int
	lastErr string
	closed  bool

	wake chan struct{}
	stop chan struct{}
	done chan struct{}
}

// Headers resolves configured headers: a value "secret:<name>" is read from
// the vault each time, so a token can be changed without a restart.
func Headers(configured map[string]string, secret func(name string) (string, bool)) func() (map[string]string, error) {
	return func() (map[string]string, error) {
		out := map[string]string{}
		for k, v := range configured {
			if name, ok := strings.CutPrefix(v, "secret:"); ok {
				val, found := "", false
				if secret != nil {
					val, found = secret(name)
				}
				if !found {
					return nil, fmt.Errorf("telemetry.headers needs secret %q: run `kite secrets set %s`", name, name)
				}
				v = val
			}
			out[k] = v
		}
		return out, nil
	}
}

// New starts an exporter for the configured collector. Close it to send what
// is left. The secret function reads a named secret from the vault.
func New(cfg config.Telemetry, secret func(name string) (string, bool), version string) (*Exporter, error) {
	if err := cfg.Check(); err != nil {
		return nil, err
	}
	service := cfg.ServiceName
	if service == "" {
		service = "kite"
	}
	e := &Exporter{to: cfg.TracesTo, headers: Headers(cfg.Headers, secret), service: service, version: version,
		hc:   &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		runs: map[string]*run{}, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go e.loop()
	return e, nil
}

func newID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Observe takes one event of a run. It never blocks on the network.
func (e *Exporter) Observe(ev agent.Event) {
	if e == nil {
		return
	}
	d := ev.Data
	str := func(k string) string {
		switch v := d[k].(type) {
		case nil:
			return ""
		case string:
			return v
		default:
			return fmt.Sprint(v)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	r := e.runs[ev.SessionID]
	if ev.Type == "session" || (r == nil && ev.Type == "resumed") {
		if r != nil {
			e.finish(ev.SessionID, r, ev.Time) // a run that never said it was done
		}
		if len(e.runs) >= maxRuns {
			e.dropped++
			return
		}
		r = &run{open: map[string]*span{}, root: &span{trace: newID(16), id: newID(8), name: "kite run", kind: kindInternal, start: ev.Time,
			attrs: []attr{{"kite.session.id", ev.SessionID}, {"kite.mode", str("mode")}, {"kite.permission", str("permission")}}}}
		e.runs[ev.SessionID] = r
		return
	}
	if r == nil {
		return
	}
	child := func(name string, kind int, start time.Time) *span {
		return &span{trace: r.root.trace, id: newID(8), parent: r.root.id, name: name, kind: kind, start: start}
	}
	switch ev.Type {
	case "tool_call":
		s := child("tool "+str("tool"), kindInternal, ev.Time)
		s.attrs = []attr{{"kite.tool", str("tool")}, {"kite.tool.kind", str("kind")}}
		r.open["tool:"+str("id")] = s
	case "tool_result":
		key := "tool:" + str("id")
		s := r.open[key]
		if s == nil {
			return
		}
		delete(r.open, key)
		ok, _ := d["ok"].(bool)
		denied, _ := d["denied"].(bool)
		s.end, s.failed = ev.Time, !ok
		s.attrs = append(s.attrs, attr{"kite.ok", ok}, attr{"kite.denied", denied})
		if x, has := d["exit"]; has {
			s.attrs = append(s.attrs, attr{"kite.exit_code", x})
		}
		if denied {
			s.message = "denied"
		}
		e.add(s)
	case "usage":
		ms, _ := toInt(d["latency_ms"])
		s := child("model "+str("model"), kindClient, ev.Time.Add(-time.Duration(ms)*time.Millisecond))
		s.end = ev.Time
		s.attrs = []attr{{"gen_ai.request.model", str("model")}, {"gen_ai.usage.input_tokens", d["prompt_tokens"]},
			{"gen_ai.usage.output_tokens", d["completion_tokens"]}, {"kite.cached_tokens", d["cached_tokens"]}, {"kite.cost_usd", d["cost_usd"]}}
		e.add(s)
	case "subagent":
		key := "sub:" + str("subagent")
		if str("event") == "start" {
			s := child("subagent "+str("role"), kindInternal, ev.Time)
			s.attrs = []attr{{"kite.subagent.id", str("subagent")}, {"kite.subagent.role", str("role")}}
			r.open[key] = s
			return
		}
		s := r.open[key]
		if s == nil {
			return
		}
		delete(r.open, key)
		ok, _ := d["ok"].(bool)
		s.end, s.failed = ev.Time, !ok
		s.attrs = append(s.attrs, attr{"kite.ok", ok})
		if x, has := d["cost_usd"]; has {
			s.attrs = append(s.attrs, attr{"kite.cost_usd", x})
		}
		e.add(s)
	case "verify":
		ok, _ := d["ok"].(bool)
		s := child("verify", kindInternal, ev.Time)
		s.end, s.failed = ev.Time, !ok
		s.attrs = []attr{{"kite.ok", ok}, {"kite.checks", d["checked"]}, {"kite.checks_failed", d["failed"]}}
		e.add(s)
	case "done":
		r.root.attrs = append(r.root.attrs, attr{"kite.state", str("state")}, attr{"kite.cost_usd", d["cost_usd"]}, attr{"kite.steps", d["steps"]},
			attr{"kite.repairs", d["repairs"]}, attr{"kite.verified", d["verified"]}, attr{"kite.files_changed", d["files_changed"]},
			attr{"kite.invariants_hold", d["invariants_hold"]})
		if str("error") != "" {
			// the text of an error can quote a command or a path: only that there was one
			r.root.failed, r.root.message = true, "the run ended with an error"
		}
		e.finish(ev.SessionID, r, ev.Time)
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

// finish ends a run: what is still open ends with it.
func (e *Exporter) finish(session string, r *run, at time.Time) {
	for _, s := range r.open {
		s.end, s.failed, s.message = at, true, "not finished when the run ended"
		e.add(s)
	}
	r.root.end = at
	e.add(r.root)
	delete(e.runs, session)
}

func (e *Exporter) add(s *span) {
	if len(e.waiting) >= maxWaiting {
		e.dropped++
		return
	}
	e.waiting = append(e.waiting, s)
}

func (e *Exporter) loop() {
	defer close(e.done)
	t := time.NewTicker(sendEvery)
	defer t.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-e.wake:
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		e.flush(ctx)
		cancel()
	}
}

// flush sends the finished spans. Spans a collector did not take wait for
// the next try, up to a limit.
func (e *Exporter) flush(ctx context.Context) {
	e.mu.Lock()
	batch := e.waiting
	e.waiting = nil
	e.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	err := e.send(ctx, batch)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		e.lastErr = ""
		return
	}
	e.lastErr = err.Error()
	if room := maxWaiting - len(e.waiting); len(batch) > room {
		e.dropped += len(batch) - room
		batch = batch[:room]
	}
	e.waiting = append(batch, e.waiting...)
}

// Status is how sending goes: spans waiting, spans given up, the last error.
func (e *Exporter) Status() (waiting, dropped int, lastErr string) {
	if e == nil {
		return 0, 0, ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.waiting), e.dropped, e.lastErr
}

// Close stops following runs and sends what is finished.
func (e *Exporter) Close(ctx context.Context) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	e.mu.Unlock()
	close(e.stop)
	<-e.done
	e.flush(ctx)
}

func toInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), true
	}
	return 0, false
}

// value is an attribute value in OTLP JSON: a 64-bit integer is a string.
func value(v any) map[string]any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		if x == "" {
			return nil
		}
		return map[string]any{"stringValue": x}
	case bool:
		return map[string]any{"boolValue": x}
	case float64:
		return map[string]any{"doubleValue": x}
	case float32:
		return map[string]any{"doubleValue": float64(x)}
	}
	if n, ok := toInt(v); ok {
		return map[string]any{"intValue": strconv.FormatInt(n, 10)}
	}
	if s := fmt.Sprint(v); s != "" {
		return map[string]any{"stringValue": s}
	}
	return nil
}

func attributes(as []attr) []map[string]any {
	out := []map[string]any{}
	for _, a := range as {
		if v := value(a.val); v != nil {
			out = append(out, map[string]any{"key": a.key, "value": v})
		}
	}
	return out
}

func (e *Exporter) send(ctx context.Context, batch []*span) error {
	spans := make([]map[string]any, 0, len(batch))
	for _, s := range batch {
		m := map[string]any{"traceId": s.trace, "spanId": s.id, "name": s.name, "kind": s.kind,
			"startTimeUnixNano": strconv.FormatInt(s.start.UnixNano(), 10), "endTimeUnixNano": strconv.FormatInt(s.end.UnixNano(), 10),
			"attributes": attributes(s.attrs)}
		if s.parent != "" {
			m["parentSpanId"] = s.parent
		}
		if s.failed {
			m["status"] = map[string]any{"code": statusError, "message": s.message}
		} else {
			m["status"] = map[string]any{"code": statusOK}
		}
		spans = append(spans, m)
	}
	body, err := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": attributes([]attr{{"service.name", e.service}, {"service.version", e.version}})},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "kite", "version": e.version}, "spans": spans}},
	}}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.to, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if e.headers != nil {
		hs, err := e.headers()
		if err != nil {
			return err
		}
		for k, v := range hs {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.hc.Do(req)
	if err != nil {
		// the error of the HTTP client quotes the address, which may hold a token
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("the collector did not answer: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("the collector answered HTTP %d", res.StatusCode)
	}
	return nil
}
