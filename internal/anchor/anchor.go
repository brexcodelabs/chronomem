// Package anchor reencontra um trecho de código depois de edição, renomeação ou mudança de pasta, sem Git.
package anchor

import (
	"crypto/sha256"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
)

type State string

const (
	OK      State = "ok"
	Moved   State = "moved"
	Changed State = "changed"
	Missing State = "missing"
)

const (
	gram         = 5    // tokens por k-grama
	window       = 4    // janela do winnowing
	minTokens    = 12   // abaixo disto só vale igualdade exata
	fuzzyMinimum = 0.60 // fração das impressões do trecho que precisa reaparecer
)

type Anchor struct {
	Path        string
	FileHash    [32]byte
	Snippet     string // texto normalizado
	Fingerprint []uint64
}

type Match struct {
	State State
	Path  string
	Score float64
}

var tokenRE = regexp.MustCompile(`[\p{L}\p{N}_$]+|[^\s\p{L}\p{N}_$]`)

func New(path, content, snippet string) Anchor {
	tokens := tokenRE.FindAllString(snippet, -1)
	return Anchor{Path: path, FileHash: sha256.Sum256([]byte(content)), Snippet: strings.Join(tokens, " "), Fingerprint: winnow(tokens)}
}

// Locate procura no arquivo original e depois nos candidatos (arquivos novos ou alterados desde o snapshot).
func Locate(a Anchor, files map[string]string) Match {
	own, exists := files[a.Path]
	if exists && (sha256.Sum256([]byte(own)) == a.FileHash || containsExact(own, a.Snippet)) {
		return Match{OK, a.Path, 1}
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		if p != a.Path {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	for _, p := range paths {
		if containsExact(files[p], a.Snippet) {
			return Match{Moved, p, 1}
		}
	}
	if len(strings.Fields(a.Snippet)) < minTokens {
		return Match{State: Missing}
	}
	best := Match{State: Missing}
	if exists {
		if s := containment(a.Fingerprint, own); s >= fuzzyMinimum {
			best = Match{Changed, a.Path, s}
		}
	}
	for _, p := range paths {
		if s := containment(a.Fingerprint, files[p]); s >= fuzzyMinimum && s > best.Score {
			best = Match{Changed, p, s}
		}
	}
	return best
}

func containsExact(content, snippet string) bool {
	normalized := " " + strings.Join(tokenRE.FindAllString(content, -1), " ") + " "
	return snippet != "" && strings.Contains(normalized, " "+snippet+" ")
}

func containment(want []uint64, content string) float64 {
	if len(want) == 0 {
		return 0
	}
	have := map[uint64]bool{}
	for _, h := range grams(tokenRE.FindAllString(content, -1)) {
		have[h] = true
	}
	hit := 0
	for _, h := range want {
		if have[h] {
			hit++
		}
	}
	return float64(hit) / float64(len(want))
}

func grams(tokens []string) []uint64 {
	var out []uint64
	for i := 0; i+gram <= len(tokens); i++ {
		h := fnv.New64a()
		_, _ = h.Write([]byte(strings.Join(tokens[i:i+gram], "\x00"))) // hash.Hash nunca devolve erro
		out = append(out, h.Sum64())
	}
	return out
}

func winnow(tokens []string) []uint64 {
	all := grams(tokens)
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
