package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestProofs(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.URL.Query().Get("workspace"))
		if r.Method == "GET" {
			fmt.Fprint(w, `{"enabled":true,"proofs":[{"name":"lesson:3","kind":"lesson","ref":"3","state":"candidate","used":false,"what":"Run the linter","pairs":0,"improvements":0,"regressions":[],"cost_usd":0,"updated_at":"2026-12-17T08:00:00Z"}]}`)
			return
		}
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["workspace"] != "/w s" || req["name"] != "lesson:3" || req["decision"] != "approve" || req["note"] != "right" {
			t.Errorf("body: %v", req)
		}
		fmt.Fprint(w, `{"name":"lesson:3","state":"admitted","used":true,"human":"approved","note":"right","regressions":[],"updated_at":"2026-12-17T08:01:00Z"}`)
	}))
	defer srv.Close()
	ctx := context.Background()
	c := New(srv.URL, "k")
	list, on, err := c.Proofs(ctx, "/w s")
	if err != nil || !on || len(list) != 1 || list[0].Name != "lesson:3" || list[0].State != "candidate" || list[0].UpdatedAt.IsZero() {
		t.Fatalf("list: %+v %v %v", list, on, err)
	}
	p, err := c.DecideProof(ctx, "/w s", "lesson:3", "approve", "right")
	if err != nil || p.State != "admitted" || !p.Used || p.Human != "approved" {
		t.Fatalf("decide: %+v %v", p, err)
	}
	if got := fmt.Sprint(seen); got != "[GET /proofs /w s POST /proofs/decide ]" {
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

func TestSignInAndMachines(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(b)+" "+r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.Path {
		case "POST /auth/password/login":
			if body["password"] != "correct horse" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"error":"wrong email or password"}`)
				return
			}
			fmt.Fprint(w, `{"token":"kses_1","email":"ann@example.com","hours":168}`)
		case "GET /sessions/ses_1/machine":
			fmt.Fprint(w, `{"own":true,"isolation":"container","name":"kite-ses_1","state":"running","image":"kite-box","memory":"2g","cpus":"2","sleeps_in_seconds":1700,"memory_used_bytes":1048576}`)
		case "GET /sessions/ses_2/machine":
			fmt.Fprint(w, `{"own":false,"isolation":"auto"}`)
		case "POST /sessions/ses_1/machine":
			if body["action"] == "reset" {
				w.WriteHeader(409)
				fmt.Fprint(w, `{"error":"a task is running in this machine; cancel it first"}`)
				return
			}
			fmt.Fprint(w, `{"ok":true,"state":"asleep"}`)
		case "GET /machines":
			fmt.Fprint(w, `{"own":true,"memory":"2g","machines":[{"name":"kite-ses_1","session_id":"ses_1","title":"fix","workspace":"/w","state":"running","memory_used_bytes":1048576}]}`)
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	if _, err := New(srv.URL, "").SignIn(ctx, "ann@example.com", "wrong"); err == nil {
		t.Fatal("a wrong password signed in")
	} else if e, ok := err.(*Error); !ok || e.Status != 401 || e.Message != "wrong email or password" {
		t.Fatalf("error: %#v", err)
	}
	in, err := New(srv.URL, "").SignIn(ctx, "ann@example.com", "correct horse")
	if err != nil || in.Token != "kses_1" || in.Email != "ann@example.com" || in.Hours != 168 {
		t.Fatalf("sign-in: %+v %v", in, err)
	}
	c := New(srv.URL, in.Token)
	if err := c.ChangePassword(ctx, "correct horse", "battery staple"); err != nil {
		t.Fatal(err)
	}
	m, err := c.Machine(ctx, "ses_1")
	if err != nil || !m.Own || m.Name != "kite-ses_1" || m.State != "running" || m.CPUs != "2" || m.SleepsInSeconds != 1700 || m.MemoryUsedBytes != 1048576 {
		t.Fatalf("machine: %+v %v", m, err)
	}
	if m, err := c.Machine(ctx, "ses_2"); err != nil || m.Own || m.Isolation != "auto" {
		t.Fatalf("no machine: %+v %v", m, err)
	}
	if state, err := c.MachineAction(ctx, "ses_1", "sleep"); err != nil || state != "asleep" {
		t.Fatalf("sleep: %q %v", state, err)
	}
	if _, err := c.MachineAction(ctx, "ses_1", "reset"); err == nil {
		t.Fatal("a refused reset must be an error")
	} else if e, ok := err.(*Error); !ok || e.Status != 409 {
		t.Fatalf("error: %#v", err)
	}
	list, err := c.Machines(ctx)
	if err != nil || !list.Own || list.Memory != "2g" || len(list.Machines) != 1 || list.Machines[0].SessionID != "ses_1" {
		t.Fatalf("machines: %+v %v", list, err)
	}
	want := []string{
		`POST /auth/password/login {"email":"ann@example.com","password":"wrong"} Bearer`,
		`POST /auth/password/login {"email":"ann@example.com","password":"correct horse"} Bearer`,
		`POST /auth/password/change {"current":"correct horse","new":"battery staple"} Bearer kses_1`,
		`GET /sessions/ses_1/machine null Bearer kses_1`,
		`GET /sessions/ses_2/machine null Bearer kses_1`,
		`POST /sessions/ses_1/machine {"action":"sleep"} Bearer kses_1`,
		`POST /sessions/ses_1/machine {"action":"reset"} Bearer kses_1`,
		`GET /machines null Bearer kses_1`,
	}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}
