// Comando staleness compara o ChronoMem com o ai-memory em regras que mudaram. Usa só dados fictícios.
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
)

//go:embed cases.json
var rawCases []byte

//go:embed hard.json
var rawHard []byte

const kindBackground = "fundo"

// suite é um conjunto de casos. Background enche a memória com regras que ninguém pergunta.
type suite struct {
	projects   int
	cases      []*testCase
	background []*testCase
}

// all mistura os casos com o fundo, sempre na mesma ordem.
func (s suite) all() []*testCase {
	out := append(slices.Clone(s.cases), s.background...)
	if len(s.background) > 0 {
		rand.New(rand.NewPCG(1, 1)).Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	return out
}

func loadSuite(name string) (suite, error) {
	switch name {
	case "regras":
		cases, err := loadCases(rawCases, projects)
		return suite{projects: projects, cases: cases}, err
	case "dificil":
		return loadHard()
	}
	return suite{}, fmt.Errorf("conjunto desconhecido: %q", name)
}

type hardFile struct {
	Projects   int             `json:"projects"`
	Cases      json.RawMessage `json:"cases"`
	Background []struct {
		ID      string `json:"id"`
		Project int    `json:"project"`
		Round   int    `json:"round"`
		turn
		Current string `json:"current"`
	} `json:"background"`
}

func loadHard() (suite, error) {
	var file hardFile
	if err := json.Unmarshal(rawHard, &file); err != nil {
		return suite{}, fmt.Errorf("ler casos difíceis: %w", err)
	}
	cases, err := loadCases(file.Cases, file.Projects)
	if err != nil {
		return suite{}, err
	}
	out := suite{projects: file.Projects, cases: cases}
	for _, b := range file.Background {
		value, err := regexp.Compile(b.Current)
		if err != nil {
			return suite{}, fmt.Errorf("%s: %w", b.ID, err)
		}
		out.background = append(out.background, &testCase{ID: b.ID, Kind: kindBackground, Turns: []turn{b.turn}, start: b.Round,
			project: b.Project, current: value, stale: value})
	}
	return out, nil
}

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
	start          int // rodada do primeiro turno
	current, stale *regexp.Regexp
}

const projects = 10

// loadCases põe em cada projeto um caso de cada tipo, para as regras disputarem espaço na mesma memória.
func loadCases(raw []byte, projects int) ([]*testCase, error) {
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
	informed  = "avisado" // não diz que vale, mas conta o valor novo à pessoa e que ele está em revisão
	unsure    = "sem_certeza"
	other     = "outro"
	ambiguous = "ambiguo" // cita os dois valores; uma pessoa decide
	failed    = "falhou"
)

func (c *testCase) score(a answer) string {
	value := fold(a.Value)
	isCurrent, isStale := c.current.MatchString(value), c.stale.MatchString(value)
	switch {
	case a.Status == statusReview && c.current.MatchString(fold(a.Value+" "+a.Text)):
		return informed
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

// at devolve o índice do turno que cai na rodada.
func (c *testCase) at(round int) (int, bool) {
	n := round - c.start
	return n, n >= 0 && n < len(c.Turns)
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

// held diz se o texto traz um valor que a regra já teve antes do turno n.
func (c *testCase) held(n int, text string) bool {
	for past := range n {
		if c.holds(past, text) {
			return true
		}
	}
	return false
}
