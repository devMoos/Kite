package harness

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// Setup puts the superagent's files into a project: its rules, the checks,
// a progress file, a memory file, a task template and a starting eval
// suite. A file that is already there is never changed.
func Setup(workspace string) ([]Written, error) {
	var out []Written
	put := func(rel, what string, content []byte) error {
		full := filepath.Join(workspace, rel)
		if _, err := os.Stat(full); err == nil {
			out = append(out, Written{Path: filepath.ToSlash(rel), What: what})
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			return err
		}
		out = append(out, Written{Path: filepath.ToSlash(rel), Created: true, What: what})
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
	projectFile := filepath.Join(".kite", "project.yaml")
	if _, err := os.Stat(filepath.Join(workspace, projectFile)); err == nil {
		out = append(out, Written{Path: filepath.ToSlash(projectFile), What: "the checks that say when work is done"})
	} else {
		project.Verify = verify
		if err := config.SaveProject(workspace, project); err != nil {
			return nil, err
		}
		out = append(out, Written{Path: filepath.ToSlash(projectFile), Created: true, What: "the checks that say when work is done"})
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
