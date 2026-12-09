package connect

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/vault"
)

// A service with two keys gets both on every request, and neither reaches the
// model when the service echoes them back in an error.
func TestExtraSecretsAreSentAndHidden(t *testing.T) {
	var gotAPI, gotApp, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPI, gotApp, gotQuery = r.Header.Get("X-Api-Key"), r.Header.Get("X-App-Key"), r.URL.Query().Get("tenant")
		if r.URL.Path == "/boom" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"bad keys api-key-1234567 app-key-7654321 tenant-key-555555"}`)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `auth:
  type: header
  name: X-Api-Key
  also:
    - {name: app_key, header: X-App-Key, prefix: "App "}
    - {name: tenant, query: tenant}
operations:
  - {name: ping, description: Ping., path: /ping}
  - {name: boom, description: Fails., path: /boom}
`)
	if _, err := NewConnection(p, Credentials{Token: "api-key-1234567", Extra: map[string]string{"app_key": "x"}}); err == nil || !strings.Contains(err.Error(), "tenant") {
		t.Fatalf("a missing extra secret must be refused by name, got %v", err)
	}
	if _, err := NewConnection(p, Credentials{Token: "api-key-1234567", Extra: map[string]string{"app_key": "x", "tenant": "y", "other": "z"}}); err == nil {
		t.Fatal("an extra secret the provider does not declare must be refused")
	}
	conn, err := NewConnection(p, Credentials{Token: "api-key-1234567", Extra: map[string]string{"app_key": "app-key-7654321", "tenant": "tenant-key-555555"}})
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(p, conn, nil)
	if _, err := call(t, c, "ping", ""); err != nil {
		t.Fatal(err)
	}
	if gotAPI != "api-key-1234567" || gotApp != "App app-key-7654321" || gotQuery != "tenant-key-555555" {
		t.Fatalf("keys sent as %q, %q, %q", gotAPI, gotApp, gotQuery)
	}
	_, err = call(t, c, "boom", "")
	if err == nil {
		t.Fatal("expected the failure")
	}
	for _, s := range conn.Secrets() {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("the error shows a secret: %v", err)
		}
	}
}

// A token that is part of the address (Telegram) is placed in the path and is
// never shown, also not in its escaped form inside an error.
func TestPathTokenIsPlacedAndHidden(t *testing.T) {
	const token = "123456:AA-secret/part"
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		if strings.HasSuffix(r.URL.Path, "/fail") {
			w.WriteHeader(404)
			io.WriteString(w, `{"ok":false,"description":"no method at `+r.URL.EscapedPath()+`"}`)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("a path token must not also be sent as a header")
		}
		io.WriteString(w, `{"ok":true,"result":{"id":7}}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL+"/bot{token}", `auth: {type: path}
ok_field: ok
error_field: description
test: /getMe
operations:
  - {name: get_me, description: Me., path: /getMe}
  - {name: fail, description: Fails., path: /fail}
`)
	c := client(p, token)
	out, err := call(t, c, "get_me", "")
	if err != nil || !strings.Contains(out, `"id":7`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
	if path != "/bot123456:AA-secret%2Fpart/getMe" {
		t.Fatalf("path was %q", path)
	}
	if err := c.Test(context.Background()); err != nil {
		t.Fatalf("test request: %v", err)
	}
	_, err = call(t, c, "fail", "")
	if err == nil {
		t.Fatal("expected the failure")
	}
	if strings.Contains(err.Error(), "AA-secret") {
		t.Fatalf("the error shows the token: %v", err)
	}
	if _, err := Parse([]byte("name: x\ntitle: X\nbase_url: https://h.example\nauth: {type: path}\noperations:\n  - {name: a, description: A., path: /a}\n")); err == nil {
		t.Fatal("auth type path without {token} in base_url must be refused")
	}
}

// Fixed values, the provider's query, and an argument that is the whole body.
func TestFixedQueryAndWholeBody(t *testing.T) {
	var query, body, method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		query, body, method = r.URL.RawQuery, string(b), r.Method
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `auth: {type: bearer}
query: {api-version: "7.1"}
operations:
  - name: search
    description: Search.
    method: POST
    read_only: true
    path: /search
    fixed: {kind: issue, limit: 5}
    params:
      - {name: text, in: body, required: true}
  - name: put_doc
    description: Replace a document.
    method: PUT
    path: /docs/{id}
    params:
      - {name: id, required: true}
      - {name: doc, in: body, as: ".", type: object, required: true}
  - name: list
    description: List.
    path: /list
    params:
      - {name: version, as: api-version, description: Override.}
`)
	c := client(p, "t")
	if _, err := call(t, c, "search", `{"text":"hi"}`); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	if got["text"] != "hi" || got["kind"] != "issue" || got["limit"] != float64(5) {
		t.Fatalf("body was %s", body)
	}
	if query != "api-version=7.1" {
		t.Fatalf("query was %q", query)
	}
	if _, err := call(t, c, "put_doc", `{"id":"a1","doc":{"title":"T","tags":["x"]}}`); err != nil {
		t.Fatal(err)
	}
	if method != "PUT" || body != `{"tags":["x"],"title":"T"}` {
		t.Fatalf("%s body was %s", method, body)
	}
	if _, err := call(t, c, "list", `{"version":"8.0"}`); err != nil {
		t.Fatal(err)
	}
	if query != "api-version=7.1" {
		t.Fatalf("the provider's query is fixed and an argument must not replace it, got %q", query)
	}
}

// Page numbering that starts at zero, the rest of the envelope, and a
// continuation named by the argument, not by the wire parameter.
func TestFirstPageRestAndHintNames(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pg := r.URL.Query().Get("pageNumber")
		pages = append(pages, pg)
		if pg == "" || pg == "0" {
			io.WriteString(w, `{"total":3,"items":[{"id":1},{"id":2}]}`)
			return
		}
		io.WriteString(w, `{"total":3,"items":[{"id":3}]}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `auth: {type: bearer}
pagination: {type: page, page_param: pageNumber, limit_param: size, first_page: 0}
operations:
  - name: list
    description: List.
    path: /list
    paginate: true
    items: items
    params:
      - {name: page, as: pageNumber, type: integer}
      - {name: size, type: integer, default: 2}
`)
	c := client(p, "t")
	out, err := call(t, c, "list", "")
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Items []map[string]any `json:"items"`
		More  bool             `json:"more"`
		Next  map[string]any   `json:"next"`
		Rest  map[string]any   `json:"rest"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if len(env.Items) != 2 || !env.More || env.Next["page"] != float64(1) || env.Rest["total"] != float64(3) {
		t.Fatalf("first page: %s", out)
	}
	if _, has := env.Next["pageNumber"]; has {
		t.Fatalf("the continuation uses the wire name: %s", out)
	}
	out, err = call(t, c, "list", `{"pages":3}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"id":3`) || strings.Contains(out, `"more":true`) {
		t.Fatalf("all pages: %s", out)
	}
	if got := strings.Join(pages, ","); got != ",,1" && got != ",0,1" {
		t.Fatalf("pages asked: %q", got)
	}
}

// Two processes renewing the same token must not both spend the refresh
// token: the second waits for the lock and uses what the first stored.
func TestRefreshIsSerialisedAcrossClients(t *testing.T) {
	var mu sync.Mutex
	renewals := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			mu.Lock()
			renewals++
			n := renewals
			mu.Unlock()
			_ = r.ParseForm()
			if n > 1 || r.Form.Get("refresh_token") != "r1" {
				w.WriteHeader(400)
				io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			time.Sleep(150 * time.Millisecond)
			io.WriteString(w, `{"access_token":"a2","refresh_token":"r2","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer a2" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `auth: {type: bearer}
oauth: {authorize_url: `+srv.URL+`/auth, token_url: `+srv.URL+`/token}
operations:
  - {name: ping, description: Ping., path: /ping}
`)
	dir := t.TempDir()
	store := NewStore(vault.Open(dir))
	conn := &Connection{Name: "fake", Provider: "fake", Token: "a1", Refresh: "r1", Expiry: time.Now().Add(-time.Minute), ClientID: "id"}
	if err := store.Put(conn); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		own, err := store.Get("fake")
		if err != nil {
			t.Fatal(err)
		}
		c := NewClient(p, own, store)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = c.Call(context.Background(), &p.Operations[0], nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("client %d: %v", i, err)
		}
	}
	if renewals != 1 {
		t.Fatalf("the token was renewed %d times", renewals)
	}
	saved, _ := store.Get("fake")
	if saved.Token != "a2" || saved.Refresh != "r2" {
		t.Fatalf("stored %q / %q", saved.Token, saved.Refresh)
	}
}

// Microsoft Graph names the next page with a full address under a key that
// has a dot in it.
func TestNextLinkUnderADottedKey(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("$skiptoken") == "" {
			io.WriteString(w, `{"value":[{"id":"a"}],"@odata.nextLink":"`+srv.URL+`/me/messages?$skiptoken=X1"}`)
			return
		}
		io.WriteString(w, `{"value":[{"id":"b"}]}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `auth: {type: bearer}
pagination: {type: cursor, cursor_path: "@odata.nextLink"}
operations:
  - {name: list, description: List., path: /me/messages, items: value, paginate: true}
`)
	out, err := call(t, client(p, "t"), "list", `{"pages":5}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"id":"a"`) || !strings.Contains(out, `"id":"b"`) || strings.Contains(out, `"more":true`) {
		t.Fatalf("got %s", out)
	}
	c := LoadCatalog("")
	ms, _ := c.Get("microsoft")
	if ms.Pagination == nil || ms.Pagination.CursorPath != "@odata.nextLink" {
		t.Fatal("the Microsoft definition must follow @odata.nextLink")
	}
}

// A few new built-in definitions, pointed at a local stand-in: the headers,
// account values and body shapes their services expect.
func TestNewBuiltinsSendWhatTheServiceExpects(t *testing.T) {
	type got struct{ method, path, query, auth, key, version, beta, body string }
	var last got
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last = got{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), r.Header.Get("anthropic-beta"), string(b)}
		io.WriteString(w, `{"data":[],"has_more":false}`)
	}))
	defer srv.Close()
	cat := LoadCatalog("")
	use := func(name string, conn *Connection) *Client {
		p, ok := cat.Get(name)
		if !ok {
			t.Fatalf("%s missing", name)
		}
		cp := *p
		cp.BaseURL = srv.URL
		conn.Provider = name
		c := NewClient(&cp, conn, nil)
		c.wait = func(context.Context, time.Duration) error { return nil }
		return c
	}
	c := use("anthropic", &Connection{Name: "a", Token: "sk-ant-test-123456"})
	if _, err := call(t, c, "count_tokens", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`); err != nil {
		t.Fatal(err)
	}
	if last.key != "sk-ant-test-123456" || last.auth != "" || last.version != "2023-06-01" || !strings.Contains(last.body, `"messages":[{`) {
		t.Errorf("anthropic: %+v", last)
	}
	if _, err := call(t, c, "list_files", ""); err != nil {
		t.Fatal(err)
	}
	if last.beta == "" {
		t.Error("anthropic files: no beta header")
	}
	c = use("mixpanel", &Connection{Name: "m", User: "svc.user", Token: "secret-123456", Vars: map[string]string{"project_id": "42"}})
	if _, err := call(t, c, "event_names", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(last.query, "project_id=42") || !strings.HasPrefix(last.auth, "Basic ") {
		t.Errorf("mixpanel: %+v", last)
	}
	c = use("box", &Connection{Name: "b", Token: "box-token-123456"})
	if _, err := call(t, c, "add_comment", `{"file_id":"9","message":"ok"}`); err != nil {
		t.Fatal(err)
	}
	if last.body != `{"item":{"id":"9","type":"file"},"message":"ok"}` {
		t.Errorf("box comment body: %s", last.body)
	}
	c = use("miro", &Connection{Name: "mi", Token: "miro-token-123456"})
	if _, err := call(t, c, "create_sticky_note", `{"board_id":"b1","content":"Hi","x":10}`); err != nil {
		t.Fatal(err)
	}
	if last.path != "/boards/b1/sticky_notes" || !strings.Contains(last.body, `"data":{"content":"Hi"}`) || !strings.Contains(last.body, `"position":{"x":10}`) {
		t.Errorf("miro: %+v", last)
	}
}
