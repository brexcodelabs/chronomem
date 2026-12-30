// Package scrub mascara segredos antes de o texto sair da máquina.
package scrub

import (
	"math"
	"regexp"
	"strings"
)

type rule struct {
	name  string
	re    *regexp.Regexp
	group int // grupo mascarado; 0 = o trecho inteiro
}

var rules = []rule{
	{"private_key", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`), 0},
	{"aws_key_id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), 0},
	{"github_token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,})\b`), 0},
	{"llm_key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), 0},
	{"chronomem_token", regexp.MustCompile(`\bcmk_[a-z2-7]{52}\b`), 0},
	{"google_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), 0},
	{"slack_token", regexp.MustCompile(`\bxox[abeoprs]-[A-Za-z0-9-]{10,}`), 0},
	{"stripe_key", regexp.MustCompile(`\b[rs]k_(?:live|test)_[A-Za-z0-9]{16,}`), 0},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 0},
	{"url_password", regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@]*:([^\s@/]{3,})@`), 1},
	{"bearer", regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/=-]{16,})`), 1},
	{"assignment", regexp.MustCompile(`(?i)(?:password|passwd|pwd|senha|secret|segredo|token|api[_-]?key|chave[_-]?api|private[_-]?key|credential)[A-Za-z0-9_]*["']?\s*(?::=|=>|[:=])\s*["']([^"'\s]{6,})["']`), 1},
	{"env_assignment", regexp.MustCompile(`(?m)^[+\- ]?(?:export\s+)?[A-Z0-9_]*(?:PASSWORD|PASSWD|SENHA|SECRET|TOKEN|API_KEY|PRIVATE_KEY)[A-Z0-9_]*=([^\s"'$][^\s]{5,})`), 1},
	{"cpf", regexp.MustCompile(`\b\d{3}\.\d{3}\.\d{3}-\d{2}\b`), 0},
}

var (
	candidate = regexp.MustCompile(`[A-Za-z0-9+/_=-]{24,}`)
	hexOnly   = regexp.MustCompile(`^[0-9a-fA-F-]+$`)
)

const minEntropyBits = 4.2

// Text devolve o texto mascarado e quantos trechos foram trocados por regra.
func Text(in string) (string, map[string]int) {
	hits := map[string]int{}
	out := in
	for _, r := range rules {
		out = mask(out, r, hits)
	}
	out = candidate.ReplaceAllStringFunc(out, func(s string) string {
		if strings.Contains(s, "REDACTED") || !looksRandom(s) {
			return s
		}
		hits["entropy"]++
		return "[REDACTED:entropy]"
	})
	return out, hits
}

func mask(in string, r rule, hits map[string]int) string {
	var b strings.Builder
	last := 0
	for _, m := range r.re.FindAllStringSubmatchIndex(in, -1) {
		start, end := m[2*r.group], m[2*r.group+1]
		if strings.HasPrefix(in[start:end], "[REDACTED:") {
			continue
		}
		b.WriteString(in[last:start])
		b.WriteString("[REDACTED:" + r.name + "]")
		last = end
		hits[r.name]++
	}
	b.WriteString(in[last:])
	return b.String()
}

// looksRandom exige três classes de caractere: poupa caminhos, slugs, UUIDs e hashes hexadecimais.
func looksRandom(s string) bool {
	if hexOnly.MatchString(s) || strings.Count(s, "/") > 2 {
		return false
	}
	var lower, upper, digit bool
	freq := map[rune]float64{}
	for _, c := range s {
		freq[c]++
		lower = lower || (c >= 'a' && c <= 'z')
		upper = upper || (c >= 'A' && c <= 'Z')
		digit = digit || (c >= '0' && c <= '9')
	}
	if !lower || !upper || !digit {
		return false
	}
	bits, n := 0.0, float64(len(s))
	for _, f := range freq {
		bits -= f / n * math.Log2(f/n)
	}
	return bits >= minEntropyBits
}
