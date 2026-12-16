package apply

import (
	"fmt"
	"strings"
)

// Unified returns a unified diff of the deployed text a and the draft text b for the file name, with 3 lines of
// context around each change; "" when they are equal. It is a plain LCS over lines: the rendered files are a few
// thousand lines at most.
func Unified(name, a, b string) string {
	al, bl := splitLines(a), splitLines(b)
	n, m := len(al), len(bl)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if al[i] == bl[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}

	type op struct {
		kind byte // ' ' same, '-' deployed only, '+' draft only
		text string
	}
	var ops []op
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case al[i] == bl[j]:
			ops = append(ops, op{' ', al[i]})
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, op{'-', al[i]})
			i++
		default:
			ops = append(ops, op{'+', bl[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, op{'-', al[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, op{'+', bl[j]})
	}

	const context = 3
	keep := make([]bool, len(ops))
	changed := false
	for k, o := range ops {
		if o.kind == ' ' {
			continue
		}
		changed = true
		for x := max(0, k-context); x <= min(len(ops)-1, k+context); x++ {
			keep[x] = true
		}
	}
	if !changed {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- deployed/%s\n+++ draft/%s\n", name, name)
	prev := -2
	for k, o := range ops {
		if !keep[k] {
			continue
		}
		if k != prev+1 {
			out.WriteString("@@\n")
		}
		prev = k
		fmt.Fprintf(&out, "%c%s\n", o.kind, o.text)
	}
	return out.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
