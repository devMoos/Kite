package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsValidAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.DefaultMode = "smart"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := LoadFile(path)
	if err != nil || again.DefaultMode != "smart" || len(again.Models) != len(cfg.Models) {
		t.Fatalf("round trip: %v %+v", err, again.DefaultMode)
	}
	if err := os.WriteFile(path, []byte("default_mode: turbo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil {
		t.Fatal("invalid mode accepted")
	}
}

func TestDetectVerify(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644)
	if v := DetectVerify(dir); len(v) != 2 || v[1] != "go test ./..." {
		t.Fatalf("go: %v", v)
	}
}

// Projects in the languages beyond Go, Rust, Node and Python are verified
// with their own tools.
func TestDetectToolchain(t *testing.T) {
	for _, c := range []struct {
		files  []string
		name   string
		verify string // the last verify command
		check  string
	}{
		{[]string{"pom.xml"}, "Maven", "mvn -q test", "mvn -q -DskipTests compile"},
		{[]string{"build.gradle.kts"}, "Gradle", "gradle test", "gradle classes"},
		{[]string{"build.gradle", "gradlew"}, "Gradle", "./gradlew test", "./gradlew classes"},
		{[]string{"build.sbt"}, "sbt", "sbt test", "sbt compile"},
		{[]string{"App.sln"}, ".NET", "dotnet test --nologo", "dotnet build --nologo"},
		{[]string{"lib.csproj"}, ".NET", "dotnet test --nologo", "dotnet build --nologo"},
		{[]string{"CMakeLists.txt"}, "CMake", "ctest --test-dir build --output-on-failure", "cmake -S . -B build && cmake --build build"},
		{[]string{"DESCRIPTION", "R/x.R"}, "R package", `Rscript -e "testthat::test_local()"`, ""},
		{[]string{"deploy.sh"}, "shell scripts", "", `for f in *.sh; do bash -n "$f" || exit 1; done`},
	} {
		dir := t.TempDir()
		for _, f := range c.files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
			_ = os.WriteFile(filepath.Join(dir, f), []byte("x\n"), 0o644)
		}
		tc := DetectToolchain(dir)
		if tc == nil || tc.Name != c.name || tc.Check != c.check {
			t.Errorf("%v: %+v", c.files, tc)
			continue
		}
		v := DetectVerify(dir)
		last := ""
		if len(v) > 0 {
			last = v[len(v)-1]
		}
		if last != c.verify {
			t.Errorf("%v: verified with %v, want it to end with %q", c.files, v, c.verify)
		}
	}
	if tc := DetectToolchain(t.TempDir()); tc != nil {
		t.Errorf("an empty folder: %+v", tc)
	}
	// the older rules still come first, and Node uses the project's package manager
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"test":"vitest"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pnpm-lock.yaml"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "CMakeLists.txt"), nil, 0o644)
	if v := DetectVerify(dir); len(v) != 1 || v[0] != "pnpm test" {
		t.Errorf("a pnpm project: %v", v)
	}
}

// Every isolation the sandbox offers is one the configuration accepts. The
// list is repeated here because this package does not import the sandbox.
func TestEveryIsolationIsAccepted(t *testing.T) {
	for _, mode := range []string{"auto", "none", "bwrap", "landlock", "seatbelt", "job", "strict", "container"} {
		cfg, err := LoadFile(filepath.Join(t.TempDir(), "config.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Sandbox.Isolation = mode
		if err := cfg.Validate(); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
	}
	cfg, _ := LoadFile(filepath.Join(t.TempDir(), "config.yaml"))
	cfg.Sandbox.Isolation = "vm"
	if err := cfg.Validate(); err == nil {
		t.Fatal("an unknown isolation was accepted")
	}
	// apps are not put into the machine of one session
	cfg.Sandbox.Isolation = "container"
	if got := cfg.PluginIsolation(); got != "auto" {
		t.Fatalf("apps under container isolation run under %q", got)
	}
}
