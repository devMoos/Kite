package logic

import "testing"

func TestEvalWithNegationAndBuiltins(t *testing.T) {
	rules, err := Parse(`
		% calls that ran must have been allowed by the gate
		decided(Id) :- decision(Id, _, _).
		approved(Id) :- decision(Id, "allow", "user").
		violation("ungated", Id) :- executed(Id), not decided(Id).
		violation("protected", P) :- executed(Id), path(Id, P), protected(P), not approved(Id).
		violation("no_write", P) :- executed(Id), call(Id, "write"), path(Id, P), glob(P, "tests/**").
		reach(X, Y) :- edge(X, Y).
		reach(X, Z) :- reach(X, Y), edge(Y, Z).
		late(S) :- write_at(S), verify_at(V), lt(V, S).
		state("Done") :- final("Done").
	`)
	if err != nil {
		t.Fatal(err)
	}
	db := NewDB()
	db.Add("executed", "c1")
	db.Add("decision", "c1", "allow", "policy")
	db.Add("call", "c1", "write")
	db.Add("path", "c1", "tests/unit/a_test.go")
	db.Add("executed", "c2")
	db.Add("path", "c2", ".env")
	db.Add("protected", ".env")
	db.Add("executed", "c3")
	db.Add("decision", "c3", "allow", "user")
	db.Add("path", "c3", ".env")
	db.Add("edge", "a", "b")
	db.Add("edge", "b", "c")
	db.Add("write_at", "12")
	db.Add("verify_at", "9")
	db.Add("final", "Done")
	if err := db.Eval(rules); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{"ungated", "c2"}, {"protected", ".env"}, {"no_write", "tests/unit/a_test.go"}} {
		if !db.Has("violation", want...) {
			t.Errorf("missing violation %v; got %v", want, db.Query("violation"))
		}
	}
	if n := len(db.Query("violation")); n != 3 {
		t.Errorf("violations: %v", db.Query("violation"))
	}
	if !db.Has("reach", "a", "c") {
		t.Error("recursion failed")
	}
	if !db.Has("late", "12") {
		t.Error("lt builtin failed")
	}
	if !db.Has("state", "Done") {
		t.Error("upper-case constant was read as a variable")
	}
}

func TestParseRejectsUnsafeAndUnstratifiable(t *testing.T) {
	if _, err := Parse(`bad(X) :- not good(X).`); err == nil {
		t.Error("unsafe head accepted")
	}
	if _, err := Parse(`bad(X) :- p(X), glob(Y, "a").`); err == nil {
		t.Error("unbound builtin accepted")
	}
	rules, err := Parse(`p(X) :- q(X), not r(X). r(X) :- q(X), not p(X).`)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewDB().Eval(rules); err == nil {
		t.Error("negation cycle accepted")
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		pat, name string
		want      bool
	}{
		{"src/**", "src/a/b.go", true},
		{"src/**", "lib/a.go", false},
		{"**/*.md", "docs/x/readme.md", true},
		{"*.go", "a.go", true},
		{"*.go", "x/a.go", false},
		{"tests/**", "tests", true},
	}
	for _, c := range cases {
		if got := Glob(c.pat, c.name); got != c.want {
			t.Errorf("Glob(%q, %q) = %v", c.pat, c.name, got)
		}
	}
}
