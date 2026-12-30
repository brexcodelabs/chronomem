// Package anchor reencontra um trecho de código depois de edição, renomeação ou mudança de pasta, sem Git.
package anchor

import (
	"hash/fnv"
	"slices"
	"strings"
	"unicode"
)

type State string

const (
	OK      State = "ok"
	Moved   State = "moved"
	Changed State = "changed"
	Missing State = "missing"
)

const (
	MinTokens    = 3    // um "}" sozinho aparece em qualquer lugar
	MaxSnippet   = 2000 // caracteres do trecho normalizado
	gram         = 5    // tokens por k-grama
	window       = 4    // janela do winnowing
	following    = 10   // tokens mostrados depois de um trecho intacto
	fuzzyTokens  = 12   // abaixo disto só vale igualdade exata
	fuzzyMinimum = 0.60 // fração das impressões do trecho que precisa reaparecer
)

type Anchor struct {
	Path    string
	Snippet string  // normalizado por Normalize
	Edge    *string // o que Edge devolveu quando o trecho foi visto; nil na primeira vez
	tokens  []string
	prints  []uint64
}

func New(path, normalized string) Anchor {
	tokens := strings.Fields(normalized)
	return Anchor{Path: path, Snippet: normalized, tokens: tokens, prints: winnow(grams(tokens))}
}

// Normalize deixa só o que muda o sentido do código: sem espaço, quebra de linha, vírgula, ponto e vírgula, tipo de aspas
// nem linhas de comentário. É o que um formatador automático mexe.
func Normalize(code string) string { return strings.Join(tokenize(code), " ") }

// Weak diz se o trecho é curto demais para apontar um lugar do código.
func Weak(normalized string) bool {
	words := 0
	for _, token := range strings.Fields(normalized) {
		if r := []rune(token)[0]; isWord(r) {
			words++
		}
	}
	return words < 2 || len(strings.Fields(normalized)) < MinTokens
}

// File é um arquivo já quebrado em tokens, para várias âncoras usarem a mesma leitura.
type File struct {
	tokens []string
	joined string
	prints map[uint64]bool
}

func Parse(content string) *File {
	tokens := tokenize(content)
	return &File{tokens: tokens, joined: " " + strings.Join(tokens, " ") + " "}
}

// Contains diz se o trecho está inteiro no arquivo.
func (f *File) Contains(a Anchor) bool {
	return f != nil && a.Snippet != "" && strings.Contains(f.joined, " "+a.Snippet+" ")
}

func (f *File) similarity(a Anchor) float64 {
	if f == nil || len(a.tokens) < fuzzyTokens || len(a.prints) == 0 {
		return 0
	}
	if f.prints == nil {
		f.prints = map[uint64]bool{}
		for _, h := range grams(f.tokens) {
			f.prints[h] = true
		}
	}
	hit := 0
	for _, h := range a.prints {
		if f.prints[h] {
			hit++
		}
	}
	return float64(hit) / float64(len(a.prints))
}

// Edge devolve os conectores lógicos colados no trecho. Um "&& outraCondicao" acrescentado logo depois deixa o trecho intacto e
// muda a regra.
func (f *File) Edge(a Anchor) string {
	before, after, ok := strings.Cut(f.joined, " "+a.Snippet+" ")
	if !ok {
		return ""
	}
	logical := func(words []string, i int) string {
		if i >= 0 && i < len(words) {
			switch word := strings.ToLower(words[i]); word {
			case "&", "|", "and", "or":
				return word
			}
		}
		return "."
	}
	left, right := strings.Fields(before), strings.Fields(after)
	return logical(left, len(left)-1) + logical(right, 0)
}

// Region devolve a parte do arquivo mais parecida com o trecho, do mesmo tamanho dele. Com o trecho intacto, inclui um pouco do que
// vem depois, que é onde está a novidade.
func (f *File) Region(a Anchor) string {
	if before, _, ok := strings.Cut(f.joined, " "+a.Snippet+" "); ok {
		start := len(strings.Fields(before))
		return strings.Join(f.tokens[start:min(len(f.tokens), start+len(a.tokens)+following)], " ")
	}
	if len(a.tokens) < gram {
		return ""
	}
	want := map[uint64]bool{}
	for _, h := range grams(a.tokens) {
		want[h] = true
	}
	all := grams(f.tokens)
	size := len(a.tokens) - gram + 1
	hits, best, start := 0, 0, 0
	for i, h := range all {
		if want[h] {
			hits++
		}
		if i >= size && want[all[i-size]] {
			hits--
		}
		if hits > best {
			best, start = hits, max(0, i-size+1)
		}
	}
	return strings.Join(f.tokens[start:min(len(f.tokens), start+len(a.tokens))], " ")
}

// Candidate é um arquivo novo ou alterado desde a última conferência. Before é nil quando ele não existia.
type Candidate struct{ Now, Before *File }

type Match struct {
	State State
	Path  string
}

// Locate procura no arquivo da âncora e depois nos candidatos. Um arquivo que já tinha o mesmo trecho antes é cópia, não mudança
// de lugar: sem essa distinção, editar a regra enquanto outro arquivo guarda o valor antigo passaria em silêncio.
func Locate(a Anchor, own *File, others map[string]Candidate) Match {
	if own.Contains(a) {
		if a.Edge != nil && own.Edge(a) != *a.Edge {
			return Match{Changed, a.Path}
		}
		return Match{State: OK, Path: a.Path}
	}
	if own.similarity(a) >= fuzzyMinimum {
		return Match{Changed, a.Path}
	}
	paths := make([]string, 0, len(others))
	for p := range others {
		if p != a.Path {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	best := Match{State: Missing, Path: a.Path}
	score := 0.0
	for _, p := range paths {
		c := others[p]
		if c.Before.Contains(a) {
			continue
		}
		if c.Now.Contains(a) {
			return Match{State: Moved, Path: p}
		}
		if s := c.Now.similarity(a); s >= fuzzyMinimum && s > score {
			best, score = Match{Changed, p}, s
		}
	}
	return best
}

func isWord(r rune) bool { return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func tokenize(code string) []string {
	var out []string
	block := false
	for line := range strings.Lines(code) {
		trimmed := strings.TrimSpace(line)
		if block {
			end := strings.Index(trimmed, "*/")
			if end < 0 {
				continue
			}
			block, trimmed = false, trimmed[end+2:]
		} else if strings.HasPrefix(trimmed, "/*") {
			end := strings.Index(trimmed, "*/")
			if end < 0 {
				block = true
				continue
			}
			trimmed = trimmed[end+2:]
		}
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "-- ") {
			continue
		}
		out = appendTokens(out, trimmed)
	}
	return out
}

func appendTokens(out []string, line string) []string {
	start := -1
	for i, r := range line {
		if isWord(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			out, start = append(out, line[start:i]), -1
		}
		switch {
		case unicode.IsSpace(r) || r == ',' || r == ';':
		case r == '\'' || r == '`':
			out = append(out, `"`)
		default:
			out = append(out, string(r))
		}
	}
	if start >= 0 {
		out = append(out, line[start:])
	}
	return out
}

func grams(tokens []string) []uint64 {
	var out []uint64
	for i := 0; i+gram <= len(tokens); i++ {
		h := fnv.New64a()
		for _, token := range tokens[i : i+gram] {
			_, _ = h.Write([]byte(token)) // hash.Hash nunca devolve erro
			_, _ = h.Write([]byte{0})
		}
		out = append(out, h.Sum64())
	}
	return out
}

func winnow(all []uint64) []uint64 {
	if len(all) <= window {
		return all
	}
	var out []uint64
	for i := 0; i+window <= len(all); i++ {
		m := slices.Min(all[i : i+window])
		if len(out) == 0 || out[len(out)-1] != m {
			out = append(out, m)
		}
	}
	return out
}
