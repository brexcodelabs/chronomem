package snapshot

import (
	"fmt"
	"strings"
)

const (
	contextLines = 3
	maxEdits     = 1500 // acima disto o arquivo conta como reescrito: o custo cresce com o quadrado das edições
)

type edit struct {
	op   byte // ' ', '-' ou '+'
	line string
}

// lines separa em linhas e ignora a diferença entre CRLF e LF.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
}

// compare devolve o caminho de edição mínimo (Myers) entre duas listas de linhas.
func compare(a, b []string) []edit {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA, endB = endA-1, endB-1
	}
	out := make([]edit, 0, len(a)+len(b)-start)
	for _, l := range a[:start] {
		out = append(out, edit{' ', l})
	}
	out = append(out, myers(a[start:endA], b[start:endB])...)
	for _, l := range a[endA:] {
		out = append(out, edit{' ', l})
	}
	return out
}

func myers(a, b []string) []edit {
	n, m := len(a), len(b)
	limit := min(n+m, maxEdits)
	v := make([]int, 2*limit+2)
	var trace [][]int
	found := false
search:
	for d := 0; d <= limit; d++ {
		// Só as diagonais -d..d mudam no passo d; guardar o trecho mantém a memória em O(d²).
		trace = append(trace, append([]int(nil), v[limit-d:limit+d+1]...))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[limit+k-1] < v[limit+k+1]) {
				x = v[limit+k+1]
			} else {
				x = v[limit+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[limit+k] = x
			if x >= n && y >= m {
				found = true
				break search
			}
		}
	}
	if !found {
		return rewrite(a, b)
	}
	reversed := make([]edit, 0, n+m)
	x, y := n, m
	for d := len(trace) - 1; d > 0; d-- {
		prev := trace[d] // estado antes do passo d; prev[i] é a diagonal i-d
		at := func(k int) int { return prev[k+d] }
		k := x - y
		var before int
		if k == -d || (k != d && at(k-1) < at(k+1)) {
			before = k + 1
		} else {
			before = k - 1
		}
		px := at(before)
		py := px - before
		for x > px && y > py {
			x, y = x-1, y-1
			reversed = append(reversed, edit{' ', a[x]})
		}
		if x == px {
			y--
			reversed = append(reversed, edit{'+', b[y]})
		} else {
			x--
			reversed = append(reversed, edit{'-', a[x]})
		}
	}
	for x > 0 && y > 0 {
		x, y = x-1, y-1
		reversed = append(reversed, edit{' ', a[x]})
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return reversed
}

func rewrite(a, b []string) []edit {
	out := make([]edit, 0, len(a)+len(b))
	for _, l := range a {
		out = append(out, edit{'-', l})
	}
	for _, l := range b {
		out = append(out, edit{'+', l})
	}
	return out
}

// unified escreve os trechos no formato de diff -u.
func unified(oldName, newName string, edits []edit) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", oldName, newName)
	oldLine, newLine := 1, 1
	for i := 0; i < len(edits); {
		if edits[i].op == ' ' {
			i, oldLine, newLine = i+1, oldLine+1, newLine+1
			continue
		}
		start := max(0, i-contextLines)
		end, quiet := i, 0
		for j := i; j < len(edits) && quiet <= 2*contextLines; j++ {
			if edits[j].op == ' ' {
				quiet++
			} else {
				quiet, end = 0, j+1
			}
		}
		end = min(len(edits), end+contextLines)
		oldLine, newLine = oldLine-(i-start), newLine-(i-start)
		oldCount, newCount := 0, 0
		for _, e := range edits[start:end] {
			if e.op != '+' {
				oldCount++
			}
			if e.op != '-' {
				newCount++
			}
		}
		fmt.Fprintf(&b, "@@ -%s +%s @@\n", span(oldLine, oldCount), span(newLine, newCount))
		for _, e := range edits[start:end] {
			b.WriteByte(e.op)
			b.WriteString(e.line)
			b.WriteByte('\n')
		}
		i, oldLine, newLine = end, oldLine+oldCount, newLine+newCount
	}
	return b.String()
}

func span(line, count int) string {
	if count == 0 {
		line--
	}
	return fmt.Sprintf("%d,%d", line, count)
}
