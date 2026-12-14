package server

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
	"unicode/utf8"
)

// The dashboard's text files must be plain UTF-8: an editor that reads them in
// another encoding and saves them again turns "·" into "Â·" on every page.
func TestWebTextIsCleanUTF8(t *testing.T) {
	checked := 0
	err := fs.WalkDir(webFS, "web", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".js") && !strings.HasSuffix(path, ".css") && !strings.HasSuffix(path, ".html") {
			return nil
		}
		b, err := fs.ReadFile(webFS, path)
		if err != nil {
			return err
		}
		checked++
		if bytes.HasPrefix(b, []byte("\xef\xbb\xbf")) {
			t.Errorf("%s starts with a byte order mark", path)
		}
		if !utf8.Valid(b) {
			t.Errorf("%s is not valid UTF-8", path)
		}
		// what UTF-8 read as Windows-1252 and saved again looks like
		for _, bad := range []string{"Â·", "Â ", "â€", "Ã©", "âœ", "â†"} {
			if i := bytes.Index(b, []byte(bad)); i >= 0 {
				t.Errorf("%s has text encoded twice at line %d", path, 1+bytes.Count(b[:i], []byte("\n")))
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 4 {
		t.Fatalf("checked %d files, want the dashboard's scripts, styles and page", checked)
	}
}
