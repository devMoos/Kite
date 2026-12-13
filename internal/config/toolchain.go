package config

import (
	"io/fs"
	"os"
	"path/filepath"
)

// Toolchain is how a project of one kind is built, tested and checked. It
// covers the kinds that the first, older rules (Go, Rust, Node, Python) do
// not: Java and Kotlin, Scala, C#, C and C++, R, and a folder of shell scripts.
type Toolchain struct {
	// Name is the kind of project, for messages.
	Name string
	// Verify are the commands that show the project still builds and passes.
	Verify []string
	// Test runs the tests; TestOne runs those matching a target (%s).
	Test, TestOne string
	// Check is the static check: a compile without the tests, or a linter.
	Check string
}

// DetectToolchain reads the files in the root of a workspace and returns how
// that kind of project is tested, or nil when it cannot tell.
func DetectToolchain(root string) *Toolchain {
	// the folder is opened as a root: a name can only be looked up inside it
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	exists := func(name string) bool {
		_, err := dir.Stat(name)
		return err == nil
	}
	glob := func(pattern string) bool {
		m, _ := fs.Glob(dir.FS(), pattern)
		return len(m) > 0
	}
	switch {
	case exists("pom.xml"):
		return &Toolchain{Name: "Maven", Verify: []string{"mvn -q test"},
			Test: "mvn -q test", TestOne: "mvn -q test -Dtest=%s", Check: "mvn -q -DskipTests compile"}
	case exists("build.gradle") || exists("build.gradle.kts"):
		g := "gradle"
		if exists("gradlew") {
			g = "./gradlew" // the version the project pins
		}
		return &Toolchain{Name: "Gradle", Verify: []string{g + " test"},
			Test: g + " test", TestOne: g + " test --tests %s", Check: g + " classes"}
	case exists("build.sbt"):
		return &Toolchain{Name: "sbt", Verify: []string{"sbt test"},
			Test: "sbt test", TestOne: `sbt "testOnly %s"`, Check: "sbt compile"}
	case glob("*.sln") || glob("*.csproj") || glob("*.fsproj"):
		return &Toolchain{Name: ".NET", Verify: []string{"dotnet build --nologo", "dotnet test --nologo"},
			Test: "dotnet test --nologo", TestOne: "dotnet test --nologo --filter %s", Check: "dotnet build --nologo"}
	case exists("CMakeLists.txt"):
		build := "cmake -S . -B build && cmake --build build"
		return &Toolchain{Name: "CMake", Verify: []string{"cmake -S . -B build", "cmake --build build", "ctest --test-dir build --output-on-failure"},
			Test:    build + " && ctest --test-dir build --output-on-failure",
			TestOne: build + " && ctest --test-dir build --output-on-failure -R %s", Check: build}
	case exists("DESCRIPTION") && (exists("R") || exists(filepath.Join("tests", "testthat"))):
		t := `Rscript -e "testthat::test_local()"`
		return &Toolchain{Name: "R package", Verify: []string{t}, Test: t}
	case glob("*.sh"):
		// nothing to run, but a script that does not parse is caught
		return &Toolchain{Name: "shell scripts", Check: `for f in *.sh; do bash -n "$f" || exit 1; done`}
	}
	return nil
}
