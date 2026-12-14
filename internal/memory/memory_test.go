package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/devmoos/kite/internal/store"
)

func open(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestRememberValidatesAndTrims(t *testing.T) {
	ctx := context.Background()
	m := New(open(t), "/ws", "ses_1")
	if _, err := m.Remember(ctx, Episode, "a model must not write episodes", nil); err == nil {
		t.Fatal("an episode was accepted from Remember")
	}
	if _, err := m.Remember(ctx, "gossip", "x", nil); err == nil {
		t.Fatal("an unknown kind was accepted")
	}
	// long content is cut at a character boundary, not in the middle of one
	long := "a" + strings.Repeat("š", 600) // 1201 bytes; byte 1000 is the middle of a character
	id, err := m.Remember(ctx, Fact, "  "+long+"  ", []string{"t"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Search(ctx, "", []string{Fact}, 10)
	if err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("search: %+v %v", got, err)
	}
	if c := got[0].Content; len(c) > 1000 || !utf8.ValidString(c) || strings.HasPrefix(c, " ") {
		t.Fatalf("stored content: %d bytes, valid UTF-8 %v", len(c), utf8.ValidString(c))
	}
}

func TestSearchRanksByRelevanceAndStaysInItsWorkspace(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	m := New(st, "/ws", "ses_1")
	other := New(st, "/other", "ses_2")
	tests, _ := m.Remember(ctx, Fact, "Run the tests with go test ./...", nil)
	_, _ = m.Remember(ctx, Fact, "The deploy script lives in scripts/deploy.sh", nil)
	_, _ = m.Remember(ctx, Decision, "We keep migrations additive", []string{"database"})
	_, _ = other.Remember(ctx, Fact, "Testing here uses pytest", nil)

	// stemming: "testing" finds "tests"
	got, err := m.Search(ctx, "how is testing done", nil, 10)
	if err != nil || len(got) == 0 || got[0].ID != tests {
		t.Fatalf("search for testing: %+v %v", got, err)
	}
	for _, g := range got {
		if strings.Contains(g.Content, "pytest") {
			t.Fatal("a memory of another workspace was returned")
		}
		if strings.Contains(g.Content, "deploy") {
			t.Fatal("a memory with no word in common was returned")
		}
	}
	// tags are searched too
	if got, _ := m.Search(ctx, "database", nil, 10); len(got) != 1 || got[0].Kind != Decision {
		t.Fatalf("search by tag: %+v", got)
	}
	// kinds filter, and the limit
	if got, _ := m.Search(ctx, "", []string{Decision}, 10); len(got) != 1 {
		t.Fatalf("kind filter: %+v", got)
	}
	if got, _ := m.Search(ctx, "", nil, 2); len(got) != 2 {
		t.Fatalf("limit: %d", len(got))
	}
	// stop words alone match nothing
	if got, _ := m.Search(ctx, "the of and", nil, 10); len(got) != 3 {
		t.Fatalf("a query of stop words is an empty query and lists everything: %d", len(got))
	}
	lines, err := m.Recall(ctx, "deploy", 5)
	if err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], "[fact #") || !strings.Contains(lines[0], "deploy.sh") {
		t.Fatalf("recall: %v %v", lines, err)
	}
}

func TestEpisodesLessonsAndBrief(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	m := New(st, "/ws", "ses_1")
	if err := m.RecordEpisode(ctx, "Fixed the login bug", true, []string{"Run the linter before finishing", "  ", "Ask before deleting files"}, nil); err != nil {
		t.Fatal(err)
	}
	lessons, _ := m.Search(ctx, "", []string{Lesson}, 10)
	if len(lessons) != 2 {
		t.Fatalf("lessons stored: %+v", lessons)
	}
	// the lesson learned from a matching episode comes along through the graph
	got, _ := m.Search(ctx, "login", nil, 10)
	kinds := map[string]int{}
	for _, g := range got {
		kinds[g.Kind]++
	}
	if kinds[Episode] != 1 || kinds[Lesson] != 2 {
		t.Fatalf("graph neighbours of the episode: %v", kinds)
	}

	// a lesson that was in the prompt of a failed run sinks below one from a good run
	var linter, ask int64
	for _, l := range lessons {
		if strings.Contains(l.Content, "linter") {
			linter = l.ID
		} else {
			ask = l.ID
		}
	}
	if err := m.RecordEpisode(ctx, "Broke the build", false, nil, []int64{linter}); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordEpisode(ctx, "Cleaned up safely", true, nil, []int64{ask}); err != nil {
		t.Fatal(err)
	}
	_, _ = m.Remember(ctx, Fact, "The login form is in web/login.tsx", nil)
	brief, used, err := m.Brief(ctx, "change the login form")
	if err != nil {
		t.Fatal(err)
	}
	iAsk, iLinter := strings.Index(brief, "Ask before deleting"), strings.Index(brief, "Run the linter")
	if iAsk < 0 || iLinter < 0 || iAsk > iLinter {
		t.Fatalf("lessons are not ordered by how they worked out:\n%s", brief)
	}
	for _, want := range []string{"Learned guidelines", "Relevant project memory", "[fact] The login form", "Recent runs in this workspace", "Cleaned up safely"} {
		if !strings.Contains(brief, want) {
			t.Errorf("the brief lacks %q:\n%s", want, brief)
		}
	}
	if len(used) != 3 { // two lessons and the fact; episodes are not counted as used
		t.Fatalf("used ids: %v", used)
	}
	// an empty workspace has an empty brief
	if b, u, err := New(st, "/empty", "").Brief(ctx, "anything"); err != nil || b != "" || len(u) != 0 {
		t.Fatalf("brief of an empty workspace: %q %v %v", b, u, err)
	}
}

func TestProjectNotes(t *testing.T) {
	ws := t.TempDir()
	if got := ProjectNotes(ws, nil); got != "" {
		t.Fatalf("notes of an empty workspace: %q", got)
	}
	_ = os.WriteFile(filepath.Join(ws, "KITE.md"), []byte("Use tabs.\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(ws, ".kite"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".kite", "memory.md"), []byte(strings.Repeat("x", 9000)), 0o644)
	got := ProjectNotes(ws, nil)
	if !strings.Contains(got, "### KITE.md\nUse tabs.") || !strings.Contains(got, "### .kite/memory.md") || !strings.Contains(got, "… (truncated)") {
		t.Fatalf("notes: %.200q", got)
	}
	if strings.Count(got, "x") > 8000 {
		t.Fatal("a long notes file was not cut")
	}
}

// A note file that is a link to a file outside the workspace is not read:
// what it points to never reaches the prompt. A file the caller marks is
// left out too.
func TestProjectNotesStayInTheWorkspace(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "id_rsa")
	if err := os.WriteFile(secret, []byte("PRIVATE-KEY-MATERIAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".kite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(ws, ".kite", "progress.md")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(ws, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "KITE.md"), []byte("run the tests"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("left out by the caller"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ProjectNotes(ws, func(rel string) bool { return rel == "CLAUDE.md" })
	if strings.Contains(got, "PRIVATE-KEY-MATERIAL") {
		t.Errorf("a file outside the workspace reached the notes:\n%s", got)
	}
	if !strings.Contains(got, "run the tests") || strings.Contains(got, "left out by the caller") {
		t.Errorf("notes:\n%s", got)
	}
}
