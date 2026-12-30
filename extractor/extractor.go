// Package extractor define o contrato com o modelo: prompt, schema e leitura da resposta.
package extractor

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

//go:embed system.md
var SystemPrompt string

//go:embed schema.json
var Schema json.RawMessage

type ActiveFact struct {
	Ref      int
	TopicKey string
	Title    string
	Body     string
}

type Episode struct {
	UserRequest    string
	Diff           string
	AssistantFinal string
	ActiveFacts    []ActiveFact
	ExistingTopics []string
}

type Evidence struct {
	Source string `json:"source"`
	Quote  string `json:"quote"`
}

type Anchor struct {
	Path    string `json:"path"`
	Snippet string `json:"snippet"`
}

type Item struct {
	Op          string     `json:"op"`
	TargetRef   *int       `json:"target_ref"`
	Kind        string     `json:"kind"`
	TopicKey    string     `json:"topic_key"`
	SingleValue bool       `json:"single_value"`
	Scope       string     `json:"scope"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	Reason      *string    `json:"reason"`
	ValidFrom   *string    `json:"valid_from"`
	Confidence  float64    `json:"confidence"`
	Evidence    []Evidence `json:"evidence"`
	Anchors     []Anchor   `json:"anchors"`
}

type Extraction struct {
	DiscardReason *string `json:"discard_reason"`
	Items         []Item  `json:"items"`
}

// Um texto que contenha </diff> não pode fechar o bloco e passar a falar como instrução.
var blockTag = regexp.MustCompile(`(?i)<(/?\s*(?:pedido|diff|resposta_do_agente|fatos_ativos|topicos_existentes))`)

func UserMessage(e Episode) string {
	var facts strings.Builder
	for _, f := range e.ActiveFacts {
		facts.WriteString("[" + strconv.Itoa(f.Ref) + "] " + f.TopicKey + " | " + f.Title + " | " + f.Body + "\n")
	}
	var b strings.Builder
	for _, block := range [][2]string{
		{"pedido", e.UserRequest}, {"diff", e.Diff}, {"resposta_do_agente", e.AssistantFinal},
		{"fatos_ativos", facts.String()}, {"topicos_existentes", strings.Join(e.ExistingTopics, "\n")},
	} {
		fmt.Fprintf(&b, "<%s>\n%s\n</%s>\n", block[0], blockTag.ReplaceAllString(block[1], "‹$1"), block[0])
	}
	return b.String()
}

// Parse recusa campo desconhecido, texto depois do JSON e item sem citação literal.
func Parse(raw string, e Episode) (Extraction, error) {
	var out Extraction
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return Extraction{}, fmt.Errorf("resposta fora do schema: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Extraction{}, errors.New("resposta com texto depois do JSON")
	}
	if out.Items == nil {
		return Extraction{}, errors.New("resposta sem a lista items")
	}
	for i, item := range out.Items {
		if err := item.check(e); err != nil {
			return Extraction{}, fmt.Errorf("item %d: %w", i, err)
		}
	}
	return out, nil
}

func (it Item) check(e Episode) error {
	switch it.Op {
	case "ADD":
		if it.TargetRef != nil {
			return errors.New("ADD não aceita target_ref")
		}
	case "CONFIRM", "SUPERSEDE", "CONTRADICTS":
		if it.TargetRef == nil || !hasRef(e.ActiveFacts, *it.TargetRef) {
			return fmt.Errorf("%s exige um target_ref entre os fatos enviados", it.Op)
		}
	default:
		return fmt.Errorf("op inválida: %q", it.Op)
	}
	switch it.Kind {
	case "BUSINESS_RULE", "ARCHITECTURE", "FEATURE", "BUGFIX_LESSON":
	default:
		return fmt.Errorf("kind inválido: %q", it.Kind)
	}
	if it.Scope != "module" && it.Scope != "project" {
		return fmt.Errorf("scope inválido: %q", it.Scope)
	}
	if it.TopicKey == "" || it.Title == "" || it.Body == "" {
		return errors.New("topic_key, title e body são obrigatórios")
	}
	if len(it.Evidence) == 0 {
		return errors.New("item sem evidência")
	}
	sources := map[string]string{"pedido": e.UserRequest, "diff": e.Diff, "resposta_do_agente": e.AssistantFinal}
	for _, ev := range it.Evidence {
		text, known := sources[ev.Source]
		if !known {
			return fmt.Errorf("fonte inválida: %q", ev.Source)
		}
		quote := collapse(ev.Quote)
		if quote == "" || !strings.Contains(collapse(text), quote) {
			return fmt.Errorf("citação não existe em %s: %q", ev.Source, ev.Quote)
		}
	}
	return nil
}

func hasRef(facts []ActiveFact, ref int) bool {
	for _, f := range facts {
		if f.Ref == ref {
			return true
		}
	}
	return false
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// CompactSchema devolve o schema em uma linha, para o corpo da requisição.
func CompactSchema() (json.RawMessage, error) {
	var b bytes.Buffer
	if err := json.Compact(&b, Schema); err != nil {
		return nil, fmt.Errorf("schema embutido inválido: %w", err)
	}
	return b.Bytes(), nil
}
