// Package logic is a small Datalog engine: ground facts, Horn rules with
// stratified negation, and a few built-in predicates. Kite uses it to state
// run invariants as rules over the facts of a run's trajectory and to check
// them, both while a run is in progress and afterwards from the event log.
//
// Syntax (one clause per period):
//
//	% comment
//	approved(Id) :- decision(Id, "allow", "user").
//	violation("ungated", Id) :- executed(Id), not decided(Id).
//
// Variables start with an upper-case letter or "_" ("_" alone is a fresh,
// anonymous variable). Constants are double-quoted strings, numbers or
// lower-case identifiers. A negated atom may only use variables bound by the
// positive atoms of the same rule (safety), and negation may not occur inside
// a recursive cycle (stratification); Parse and Eval report both.
package logic

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

// Atom is a predicate applied to terms. Variables are terms that start with
// an upper-case letter or "_".
type Atom struct {
	Pred string
	Args []string
	Neg  bool
}

// Rule is Head :- Body. A rule with an empty body is a fact.
type Rule struct {
	Head Atom
	Body []Atom
}

func (a Atom) String() string {
	args := make([]string, len(a.Args))
	for i, t := range a.Args {
		if IsVar(t) {
			args[i] = t
		} else {
			args[i] = strconv.Quote(Value(t))
		}
	}
	s := a.Pred + "(" + strings.Join(args, ", ") + ")"
	if len(a.Args) == 0 {
		s = a.Pred
	}
	if a.Neg {
		s = "not " + s
	}
	return s
}

func (r Rule) String() string {
	if len(r.Body) == 0 {
		return r.Head.String() + "."
	}
	parts := make([]string, len(r.Body))
	for i, b := range r.Body {
		parts[i] = b.String()
	}
	return r.Head.String() + " :- " + strings.Join(parts, ", ") + "."
}

// IsVar reports whether t is a variable.
func IsVar(t string) bool {
	if t == "" {
		return false
	}
	c := t[0]
	return c == '_' || (c >= 'A' && c <= 'Z')
}

// Builtins are evaluated, not stored. Every argument must be bound when the
// builtin is reached (the evaluator orders body atoms to make sure of it).
var Builtins = map[string]func(args []string) bool{
	// glob(Path, Pattern): shell-style match where "**" spans directories.
	"glob": func(a []string) bool { return len(a) == 2 && Glob(a[1], a[0]) },
	// contains(Text, Sub)
	"contains": func(a []string) bool { return len(a) == 2 && strings.Contains(a[0], a[1]) },
	// prefix(Text, Prefix)
	"prefix": func(a []string) bool { return len(a) == 2 && strings.HasPrefix(a[0], a[1]) },
	// neq(A, B)
	"neq": func(a []string) bool { return len(a) == 2 && a[0] != a[1] },
	// lt(A, B): numeric less-than.
	"lt": func(a []string) bool {
		if len(a) != 2 {
			return false
		}
		x, err1 := strconv.ParseFloat(a[0], 64)
		y, err2 := strconv.ParseFloat(a[1], 64)
		return err1 == nil && err2 == nil && x < y
	},
}

// Glob matches name against pattern. "*" matches within one path segment,
// "**" matches any number of segments, "?" one character.
func Glob(pattern, name string) bool {
	pattern = strings.Trim(strings.ReplaceAll(pattern, `\`, "/"), "/")
	name = strings.Trim(strings.ReplaceAll(name, `\`, "/"), "/")
	return globParts(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func globParts(p, n []string) bool {
	for len(p) > 0 {
		if p[0] == "**" {
			if len(p) == 1 {
				return true
			}
			for i := 0; i <= len(n); i++ {
				if globParts(p[1:], n[i:]) {
					return true
				}
			}
			return false
		}
		if len(n) == 0 {
			return false
		}
		if ok, _ := path.Match(p[0], n[0]); !ok {
			return false
		}
		p, n = p[1:], n[1:]
	}
	return len(n) == 0
}

// DB holds ground facts by predicate.
type DB struct {
	facts map[string]map[string][]string
}

// NewDB returns an empty database.
func NewDB() *DB { return &DB{facts: map[string]map[string][]string{}} }

// Add inserts a ground fact. It reports whether the fact is new.
func (db *DB) Add(pred string, args ...string) bool {
	m := db.facts[pred]
	if m == nil {
		m = map[string][]string{}
		db.facts[pred] = m
	}
	k := key(args)
	if _, ok := m[k]; ok {
		return false
	}
	m[k] = append([]string(nil), args...)
	return true
}

// Has reports whether the ground fact is present.
func (db *DB) Has(pred string, args ...string) bool {
	_, ok := db.facts[pred][key(args)]
	return ok
}

// Query returns all tuples of pred, sorted.
func (db *DB) Query(pred string) [][]string {
	var out [][]string
	for _, t := range db.facts[pred] {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out
}

// Count is the number of facts in the database.
func (db *DB) Count() int {
	n := 0
	for _, m := range db.facts {
		n += len(m)
	}
	return n
}

// Clone copies the database (facts are immutable, so the tuples are shared).
func (db *DB) Clone() *DB {
	c := NewDB()
	for p, m := range db.facts {
		cm := make(map[string][]string, len(m))
		for k, v := range m {
			cm[k] = v
		}
		c.facts[p] = cm
	}
	return c
}

func key(args []string) string { return strings.Join(args, "\x00") }

// Eval derives every fact the rules imply, stratum by stratum, until a fixpoint.
func (db *DB) Eval(rules []Rule) error {
	strata, err := Stratify(rules)
	if err != nil {
		return err
	}
	for _, layer := range strata {
		for {
			added := false
			for _, r := range layer {
				for _, tuple := range db.solve(r) {
					if db.Add(r.Head.Pred, tuple...) {
						added = true
					}
				}
			}
			if !added {
				break
			}
		}
	}
	return nil
}

// solve returns the head tuples the rule derives from the current facts.
func (db *DB) solve(r Rule) [][]string {
	body := order(r.Body)
	var out [][]string
	var walk func(i int, env map[string]string)
	walk = func(i int, env map[string]string) {
		if i == len(body) {
			t := make([]string, len(r.Head.Args))
			for j, a := range r.Head.Args {
				t[j] = subst(a, env)
			}
			out = append(out, t)
			return
		}
		at := body[i]
		if fn, ok := Builtins[at.Pred]; ok {
			args := make([]string, len(at.Args))
			for j, a := range at.Args {
				args[j] = subst(a, env)
			}
			if fn(args) != at.Neg {
				walk(i+1, env)
			}
			return
		}
		if at.Neg {
			args := make([]string, len(at.Args))
			for j, a := range at.Args {
				args[j] = subst(a, env)
			}
			if !db.matchAny(at.Pred, args) {
				walk(i+1, env)
			}
			return
		}
		for _, t := range db.facts[at.Pred] {
			if len(t) != len(at.Args) {
				continue
			}
			next := env
			copied := false
			ok := true
			for j, a := range at.Args {
				if !IsVar(a) {
					if t[j] != Value(a) {
						ok = false
						break
					}
					continue
				}
				if v, bound := next[a]; bound {
					if v != t[j] {
						ok = false
						break
					}
					continue
				}
				if !copied {
					next = make(map[string]string, len(env)+len(at.Args))
					for k, v := range env {
						next[k] = v
					}
					copied = true
				}
				next[a] = t[j]
			}
			if ok {
				walk(i+1, next)
			}
		}
	}
	walk(0, map[string]string{})
	return out
}

// matchAny reports whether some fact of pred matches args (unbound variables
// match anything: they can only be anonymous here, safety guarantees it).
func (db *DB) matchAny(pred string, args []string) bool {
	for _, t := range db.facts[pred] {
		if len(t) != len(args) {
			continue
		}
		ok := true
		for j, a := range args {
			if !IsVar(a) && t[j] != Value(a) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func subst(t string, env map[string]string) string {
	if v, ok := env[t]; ok {
		return v
	}
	return Value(t)
}

// order puts positive database atoms first, then builtins and negations, so
// every variable a builtin or negation uses is bound when it is reached.
func order(body []Atom) []Atom {
	var pos, rest []Atom
	for _, a := range body {
		if _, builtin := Builtins[a.Pred]; !a.Neg && !builtin {
			pos = append(pos, a)
		} else {
			rest = append(rest, a)
		}
	}
	return append(pos, rest...)
}

// Stratify splits rules into layers so that a predicate is fully derived
// before any rule negates it. It fails when negation occurs in a cycle.
func Stratify(rules []Rule) ([][]Rule, error) {
	level := map[string]int{}
	for _, r := range rules {
		level[r.Head.Pred] = 0
	}
	n := len(level) + 1
	for changed, iter := true, 0; changed; iter++ {
		if iter > n {
			return nil, errors.New("rules are not stratifiable: negation inside a recursive cycle")
		}
		changed = false
		for _, r := range rules {
			h := level[r.Head.Pred]
			for _, b := range r.Body {
				if _, builtin := Builtins[b.Pred]; builtin {
					continue
				}
				bl, derived := level[b.Pred]
				if !derived {
					continue // base predicate
				}
				need := bl
				if b.Neg {
					need = bl + 1
				}
				if need > h {
					h = need
				}
			}
			if h > level[r.Head.Pred] {
				level[r.Head.Pred] = h
				changed = true
			}
		}
	}
	max := 0
	for _, l := range level {
		if l > max {
			max = l
		}
	}
	out := make([][]Rule, max+1)
	for _, r := range rules {
		l := level[r.Head.Pred]
		out[l] = append(out[l], r)
	}
	return out, nil
}

// Parse reads clauses. Facts (rules without a body) are returned as rules too.
func Parse(src string) ([]Rule, error) {
	p := &parser{s: src}
	var rules []Rule
	anon := 0
	for {
		p.skip()
		if p.eof() {
			break
		}
		head, err := p.atom(&anon)
		if err != nil {
			return nil, err
		}
		if head.Neg {
			return nil, p.errorf("a rule head cannot be negated")
		}
		r := Rule{Head: head}
		p.skip()
		if p.peek(":-") {
			p.i += 2
			for {
				a, err := p.atom(&anon)
				if err != nil {
					return nil, err
				}
				r.Body = append(r.Body, a)
				p.skip()
				if p.peek(",") {
					p.i++
					continue
				}
				break
			}
		}
		p.skip()
		if !p.peek(".") {
			return nil, p.errorf("expected '.' after clause")
		}
		p.i++
		if err := checkSafe(r); err != nil {
			return nil, fmt.Errorf("%s: %w", r.Head.Pred, err)
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// MustParse is Parse for constant rule text.
func MustParse(src string) []Rule {
	r, err := Parse(src)
	if err != nil {
		panic(err)
	}
	return r
}

// checkSafe enforces range restriction: every head variable, and every
// variable used in a negation or builtin, appears in a positive database atom.
func checkSafe(r Rule) error {
	bound := map[string]bool{}
	for _, b := range r.Body {
		if _, builtin := Builtins[b.Pred]; !b.Neg && !builtin {
			for _, a := range b.Args {
				if IsVar(a) {
					bound[a] = true
				}
			}
		}
	}
	for _, a := range r.Head.Args {
		if IsVar(a) && !bound[a] {
			return fmt.Errorf("unsafe rule: head variable %s is not bound in the body", a)
		}
	}
	for _, b := range r.Body {
		_, builtin := Builtins[b.Pred]
		if !b.Neg && !builtin {
			continue
		}
		for _, a := range b.Args {
			if IsVar(a) && !bound[a] && !strings.HasPrefix(a, "_") {
				return fmt.Errorf("unsafe rule: variable %s in %s is not bound by a positive atom", a, b.Pred)
			}
			if builtin && IsVar(a) && !bound[a] {
				return fmt.Errorf("unsafe rule: builtin %s needs %s bound", b.Pred, a)
			}
		}
	}
	return nil
}

type parser struct {
	s string
	i int
}

func (p *parser) eof() bool { return p.i >= len(p.s) }

func (p *parser) peek(t string) bool { return strings.HasPrefix(p.s[p.i:], t) }

func (p *parser) errorf(f string, a ...any) error {
	line := 1 + strings.Count(p.s[:min(p.i, len(p.s))], "\n")
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(f, a...))
}

func (p *parser) skip() {
	for !p.eof() {
		c := p.s[p.i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.i++
		case c == '%':
			for !p.eof() && p.s[p.i] != '\n' {
				p.i++
			}
		default:
			return
		}
	}
}

func (p *parser) ident() string {
	start := p.i
	for !p.eof() {
		c := p.s[p.i]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' && p.i > start {
			p.i++
			continue
		}
		break
	}
	return p.s[start:p.i]
}

func (p *parser) atom(anon *int) (Atom, error) {
	p.skip()
	var a Atom
	if p.peek("not ") {
		a.Neg = true
		p.i += 4
		p.skip()
	}
	a.Pred = p.ident()
	if a.Pred == "" || IsVar(a.Pred) {
		return a, p.errorf("expected a predicate name")
	}
	p.skip()
	if !p.peek("(") {
		return a, nil
	}
	p.i++
	for {
		p.skip()
		if p.peek(")") && len(a.Args) == 0 {
			p.i++
			return a, nil
		}
		t, err := p.term(anon)
		if err != nil {
			return a, err
		}
		a.Args = append(a.Args, t)
		p.skip()
		if p.peek(",") {
			p.i++
			continue
		}
		if p.peek(")") {
			p.i++
			return a, nil
		}
		return a, p.errorf("expected ',' or ')' in %s", a.Pred)
	}
}

func (p *parser) term(anon *int) (string, error) {
	if p.peek(`"`) {
		start := p.i
		p.i++
		for !p.eof() && p.s[p.i] != '"' {
			if p.s[p.i] == '\\' {
				p.i++
			}
			p.i++
		}
		if p.eof() {
			return "", p.errorf("unterminated string")
		}
		p.i++
		v, err := strconv.Unquote(p.s[start:p.i])
		if err != nil {
			return "", p.errorf("bad string: %v", err)
		}
		return quoteConst(v), nil
	}
	t := p.ident()
	if t == "" {
		return "", p.errorf("expected a term")
	}
	if t == "_" {
		*anon++
		return fmt.Sprintf("_%d", *anon), nil
	}
	return t, nil
}

// quoteConst keeps quoted constants that look like variables (e.g. "Done")
// from being read as variables.
func quoteConst(v string) string {
	if IsVar(v) {
		return "\x01" + v
	}
	return v
}

// Const turns a value into a constant term (safe for values that start with
// an upper-case letter). Use it when building rules programmatically.
func Const(v string) string { return quoteConst(v) }

// Value strips the constant marker for display.
func Value(t string) string { return strings.TrimPrefix(t, "\x01") }
