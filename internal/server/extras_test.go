package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// writingLLM answers a request that offers tools with one write_file call
// (path taken from the task), then with text.
func writingLLM() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Tools    []any `json:"tools"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		toolSeen := false
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolSeen = true
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if len(req.Tools) > 0 && !toolSeen {
			path := "out.txt"
			if bytes.Contains(body, []byte("the secret")) {
				path = "secrets/key.txt"
			}
			args, _ := json.Marshal(map[string]any{"path": path, "content": "new\n"})
			delta, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": 0, "id": "c1", "type": "function", "function": map[string]any{"name": "write_file", "arguments": string(args)}}}}}}})
			fmt.Fprintf(w, "data: %s\n\n", delta)
		} else {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Done."},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func TestNotificationsGuardsWhatIfRevertReceipt(t *testing.T) {
	llmSrv := writingLLM()
	defer llmSrv.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	off := false
	cfg.Updates.Check = &off
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg.Server.WorkspaceRoots = []string{os.TempDir()} // tests work in temp directories
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	h := s.Handler()
	_, token, _ := st.CreateAPIKey(context.Background(), "test")
	do := func(method, path string, body any, out any) int {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body)
			}
		}
		return rec.Code
	}
	runTask := func(ws, task string) store.Session {
		t.Helper()
		var sess store.Session
		if code := do("POST", "/sessions", map[string]any{"workspace": ws, "task": task, "no_verify": true}, &sess); code != 201 {
			t.Fatalf("create: %d", code)
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			var got struct {
				Busy    bool          `json:"busy"`
				Session store.Session `json:"session"`
			}
			do("GET", "/sessions/"+sess.ID, nil, &got)
			if !got.Busy && got.Session.Status != "running" && got.Session.Status != "idle" {
				return got.Session
			}
			if time.Now().After(deadline) {
				t.Fatal("task did not finish")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "out.txt"), []byte("old\n"), 0o644)
	sess := runTask(ws, "write the file")
	if b, _ := os.ReadFile(filepath.Join(ws, "out.txt")); string(b) != "new\n" {
		t.Fatalf("the run did not write: %q (status %s)", b, sess.Status)
	}

	// a finished run leaves a notification
	var nl struct {
		Items  []store.Notification `json:"items"`
		Unread int                  `json:"unread"`
	}
	do("GET", "/notifications", nil, &nl)
	if nl.Unread != 1 || len(nl.Items) != 1 || nl.Items[0].Kind != "unverified" || nl.Items[0].SessionID != sess.ID {
		t.Fatalf("notifications: %+v", nl)
	}
	do("POST", "/notifications/read", map[string]any{}, nil)
	do("GET", "/notifications", nil, &nl)
	if nl.Unread != 0 || !nl.Items[0].Read {
		t.Fatalf("not marked read: %+v", nl)
	}

	// what-if: a guard on out.txt would have blocked the write that ran
	var wi struct {
		WouldBlock []agent.Violation `json:"would_block"`
	}
	if code := do("POST", "/sessions/"+sess.ID+"/trajectory", map[string]any{"invariants": []string{"no_write:out.txt"}}, &wi); code != 200 || len(wi.WouldBlock) != 1 || !strings.Contains(wi.WouldBlock[0].Subject, "out.txt") {
		t.Fatalf("what-if: %d %+v", code, wi)
	}
	do("POST", "/sessions/"+sess.ID+"/trajectory", map[string]any{"invariants": []string{"no_write:other/**"}}, &wi)
	if len(wi.WouldBlock) != 0 {
		t.Fatalf("what-if for an unrelated guard: %+v", wi)
	}
	if code := do("POST", "/sessions/"+sess.ID+"/trajectory", map[string]any{"invariants": []string{"nonsense"}}, nil); code != 400 {
		t.Fatalf("invalid what-if: %d", code)
	}

	// receipt: matches now, and no longer once the log is touched
	var rc agent.Receipt
	if code := do("GET", "/sessions/"+sess.ID+"/receipt", nil, &rc); code != 200 || rc.Events == 0 || len(rc.Head) != 64 || !rc.OK {
		t.Fatalf("receipt: %d %+v", code, rc)
	}
	ctx := context.Background()
	if err := agent.VerifyReceipt(ctx, st, &rc); err != nil {
		t.Fatalf("fresh receipt does not verify: %v", err)
	}

	// revert restores the original and is recorded
	var rv struct {
		Reverted int `json:"reverted"`
	}
	if code := do("POST", "/sessions/"+sess.ID+"/revert", nil, &rv); code != 200 || rv.Reverted != 1 {
		t.Fatalf("revert: %d %+v", code, rv)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "out.txt")); string(b) != "old\n" {
		t.Fatalf("revert left %q", b)
	}
	if err := agent.VerifyReceipt(ctx, st, &rc); err == nil || !strings.Contains(err.Error(), "continued") {
		t.Fatalf("a receipt from before the revert must not verify as current: %v", err)
	}
	do("GET", "/sessions/"+sess.ID+"/receipt", nil, &rc)
	if _, err := st.AppendEvent(ctx, sess.ID, "state", map[string]any{"from": "done", "to": "done"}); err != nil {
		t.Fatal(err)
	}
	if err := agent.VerifyReceipt(ctx, st, &rc); err == nil {
		t.Fatal("a changed log still matches the receipt")
	}

	// a guard remembered for the project applies to the next run there
	var gl struct {
		Guards []store.Guard `json:"guards"`
	}
	if code := do("POST", "/guards", map[string]any{"workspace": ws, "invariant": "no_write:secrets/**", "source": "test"}, &gl); code != 200 || len(gl.Guards) != 1 {
		t.Fatalf("add guard: %d %+v", code, gl)
	}
	if code := do("POST", "/guards", map[string]any{"workspace": ws, "invariant": "be nice"}, nil); code != 400 {
		t.Fatalf("invalid guard: %d", code)
	}
	runTask(ws, "write the secret")
	if _, err := os.Stat(filepath.Join(ws, "secrets", "key.txt")); !os.IsNotExist(err) {
		t.Fatal("the remembered guard did not block the write")
	}
	if code := do("DELETE", "/guards?workspace="+url.QueryEscape(ws)+"&invariant="+url.QueryEscape("no_write:secrets/**"), nil, &gl); code != 200 || len(gl.Guards) != 0 {
		t.Fatalf("remove guard: %d %+v", code, gl)
	}

	// statistics and forecast come from the same store
	var sr struct {
		Stats store.Stats `json:"stats"`
	}
	do("GET", "/stats?days=7", nil, &sr)
	if sr.Stats.Runs != 2 || sr.Stats.ModelCalls == 0 || sr.Stats.BlockedByRule != 1 || len(sr.Stats.ByDay) != 7 || sr.Stats.ByDay[6].Runs != 2 {
		t.Fatalf("stats: %+v", sr.Stats)
	}
	var fr struct {
		Forecast store.Forecast `json:"forecast"`
	}
	do("GET", "/forecast?workspace="+url.QueryEscape(ws)+"&mode=auto", nil, &fr)
	if fr.Forecast.Samples != 2 || fr.Forecast.Basis != "all" {
		t.Fatalf("forecast: %+v", fr.Forecast)
	}
	var up map[string]any
	if code := do("GET", "/update", nil, &up); code != 200 || up["available"] != false {
		t.Fatalf("update with the check off: %d %v", code, up)
	}
}
