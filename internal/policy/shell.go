package policy

import (
	"path/filepath"
	"runtime"
	"strings"
)

// Segment is one simple command inside a shell line (split on ; && || | & newlines).
type Segment struct {
	Words     []string // command name first; leading VAR=x assignments removed
	Redirects []string // targets of > >> 2> < etc.
	Raw       string
}

// ShellInfo is the result of analysing a command line.
type ShellInfo struct {
	Segments []Segment
	// Complex is true when the line uses command substitution, eval-like
	// constructs or anything else that cannot be analysed statically.
	Complex       bool
	ComplexReason string
}

// ParseShell splits a command line into segments. It understands quotes,
// escapes, operators and redirections well enough for policy decisions; when
// it meets something it cannot reason about it marks the line as complex.
func ParseShell(line string) ShellInfo {
	var info ShellInfo
	var words []string
	var redirects []string
	var cur strings.Builder
	inWord := false
	pendingRedirect := false
	segStart := 0

	flushWord := func() {
		if !inWord {
			return
		}
		w := cur.String()
		cur.Reset()
		inWord = false
		if pendingRedirect {
			redirects = append(redirects, w)
			pendingRedirect = false
			return
		}
		words = append(words, w)
	}
	flushSeg := func(end int) {
		flushWord()
		raw := strings.TrimSpace(line[segStart:end])
		// drop leading environment assignments and transparent wrappers
		for len(words) > 0 {
			w := words[0]
			if eq := strings.IndexByte(w, '='); eq > 0 && isIdent(w[:eq]) {
				words = words[1:]
				continue
			}
			if w == "env" || w == "nohup" || w == "time" || w == "command" || w == "builtin" {
				words = words[1:]
				continue
			}
			break
		}
		if len(words) > 0 || len(redirects) > 0 {
			info.Segments = append(info.Segments, Segment{Words: words, Redirects: redirects, Raw: raw})
		}
		words, redirects = nil, nil
		pendingRedirect = false
	}
	markComplex := func(reason string) {
		if !info.Complex {
			info.Complex, info.ComplexReason = true, reason
		}
	}

	runes := []rune(line)
	// byte offsets for segment raw text
	offsets := make([]int, len(runes)+1)
	{
		o := 0
		for i, r := range runes {
			offsets[i] = o
			o += len(string(r))
		}
		offsets[len(runes)] = o
	}

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\'':
			inWord = true
			j := i + 1
			for j < len(runes) && runes[j] != '\'' {
				cur.WriteRune(runes[j])
				j++
			}
			if j >= len(runes) {
				markComplex("unterminated quote")
			}
			i = j
		case r == '"':
			inWord = true
			j := i + 1
			for j < len(runes) && runes[j] != '"' {
				if runes[j] == '\\' && j+1 < len(runes) && runtime.GOOS != "windows" {
					j++
				} else if runes[j] == '$' && j+1 < len(runes) && runes[j+1] == '(' {
					markComplex("command substitution $(...)")
				} else if runes[j] == '`' {
					markComplex("command substitution `...`")
				}
				cur.WriteRune(runes[j])
				j++
			}
			if j >= len(runes) {
				markComplex("unterminated quote")
			}
			i = j
		case r == '\\' && runtime.GOOS != "windows":
			inWord = true
			if i+1 < len(runes) {
				i++
				if runes[i] != '\n' {
					cur.WriteRune(runes[i])
				}
			}
		case r == '`':
			markComplex("command substitution `...`")
			inWord = true
			cur.WriteRune(r)
		case r == '$' && i+1 < len(runes) && (runes[i+1] == '(' || runes[i+1] == '{'):
			if runes[i+1] == '(' {
				markComplex("command substitution $(...)")
			}
			inWord = true
			cur.WriteRune(r)
		case r == '<' && i+1 < len(runes) && runes[i+1] == '(':
			markComplex("process substitution")
			inWord = true
			cur.WriteRune(r)
		case r == ' ' || r == '\t':
			flushWord()
		case r == '\n' || r == ';':
			flushSeg(offsets[i])
			segStart = offsets[i+1]
		case r == '&' || r == '|':
			// &&, ||, |, &, |&  (but not 2>&1 which is handled under '>')
			if r == '&' && i+1 < len(runes) && runes[i+1] == '>' {
				// &> file
				flushWord()
				i++
				if i+1 < len(runes) && runes[i+1] == '>' {
					i++
				}
				pendingRedirect = true
				continue
			}
			flushSeg(offsets[i])
			if i+1 < len(runes) && (runes[i+1] == r || (r == '|' && runes[i+1] == '&')) {
				i++
			}
			segStart = offsets[i+1]
		case r == '>' || r == '<':
			// a digit immediately before (2>) belongs to the operator
			if inWord && isDigits(cur.String()) {
				cur.Reset()
				inWord = false
			} else {
				flushWord()
			}
			if i+1 < len(runes) && (runes[i+1] == '>' || runes[i+1] == '<') {
				i++
			}
			if i+1 < len(runes) && runes[i+1] == '&' {
				// >&2, 2>&1: duplication, not a file
				i++
				for i+1 < len(runes) && (runes[i+1] >= '0' && runes[i+1] <= '9' || runes[i+1] == '-') {
					i++
				}
				continue
			}
			pendingRedirect = true
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	flushSeg(len(line))

	for _, s := range info.Segments {
		if len(s.Words) == 0 {
			continue
		}
		switch CommandName(s.Words[0]) {
		case "eval", "exec", "source", ".", "xargs", "invoke-expression", "iex", "start-process", "saps":
			markComplex("dynamic execution via " + s.Words[0])
		}
	}
	return info
}

// CommandName normalizes a command word: base name, lower-case on Windows, no .exe.
func CommandName(w string) string {
	name := w
	if strings.ContainsAny(w, `/\`) {
		name = filepath.Base(strings.ReplaceAll(w, `\`, "/"))
	}
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
		for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
			name = strings.TrimSuffix(name, ext)
		}
	}
	return name
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// matchPrefix reports whether a rule like "git status" is an ordered prefix of words.
func matchPrefix(words []string, rule string) bool {
	toks := strings.Fields(rule)
	if len(toks) == 0 || len(words) < len(toks) {
		return false
	}
	if CommandName(words[0]) != normRuleName(toks[0]) {
		return false
	}
	for i := 1; i < len(toks); i++ {
		if words[i] != toks[i] {
			return false
		}
	}
	return true
}

// matchDeny reports whether a deny rule matches: the command name must match and
// every other rule token must appear somewhere in the command (order-free).
// Short flag clusters match by letters ("-rf" matches "-fr" and "-r -f").
// A token ending in "=" matches any word with that prefix ("if=" matches "if=/dev/zero").
func matchDeny(seg Segment, rule string) bool {
	if strings.Contains(rule, "(){") {
		return strings.Contains(strings.ReplaceAll(seg.Raw, " ", ""), strings.ReplaceAll(rule, " ", ""))
	}
	toks := strings.Fields(rule)
	if len(toks) == 0 || len(seg.Words) == 0 {
		return false
	}
	if CommandName(seg.Words[0]) != normRuleName(toks[0]) {
		return false
	}
	rest := seg.Words[1:]
	shortFlags := map[rune]bool{}
	for _, w := range rest {
		if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && len(w) > 1 {
			for _, c := range w[1:] {
				shortFlags[c] = true
			}
		}
	}
	for _, t := range toks[1:] {
		found := false
		switch {
		case strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && len(t) > 1:
			found = true
			for _, c := range t[1:] {
				if !shortFlags[c] {
					found = false
					break
				}
			}
		case strings.HasSuffix(t, "="):
			for _, w := range rest {
				if strings.HasPrefix(w, t) {
					found = true
					break
				}
			}
		default:
			for _, w := range rest {
				if w == t {
					found = true
					break
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func normRuleName(s string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(s)
	}
	return s
}
