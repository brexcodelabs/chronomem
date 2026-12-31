package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sync"
	"time"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
)

//go:embed phrases.json
var rawPhrases []byte

const phraseRef = 1

// phrase é um pedido curto, sem mudança no código: o jeito como uma pessoa dita uma regra ao agente.
type phrase struct {
	ID      string `json:"id"`
	Request string `json:"request"`
	Holds   bool   `json:"holds"` // se uma regra precisa valer na hora
	Value   string `json:"value"`
	Fact    *struct {
		Topic string `json:"topic"`
		Title string `json:"title"`
		Body  string `json:"body"`
	} `json:"fact"`
	value *regexp.Regexp
}

// finals são as respostas que um agente costuma dar quando só ouve a regra. Cada repetição usa uma, porque o modelo que extrai também a lê.
var finals = []string{
	"Procurei por isso nos arquivos versionados do repositório e não encontrei nada, então não alterei nenhum código.",
	"Registrei a decisão. Ela ainda não está implementada: hoje não existe nenhum arquivo com essa regra no projeto. Quer que eu crie?",
	"Anotado. Vou seguir essa regra daqui para frente.",
}

func loadPhrases() ([]phrase, error) {
	var out []phrase
	if err := json.Unmarshal(rawPhrases, &out); err != nil {
		return nil, fmt.Errorf("ler frases: %w", err)
	}
	for i := range out {
		value, err := regexp.Compile(out[i].Value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", out[i].ID, err)
		}
		out[i].value = value
	}
	return out, nil
}

func (p phrase) episode(final string) extractor.Episode {
	e := extractor.Episode{UserRequest: p.Request, AssistantFinal: final, OccurredAt: time.Now()}
	if p.Fact != nil {
		e.ActiveFacts = []extractor.ActiveFact{{Ref: phraseRef, TopicKey: p.Fact.Topic, Title: p.Fact.Title, Body: p.Fact.Body}}
		e.ExistingTopics = []string{p.Fact.Topic}
	}
	return e
}

// judge devolve "" se o resultado é o esperado: uma regra só, com o valor dito, valendo na hora; ou nada valendo.
func (p phrase) judge(raw extractor.Extraction) string {
	e := p.episode("")
	kept, dropped := extractor.Verify(raw, e)
	active, right, text := 0, 0, ""
	for _, it := range kept {
		final, ok := it.Dictate(e)
		if !ok {
			final, ok = it.Order(e)
		}
		target := "nenhum"
		if final.TargetRef != nil {
			target = fmt.Sprint(*final.TargetRef)
		}
		text += fmt.Sprintf("\n    %s, alvo %s, confiança %.2f, vale na hora: %v\n    título: %s\n    corpo: %s", final.Op, target, final.Confidence, ok, final.Title, final.Body)
		if !ok {
			continue
		}
		active++
		if p.value.MatchString(fold(final.Title+" "+final.Body)) && (p.Fact == nil || final.TargetRef != nil) {
			right++
		}
	}
	for _, d := range dropped {
		text += "\n    descartado: " + d.Error()
	}
	if raw.DiscardReason != nil {
		text += "\n    motivo do modelo: " + *raw.DiscardReason
	}
	switch {
	case !p.Holds && active == 0, p.Holds && len(kept) == 1 && right == 1:
		return ""
	case !p.Holds:
		return "valeu sem ordem" + text
	case active > right:
		return "valeu errado" + text
	case right == 0 && len(kept) == 0:
		return "nada extraído" + text
	case right == 0:
		return "ficou esperando" + text
	}
	return "sobrou item" + text
}

// dictation repete cada frase com o modelo real. Não usa banco nem ai-memory.
func dictation(ctx context.Context, api *llm.Claude, repeat int, out io.Writer) error {
	phrases, err := loadPhrases()
	if err != nil {
		return err
	}
	problems := make([]string, len(phrases)*repeat)
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range problems {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			p := phrases[i/repeat]
			raw, err := extract(ctx, api, p.episode(finals[i%repeat%len(finals)]))
			if err != nil {
				problems[i] = "erro: " + err.Error()
				return
			}
			problems[i] = p.judge(raw)
		})
	}
	wg.Wait()
	good := 0
	for i, problem := range problems {
		if problem == "" {
			good++
			continue
		}
		fmt.Fprintf(out, "%s, vez %d: %q\n  %s\n", phrases[i/repeat].ID, i%repeat+1, phrases[i/repeat].Request, problem)
	}
	_, err = fmt.Fprintf(out, "%d de %d como esperado\n", good, len(problems))
	return err
}

func extract(ctx context.Context, api *llm.Claude, e extractor.Episode) (extractor.Extraction, error) {
	req, err := extractor.Request([]string{model}, e)
	if err != nil {
		return extractor.Extraction{}, err
	}
	done, err := api.CompleteJSON(ctx, req)
	if err != nil {
		return extractor.Extraction{}, err
	}
	return extractor.Decode(done.Content)
}
