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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/internal/anchor"
	"github.com/brexcodelabs/chronomem/internal/llm"
)

// Models na ordem de preferência. O claude-haiku-5.5 é reserva: em 30/12/2026, seu único endpoint ZDR com schema
// estrito era o Google Vertex, que pode reter prompts sinalizados.
var Models = []string{"openai/gpt-6-luna", "anthropic/claude-haiku-5.5"}

// O raciocínio do modelo também conta neste limite; um CRUD novo rende perto de 20 itens.
const maxTokens = 8000

//go:embed system.md
var SystemPrompt string

//go:embed schema.json
var Schema json.RawMessage

type ActiveFact struct {
	Ref      int
	TopicKey string
	Title    string
	Body     string
	Kind     string
}

type Episode struct {
	OccurredAt     time.Time
	UserRequest    string
	ChangedFiles   []string // um por linha, com a situação: inclui os que não couberam no diff
	Diff           string
	AssistantFinal string
	ActiveFacts    []ActiveFact
	ExistingTopics []string
	Recorded       []string // o que a leitura das regras já tirou deste turno; só a segunda leitura usa
	Rules          []string // os títulos das regras entre eles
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
	// Doubtful marca o item que perdeu o alvo na conferência e por isso exige revisão.
	Doubtful bool `json:"-"`
	// Unquoted marca o item sem citação do modelo, com a prova achada pela conferência. Pode ser um fato inventado que coincide num número.
	Unquoted bool `json:"-"`
	// Commanded marca a mudança que o pedido manda fazer sem dizer o valor.
	Commanded bool `json:"-"`
	// Swapped é o título da regra em que o código trocou um nome por outro, quando o pedido fala em mudança.
	Swapped string `json:"-"`
	// renamed é o título da regra antiga com o nome novo no lugar do antigo.
	renamed string
}

type Extraction struct {
	DiscardReason *string `json:"discard_reason"`
	Items         []Item  `json:"items"`
}

// Um texto que contenha </diff> não pode fechar o bloco e passar a falar como instrução.
var blockTag = regexp.MustCompile(`(?i)<(/?\s*(?:data_do_turno|pedido|arquivos_alterados|diff|resposta_do_agente|fatos_ativos|topicos_existentes|registrado_neste_turno))`)

func UserMessage(e Episode) string {
	var facts strings.Builder
	for _, f := range e.ActiveFacts {
		facts.WriteString("[" + strconv.Itoa(f.Ref) + "] " + f.TopicKey + " | " + f.Title + " | " + f.Body + "\n")
	}
	var b strings.Builder
	if !e.OccurredAt.IsZero() {
		fmt.Fprintf(&b, "<data_do_turno>%s</data_do_turno>\n", e.OccurredAt.Local().Format(time.DateOnly))
	}
	for _, block := range [][2]string{
		{"pedido", e.UserRequest}, {"arquivos_alterados", strings.Join(e.ChangedFiles, "\n")}, {"diff", e.Diff}, {"resposta_do_agente", e.AssistantFinal},
		{"fatos_ativos", facts.String()}, {"topicos_existentes", strings.Join(e.ExistingTopics, "\n")},
		{"registrado_neste_turno", strings.Join(e.Recorded, "\n")},
	} {
		if block[0] == "registrado_neste_turno" && block[1] == "" {
			continue
		}
		fmt.Fprintf(&b, "<%s>\n%s\n</%s>\n", block[0], blockTag.ReplaceAllString(block[1], "‹$1"), block[0])
	}
	return b.String()
}

// Decode lê a resposta. Campo desconhecido, texto depois do JSON ou valor fora do schema invalida tudo.
func Decode(raw string) (Extraction, error) {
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
		if err := item.checkShape(); err != nil {
			return Extraction{}, fmt.Errorf("item %d: %w", i, err)
		}
	}
	return out, nil
}

func (it Item) checkShape() error {
	switch it.Op {
	case "ADD", "CONFIRM", "SUPERSEDE", "CONTRADICTS":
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
	for _, ev := range it.Evidence {
		if ev.Source != SourceRequest && ev.Source != SourceDiff && ev.Source != SourceAnswer {
			return fmt.Errorf("fonte inválida: %q", ev.Source)
		}
	}
	return nil
}

const (
	SourceRequest = "pedido"
	SourceDiff    = "diff"
	SourceAnswer  = "resposta_do_agente"

	minConfidence = 0.5
	minQuote      = 8
	maxQuote      = 600
	maxTitle      = 120
	maxBody       = 4000
	maxItems      = 24
	maxAnchors    = 3
)

var topicFormat = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*){0,4}$`)

var (
	topicSeparators = regexp.MustCompile(`[\s_/-]+`)
	topicEdges      = regexp.MustCompile(`-*\.-*`)
	withoutAccent   = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a", "é", "e", "ê", "e", "è", "e", "í", "i", "ó", "o", "ô", "o",
		"õ", "o", "ö", "o", "ú", "u", "ü", "u", "ç", "c", "ñ", "n")
)

// cleanTopic acerta a escrita da chave. O modelo troca hífen por sublinhado ou deixa acento, e isso não é motivo para perder o fato.
func cleanTopic(key string) string {
	key = topicSeparators.ReplaceAllString(withoutAccent.Replace(strings.ToLower(strings.TrimSpace(key))), "-")
	return strings.Trim(topicEdges.ReplaceAllString(key, "."), "-.")
}

// withoutValue tira da chave o número do valor: "paginacao-20-itens" continuaria com esse nome depois de a regra virar 50.
func withoutValue(key string) string {
	parts := strings.Split(key, ".")
	for i, part := range parts {
		words := slices.DeleteFunc(strings.Split(part, "-"), func(w string) bool {
			_, err := strconv.Atoi(w)
			n, spoken := units[w]
			return err == nil || (spoken && n != "1")
		})
		if len(words) > 0 {
			parts[i] = strings.Join(words, "-")
		}
	}
	return strings.Join(parts, ".")
}

// Verify confere cada item contra o episódio e contra os limites do banco. O que não se sustenta sai, com o motivo;
// o resto da resposta continua valendo.
func Verify(raw Extraction, e Episode) (kept []Item, dropped []error) {
	for i, item := range raw.Items {
		if i >= maxItems {
			dropped = append(dropped, fmt.Errorf("%d item(ns) acima do limite de %d", len(raw.Items)-maxItems, maxItems))
			break
		}
		checked, err := item.verify(e)
		if err != nil {
			dropped = append(dropped, fmt.Errorf("item %d: %w", i, err))
			continue
		}
		kept = append(kept, checked)
	}
	return kept, dropped
}

func (it Item) verify(e Episode) (Item, error) {
	if it.Confidence < minConfidence || it.Confidence > 1 {
		return Item{}, fmt.Errorf("confiança %.2f", it.Confidence)
	}
	if it.TopicKey = cleanTopic(it.TopicKey); !slices.Contains(e.ExistingTopics, it.TopicKey) {
		it.TopicKey = withoutValue(it.TopicKey)
	}
	it.Title, it.Body = collapse(withoutNUL(it.Title)), strings.TrimSpace(withoutNUL(it.Body))
	if !topicFormat.MatchString(it.TopicKey) {
		return Item{}, fmt.Errorf("topic_key inválido: %q", it.TopicKey)
	}
	if n := len([]rune(it.Title)); n < 3 || n > maxTitle {
		return Item{}, fmt.Errorf("título com %d caracteres", n)
	}
	if n := len([]rune(it.Body)); n < 3 || n > maxBody {
		return Item{}, fmt.Errorf("corpo com %d caracteres", n)
	}
	if it.Reason != nil {
		reason := strings.TrimSpace(withoutNUL(*it.Reason))
		if it.Reason = &reason; reason == "" {
			it.Reason = nil
		}
	}
	if len(it.Evidence) == 0 {
		it.Evidence, it.Unquoted = e.prove(it.Title), true
	}
	var valid []Evidence
	var problem error
	for _, ev := range it.Evidence {
		if err := e.supports(ev); err != nil {
			problem = err
			continue
		}
		if quote := []rune(strings.TrimSpace(ev.Quote)); len(quote) > maxQuote {
			ev.Quote = string(quote[:maxQuote])
		} else {
			ev.Quote = string(quote)
		}
		valid = append(valid, ev)
	}
	if len(valid) == 0 {
		return Item{}, errors.Join(errors.New("sem citação válida"), problem)
	}
	it.Evidence = valid
	if it.ValidFrom != nil && !dateWords.MatchString(plainText(e.UserRequest)) {
		it.ValidFrom = nil // o pedido não fala em data: a do modelo é invenção
	}
	// Referência inventada não vira troca: o item segue como proposta nova, sempre em revisão.
	if it.Op == "ADD" {
		it.TargetRef = nil
	} else if it.TargetRef == nil || !hasRef(e.ActiveFacts, *it.TargetRef) {
		it.Op, it.TargetRef, it.Doubtful = "ADD", nil, true
	}
	it.Evidence = append(it.Evidence, it.quoteRequest(e)...)
	if _, renamed, ok := it.swappedLine(e); ok {
		it.renamed = renamed
		it.Swapped = e.ActiveFacts[it.target(e)].Title
	}
	it.Anchors = e.anchors(it.Anchors)
	return it.checkConfirm(e).ownTopic(e), nil
}

// anchors guarda só trechos que o diff deixou no arquivo, já normalizados. Âncora ruim não derruba o item: ele só fica sem vigia.
func (e Episode) anchors(raw []Anchor) []Anchor {
	files := diffText(e.Diff)
	var out []Anchor
	for _, a := range raw {
		a.Path = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(a.Path), "b/"), "./")
		a.Snippet = anchor.Normalize(withoutNUL(a.Snippet))
		if len([]rune(a.Snippet)) > anchor.MaxSnippet || anchor.Weak(a.Snippet) || strings.Contains(a.Snippet, "[ REDACTED") {
			continue
		}
		text, ok := files[a.Path]
		if !ok || !anchor.Parse(text).Contains(anchor.New(a.Path, a.Snippet)) || slices.Contains(out, a) {
			continue
		}
		if out = append(out, a); len(out) == maxAnchors {
			break
		}
	}
	return out
}

// diffText devolve, por arquivo, as linhas que o diff mostra depois da mudança.
func diffText(diff string) map[string]string {
	out := map[string]string{}
	current, previous := "", ""
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, "+++ ") && strings.HasPrefix(previous, "--- "):
			current = strings.TrimPrefix(strings.TrimSpace(line[4:]), "b/")
		case current != "" && (line[0] == '+' || line[0] == ' '):
			out[current] += line[1:]
		}
		previous = line
	}
	return out
}

// prove procura no turno a prova que o modelo esqueceu de citar: o pedido ou a linha adicionada que traz todo número do título.
func (e Episode) prove(title string) []Evidence {
	want := numberSet(title)
	if len(want) == 0 {
		return nil
	}
	carries := func(text string) bool {
		has := withUnits(text)
		for n := range want {
			if !has[n] {
				return false
			}
		}
		return true
	}
	if carries(e.UserRequest) {
		return []Evidence{{Source: SourceRequest, Quote: e.UserRequest}}
	}
	for line := range strings.Lines(e.Diff) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++ ") && carries(line) {
			return []Evidence{{Source: SourceDiff, Quote: strings.TrimSpace(line[1:])}}
		}
	}
	return nil
}

func (e Episode) supports(ev Evidence) error {
	text := map[string]string{SourceRequest: e.UserRequest, SourceDiff: e.Diff, SourceAnswer: e.AssistantFinal}[ev.Source]
	quote := collapse(ev.Quote)
	switch {
	case len([]rune(quote)) < minQuote:
		return fmt.Errorf("citação curta demais: %q", ev.Quote)
	case strings.Contains(quote, "[REDACTED:"):
		return errors.New("citação com segredo mascarado")
	case !strings.Contains(collapse(text), quote):
		return fmt.Errorf("citação não existe em %s: %q", ev.Source, ev.Quote)
	}
	return nil
}

// Parse é a leitura sem tolerância usada no teste dos modelos: qualquer item recusado reprova a resposta.
func Parse(raw string, e Episode) (Extraction, error) {
	out, err := Decode(raw)
	if err != nil {
		return Extraction{}, err
	}
	kept, dropped := Verify(out, e)
	for i, item := range out.Items {
		for _, ev := range item.Evidence {
			if err := e.supports(ev); err != nil {
				dropped = append(dropped, fmt.Errorf("item %d: %w", i, err))
			}
		}
	}
	for i, item := range kept {
		if item.Doubtful {
			dropped = append(dropped, fmt.Errorf("item %d: target_ref não está entre os fatos enviados", i))
		}
	}
	if len(dropped) > 0 {
		return Extraction{}, errors.Join(dropped...)
	}
	out.Items = kept
	return out, nil
}

func withoutNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }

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

// Request monta a chamada para os modelos dados, na ordem de preferência.
func Request(models []string, e Episode) (llm.Request, error) {
	schema, err := CompactSchema()
	if err != nil {
		return llm.Request{}, err
	}
	return llm.Request{Models: models, System: SystemPrompt, User: UserMessage(e),
		SchemaName: "memory_extraction", Schema: schema, MaxTokens: maxTokens}, nil
}
