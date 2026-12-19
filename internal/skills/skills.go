// Package skills loads reusable instructions the agent reads on demand.
//
// A skill is a folder with a SKILL.md: a short front matter (name,
// description) and a body. Only the name and description go into the system
// prompt; the body is loaded when the agent decides the skill fits the task,
// so many skills cost almost no context.
package skills

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/devmoos/kite/internal/config"
)

// Skill is one skill's header.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"` // "project", "user" or "built-in"
	Path        string `json:"path"`   // the SKILL.md file; "builtin:<name>" for a built-in one
	// workspace is the project a project skill belongs to: its file is
	// read inside that project, so a SKILL.md that is a link out of it
	// (to a file of the user's) is not read into the agent's prompt
	workspace string
}

// read returns a skill's file: a project skill's through the workspace, so
// that a link cannot lead out of it.
func (s Skill) read() ([]byte, error) {
	if s.workspace == "" {
		return os.ReadFile(s.Path)
	}
	rel, err := filepath.Rel(s.workspace, s.Path)
	if err != nil {
		return nil, err
	}
	return config.ReadWorkspaceFile(s.workspace, rel)
}

// Built-in skills ship inside the binary and are there in every project. A
// project or user skill with the same name replaces one.
//
//go:embed builtin/*/SKILL.md
var builtinFS embed.FS

// SourceBuiltin marks a skill that ships with Kite.
const SourceBuiltin = "built-in"

const builtinPrefix = "builtin:"

func builtinFile(name string) string { return "builtin/" + name + "/SKILL.md" }

// Builtin returns the instructions of a built-in skill.
func Builtin(name string) (string, bool) {
	data, err := builtinFS.ReadFile(builtinFile(name))
	if err != nil {
		return "", false
	}
	_, body := split(string(data))
	return strings.TrimSpace(body), true
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// ValidName reports whether name can be a skill name.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// ProjectDir and UserDir are where skills live.
func ProjectDir(workspace string) string { return filepath.Join(workspace, ".kite", "skills") }
func UserDir(kiteDir string) string      { return filepath.Join(kiteDir, "skills") }

// Load returns the skills of a project, of the user and the built-in ones, in
// that order. An earlier skill hides a later one with the same name.
func Load(workspace, kiteDir string) []Skill {
	var out []Skill
	seen := map[string]bool{}
	add := func(dir, source, workspace string) {
		if dir == "" {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		var found []Skill
		for _, e := range entries {
			if !e.IsDir() || !ValidName(e.Name()) || seen[e.Name()] {
				continue
			}
			s := Skill{Name: e.Name(), Source: source, Path: filepath.Join(dir, e.Name(), "SKILL.md"), workspace: workspace}
			data, err := s.read()
			if err != nil {
				continue
			}
			head, body := split(string(data))
			s.Description = head["description"]
			if s.Description == "" {
				s.Description = firstLine(body)
			}
			found = append(found, s)
		}
		sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
		for _, s := range found {
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	if workspace != "" {
		add(ProjectDir(workspace), "project", workspace)
	}
	if kiteDir != "" {
		add(UserDir(kiteDir), "user", "")
	}
	if entries, err := builtinFS.ReadDir("builtin"); err == nil {
		for _, e := range entries {
			if !e.IsDir() || seen[e.Name()] {
				continue
			}
			data, err := builtinFS.ReadFile(builtinFile(e.Name()))
			if err != nil {
				continue
			}
			head, body := split(string(data))
			s := Skill{Name: e.Name(), Description: head["description"], Source: SourceBuiltin, Path: builtinPrefix + e.Name()}
			if s.Description == "" {
				s.Description = firstLine(body)
			}
			out = append(out, s)
		}
	}
	return out
}

// Body returns a skill's instructions (the file without its front matter).
func Body(s Skill) (string, error) {
	if name, ok := strings.CutPrefix(s.Path, builtinPrefix); ok {
		body, found := Builtin(name)
		if !found {
			return "", fmt.Errorf("no built-in skill named %s", name)
		}
		return body, nil
	}
	data, err := s.read()
	if err != nil {
		return "", err
	}
	if len(data) > 64<<10 {
		data = data[:64<<10]
	}
	_, body := split(string(data))
	return strings.TrimSpace(body), nil
}

// File returns a skill's whole SKILL.md, front matter and all. Proof hashes
// this and not the body: the description decides when the agent reaches
// for a skill, so a changed description is a changed skill.
func File(s Skill) (string, error) {
	if name, ok := strings.CutPrefix(s.Path, builtinPrefix); ok {
		data, err := builtinFS.ReadFile(builtinFile(name))
		return string(data), err
	}
	data, err := s.read()
	if err != nil {
		return "", err
	}
	if len(data) > 64<<10 {
		data = data[:64<<10]
	}
	return string(data), nil
}

// Create writes a starter skill and returns its path.
func Create(dir, name, description string) (string, error) {
	if !ValidName(name) {
		return "", errors.New("skill names use lowercase letters, digits, dash and underscore")
	}
	path := filepath.Join(dir, name, "SKILL.md")
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("skill %s already exists", name)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if description == "" {
		description = "When to use this skill, in one sentence."
	}
	text := "---\nname: " + name + "\ndescription: " + strings.ReplaceAll(description, "\n", " ") + "\n---\n\n# " + name + "\n\nSteps the agent should follow:\n\n1. \n"
	return path, os.WriteFile(path, []byte(text), 0o644)
}

func split(text string) (map[string]string, string) {
	head := map[string]string{}
	text = strings.TrimPrefix(text, "\ufeff")
	if !strings.HasPrefix(text, "---") {
		return head, text
	}
	rest := strings.TrimLeft(text[3:], "-")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return head, text
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			head[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	body := rest[end+4:]
	if i := strings.Index(body, "\n"); i >= 0 {
		body = body[i+1:]
	} else {
		body = ""
	}
	return head, body
}

func firstLine(body string) string {
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(l, "# "))
		if l != "" {
			if len(l) > 160 {
				l = l[:160]
			}
			return l
		}
	}
	return ""
}
