// Package memory is Kite's persistent, cross-session memory.
//
// Three layers are kept per workspace in SQLite:
//
//   - episodic: one record per finished run (task, outcome, cost, what changed)
//   - semantic: facts, decisions, known bugs and user preferences
//   - procedural: skills and lessons learned; lessons are injected into the
//     system prompt and reinforced or weakened by later run outcomes, which is
//     how the agent's own instructions improve over time
//
// Memories are linked into a graph (episode → lesson "learned", lesson →
// episode "applied_in"), and retrieval combines keyword relevance, recency,
// reinforcement score and one hop of graph neighbours.
package memory

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/store"
)

// Kinds of memory.
const (
	Episode    = "episode"
	Fact       = "fact"
	Decision   = "decision"
	Bug        = "bug"
	Preference = "preference"
	Skill      = "skill"
	Lesson     = "lesson"
)

// Valid reports whether kind is a memory kind that can be stored by hand.
func Valid(kind string) bool {
	switch kind {
	case Fact, Decision, Bug, Preference, Skill, Lesson:
		return true
	}
	return false
}

// ModelKinds are the kinds a model may write with the remember tool. A
// lesson is not one of them: lessons come from a run's outcome, where proof
// can test them, and one written directly would go into every later prompt
// without that test.
var ModelKinds = []string{Fact, Decision, Bug, Preference, Skill}

// ModelMay reports whether a model may write a memory of kind.
func ModelMay(kind string) bool {
	for _, k := range ModelKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// steering are the kinds that change how later runs behave (a lesson or a
// preference goes into every prompt, a skill into the prompts it matches);
// under ProofOnly, the ones a run wrote need an admitted proof.
func steering(kind string) bool { return kind == Lesson || kind == Preference || kind == Skill }

// Memory is the memory system for one workspace.
type Memory struct {
	st        *store.Store
	workspace string
	sessionID string
	// ProofOnly keeps a lesson a run learned out of the prompt until it is
	// admitted (see package proof), and puts new lessons forward for it.
	ProofOnly bool
	// ProofUnknown says the standing of the proofs could not be checked:
	// nothing that depends on a proof is served, only what a person wrote
	// and never put forward.
	ProofUnknown bool
}

// New returns the memory for a workspace.
func New(st *store.Store, workspace, sessionID string) *Memory {
	return &Memory{st: st, workspace: workspace, sessionID: sessionID}
}

// Remember stores a semantic or procedural memory. One written during a
// run (with a session) is a model's: it may not be a lesson, and with
// ProofOnly a preference or skill is put forward for proof like a lesson.
func (m *Memory) Remember(ctx context.Context, kind, content string, tags []string) (int64, error) {
	if !Valid(kind) {
		return 0, fmt.Errorf("unknown memory kind %q", kind)
	}
	if m.sessionID != "" && !ModelMay(kind) {
		return 0, fmt.Errorf("a run cannot remember a %s (kinds: %s)", kind, strings.Join(ModelKinds, ", "))
	}
	content = strings.TrimSpace(content)
	if len(content) > 1000 {
		content = content[:1000]
		// do not end in the middle of a character
		for len(content) > 0 && !utf8.ValidString(content) {
			content = content[:len(content)-1]
		}
	}
	mem := &store.Memory{Workspace: m.workspace, Kind: kind, Content: content, Tags: tags, SessionID: m.sessionID}
	if m.ProofOnly && m.sessionID != "" && steering(kind) {
		return m.st.AddMemoryForProof(ctx, mem, store.ProofLesson, proof.Hash([]byte(content)))
	}
	return m.st.AddMemory(ctx, mem)
}

// Recall searches memories and returns formatted lines.
func (m *Memory) Recall(ctx context.Context, query string, limit int) ([]string, error) {
	items, err := m.Search(ctx, query, nil, limit)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, fmt.Sprintf("[%s #%d, %s] %s", it.Kind, it.ID, it.CreatedAt.Format("2006-01-02"), it.Content))
	}
	return out, nil
}

// Search ranks memories for a query.
func (m *Memory) Search(ctx context.Context, query string, kinds []string, limit int) ([]store.Memory, error) {
	all, err := m.st.ListMemories(ctx, m.workspace, kinds, 2000)
	if err != nil {
		return nil, err
	}
	q := tokens(query)
	type scored struct {
		mem   store.Memory
		score float64
	}
	var ranked []scored
	byID := map[int64]int{}
	now := time.Now()
	for _, mem := range all {
		rel := relevance(q, tokens(mem.Content+" "+strings.Join(mem.Tags, " ")))
		if len(q) > 0 && rel == 0 {
			continue
		}
		ageDays := now.Sub(mem.CreatedAt).Hours() / 24
		recency := math.Exp(-ageDays / 30)
		s := rel*3 + recency + mem.Score*0.3 + math.Log1p(float64(mem.Uses))*0.2
		byID[mem.ID] = len(ranked)
		ranked = append(ranked, scored{mem, s})
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	if limit <= 0 {
		limit = 10
	}
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]store.Memory, 0, len(ranked))
	seen := map[int64]bool{}
	for _, r := range ranked {
		out = append(out, r.mem)
		seen[r.mem.ID] = true
	}
	// one hop of graph neighbours (e.g. the lesson learned from a matching episode)
	if len(q) > 0 {
		index := map[int64]store.Memory{}
		for _, mem := range all {
			index[mem.ID] = mem
		}
		for _, r := range ranked {
			links, err := m.st.LinkedMemories(ctx, r.mem.ID)
			if err != nil {
				continue
			}
			for _, id := range links {
				if mem, ok := index[id]; ok && !seen[id] && len(out) < limit+5 {
					out = append(out, mem)
					seen[id] = true
				}
			}
		}
	}
	return out, nil
}

// Brief returns the memory block for the system prompt and the ids it used.
func (m *Memory) Brief(ctx context.Context, task string) (string, []int64, error) {
	var sb strings.Builder
	var used []int64

	// Procedural memory: learned lessons and preferences are always included (best first).
	lessons, err := m.st.ListMemories(ctx, m.workspace, []string{Lesson, Preference}, 200)
	if err != nil {
		return "", nil, err
	}
	if m.ProofOnly {
		if lessons, err = m.proven(ctx, lessons); err != nil {
			return "", nil, err
		}
	}
	sort.SliceStable(lessons, func(i, j int) bool { return lessons[i].Score > lessons[j].Score })
	if len(lessons) > 12 {
		lessons = lessons[:12]
	}
	if len(lessons) > 0 {
		sb.WriteString("Learned guidelines for this project (from earlier runs and user feedback):\n")
		for _, l := range lessons {
			fmt.Fprintf(&sb, "- %s\n", l.Content)
			used = append(used, l.ID)
		}
	}

	// Semantic + skills relevant to the task.
	rel, err := m.Search(ctx, task, []string{Fact, Decision, Bug, Skill}, 8)
	if err != nil {
		return "", nil, err
	}
	if m.ProofOnly {
		if rel, err = m.proven(ctx, rel); err != nil {
			return "", nil, err
		}
	}
	if len(rel) > 0 {
		sb.WriteString("\nRelevant project memory:\n")
		for _, r := range rel {
			fmt.Fprintf(&sb, "- [%s] %s\n", r.Kind, r.Content)
			used = append(used, r.ID)
		}
	}

	// Episodic: the last few runs.
	eps, err := m.st.ListMemories(ctx, m.workspace, []string{Episode}, 3)
	if err != nil {
		return "", nil, err
	}
	if len(eps) > 0 {
		sb.WriteString("\nRecent runs in this workspace:\n")
		for _, e := range eps {
			fmt.Fprintf(&sb, "- %s: %s\n", e.CreatedAt.Format("2006-01-02"), e.Content)
		}
	}
	return sb.String(), used, nil
}

// proven leaves out the lessons, preferences and skills that are not
// admitted as they stand. One a run wrote (it has a session) counts as
// unproven until it has an admitted proof, put forward or not: a model
// could otherwise write past proof. One a person wrote, with no session,
// stays unless it was put forward and not admitted. Other kinds pass.
func (m *Memory) proven(ctx context.Context, lessons []store.Memory) ([]store.Memory, error) {
	all, err := m.st.ListProofs(ctx, m.workspace)
	if err != nil {
		return nil, err
	}
	standing := map[string]store.Proof{}
	for _, p := range all {
		if p.Kind == store.ProofLesson {
			standing[p.Ref] = p
		}
	}
	out := lessons[:0:0]
	for _, l := range lessons {
		p, put := standing[strconv.FormatInt(l.ID, 10)]
		switch {
		case !steering(l.Kind):
			out = append(out, l)
		case put && !m.ProofUnknown && proof.Served(p.State) && p.ContentHash == proof.Hash([]byte(l.Content)):
			out = append(out, l)
		case !put && l.SessionID == "":
			out = append(out, l)
		}
	}
	return out, nil
}

// RecordEpisode stores a finished run and the lessons reflected from it, linked in the graph.
// It also reinforces (success) or weakens (failure) the lessons that were in the prompt.
func (m *Memory) RecordEpisode(ctx context.Context, summary string, success bool, lessons []string, usedLessons []int64) error {
	epID, err := m.st.AddMemory(ctx, &store.Memory{Workspace: m.workspace, Kind: Episode, Content: summary, SessionID: m.sessionID})
	if err != nil {
		return err
	}
	for _, l := range lessons {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		mem := &store.Memory{Workspace: m.workspace, Kind: Lesson, Content: l, SessionID: m.sessionID}
		var id int64
		if m.ProofOnly {
			// what a run taught itself is a candidate until it is proven
			id, err = m.st.AddMemoryForProof(ctx, mem, store.ProofLesson, proof.Hash([]byte(l)))
		} else {
			id, err = m.st.AddMemory(ctx, mem)
		}
		if err != nil {
			return err
		}
		_ = m.st.LinkMemories(ctx, epID, id, "learned")
	}
	delta := 0.2
	if !success {
		delta = -0.3
	}
	for _, id := range usedLessons {
		_ = m.st.AdjustMemoryScore(ctx, id, delta)
		_ = m.st.LinkMemories(ctx, id, epID, "applied_in")
	}
	return m.st.TouchMemories(ctx, usedLessons)
}

// ProjectNotes reads the files people and agents keep for a project: its rules
// (KITE.md, AGENTS.md, CLAUDE.md), its facts (.kite/memory.md) and the state
// of the task in hand (.kite/progress.md).
//
// The notes go into the prompt, so they are read inside the workspace only:
// a link to a file elsewhere on the machine is not followed. skip, when
// given, leaves out a file by its name relative to the workspace (a
// protected path, for one).
func ProjectNotes(workspace string, skip func(rel string) bool) string {
	var sb strings.Builder
	for _, name := range []string{"KITE.md", "AGENTS.md", "CLAUDE.md", filepath.Join(".kite", "memory.md"), filepath.Join(".kite", "progress.md")} {
		if skip != nil && skip(name) {
			continue
		}
		data, err := config.ReadWorkspaceFile(workspace, name)
		if err != nil {
			continue
		}
		s := string(data)
		if len(s) > 8000 {
			s = s[:8000] + "\n… (truncated)"
		}
		fmt.Fprintf(&sb, "### %s\n%s\n\n", filepath.ToSlash(name), strings.TrimSpace(s))
	}
	return sb.String()
}

var stop = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true, "to": true, "of": true, "in": true, "on": true,
	"for": true, "is": true, "it": true, "this": true, "that": true, "with": true, "be": true, "as": true, "at": true,
	"by": true, "from": true, "we": true, "i": true, "you": true, "a,": true, "je": true, "na": true, "sa": true, "do": true,
}

func tokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) {
		if len(f) < 2 || stop[f] {
			continue
		}
		out[f] = true
		// crude stemming so "tests"/"testing" match "test"
		for _, suf := range []string{"ing", "ed", "es", "s"} {
			if strings.HasSuffix(f, suf) && len(f)-len(suf) >= 3 {
				out[strings.TrimSuffix(f, suf)] = true
			}
		}
	}
	return out
}

func relevance(q, d map[string]bool) float64 {
	if len(q) == 0 {
		return 0
	}
	hits := 0
	for t := range q {
		if d[t] {
			hits++
		}
	}
	return float64(hits) / math.Sqrt(float64(len(q)))
}
