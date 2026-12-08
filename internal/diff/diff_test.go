package diff

import (
	"strings"
	"testing"
)

func TestUnified(t *testing.T) {
	a := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"
	b := "one\ntwo\nTHREE\nfour\nfive\nsix\nseven\neight\nnine\nten\neleven\n"
	d := Unified("f.txt", a, b)
	for _, want := range []string{"--- a/f.txt", "+++ b/f.txt", "-three", "+THREE", "+eleven", "@@ -1,6 +1,6 @@"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q in:\n%s", want, d)
		}
	}
	if Unified("x", "same", "same") != "" {
		t.Error("identical should be empty")
	}
	if !strings.Contains(Unified("new.txt", "", "hi\n"), "--- /dev/null") {
		t.Error("new file header")
	}
	add, del := Stat(a, b)
	if add != 2 || del != 1 {
		t.Errorf("stat %d %d", add, del)
	}
}
