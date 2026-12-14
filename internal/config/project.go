package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Project is the per-repository configuration in <workspace>/.kite/project.yaml.
//
// A project file comes from the repository, so it is untrusted: it can describe
// how to verify work and add instructions, but it can never raise permissions.
// Verify commands still pass through the policy gate like any other command.
type Project struct {
	// Verify commands run after the agent changes files (tests, lint, typecheck).
	Verify []string `yaml:"verify"`
	// Instructions are appended to the system prompt.
	Instructions string `yaml:"instructions,omitempty"`
	// Hooks are commands Kite runs for the agent at fixed moments.
	Hooks Hooks `yaml:"hooks,omitempty"`
	// Template the project was initialised from.
	Template string `yaml:"template,omitempty"`
}

// Hooks are shell commands run at fixed moments of a task. They pass the same
// policy gate as any command the agent runs.
type Hooks struct {
	// AfterWrite runs after the agent changed a file; {path} is that file
	// (relative to the workspace), e.g. "gofmt -w {path}".
	AfterWrite []string `yaml:"after_write,omitempty"`
	// BeforeDone runs with the verification commands before a task may finish.
	BeforeDone []string `yaml:"before_done,omitempty"`
}

// ProjectDir is the per-workspace Kite directory.
func ProjectDir(workspace string) string { return filepath.Join(workspace, ".kite") }

// LoadProject reads .kite/project.yaml, returning an empty project if absent.
func LoadProject(workspace string) (*Project, error) {
	p := &Project{}
	// the workspace is opened as a root: the file is read inside it, whatever
	// the name of the workspace was
	root, err := openWorkspace(workspace)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := root.ReadFile(filepath.Join(".kite", "project.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(data, p); err != nil {
		return nil, err
	}
	return p, nil
}

// SaveProject writes .kite/project.yaml.
func SaveProject(workspace string, p *Project) error {
	dir := ProjectDir(workspace)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := yaml.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "project.yaml"), data, 0o644)
}

// openWorkspace opens a workspace as a root, so that a name is only ever
// looked up inside it.
func openWorkspace(workspace string) (*os.Root, error) {
	if workspace == "" {
		workspace = "."
	}
	return os.OpenRoot(workspace)
}

// DetectVerify guesses verification commands from files in the workspace.
func DetectVerify(workspace string) []string {
	root, err := openWorkspace(workspace)
	if err != nil {
		return nil
	}
	defer root.Close()
	exists := func(name string) bool {
		_, err := root.Stat(name)
		return err == nil
	}
	var out []string
	switch {
	case exists("go.mod"):
		out = append(out, "go build ./...", "go test ./...")
	case exists("Cargo.toml"):
		out = append(out, "cargo test")
	case exists("package.json"):
		if data, err := root.ReadFile("package.json"); err == nil && containsBytes(data, `"test"`) {
			// the package manager the project locks its dependencies with
			switch {
			case exists("pnpm-lock.yaml"):
				out = append(out, "pnpm test")
			case exists("yarn.lock"):
				out = append(out, "yarn test")
			default:
				out = append(out, "npm test")
			}
		}
		if exists("tsconfig.json") {
			out = append(out, "npx tsc --noEmit")
		}
	case exists("pyproject.toml") || exists("pytest.ini") || exists("setup.py"):
		out = append(out, "python -m pytest -q")
	case exists("Makefile"):
		out = append(out, "make test")
	default:
		if tc := DetectToolchain(workspace); tc != nil {
			out = append(out, tc.Verify...)
		}
	}
	return out
}

func containsBytes(data []byte, s string) bool { return strings.Contains(string(data), s) }
