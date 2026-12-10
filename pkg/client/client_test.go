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

func TestConnections(t *testing.T) {
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /connections":
			fmt.Fprint(w, `{"connections":[{"name":"work","provider":"github","tools":32,"auth":"token"}]}`)
		case "POST /connections":
			var req AddConnection
			_ = json.NewDecoder(r.Body).Decode(&req)
			fmt.Fprintf(w, `{"name":%q,"tools":32}`, req.Name)
		case "POST /connections/work/test":
			fmt.Fprint(w, `{"ok":false,"checked":true,"error":"HTTP 401"}`)
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()
	c := New(srv.URL, "k")
	list, err := c.Connections(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "work" || list[0].Tools != 32 {
		t.Fatalf("list: %v %v", list, err)
	}
	added, err := c.AddConnection(ctx, AddConnection{Provider: "github", Name: "work", Token: "t"})
	if err != nil || added.Name != "work" {
		t.Fatalf("add: %v %v", added, err)
	}
	if err := c.TestConnection(ctx, "work"); err == nil || err.Error() == "" {
		t.Fatalf("a failed test must be an error, got %v", err)
	}
	if err := c.RemoveConnection(ctx, "work"); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(seen); got != "[GET /connections POST /connections POST /connections/work/test DELETE /connections/work]" {
		t.Fatalf("routes: %s", got)
	}
}

func TestSchedules(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /schedules":
			fmt.Fprint(w, `{"schedules":[{"name":"nightly","cron":"0 2 * * *","enabled":true,"next_run":"2026-12-11T02:00:00Z","running":false}],"local":true}`)
		case "POST /schedules":
			var req AddSchedule
			_ = json.NewDecoder(r.Body).Decode(&req)
			fmt.Fprintf(w, `{"name":%q,"cron":%q,"enabled":true}`, req.Name, req.Cron)
		case "POST /schedules/nightly/run":
			fmt.Fprint(w, `{"session_id":"ses_1"}`)
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	c := New(srv.URL, "k")
	list, err := c.Schedules(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "nightly" || list[0].NextRun == nil {
		t.Fatalf("list: %+v %v", list, err)
	}
	if sc, err := c.AddSchedule(ctx, AddSchedule{Name: "nightly", Cron: "0 2 * * *", Workspace: "/w", Task: "t"}); err != nil || sc.Cron != "0 2 * * *" {
		t.Fatalf("add: %+v %v", sc, err)
	}
	if err := c.SetScheduleEnabled(ctx, "nightly", false); err != nil {
		t.Fatal(err)
	}
	if id, err := c.RunSchedule(ctx, "nightly"); err != nil || id != "ses_1" {
		t.Fatalf("run: %q %v", id, err)
	}
	if err := c.RemoveSchedule(ctx, "nightly"); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(seen); got != "[GET /schedules POST /schedules PATCH /schedules/nightly POST /schedules/nightly/run DELETE /schedules/nightly]" {
		t.Fatalf("routes: %s", got)
	}
}
