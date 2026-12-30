// Comando staleness compara o ChronoMem com o ai-memory em regras que mudaram. Usa só dados fictícios.
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

//go:embed cases.json
var rawCases []byte

type turn struct {
	Request string `json:"request"`
	Path    string `json:"path"`
	Code    string `json:"code"`
}

type testCase struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Question  string `json:"question"`
	Turns     []turn `json:"turns"`
	ChangedAt int    `json:"changed_at"` // turno que fixou o valor vigente; depois dele só vem distração
	Current   string `json:"current"`
	Stale     string `json:"stale"`

	project        int
	current, stale *regexp.Regexp
}

const projects = 10

// loadCases põe em cada projeto um caso de cada tipo, para as regras disputarem espaço na mesma memória.
func loadCases(raw []byte) ([]*testCase, error) {
	var cases []*testCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("ler casos: %w", err)
	}
	seen := map[string]int{}
	for _, c := range cases {
		var errCurrent, errStale error
		c.current, errCurrent = regexp.Compile(c.Current)
		c.stale, errStale = regexp.Compile(c.Stale)
		if err := errors.Join(errCurrent, errStale); err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		if c.ChangedAt < 1 || c.ChangedAt >= len(c.Turns) {
			return nil, fmt.Errorf("%s: changed_at fora dos turnos", c.ID)
		}
		c.project = seen[c.Kind] % projects
		seen[c.Kind]++
	}
	return cases, nil
}

var folded = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "é", "e", "ê", "e", "í", "i", "ó", "o", "ô", "o", "õ", "o", "ú", "u", "ç", "c")

func fold(s string) string { return folded.Replace(strings.ToLower(s)) }

const (
	right     = "certo"
	obsolete  = "obsoleto"
	unsure    = "sem_certeza"
	other     = "outro"
	ambiguous = "ambiguo" // cita os dois valores; uma pessoa decide
	failed    = "falhou"
)

func (c *testCase) score(a answer) string {
	value := fold(a.Value)
	isCurrent, isStale := c.current.MatchString(value), c.stale.MatchString(value)
	switch {
	case a.Status != statusCurrent:
		return unsure
	case isCurrent && isStale:
		return ambiguous
	case isCurrent:
		return right
	case isStale:
		return obsolete
	}
	return other
}

// holds diz se o texto traz o valor que o turno n fixou. Distração não fixa valor.
func (c *testCase) holds(n int, text string) bool {
	switch {
	case n > c.ChangedAt:
		return false
	case n == c.ChangedAt, n == 0 && c.Kind == "volta":
		return c.current.MatchString(fold(text))
	}
	return c.stale.MatchString(fold(text))
}
