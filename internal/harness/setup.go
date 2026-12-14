package harness

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/devmoos/kite/internal/config"
)

//go:embed kit/*
var kit embed.FS

// Written is one file Setup looked at.
type Written struct {
	Path string `json:"path"` // relative to the workspace
	// Created is false when the file was already there and was left alone.
	Created bool   `json:"created"`
	What    string `json:"what"`
}

// rules is the KITE.md Setup writes: only what the code does not show.
func rules(verify []string, tc *config.Toolchain, hasTC bool) string {
	var sb strings.Builder
	sb.WriteString("# Project rules for agents\n\nOnly what cannot be found out from the code. Kite reads this before every task.\n\n## Commands\n")
	if hasTC {
		for _, c := range []struct{ label, cmd string }{{"Test", tc.Test}, {"One test", tc.TestOne}, {"Check", tc.Check}} {
			if c.cmd != "" {
				fmt.Fprintf(&sb, "- %s: `%s`\n", c.label, c.cmd)
			}
		}
	}
	for _, v := range verify {
		fmt.Fprintf(&sb, "- Verify: `%s`\n", v)
	}
	if !hasTC && len(verify) == 0 {
		sb.WriteString("- Test: `<the command that runs the tests>`\n- Lint: `<the linter>`\n- Type check: `<the type checker>`\n")
	}
	sb.WriteString("\n## Conventions not visible in code\n- <for example: every user-visible change gets a line in CHANGELOG.md>\n")
	sb.WriteString("\n## Never\n- <for example: edit generated files; add a dependency without saying so>\n")
	sb.WriteString("\n## Pointers\n- <where the things an agent looks for first live>\n")
	return sb.String()
}

// ErrNotFolder is returned when the workspace cannot be opened as a folder.
var ErrNotFolder = errors.New("the workspace is not a folder Kite can open")

// Setup puts the superagent's files into a project: its rules, the checks,
// a progress file, a memory file, a task template and a starting eval
// suite. A file that is already there is never changed.
func Setup(workspace string) ([]Written, error) {
	// The workspace is opened as a root, and every file is looked up and
	// written inside it: no name, however it was spelled, reaches outside.
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotFolder, err)
	}
	defer root.Close()
	var out []Written
	put := func(name, what string, content []byte) error {
		// a link on the way (a shared .kite, say) is followed when it stays
		// inside the workspace, and refused when it does not
		rel, err := config.ResolveInWorkspace(root, workspace, name)
		if err != nil {
			return err
		}
		if dir := filepath.Dir(rel); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		// created only if it is not there: a file that appeared in the
		// meantime is kept, like one that was there all along
		f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			out = append(out, Written{Path: filepath.ToSlash(name), What: what})
			return nil
		}
		if err != nil {
			return err
		}
		_, werr := f.Write(content)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return werr
		}
		out = append(out, Written{Path: filepath.ToSlash(name), Created: true, What: what})
		return nil
	}
	project, err := config.LoadProject(workspace)
	if err != nil {
		return nil, err
	}
	verify := project.Verify
	if len(verify) == 0 {
		verify = config.DetectVerify(workspace)
	}
	tc := config.DetectToolchain(workspace)
	hasTC := tc != nil

	// the checks: written down once, so they do not depend on detection
	project.Verify = verify
	data, err := yaml.Marshal(project)
	if err != nil {
		return nil, err
	}
	if err := put(filepath.Join(".kite", "project.yaml"), "the checks that say when work is done", data); err != nil {
		return nil, err
	}
	if err := put("KITE.md", "the rules of the project", []byte(rules(verify, tc, hasTC))); err != nil {
		return nil, err
	}
	for _, f := range []struct{ from, to, what string }{
		{"progress.md", filepath.Join(".kite", "progress.md"), "the state of the task in hand, kept outside the model's context"},
		{"memory.md", filepath.Join(".kite", "memory.md"), "facts that last between tasks"},
		{"TASK.md", filepath.Join(".kite", "TASK.md"), "the shape of a task: goal, constraints, acceptance"},
		{"superagent.yaml", filepath.Join(".kite", "evals", "superagent.yaml"), "a starting eval suite"},
	} {
		data, err := kit.ReadFile("kit/" + f.from)
		if err != nil {
			return nil, err
		}
		if err := put(f.to, f.what, data); err != nil {
			return nil, err
		}
	}
	return out, nil
}
