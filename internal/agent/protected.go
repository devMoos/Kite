package agent

import (
	"bufio"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/devmoos/kite/internal/tools"
)

// The policy gate stops a tool from reading a protected file by name. A
// command can still come across one without naming it ("grep -r KEY .").
// Under OS isolation the command cannot read such a file at all (see
// armExecutor). Without isolation the file cannot be taken away, so what it
// holds is hidden from everything the model is shown: a value that looks like
// a secret is hidden wherever it appears, the way vault secrets are, and
// every other value is hidden where it appears next to its name.

const (
	maxProtectedFiles = 200
	maxProtectedSize  = 4 << 20
	maxProtectedLines = 5000 // per file
)

var (
	assignRE     = regexp.MustCompile(`^(?:export\s+)?["']?([A-Za-z_][A-Za-z0-9_.-]*)["']?\s*[=:]\s*(.+)$`)
	secretNameRE = regexp.MustCompile(`(?i)key|token|secret|pass|pwd|credential|auth|private|dsn|cookie|session|salt|signature`)
)

// protectedPair is one assignment of a protected file.
type protectedPair struct{ name, value string }

// protectedValues picks out of a protected file the values hidden everywhere
// (secrets) and the assignments hidden as name and value together.
func protectedValues(data string) (secrets []string, pairs []protectedPair) {
	sc := bufio.NewScanner(strings.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 0; sc.Scan() && n < maxProtectedLines; n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "-----") {
			continue
		}
		if m := assignRE.FindStringSubmatch(line); m != nil {
			v := strings.TrimSpace(m[2])
			if i := strings.Index(v, " #"); i > 0 {
				v = strings.TrimSpace(v[:i])
			}
			v = strings.Trim(strings.TrimSuffix(v, ","), `"'`)
			if v == "" {
				continue
			}
			if secretNameRE.MatchString(m[1]) && !plainValue(v) || looksSecret(v) {
				secrets = append(secrets, v)
			} else {
				pairs = append(pairs, protectedPair{m[1], v})
			}
			continue
		}
		// key material and bare tokens: one long word on a line
		if len(line) >= 24 && !strings.ContainsAny(line, " \t") {
			secrets = append(secrets, line)
		}
	}
	return secrets, pairs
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

// hideProtectedValues adds what the workspace's protected files hold to the
// redactor, and remembers which files those are. Files are read again only
// when they changed.
func (a *Agent) hideProtectedValues() {
	if a.env == nil || a.env.Protected == nil {
		return
	}
	files := tools.ProtectedFiles(a.ws.Root, a.env.Protected, maxProtectedFiles)
	a.protectedMu.Lock()
	defer a.protectedMu.Unlock()
	a.protectedFiles = files
	if a.protectedSeen == nil {
		a.protectedSeen = map[string]string{}
	}
	for _, abs := range files {
		st, err := os.Stat(abs)
		if err != nil {
			continue
		}
		stamp := strconv.FormatInt(st.Size(), 10) + "@" + st.ModTime().String()
		if a.protectedSeen[abs] == stamp {
			continue
		}
		a.protectedSeen[abs] = stamp
		rel := a.ws.Rel(abs)
		if st.Size() > maxProtectedSize {
			a.emit("warning", map[string]any{"message": "protected file " + rel + " is too large to read; its values are not hidden from command output (OS isolation keeps commands from reading it)"})
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		secrets, pairs := protectedValues(string(data))
		for _, v := range secrets {
			a.redact.Add(v)
		}
		for _, p := range pairs {
			if !a.redact.AddPair(p.name, p.value) {
				a.protectedFull.Do(func() {
					a.emit("warning", map[string]any{"message": "the protected files hold more values than Kite hides by name; some may show in command output (OS isolation keeps commands from reading them)"})
				})
				break
			}
		}
	}
}
