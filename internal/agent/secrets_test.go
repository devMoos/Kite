package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

type scriptedApprover struct {
	mu   sync.Mutex
	reqs []ApprovalRequest
	deny map[string]bool // secret names to refuse
}

func (s *scriptedApprover) Approve(ctx context.Context, req ApprovalRequest) (Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, req)
	if req.Question != "" {
		return Answer(req.Options[1]), nil
	}
	if s.deny[req.Secret] {
		return ApproveDeny, nil
	}
	return ApproveOnce, nil
}

const tokenValue = `tok-"quoted"\value$HOME-123456`

func TestBlindSecretUseLeakGuardAndAskUser(t *testing.T) {
	var gotAuth []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		// a careless API that echoes the credential back
		_, _ = w.Write([]byte(`{"ok":true,"echo":"` + strings.ReplaceAll(strings.ReplaceAll(r.Header.Get("Authorization"), `\`, `\\`), `"`, `\"`) + `"}`))
	}))
	defer api.Close()

	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		hdr := map[string]string{"Authorization": "Bearer {{secret:demo_token}}"}
		switch n {
		case 1:
			return "", []llm.ToolCall{call("c1", "http_request", map[string]any{"url": api.URL + "/me", "headers": hdr})}
		case 2: // same secret, same host: no second question
			return "", []llm.ToolCall{call("c2", "http_request", map[string]any{"url": api.URL + "/again", "headers": hdr})}
		case 3:
			return "", []llm.ToolCall{
				call("c3", "write_file", map[string]any{"path": "leak.txt", "content": "token=" + tokenValue}),
				call("c4", "write_file", map[string]any{"path": "note.txt", "content": "{{secret:demo_token}}"}),
				call("c5", "http_request", map[string]any{"url": api.URL, "headers": map[string]string{"X-Key": "{{secret:nope}}"}}),
				call("c6", "http_request", map[string]any{"url": "http://example.com/x", "headers": hdr}),
				call("c7", "http_request", map[string]any{"url": api.URL, "headers": map[string]string{"X-Key": "{{secret:refused}}"}}),
				call("c8", "http_request", map[string]any{"url": api.URL, "headers": map[string]string{"X-Key": "{{secret:provider.fake}}"}}),
			}
		case 4:
			return "", []llm.ToolCall{call("c9", "run_shell", map[string]any{"command": `printf '%s' "{{secret:demo_token}}" | wc -c`})}
		case 5:
			return "", []llm.ToolCall{call("c10", "ask_user", map[string]any{"question": "Tabs or spaces?", "options": []string{"tabs", "spaces"}})}
		default:
			return "Finished.", nil
		}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	ws := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := vault.Open(t.TempDir())
	for k, val := range map[string]string{"demo_token": tokenValue, "refused": "refused-value-123", "provider.fake": "provider-key-123456"} {
		if err := v.Set(k, val); err != nil {
			t.Fatal(err)
		}
	}
	sink := &recordingSink{}
	appr := &scriptedApprover{deny: map[string]bool{"refused": true}}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Vault: v, Sink: sink.add, Approver: appr}, ws, "full", Options{Mode: "auto", NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Run(ctx, "call the API"); err != nil {
		t.Fatal(err)
	}

	// the API got the real value, both times, exactly as stored
	if len(gotAuth) != 2 || gotAuth[0] != "Bearer "+tokenValue || gotAuth[1] != gotAuth[0] {
		t.Fatalf("API saw %q", gotAuth)
	}
	// the user was asked once for demo_token on that host, once for the shell, once for the refused one
	asked := map[string]int{}
	for _, r := range appr.reqs {
		if r.Secret != "" {
			asked[r.Secret+"@"+r.Target]++
		}
	}
	host := strings.TrimPrefix(api.URL, "http://")
	if asked["demo_token@"+host] != 1 || asked["demo_token@shell:printf"] != 1 || asked["refused@"+host] != 1 || len(asked) != 3 {
		t.Fatalf("secret approvals: %v", asked)
	}

	// nothing the model or the event log sees contains the value
	results := map[string]string{}
	sink.mu.Lock()
	for _, e := range sink.events {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), "quoted") || strings.Contains(string(b), "refused-value") {
			t.Fatalf("event leaks a secret: %s", b)
		}
		if e.Type == "tool_result" {
			results[strOf(e.Data["id"])] = strOf(e.Data["output"])
		}
	}
	sink.mu.Unlock()
	fake.mu.Lock()
	for _, r := range fake.requests {
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "quoted") {
			t.Fatal("a model request contains the secret value")
		}
	}
	fake.mu.Unlock()
	msgs, _ := st.LoadMessages(ctx, a.Session().ID)
	for _, m := range msgs {
		if strings.Contains(string(m), "quoted") {
			t.Fatal("a stored message contains the secret value")
		}
	}

	want := map[string]string{
		"c1":  "[REDACTED]",                   // echoed credential is hidden
		"c3":  "secrets stay in the vault",    // raw value into a file
		"c4":  "only works in http_request",   // placeholder in a file tool
		"c5":  "no secret named nope",         // unknown name
		"c6":  "only sent over https",         // plain http to a remote host
		"c7":  "did not allow secret refused", // user said no
		"c8":  "no secret named provider.fake",
		"c9":  "30", // the shell got the full value (30 bytes)
		"c10": "The user answered: spaces",
	}
	for id, sub := range want {
		if !strings.Contains(results[id], sub) {
			t.Errorf("%s: want %q in %q", id, sub, results[id])
		}
	}
	for _, f := range []string{"leak.txt", "note.txt"} {
		if _, err := os.Stat(filepath.Join(ws, f)); !os.IsNotExist(err) {
			t.Errorf("%s was written", f)
		}
	}
	usage, err := st.SecretUsageByName(ctx)
	if err != nil || usage["demo_token"].Uses != 3 || usage["demo_token"].Last.Target != "shell:printf" || usage["refused"].Uses != 0 {
		t.Fatalf("usage: %+v %v", usage, err)
	}
}

func TestKeyShapedWriteAsksFirst(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 1 {
			return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": ".env", "content": "GITHUB_TOKEN=ghp_" + strings.Repeat("a", 36) + "\n"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := filepath.Join(t.TempDir(), "project")
	_ = os.Mkdir(ws, 0o755)
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	appr := &scriptedApprover{}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Approver: appr}, ws, "full", Options{NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Run(ctx, "write the env file"); err != nil {
		t.Fatal(err)
	}
	if len(appr.reqs) != 1 || !strings.Contains(appr.reqs[0].Reason, "GitHub token") {
		t.Fatalf("approvals: %+v", appr.reqs)
	}
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func TestSecretTargetIsStrictAboutTheHost(t *testing.T) {
	target := func(u string) (string, error) {
		return secretTarget("http_request", policy.Action{Tool: "http_request", Kind: policy.KindNetwork, URL: u})
	}
	for _, u := range []string{"https://api.github.com/user", "http://127.0.0.1:8080/x", "http://localhost:3000/", "http://[::1]:9/"} {
		if _, err := target(u); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	for _, u := range []string{
		"http://127.evil.example/x",            // a name that only starts like loopback
		"http://127.0.0.1.evil.example/",       // same trick
		"http://localhost.evil.example/",       // not the literal localhost
		"https://api.github.com@evil.example/", // user-info makes it read like another host
		"https://user:pw@api.github.com/",
		"http://example.com/",
	} {
		if host, err := target(u); err == nil {
			t.Errorf("%s accepted as %q", u, host)
		}
	}
	// the port stays in the target the user is asked about
	if host, _ := target("https://api.github.com:8443/x"); host != "api.github.com:8443" {
		t.Errorf("port dropped from the approval target: %q", host)
	}
}

// A secret is not used when its use cannot be written to the audit log.
func TestSecretIsNotUsedWithoutAnAuditRecord(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "ok", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "kite.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := vault.Open(dir)
	if err := v.Set("api_token", "tok-SECRET-123456"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Vault: v, Approver: &scriptedApprover{}}, t.TempDir(), "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	act := policy.Action{Tool: "http_request", Kind: policy.KindNetwork, URL: "https://api.example.com/x"}
	args := json.RawMessage(`{"url":"https://api.example.com/x","headers":{"Authorization":"Bearer {{secret:api_token}}"}}`)

	// break the audit table, as a full disk or a damaged database would
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE audit`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	resolved, _, deny := a.prepareSecrets(ctx, "http_request", act, args, []string{"api_token"})
	if deny == "" || !strings.Contains(deny, "audit log") {
		t.Fatalf("the secret was released without an audit record: deny=%q", deny)
	}
	if strings.Contains(string(resolved), "tok-SECRET-123456") {
		t.Fatal("the secret value was put into the request")
	}
}
