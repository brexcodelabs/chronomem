// Package doctor confere banco, privacidade dos modelos e extração, sem gravar nada.
package doctor

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/migrate"
)

type Status string

const (
	OK      Status = "ok"
	Failed  Status = "falha"
	Skipped Status = "pulado"
)

type Result struct {
	Name   string
	Status Status
	Detail string
}

// ClaudeTestModel é o mesmo modelo da reserva no OpenRouter, com o nome usado pela API do Claude.
const ClaudeTestModel = "claude-haiku-5-5"

// Dados fictícios: o teste real não envia nada do seu código.
var sample = extractor.Episode{
	UserRequest:    "o financeiro mudou o contrato: a multa por atraso agora vale a partir de 100 reais, inclusive",
	Diff:           "--- a/src/multa.ts\n+++ b/src/multa.ts\n-  if (valor > 100) {\n+  if (valor >= 100) {",
	AssistantFinal: "Ajustei a comparação em src/multa.ts.",
	ActiveFacts: []extractor.ActiveFact{{Ref: 12, TopicKey: "cobranca.multa", Title: "Multa por atraso acima de R$ 100",
		Body: "Títulos vencidos com valor maior que R$ 100 recebem multa de 2%."}},
	ExistingTopics: []string{"cobranca.multa"},
}

func Database(ctx context.Context, dsn string, files fs.FS) []Result {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return []Result{{"banco", Failed, err.Error()}}
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var major int
	if err := conn.QueryRow(ctx, `SELECT current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		return []Result{{"banco", Failed, err.Error()}}
	}
	if major < 18 {
		return []Result{{"banco", Failed, fmt.Sprintf("PostgreSQL %d; o mínimo é 18, por causa de uuidv7()", major)}}
	}
	results := []Result{{"banco", OK, fmt.Sprintf("PostgreSQL %d", major)}}
	pending, err := migrate.Pending(ctx, conn, files)
	switch {
	case err != nil:
		return append(results, Result{"migrações", Failed, err.Error()})
	case len(pending) > 0:
		return append(results, Result{"migrações", Failed, "faltam " + strings.Join(pending, ", ") + "; rode chronomem migrate"})
	}
	return append(results, Result{"migrações", OK, "em dia"})
}

// Models confere a lista ZDR e faz uma extração real por modelo que passou nela.
func Models(ctx context.Context, client *llm.Client, models []string) []Result {
	endpoints, err := client.ZDREndpoints(ctx)
	if err != nil {
		return []Result{{"lista ZDR", Failed, err.Error()}}
	}
	var results []Result
	for _, model := range models {
		providers := llm.StrictProviders(endpoints, model)
		if len(providers) == 0 {
			results = append(results, Result{"ZDR " + model, Failed, "nenhum endpoint ZDR aceita structured_outputs"})
			continue
		}
		results = append(results, Result{"ZDR " + model, OK, strings.Join(providers, ", ")}, extract(ctx, client, model))
	}
	return results
}

func extract(ctx context.Context, client *llm.Client, model string) Result {
	return attempt(ctx, client, "extração "+model, model)
}

// Claude testa o prompt e o schema direto na API do Claude. Não comprova nada sobre zdr no OpenRouter.
func Claude(ctx context.Context, client *llm.Claude, model string) Result {
	return attempt(ctx, client, "teste na API do Claude, "+model, model)
}

type completer interface {
	CompleteJSON(context.Context, llm.Request) (llm.Completion, error)
}

func attempt(ctx context.Context, client completer, name, model string) Result {
	request, err := extractor.Request([]string{model}, sample)
	if err != nil {
		return Result{name, Failed, err.Error()}
	}
	done, err := client.CompleteJSON(ctx, request)
	return judge(name, done, err)
}

func judge(name string, done llm.Completion, err error) Result {
	if err != nil {
		return Result{name, Failed, err.Error()}
	}
	out, err := extractor.Parse(done.Content, sample)
	if err != nil {
		return Result{name, Failed, err.Error()}
	}
	for _, item := range out.Items {
		if item.Op == "SUPERSEDE" && item.Kind == "BUSINESS_RULE" && item.TopicKey == "cobranca.multa" {
			return Result{name, OK, fmt.Sprintf("via %s, %d + %d tokens", done.Provider, done.InputTokens, done.OutputTokens)}
		}
	}
	return Result{name, Failed, "o modelo respondeu no schema, mas não reconheceu a troca da regra"}
}

// Healthy exige que nada tenha falhado fora dos modelos e, se eles foram testados, que ao menos um extraia.
func Healthy(results []Result) bool {
	tested, extracted := false, false
	for _, r := range results {
		isModel := strings.HasPrefix(r.Name, "ZDR ") || strings.HasPrefix(r.Name, "extração ")
		if isModel {
			tested = true
			extracted = extracted || (r.Status == OK && strings.HasPrefix(r.Name, "extração "))
		} else if r.Status == Failed {
			return false
		}
	}
	return !tested || extracted
}
