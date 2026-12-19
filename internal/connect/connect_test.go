package connect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/vault"
)

func provider(t *testing.T, base, extra string) *Provider {
	t.Helper()
	p, err := Parse([]byte("name: fake\ntitle: Fake\nbase_url: " + base + "\n" + extra))
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	return p
}

func client(p *Provider, token string) *Client {
	c := NewClient(p, &Connection{Name: "fake", Provider: p.Name, Token: token}, nil)
	c.wait = func(context.Context, time.Duration) error { return nil }
	return c
}

func call(t *testing.T, c *Client, op string, args string) (string, error) {
	t.Helper()
	o, ok := c.P.Op(op)
	if !ok {
		t.Fatalf("no operation %s", op)
	}
	m := map[string]any{}
	if args != "" {
		if err := json.Unmarshal([]byte(args), &m); err != nil {
			t.Fatal(err)
		}
	}
	return c.Call(context.Background(), o, m)
}

// Every built-in definition must load, and its tools must have names a model
// provider accepts.
func TestBuiltinCatalogIsValid(t *testing.T) {
	c := LoadCatalog("")
	if len(c.Problems) > 0 {
		t.Fatalf("built-in providers with mistakes:\n%s", strings.Join(c.Problems, "\n"))
	}
	if _, ok := c.Get("github"); !ok {
		t.Fatal("github is missing from the catalog")
	}
	entries, _ := builtin.ReadDir("providers")
	if len(entries) != len(c.Names()) {
		t.Fatalf("%d files but %d providers: two files share a name", len(entries), len(c.Names()))
	}
	for _, name := range c.Names() {
		p, _ := c.Get(name)
		if p.Title == "" || p.Docs == "" {
			t.Errorf("%s: title and docs are required for a built-in provider", name)
		}
		if p.Auth.Type != "none" && p.Auth.Help == "" {
			t.Errorf("%s: auth.help must say where the credential comes from", name)
		}
		seen := map[string]bool{}
		for i := range p.Operations {
			op := &p.Operations[i]
			n := ToolName(name, op.Name)
			if len(n) > 64 || seen[n] {
				t.Errorf("%s: tool name %q is too long or repeated", name, n)
			}
			seen[n] = true
			var schema map[string]any
			if err := json.Unmarshal(Schema(p, op), &schema); err != nil {
				t.Errorf("%s/%s: schema: %v", name, op.Name, err)
			}
			if !op.IsReadOnly() && op.method() == "GET" {
				t.Errorf("%s/%s: a GET marked as changing data", name, op.Name)
			}
			if op.IsReadOnly() && op.GraphQL == "" && op.method() != "GET" && op.method() != "HEAD" && op.ReadOnly == nil {
				t.Errorf("%s/%s: read-only without saying so", name, op.Name)
			}
			if op.method() == "DELETE" && !op.Destructive {
				t.Errorf("%s/%s: a DELETE must be marked destructive", name, op.Name)
			}
		}
	}
}

func TestCallPlacesArgumentsAndAuthenticates(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		fmt.Fprint(w, `{"number":7,"title":"t","html_url":"u","huge":"xxxxxxxx","user":{"login":"ann"},"labels":[{"name":"bug"},{"name":"p1"}]}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `
auth: {type: bearer}
headers: {X-Api-Version: "3"}
operations:
  - name: create_issue
    description: Open an issue.
    method: POST
    path: /repos/{owner}/{repo}/issues
    pick: [number, user.login, labels.name]
    params:
      - {name: owner, required: true}
      - {name: repo, required: true}
      - {name: title, required: true}
      - {name: summary, as: fields.summary}
      - {name: notify, in: query, type: boolean}
      - {name: kind, default: task}
`)
	c := client(p, "tok-123")
	out, err := call(t, c, "create_issue", `{"owner":"a/b","repo":"r","title":"Hello","summary":"S","notify":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "POST" || got.URL.EscapedPath() != "/repos/a%2Fb/r/issues" || got.URL.Query().Get("notify") != "true" {
		t.Fatalf("request: %s %s?%s", got.Method, got.URL.EscapedPath(), got.URL.RawQuery)
	}
	if got.Header.Get("Authorization") != "Bearer tok-123" || got.Header.Get("X-Api-Version") != "3" {
		t.Fatalf("headers: %v", got.Header)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	if sent["title"] != "Hello" || sent["kind"] != "task" || sent["fields"].(map[string]any)["summary"] != "S" || sent["owner"] != nil {
		t.Fatalf("body: %s", body)
	}
	if strings.Contains(out, "huge") || !strings.Contains(out, `"user.login":"ann"`) || !strings.Contains(out, `"labels.name":["bug","p1"]`) {
		t.Fatalf("output is not the short form: %s", out)
	}
	if all, _ := call(t, c, "create_issue", `{"owner":"a","repo":"r","title":"x","all_fields":true}`); !strings.Contains(all, "huge") {
		t.Fatalf("all_fields did not return everything: %s", all)
	}

	// mistakes the model can fix are named
	for args, want := range map[string]string{
		`{"owner":"a","repo":"r"}`:                            "title is required",
		`{"owner":"a","repo":"r","title":"x","colour":"red"}`: "unknown argument colour",
		`{"owner":"..","repo":"r","title":"x"}`:               "not allowed in a path",
		`{"owner":"../admin","repo":"r","title":"x"}`:         "not allowed in a path",
		`{"owner":"a","repo":"r","title":"x","notify":"yes"}`: "notify must be a boolean",
	} {
		if _, err := call(t, c, "create_issue", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", args, err, want)
		}
	}
}

func TestLinkPaginationStaysOnTheHost(t *testing.T) {
	var evil atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evil.Add(1)
		fmt.Fprint(w, `[]`)
	}))
	defer other.Close()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("page %s came without the token", r.URL.Query().Get("page"))
		}
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("Link", fmt.Sprintf(`<%s/items?page=2>; rel="next", <%s/items?page=9>; rel="last"`, srv.URL, srv.URL))
			fmt.Fprint(w, `[{"id":1},{"id":2}]`)
		case "2":
			w.Header().Set("Link", fmt.Sprintf(`<%s/items?page=3>; rel="next"`, srv.URL))
			fmt.Fprint(w, `[{"id":3}]`)
		case "empty":
			w.Header().Set("Link", fmt.Sprintf(`<%s/items?page=1>; rel="previous"; results="false", <%s/items?page=2>; rel="next"; results="false"; cursor="0:100:0"`, srv.URL, srv.URL))
			fmt.Fprint(w, `[{"id":9}]`)
		case "3":
			// a response that tries to carry the token away
			w.Header().Set("Link", fmt.Sprintf(`<%s/steal>; rel="next"`, other.URL))
			fmt.Fprint(w, `[{"id":4}]`)
		}
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `
auth: {type: bearer}
pagination: {type: link}
operations:
  - name: list
    description: List.
    path: /items
    paginate: true
    params: [{name: page}]
`)
	c := client(p, "k")
	out, err := call(t, c, "list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"count":2`) || !strings.Contains(out, `"more":true`) || !strings.Contains(out, `"next":{"page":"2"}`) {
		t.Fatalf("one page: %s", out)
	}
	out, err = call(t, c, "list", `{"pages":10}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"count":4`) || strings.Contains(out, `"more"`) {
		t.Fatalf("all pages: %s", out)
	}
	if out, err := call(t, c, "list", `{"page":"empty"}`); err != nil || strings.Contains(out, "more") {
		t.Fatalf("a next link marked as having no results: %s %v", out, err)
	}
	if evil.Load() != 0 {
		t.Fatal("a next link to another host was followed")
	}
}

func TestCursorAndOffsetPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cursor":
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprint(w, `{"ok":true,"members":[{"id":"a"}],"meta":{"next":"c2"}}`)
			case "c2":
				fmt.Fprint(w, `{"ok":true,"members":[{"id":"b"}],"meta":{"next":""}}`)
			}
		case "/offset":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			start, _ := in["startAt"].(float64)
			if start == 0 {
				fmt.Fprint(w, `{"issues":[{"k":1},{"k":2}]}`)
			} else if start == 2 {
				fmt.Fprint(w, `{"issues":[{"k":3}]}`)
			} else {
				t.Errorf("unexpected startAt %v", start)
			}
		case "/after":
			switch r.URL.Query().Get("starting_after") {
			case "":
				fmt.Fprint(w, `{"data":[{"id":"cus_1"},{"id":"cus_2"}],"has_more":true}`)
			case "cus_2":
				fmt.Fprint(w, `{"data":[{"id":"cus_3"}],"has_more":false}`)
			default:
				t.Errorf("unexpected starting_after %q", r.URL.Query().Get("starting_after"))
			}
		case "/fail":
			fmt.Fprint(w, `{"ok":false,"error":"channel_not_found"}`)
		}
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `
auth: {type: bearer}
ok_field: ok
error_field: error
pagination: {type: cursor, cursor_path: meta.next, cursor_param: cursor}
operations:
  - name: members
    description: Members.
    path: /cursor
    paginate: true
    items: members
  - name: fail
    description: Fails.
    path: /fail
`)
	c := client(p, "k")
	if out, err := call(t, c, "members", `{}`); err != nil || !strings.Contains(out, `"next":{"cursor":"c2"}`) {
		t.Fatalf("first page: %s %v", out, err)
	}
	if out, err := call(t, c, "members", `{"cursor":"c2"}`); err != nil || !strings.Contains(out, `"id":"b"`) || strings.Contains(out, "more") {
		t.Fatalf("second page by cursor: %s %v", out, err)
	}
	if out, err := call(t, c, "members", `{"pages":5}`); err != nil || !strings.Contains(out, `"count":2`) {
		t.Fatalf("both pages: %s %v", out, err)
	}
	if _, err := call(t, c, "fail", `{}`); err == nil || !strings.Contains(err.Error(), "channel_not_found") {
		t.Fatalf("a 200 that says ok:false must be an error, got %v", err)
	}

	p = provider(t, srv.URL, `
auth: {type: bearer}
pagination: {type: offset, offset_param: startAt, limit_param: maxResults, in: body}
operations:
  - name: search
    description: Search.
    method: POST
    read_only: true
    path: /offset
    paginate: true
    items: issues
    params: [{name: maxResults, type: integer, default: 2}]
`)
	if out, err := call(t, client(p, "k"), "search", `{"pages":5}`); err != nil || !strings.Contains(out, `"count":3`) || strings.Contains(out, "more") {
		t.Fatalf("offset paging: %s %v", out, err)
	}

	p = provider(t, srv.URL, `
auth: {type: bearer}
pagination: {type: cursor, last_item: id, cursor_param: starting_after, more_path: has_more}
operations:
  - {name: customers, description: Customers., path: /after, paginate: true, items: data}
`)
	if out, err := call(t, client(p, "k"), "customers", `{}`); err != nil || !strings.Contains(out, `"next":{"starting_after":"cus_2"}`) {
		t.Fatalf("continue after the last item: %s %v", out, err)
	}
	if out, err := call(t, client(p, "k"), "customers", `{"pages":3}`); err != nil || !strings.Contains(out, `"count":3`) || strings.Contains(out, `"more":true`) {
		t.Fatalf("continue after the last item, all pages: %s %v", out, err)
	}
}

func TestRetriesHonourRetryAfter(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(429)
		case 2:
			w.WriteHeader(503)
		default:
			fmt.Fprint(w, `{"ok":1}`)
		}
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `
auth: {type: bearer}
operations:
  - {name: get, description: Get., path: /x}
  - {name: post, description: Post., method: POST, path: /x}
`)
	c := client(p, "k")
	var waits []time.Duration
	c.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	if out, err := call(t, c, "get", ""); err != nil || out != `{"ok":1}` {
		t.Fatalf("%s %v", out, err)
	}
	if len(waits) != 2 || waits[0] != 2*time.Second {
		t.Fatalf("waits: %v", waits)
	}
	// a write is not repeated after a server error: it may have happened
	n.Store(1)
	if _, err := call(t, c, "post", ""); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("a POST answered 503 must fail once, got %v", err)
	}
	if n.Load() != 2 {
		t.Fatalf("the POST was sent %d times", n.Load()-1)
	}
	// a wait longer than the cap is reported, not slept
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(429)
	}))
	defer srv2.Close()
	c2 := client(provider(t, srv2.URL, "auth: {type: bearer}\noperations:\n  - {name: get, description: Get., path: /x}\n"), "k")
	if _, err := call(t, c2, "get", ""); err == nil || !strings.Contains(err.Error(), "try later") {
		t.Fatalf("got %v", err)
	}
}

func TestOAuthSignInRefreshAndStore(t *testing.T) {
	var challenge string
	var apiCalls, refreshes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "cid" || r.Form.Get("client_secret") != "csecret" {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "the-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
			fmt.Fprint(w, `{"access_token":"at-1","refresh_token":"rt-1","expires_in":3600}`)
		case "refresh_token":
			n := refreshes.Add(1)
			if r.Form.Get("refresh_token") != fmt.Sprintf("rt-%d", n) {
				http.Error(w, `{"error":"invalid_grant","error_description":"used refresh token"}`, 400)
				return
			}
			fmt.Fprintf(w, `{"access_token":"at-%d","refresh_token":"rt-%d","expires_in":3600}`, n+1, n+1)
		}
	})
	mux.HandleFunc("/me", func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		// at-2 is revoked on the server side although it has not expired
		if tok := r.Header.Get("Authorization"); tok == "Bearer at-2" || !strings.HasPrefix(tok, "Bearer at-") {
			w.WriteHeader(401)
			return
		}
		fmt.Fprintf(w, `{"token":%q}`, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := provider(t, srv.URL, `
auth: {type: bearer}
oauth:
  authorize_url: https://login.example.com/authorize
  token_url: `+srv.URL+`/token
  scopes: [read, write]
  params: {access_type: offline}
test: /me
operations:
  - {name: me, description: Me., path: /me}
`)
	store := NewStore(vault.Open(t.TempDir()))
	conn := &Connection{Name: "fake", Provider: "fake", ClientID: "cid", ClientSecret: "csecret"}
	login, err := StartLogin(p, conn, "http://127.0.0.1:8737/callback")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(login.URL)
	q := u.Query()
	challenge = q.Get("code_challenge")
	if u.Host != "login.example.com" || q.Get("client_id") != "cid" || q.Get("scope") != "read write" || q.Get("code_challenge_method") != "S256" ||
		challenge == "" || q.Get("access_type") != "offline" || q.Get("redirect_uri") != "http://127.0.0.1:8737/callback" || strings.Contains(login.URL, "csecret") {
		t.Fatalf("authorize address: %s", login.URL)
	}
	ctx := context.Background()
	if err := login.Finish(ctx, http.DefaultClient, "http://127.0.0.1:8737/callback?code=the-code&state=forged"); err == nil {
		t.Fatal("an answer with another state was accepted")
	}
	if err := login.Finish(ctx, http.DefaultClient, "http://127.0.0.1:8737/callback?code=the-code&state="+q.Get("state")); err != nil {
		t.Fatal(err)
	}
	if conn.Token != "at-1" || conn.Refresh != "rt-1" || conn.Expiry.IsZero() {
		t.Fatalf("connection after sign-in: %+v", conn)
	}
	if err := store.Put(conn); err != nil {
		t.Fatal(err)
	}

	c := NewClient(p, conn, store)
	var told []string
	c.OnSecret = func(s string) { told = append(told, s) }
	if out, err := call(t, c, "me", ""); err != nil || out != `{"token":"at-1"}` {
		t.Fatalf("%s %v", out, err)
	}
	// the token is about to expire: it is renewed before the request
	conn.Expiry = time.Now().Add(10 * time.Second)
	if err := store.Put(conn); err != nil {
		t.Fatal(err)
	}
	// at-2 is refused by the API, so the same call renews once more
	if out, err := call(t, c, "me", ""); err != nil || out != `{"token":"at-3"}` {
		t.Fatalf("after renewal: %s %v", out, err)
	}
	if refreshes.Load() != 2 {
		t.Fatalf("%d renewals, want 2 (one for expiry, one for the 401)", refreshes.Load())
	}
	saved, err := store.Get("fake")
	if err != nil || saved.Token != "at-3" || saved.Refresh != "rt-3" {
		t.Fatalf("the renewed token was not saved: %+v %v", saved, err)
	}
	if strings.Join(told, ",") != "at-2,rt-2,at-3,rt-3" {
		t.Fatalf("new tokens were not reported for hiding: %v", told)
	}
	// a second Kite with the old state picks up the stored token instead of
	// spending a refresh token that was already used
	stale := NewClient(p, &Connection{Name: "fake", Provider: "fake", ClientID: "cid", ClientSecret: "csecret", Token: "at-1", Refresh: "rt-1", Expiry: time.Now().Add(-time.Minute)}, store)
	if out, err := call(t, stale, "me", ""); err != nil || out != `{"token":"at-3"}` {
		t.Fatalf("second process: %s %v", out, err)
	}
	if refreshes.Load() != 2 {
		t.Fatal("the second process renewed although a fresh token was stored")
	}
	// the store on disk shows no token
	if err := c.Test(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialNeverLeavesTheHost(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != "" || strings.Contains(r.URL.RawQuery, "sekret") {
			leaked.Add(1)
		}
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
			return
		}
		fmt.Fprint(w, `{"path":"`+r.URL.EscapedPath()+`"}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `
auth: {type: header, name: X-Key}
operations:
  - {name: redirect, description: Redirects away., path: /redirect}
  - name: file
    description: A file.
    path: /files/{path}
    params: [{name: path, required: true, slashes: true}]
`)
	c := client(p, "sekret")
	if _, err := call(t, c, "redirect", ""); err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("a redirect to another host must be refused, got %v", err)
	}
	if out, err := call(t, c, "file", `{"path":"docs/a b.md"}`); err != nil || !strings.Contains(out, "/files/docs/a%20b.md") {
		t.Fatalf("%s %v", out, err)
	}
	if _, err := call(t, c, "file", `{"path":"../../admin"}`); err == nil {
		t.Fatal("a path that climbs out was accepted")
	}
	ctx := context.Background()
	for _, path := range []string{"//" + strings.TrimPrefix(other.URL, "http://") + "/x", "/a/../b", "/x?y=1", "relative", `/\evil`} {
		if _, err := c.Raw(ctx, "GET", path, nil, nil); err == nil {
			t.Errorf("raw path %q was accepted", path)
		}
	}
	if out, err := c.Raw(ctx, "GET", "/projects/group%2Fname", map[string]any{"a": "b"}, nil); err != nil || !strings.Contains(out, "/projects/group%2Fname") {
		t.Fatalf("an escaped slash in a raw path: %s %v", out, err)
	}
	if leaked.Load() != 0 {
		t.Fatal("the credential reached another host")
	}

	// a key sent in the query is not quoted in transport errors
	p = provider(t, "http://127.0.0.1:1", "auth: {type: query, name: key}\noperations:\n  - {name: get, description: Get., method: POST, path: /x}\n")
	if _, err := call(t, client(p, "sekret"), "get", ""); err == nil || strings.Contains(err.Error(), "sekret") {
		t.Fatalf("error text: %v", err)
	}
}

func TestGraphQLAndFormAndVars(t *testing.T) {
	var body, ctype, host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body, ctype, host = string(b), r.Header.Get("Content-Type"), r.Header.Get("X-Site")
		if strings.Contains(body, "boom") {
			fmt.Fprint(w, `{"errors":[{"message":"no such team"}]}`)
			return
		}
		fmt.Fprint(w, `{"data":{"issues":{"nodes":[{"id":"1"}]}}}`)
	}))
	defer srv.Close()
	p := provider(t, srv.URL, `
vars: [{name: site, description: Site name}]
auth: {type: basic}
headers: {X-Site: "{site}.example.com"}
operations:
  - name: issues
    description: Issues.
    path: /graphql
    graphql: "query($team: String!) { issues(team: $team) { nodes { id } } }"
    params: [{name: team, required: true}]
  - name: charge
    description: Charge.
    method: POST
    path: /charges
    encoding: form
    params: [{name: amount, type: integer, required: true}, {name: tags, type: array, as: "tags[]"}]
`)
	if op, _ := p.Op("issues"); !op.IsReadOnly() {
		t.Fatal("a GraphQL query is read-only")
	}
	conn := &Connection{Name: "fake", Provider: "fake", User: "u", Token: "pw"}
	c := NewClient(p, conn, nil)
	if _, err := call(t, c, "issues", `{"team":"x"}`); err == nil || !strings.Contains(err.Error(), "site") {
		t.Fatalf("a missing var must stop the call, got %v", err)
	}
	if err := CheckVars(p, map[string]string{"site": "a/b"}); err == nil {
		t.Fatal("a var with a slash was accepted")
	}
	conn.Vars = map[string]string{"site": "acme"}
	if err := CheckVars(p, conn.Vars); err != nil {
		t.Fatal(err)
	}
	out, err := call(t, c, "issues", `{"team":"x"}`)
	if err != nil || out != `{"issues":{"nodes":[{"id":"1"}]}}` || host != "acme.example.com" || !strings.Contains(body, `"variables":{"team":"x"}`) {
		t.Fatalf("%s %v body=%s host=%s", out, err, body, host)
	}
	if _, err := call(t, c, "issues", `{"team":"boom"}`); err == nil || !strings.Contains(err.Error(), "no such team") {
		t.Fatalf("GraphQL errors must fail the call, got %v", err)
	}
	if _, err := call(t, c, "charge", `{"amount":5,"tags":["a","b"]}`); err != nil {
		t.Fatal(err)
	}
	if ctype != "application/x-www-form-urlencoded" || body != "amount=5&tags%5B%5D=a&tags%5B%5D=b" {
		t.Fatalf("form body: %s (%s)", body, ctype)
	}
}

func TestDefinitionMistakesAreFound(t *testing.T) {
	ok := "auth: {type: bearer}\noperations:\n  - {name: get, description: Get., path: /x}\n"
	if _, err := Parse([]byte("name: fine\nbase_url: https://api.example.com\n" + ok)); err != nil {
		t.Fatal(err)
	}
	for name, def := range map[string]string{
		"plain http":            "name: a\nbase_url: http://api.example.com\n" + ok,
		"password in address":   "name: a\nbase_url: https://u:p@api.example.com\n" + ok,
		"unknown field":         "name: a\nbase_url: https://x.example\nsurprise: 1\n" + ok,
		"undeclared var":        "name: a\nbase_url: https://{shop}.example.com\n" + ok,
		"bad name":              "name: A B\nbase_url: https://x.example\n" + ok,
		"no auth":               "name: a\nbase_url: https://x.example\noperations:\n  - {name: get, description: Get., path: /x}\n",
		"no operations":         "name: a\nbase_url: https://x.example\nauth: {type: bearer}\n",
		"no description":        "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, path: /x}\n",
		"path param undeclared": "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: '/x/{id}'}\n",
		"optional path param":   "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: '/x/{id}', params: [{name: id}]}\n",
		"body on GET":           "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: /x, params: [{name: a, in: body}]}\n",
		"query in path":         "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: '/x?a=1'}\n",
		"paginate without rule": "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: /x, paginate: true}\n",
		"reserved param":        "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: /x, params: [{name: pages}]}\n",
		"duplicate operation":   "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: get, description: d, path: /x}\n  - {name: get, description: d, path: /y}\n",
		"taken operation name":  "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noperations:\n  - {name: request, description: d, path: /x}\n",
		"oauth over http":       "name: a\nbase_url: https://x.example\nauth: {type: bearer}\noauth: {authorize_url: 'https://x.example/a', token_url: 'http://x.example/t'}\noperations:\n  - {name: get, description: d, path: /x}\n",
	} {
		if _, err := Parse([]byte(def)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStoreKeepsTokensEncrypted(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(vault.Open(dir))
	if list, err := s.List(); err != nil || len(list) != 0 {
		t.Fatalf("empty store: %v %v", list, err)
	}
	if err := s.Put(&Connection{Name: "Bad Name", Provider: "x"}); err == nil {
		t.Fatal("a bad name was accepted")
	}
	if err := s.Put(&Connection{Name: "work", Provider: "github", Token: "ghp_plaintexttoken"}); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].Token != "ghp_plaintexttoken" {
		t.Fatalf("%v %v", list, err)
	}
	found := false
	entries, _ := filepathGlob(dir)
	for _, f := range entries {
		data, _ := readFile(f)
		found = true
		if strings.Contains(string(data), "ghp_plaintexttoken") {
			t.Fatalf("%s holds the token in the clear", f)
		}
	}
	if !found {
		t.Fatal("nothing was written")
	}
	if ok, err := s.Delete("work"); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
}

func filepathGlob(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

// The connection store obeys the vault's passphrase and shares no names with
// the user's secrets.
func TestStoreIsLockedWithTheVault(t *testing.T) {
	dir := t.TempDir()
	v := vault.Open(dir)
	if err := v.Set("github", "a-user-secret"); err != nil {
		t.Fatal(err)
	}
	s := NewStore(v)
	if err := s.Put(&Connection{Name: "github", Provider: "github", Token: "ghp_abc"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := v.Get("github"); got != "a-user-secret" {
		t.Fatalf("the secret called github is now %q", got)
	}
	if names, _ := v.Names(); len(names) != 1 {
		t.Fatalf("secret names: %v", names)
	}
	if err := v.SetPassphrase("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KITE_PASSPHRASE", "")
	fresh := vault.Open(dir)
	if _, err := NewStore(fresh).List(); err == nil {
		t.Fatal("connections were readable while the vault was locked")
	}
	if err := fresh.Unlock("correct horse"); err != nil {
		t.Fatal(err)
	}
	if list, err := NewStore(fresh).List(); err != nil || len(list) != 1 || list[0].Token != "ghp_abc" {
		t.Fatalf("after unlocking: %v %v", list, err)
	}
}
