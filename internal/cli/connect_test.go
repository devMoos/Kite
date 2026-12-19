package cli

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/vault"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// kite connect from the user's side: a wrong token is not saved, a right one
// is, the browser sign-in ends with a stored, renewable token.
func TestConnectAddTestCallRemove(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/me", func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "Bearer good" && a != "Bearer from-oauth" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `{"login":"ann"}`)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "c0de" || r.Form.Get("client_secret") != "shh" || r.Form.Get("code_verifier") == "" {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		fmt.Fprint(w, `{"access_token":"from-oauth","refresh_token":"again","expires_in":3600}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	if err := os.MkdirAll(connect.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	def := "name: desk\ntitle: Desk\nbase_url: " + srv.URL + "\nauth: {type: bearer}\ntest: /me\n" +
		"oauth: {authorize_url: 'https://login.example.com/authorize', token_url: '" + srv.URL + "/token'}\n" +
		"operations:\n  - {name: me, description: Me., path: /me}\n"
	if err := os.WriteFile(filepath.Join(connect.Dir(dir), "desk.yaml"), []byte(def), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut := &syncBuffer{}
	app := &App{Dir: dir, Vault: vault.Open(dir), Err: errOut, Out: errOut}
	store := connect.NewStore(app.Vault)
	ctx := context.Background()

	t.Setenv("DESK_TOKEN", "bad")
	if err := cmdConnect(ctx, app, []string{"add", "desk", "--token-env", "DESK_TOKEN"}); err == nil || !strings.Contains(err.Error(), "nothing was saved") {
		t.Fatalf("a refused token: %v", err)
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Fatal("a refused token was saved")
	}
	t.Setenv("DESK_TOKEN", "good")
	if err := cmdConnect(ctx, app, []string{"add", "desk", "--token-env", "DESK_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"list"}, {"test", "desk"}, {"call", "desk", "me"}, {"providers"}, {"show", "desk"}} {
		if err := cmdConnect(ctx, app, args); err != nil {
			t.Fatalf("kite connect %v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"call", "desk", "nope"}, {"add", "nope"}, {"add", "desk", "--name", "Bad Name"}, {"add", "desk", "--set", "site=x"}, {"test", "nope"}} {
		if err := cmdConnect(ctx, app, args); err == nil {
			t.Fatalf("kite connect %v was accepted", args)
		}
	}
	if err := cmdConnect(ctx, app, []string{"remove", "desk"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdConnect(ctx, app, []string{"remove", "desk"}); err == nil {
		t.Fatal("removing twice succeeded")
	}

	// the browser sign-in: Kite prints the address and waits on a local port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	t.Setenv("DESK_SECRET", "shh")
	done := make(chan error, 1)
	go func() {
		done <- cmdConnect(ctx, app, []string{"add", "desk", "--name", "work", "--client-id", "cid", "--client-secret-env", "DESK_SECRET", "--port", fmt.Sprint(port)})
	}()
	re := regexp.MustCompile(`https://login\.example\.com/authorize\?\S+`)
	var auth string
	// slow CI machines (Windows) can take a few seconds to get here
	for wait := time.Now().Add(15 * time.Second); auth == "" && time.Now().Before(wait); {
		select {
		case err := <-done:
			t.Fatalf("sign-in ended before printing its address: %v; output %q", err, errOut.String())
		case <-time.After(20 * time.Millisecond):
		}
		auth = re.FindString(errOut.String())
	}
	u, err := url.Parse(auth)
	if err != nil || auth == "" {
		t.Fatalf("no sign-in address was printed: %q", errOut.String())
	}
	q := u.Query()
	// the secret is in no parameter; a substring test was flaky, as the random
	// code_challenge contains "shh" now and then
	leaked := false
	for _, vs := range q {
		for _, v := range vs {
			leaked = leaked || v == "shh"
		}
	}
	if q.Get("redirect_uri") != fmt.Sprintf("http://127.0.0.1:%d/callback", port) || q.Get("code_challenge") == "" || q.Has("client_secret") || leaked {
		t.Fatalf("sign-in address: %s", auth)
	}
	// someone else on the machine guessing the port gets nowhere without the state
	if resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?code=c0de&state=guess", port)); err == nil {
		resp.Body.Close()
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "state") {
			t.Fatalf("a forged answer: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a forged answer was not turned down")
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Fatal("a forged sign-in left a connection behind")
	}

	// the real answer, with the state Kite issued
	before := len(re.FindAllString(errOut.String(), -1))
	go func() {
		done <- cmdConnect(ctx, app, []string{"add", "desk", "--name", "work", "--client-id", "cid", "--client-secret-env", "DESK_SECRET", "--port", fmt.Sprint(port)})
	}()
	var all []string
	for wait := time.Now().Add(15 * time.Second); len(all) <= before && time.Now().Before(wait); {
		all = re.FindAllString(errOut.String(), -1)
		time.Sleep(10 * time.Millisecond)
	}
	if len(all) <= before {
		t.Fatal("no second sign-in address")
	}
	u, _ = url.Parse(all[len(all)-1])
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?code=c0de&state=%s", port, url.QueryEscape(u.Query().Get("state"))))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("sign-in: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the sign-in did not finish")
	}
	conn, err := store.Get("work")
	if err != nil || conn.Token != "from-oauth" || conn.Refresh != "again" || conn.Expiry.IsZero() || conn.ClientSecret != "shh" {
		t.Fatalf("stored connection: %+v %v", conn, err)
	}
}
