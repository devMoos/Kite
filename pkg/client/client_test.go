package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"invalid or revoked API key"}`)
			return
		}
		var req CreateSession
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(Session{ID: "s1", Workspace: req.Workspace, Status: "running"})
	})
	mux.HandleFunc("GET /sessions/s1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": ping\n\nid: 1\nevent: state\ndata: {\"seq\":1,\"type\":\"state\",\"data\":{\"to\":\"plan\"}}\n\n")
		fmt.Fprint(w, "id: 2\nevent: done\ndata: {\"seq\":2,\"type\":\"done\",\"data\":{}}\n\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()

	if _, err := New(srv.URL, "bad").CreateSession(ctx, CreateSession{Workspace: "/w"}); err == nil {
		t.Fatal("expected auth error")
	} else if e, ok := err.(*Error); !ok || e.Status != 401 || e.Message == "" {
		t.Fatalf("error: %#v", err)
	}
	c := New(srv.URL+"/", "k")
	s, err := c.CreateSession(ctx, CreateSession{Workspace: "/w", Task: "x"})
	if err != nil || s.ID != "s1" || s.Workspace != "/w" {
		t.Fatalf("%+v %v", s, err)
	}
	var types []string
	if err := c.Stream(ctx, "s1", 0, func(e Event) bool { types = append(types, e.Type); return e.Type != "done" }); err != nil {
		t.Fatal(err)
	}
	if len(types) != 2 || types[1] != "done" {
		t.Fatalf("events: %v", types)
	}
}
