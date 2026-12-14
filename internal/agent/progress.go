package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/config"
)

// progressFile is where the state of the task in hand is kept outside the
// model's context, so that a task survives a compacted history, a restart
// or a new session.
var progressFile = filepath.Join(".kite", "progress.md")

const (
	progressOpen  = "<!-- kite:state (written by Kite from what happened in the task; write your own notes below it, not inside) -->"
	progressClose = "<!-- /kite:state -->"
)

var progressBlockRE = regexp.MustCompile(`(?s)` + regexp.QuoteMeta(progressOpen[:15]) + `.*?` + regexp.QuoteMeta(progressClose) + `\n?`)

// noteFailedAttempt records something that did not work, for the progress
// file: a check that failed, a call that kept failing the same way.
func (a *Agent) noteFailedAttempt(note string) {
	note = strings.TrimSpace(strings.ReplaceAll(note, "\n", " "))
	if note == "" {
		return
	}
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	for _, have := range a.failedAttempts {
		if have == note {
			return
		}
	}
	if len(a.failedAttempts) < 20 {
		a.failedAttempts = append(a.failedAttempts, truncateStr(note, 300))
	}
}

// keepProgress writes what Kite knows about the task into the project's
// progress file: the steps that are done, the files that changed, what was
// tried and failed, and the next step. It is written from the run's own
// records, not from what the model says, and only in a project that has
// the file (kite harness init writes it). What a person or the agent wrote
// outside Kite's block is left as it is.
func (a *Agent) keepProgress(state string) {
	if a.opts.Subagent || a.ws == nil {
		return
	}
	old, err := config.ReadWorkspaceFile(a.ws.Root, progressFile)
	if err != nil {
		return // no progress file: the project does not keep one
	}
	a.progressMu.Lock()
	failed := append([]string(nil), a.failedAttempts...)
	a.progressMu.Unlock()

	task := a.progressTask
	prev := progressBlockRE.FindString(string(old))
	// an unfinished task that is being continued keeps its name and what
	// was already tried
	if prev != "" && !strings.Contains(prev, "· state: done") {
		if a.continued == "" {
			if m := regexp.MustCompile(`(?m)^- Task: (.*)$`).FindStringSubmatch(prev); m != nil && m[1] != task {
				a.continued = m[1]
			}
		}
		for _, line := range blockList(prev, "### Failed attempts") {
			seen := false
			for _, f := range failed {
				seen = seen || f == line
			}
			if !seen {
				failed = append([]string{line}, failed...)
			}
		}
	}

	var sb strings.Builder
	sb.WriteString(progressOpen + "\n## State kept by Kite\n\n")
	if a.continued != "" {
		fmt.Fprintf(&sb, "- Task: %s\n- Continued with: %s\n", a.continued, task)
	} else {
		fmt.Fprintf(&sb, "- Task: %s\n", task)
	}
	fmt.Fprintf(&sb, "- Session: %s · updated: %s · state: %s\n", a.sess.ID, time.Now().UTC().Format(time.RFC3339), state)
	switch {
	case a.lastVerify == "":
		sb.WriteString("- Last verification: none yet\n")
	case a.verifyFailed:
		fmt.Fprintf(&sb, "- Last verification: FAILED (%s)\n", firstLine(a.lastVerify))
	default:
		fmt.Fprintf(&sb, "- Last verification: passed (%s)\n", firstLine(a.lastVerify))
	}
	var done, open []string
	for _, s := range a.planSnapshot() {
		switch s.Status {
		case "done":
			done = append(done, s.Title)
		case "in_progress", "pending":
			open = append(open, s.Title)
		}
	}
	sb.WriteString("\n### Done\n")
	writeList(&sb, done, "(no plan step is finished)")
	sb.WriteString("\n### Changed files\n")
	var files []string
	for _, c := range a.env.Changes.Changes() {
		files = append(files, fmt.Sprintf("%s (+%d -%d)", filepath.ToSlash(c.Path), c.Added, c.Removed))
	}
	writeList(&sb, files, "(none)")
	sb.WriteString("\n### Failed attempts (do not repeat)\n")
	writeList(&sb, failed, "(none)")
	sb.WriteString("\n### Next\n")
	switch {
	case len(open) > 0:
		writeList(&sb, open[:1], "")
	case state == string(StateDone):
		sb.WriteString("- (the task is done)\n")
	default:
		sb.WriteString("- (the plan has no open step: run the checks, then decide)\n")
	}
	sb.WriteString("\nA new session continues from Next: run the checks first, and do not redo what is under Done.\n" + progressClose + "\n")

	rest := string(old)
	if prev != "" {
		rest = strings.Replace(rest, prev, "", 1)
	}
	out := sb.String() + "\n" + strings.TrimLeft(rest, "\r\n")
	if out == string(old) {
		return
	}
	root, err := os.OpenRoot(a.ws.Root)
	if err != nil {
		return
	}
	defer root.Close()
	rel, err := config.ResolveInWorkspace(root, a.ws.Root, progressFile)
	if err != nil {
		return // a link out of the workspace is not written through
	}
	if err := root.WriteFile(rel, []byte(out), 0o644); err != nil {
		a.emit("warning", map[string]any{"message": "could not update .kite/progress.md: " + err.Error()})
	}
}

func writeList(sb *strings.Builder, items []string, empty string) {
	if len(items) == 0 {
		if empty != "" {
			sb.WriteString("- " + empty + "\n")
		}
		return
	}
	for _, it := range items {
		fmt.Fprintf(sb, "- %s\n", strings.TrimSpace(strings.ReplaceAll(it, "\n", " ")))
	}
}

// blockList returns the items under one heading of Kite's block.
func blockList(block, heading string) []string {
	_, after, ok := strings.Cut(block, heading)
	if !ok {
		return nil
	}
	var out []string
	for i, line := range strings.Split(after, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 {
			continue // the rest of the heading line
		}
		if !strings.HasPrefix(line, "- ") {
			if line == "" {
				continue
			}
			break
		}
		if item := strings.TrimPrefix(line, "- "); !strings.HasPrefix(item, "(") {
			out = append(out, item)
		}
	}
	return out
}

func firstLine(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "Verification: ")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return truncateStr(s, 160)
}
