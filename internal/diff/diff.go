// Package diff produces unified diffs of text files.
package diff

import (
	"fmt"
	"strings"
)

// Unified returns a unified diff between a and b with 3 lines of context.
// Empty string means no difference.
func Unified(path, a, b string) string {
	if a == b {
		return ""
	}
	al := splitLines(a)
	bl := splitLines(b)
	ops := diffLines(al, bl)
	if ops == nil {
		return fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ file too large to diff line-by-line (%d → %d lines) @@\n", path, path, len(al), len(bl))
	}
	var sb strings.Builder
	fromName, toName := "a/"+path, "b/"+path
	if a == "" {
		fromName = "/dev/null"
	}
	if b == "" {
		toName = "/dev/null"
	}
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", fromName, toName)
	const ctx = 3
	// group ops into hunks
	i := 0
	for i < len(ops) {
		// find next change
		for i < len(ops) && ops[i].kind == ' ' {
			i++
		}
		if i >= len(ops) {
			break
		}
		start := i - ctx
		if start < 0 {
			start = 0
		}
		end := i
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			// count run of equal lines
			run := 0
			for end+run < len(ops) && ops[end+run].kind == ' ' {
				run++
			}
			if end+run >= len(ops) || run > 2*ctx {
				if run > ctx {
					run = ctx
				}
				end += run
				break
			}
			end += run
		}
		aStart, bStart := ops[start].a, ops[start].b
		aCount, bCount := 0, 0
		for _, op := range ops[start:end] {
			if op.kind != '+' {
				aCount++
			}
			if op.kind != '-' {
				bCount++
			}
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", hunkStart(aStart, aCount), aCount, hunkStart(bStart, bCount), bCount)
		for _, op := range ops[start:end] {
			sb.WriteByte(op.kind)
			sb.WriteString(op.text)
			sb.WriteByte('\n')
		}
		i = end
	}
	return sb.String()
}

func hunkStart(idx, count int) int {
	if count == 0 {
		return idx
	}
	return idx + 1
}

// Stat returns added and removed line counts.
func Stat(a, b string) (added, removed int) {
	ops := diffLines(splitLines(a), splitLines(b))
	for _, op := range ops {
		switch op.kind {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return
}

type op struct {
	kind byte // ' ', '-', '+'
	text string
	a, b int // index in a / b before this op
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// diffLines computes an LCS-based edit script. Returns nil for inputs too large.
func diffLines(a, b []string) []op {
	// trim common prefix/suffix to keep the table small
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	am, bm := a[pre:len(a)-suf], b[pre:len(b)-suf]
	n, m := len(am), len(bm)
	if int64(n)*int64(m) > 25_000_000 {
		return nil
	}
	// lcs[i][j] = LCS length of am[i:], bm[j:]
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if am[i] == bm[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var ops []op
	ai, bi := 0, 0
	for k := 0; k < pre; k++ {
		ops = append(ops, op{' ', a[k], ai, bi})
		ai++
		bi++
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && am[i] == bm[j]:
			ops = append(ops, op{' ', am[i], ai, bi})
			i++
			j++
			ai++
			bi++
		case j < m && (i >= n || lcs[i][j+1] >= lcs[i+1][j]):
			ops = append(ops, op{'+', bm[j], ai, bi})
			j++
			bi++
		default:
			ops = append(ops, op{'-', am[i], ai, bi})
			i++
			ai++
		}
	}
	for k := len(a) - suf; k < len(a); k++ {
		ops = append(ops, op{' ', a[k], ai, bi})
		ai++
		bi++
	}
	return ops
}
