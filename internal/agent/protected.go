package agent

import (
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/devmoos/kite/internal/tools"
)

// The policy gate stops a tool from reading a protected file by name. A
// command can still come across one without naming it ("grep -r KEY ."), and
// a project's own tests must be able to load their .env, so the file cannot
// simply be taken away. What Kite does instead: the values such files hold
// are hidden from everything the model is shown, the same way vault secrets
// are.

const (
	maxProtectedFiles = 50
	maxProtectedSize  = 64 << 10
)

var (
	assignRE     = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_.-]*)\s*[=:]\s*(.+)$`)
	secretNameRE = regexp.MustCompile(`(?i)key|token|secret|pass|pwd|credential|auth|private|dsn|cookie|session|salt|signature`)
)

// protectedValues picks the values worth hiding out of a protected file.
func protectedValues(data string) []string {
	var out []string
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "-----") {
			continue
		}
		if m := assignRE.FindStringSubmatch(line); m != nil {
			v := strings.TrimSpace(m[2])
			if i := strings.Index(v, " #"); i > 0 {
				v = strings.TrimSpace(v[:i])
			}
			v = strings.Trim(strings.TrimSuffix(v, ","), `"'`)
			if secretNameRE.MatchString(m[1]) && !plainValue(v) || looksSecret(v) {
				out = append(out, v)
			}
			continue
		}
		// key material and bare tokens: one long word on a line
		if len(line) >= 24 && !strings.ContainsAny(line, " \t") {
			out = append(out, line)
		}
	}
	return out
}

// plainValue is a value that is no secret whatever its name says.
func plainValue(v string) bool {
	if len(v) < 6 {
		return true // too short to hide without hiding ordinary text
	}
	switch strings.ToLower(v) {
	case "true", "false", "null", "none", "undefined", "changeme", "localhost":
		return true
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return true
	}
	return false
}

// looksSecret judges a value by its shape alone: long, mixed, and not a
// plain address or path.
func looksSecret(v string) bool {
	if len(v) < 12 || plainValue(v) {
		return false
	}
	lower := strings.ToLower(v)
	if (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) && !strings.Contains(v, "@") {
		return false
	}
	if strings.HasPrefix(v, "/") || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "~/") || strings.ContainsAny(v, " \t") {
		return false
	}
	var letter, digit bool
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			letter = true
		}
	}
	return letter && digit
}

// hideProtectedValues adds the values of the workspace's protected files to
// the redactor. Files are read again only when they changed.
func (a *Agent) hideProtectedValues() {
	if a.env == nil || a.env.Protected == nil {
		return
	}
	a.protectedMu.Lock()
	defer a.protectedMu.Unlock()
	if a.protectedSeen == nil {
		a.protectedSeen = map[string]string{}
	}
	for _, abs := range tools.ProtectedFiles(a.ws.Root, a.env.Protected, maxProtectedFiles) {
		st, err := os.Stat(abs)
		if err != nil || st.Size() > maxProtectedSize {
			continue
		}
		stamp := strconv.FormatInt(st.Size(), 10) + "@" + st.ModTime().String()
		if a.protectedSeen[abs] == stamp {
			continue
		}
		a.protectedSeen[abs] = stamp
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		for _, v := range protectedValues(string(data)) {
			a.redact.Add(v)
		}
	}
}
