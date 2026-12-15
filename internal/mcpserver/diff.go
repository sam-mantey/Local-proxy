package mcpserver

import (
	"fmt"
	"strings"
)

// LineDiff returns a compact unified-style diff of two texts ("-" lines from
// a, "+" from b), limited to maxLines output lines. Inputs are capped to keep
// the LCS table bounded.
func LineDiff(a, b string, maxLines int) string {
	if a == b {
		return ""
	}
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	const capLines = 3000
	note := ""
	if len(al) > capLines || len(bl) > capLines {
		al, bl = clip(al, capLines), clip(bl, capLines)
		note = fmt.Sprintf("(diff limited to first %d lines)\n", capLines)
	}
	// Trim common prefix/suffix to shrink the problem.
	pre := 0
	for pre < len(al) && pre < len(bl) && al[pre] == bl[pre] {
		pre++
	}
	suf := 0
	for suf < len(al)-pre && suf < len(bl)-pre && al[len(al)-1-suf] == bl[len(bl)-1-suf] {
		suf++
	}
	x, y := al[pre:len(al)-suf], bl[pre:len(bl)-suf]
	n, m := len(x), len(y)
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var out []string
	out = append(out, fmt.Sprintf("@@ line %d @@", pre+1))
	i, j := 0, 0
	for i < n || j < m {
		if len(out) >= maxLines {
			out = append(out, "…[diff truncated]")
			break
		}
		switch {
		case i < n && j < m && x[i] == y[j]:
			i++
			j++
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, "-"+short(x[i]))
			i++
		default:
			out = append(out, "+"+short(y[j]))
			j++
		}
	}
	return note + strings.Join(out, "\n")
}

func clip(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func short(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
