// Comando construcao repete a extração de um pedido que criou uma pasta do zero e mostra o que viraria memória.
// Não usa banco nem servidor: serve para comparar instruções do extrator sobre o mesmo código.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/scrub"
	"github.com/brexcodelabs/chronomem/internal/snapshot"
)

const maxDiff = 60 << 10 // o mesmo limite do hook

type result struct {
	Round   int              `json:"rodada"`
	Cost    float64          `json:"custo_usd"`
	Output  int              `json:"tokens_saida"`
	Kinds   map[string]int   `json:"tipos"`
	Kept    []extractor.Item `json:"aceitos"`
	Dropped []string         `json:"recusas"`
	Discard []string         `json:"descarte"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	folder := flag.String("pasta", "", "pasta com o código criado pelo pedido")
	request := flag.String("pedido", "", "arquivo com o texto do pedido")
	answer := flag.String("resposta", "", "arquivo com a resposta final do agente (opcional)")
	prompt := flag.String("instrucao", "", "outra instrução no lugar da embutida, para comparar")
	keyFile := flag.String("key-file", "", "arquivo com a chave da API do Claude")
	single := flag.Bool("so-regras", false, "faz só a primeira leitura, como antes de existir a segunda")
	rounds := flag.Int("n", 1, "quantas vezes extrair")
	flag.Parse()
	if *folder == "" || *request == "" || *keyFile == "" || *rounds < 1 {
		return errors.New("informe -pasta, -pedido, -key-file e -n maior que zero")
	}
	episode, err := load(ctx, *folder, *request, *answer)
	if err != nil {
		return err
	}
	key, err := os.ReadFile(*keyFile)
	if err != nil {
		return err
	}
	rulesPrompt := extractor.SystemPrompt
	if *prompt != "" {
		text, err := os.ReadFile(*prompt)
		if err != nil {
			return err
		}
		rulesPrompt = string(text)
	}
	api := llm.NewClaude(strings.TrimSpace(string(key)))
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	for round := range *rounds {
		out, err := extract(ctx, api, rulesPrompt, *single, episode)
		if err != nil {
			return fmt.Errorf("rodada %d: %w", round+1, err)
		}
		out.Round = round + 1
		if err := enc.Encode(out); err != nil {
			return err
		}
	}
	return nil
}

func extract(ctx context.Context, api *llm.Claude, rulesPrompt string, single bool, episode extractor.Episode) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	out := result{Kinds: map[string]int{}, Kept: []extractor.Item{}, Dropped: []string{}}
	request, err := extractor.Request([]string{llm.ClaudeModel}, episode)
	if err != nil {
		return out, err
	}
	request.System = rulesPrompt
	raw, err := out.call(ctx, api, request)
	if err != nil {
		return out, err
	}
	kept, dropped := extractor.Verify(raw, episode)
	recorded := episode.Record(kept)
	for i := range kept {
		kept[i], _ = kept[i].Dictate(episode) // o texto que o servidor gravaria
	}
	out.add(raw, kept, dropped)
	if single || !episode.Builds() {
		return out, nil
	}
	if request, err = extractor.BuiltRequest([]string{llm.ClaudeModel}, recorded); err != nil {
		return out, err
	}
	if raw, err = out.call(ctx, api, request); err != nil {
		return out, err
	}
	kept, dropped = extractor.VerifyBuilt(raw, recorded)
	out.add(raw, kept, dropped)
	return out, nil
}

func (r *result) call(ctx context.Context, api *llm.Claude, request llm.Request) (extractor.Extraction, error) {
	done, err := api.CompleteJSON(ctx, request)
	r.Cost += done.CostUSD
	r.Output += done.OutputTokens
	if err != nil {
		return extractor.Extraction{}, err
	}
	return extractor.Decode(done.Content)
}

func (r *result) add(raw extractor.Extraction, kept []extractor.Item, dropped []error) {
	if raw.DiscardReason != nil {
		r.Discard = append(r.Discard, *raw.DiscardReason)
	}
	for _, item := range kept {
		r.Kinds[item.Kind]++
	}
	r.Kept = append(r.Kept, kept...)
	for _, reason := range dropped {
		r.Dropped = append(r.Dropped, reason.Error())
	}
}

// load monta o turno como o hook faria se a pasta estivesse vazia antes do pedido.
func load(ctx context.Context, folder, request, answer string) (extractor.Episode, error) {
	said, err := os.ReadFile(request)
	if err != nil {
		return extractor.Episode{}, err
	}
	episode := extractor.Episode{OccurredAt: time.Now(), UserRequest: strings.TrimSpace(string(said))}
	if answer != "" {
		final, err := os.ReadFile(answer)
		if err != nil {
			return extractor.Episode{}, err
		}
		episode.AssistantFinal = string(final)
	}
	cache, err := os.MkdirTemp("", "construcao-")
	if err != nil {
		return extractor.Episode{}, err
	}
	defer os.RemoveAll(cache)
	content := snapshot.NewStore(cache)
	after, err := content.Scan(ctx, folder, nil)
	if err != nil {
		return extractor.Episode{}, err
	}
	var diff strings.Builder
	for _, c := range content.Diff(&snapshot.Manifest{}, after) {
		episode.ChangedFiles = append(episode.ChangedFiles, fmt.Sprintf("%s %s +%d -%d", c.Status, c.Path, len(c.Added), len(c.Removed)))
		if text, _ := scrub.Text(c.Diff); diff.Len()+len(text) <= maxDiff {
			diff.WriteString(text)
		}
	}
	if diff.Len() == 0 {
		return extractor.Episode{}, errors.New("a pasta não tem texto para comparar")
	}
	episode.Diff = diff.String()
	return episode, nil
}
