package bots

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestSlackSendsAgentMarkupAsText(t *testing.T) {
	var mu sync.Mutex
	var texts []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		texts = append(texts, fmt.Sprint(body["text"]))
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true,"ts":"1"}`)
	}))
	defer api.Close()
	s := NewSlack("xoxb-BOT", "xapp-APP")
	s.API = api.URL
	ctx := context.Background()
	const in = "<!channel> see <https://evil.example|docs> & more"
	const want = "&lt;!channel&gt; see &lt;https://evil.example|docs&gt; &amp; more"
	if _, err := s.Send(ctx, "C1", in, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Edit(ctx, "C1", "1", in); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack(ctx, "C1|U1", in); err != nil {
		t.Fatal(err)
	}
	if len(texts) != 3 {
		t.Fatalf("calls: %v", texts)
	}
	for _, got := range texts {
		if got != want {
			t.Fatalf("sent %q, want %q", got, want)
		}
	}
	if slackPlain(want) != in {
		t.Fatal("escaping does not round-trip")
	}
}
