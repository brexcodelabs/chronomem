package worker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/store"
	"github.com/brexcodelabs/chronomem/internal/storetest"
)

// fake responde com o que o teste mandar e guarda o que recebeu.
type fake struct {
	mu       sync.Mutex
	noZDR    bool
	requests []llm.Request
	answer   func(r llm.Request) (string, error)
	cost     float64
}

func (f *fake) ZDREndpoints(context.Context) ([]llm.Endpoint, error) {
	var out []llm.Endpoint
	for i, model := range extractor.Models {
		if f.noZDR && i == 1 {
			continue
		}
		out = append(out, llm.Endpoint{ModelID: model, ProviderName: "teste", SupportedParameters: []string{"structured_outputs"}})
	}
	return out, nil
}

func (f *fake) CompleteJSON(_ context.Context, r llm.Request) (llm.Completion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r)
	text, err := f.answer(r)
	return llm.Completion{Content: text, Model: r.Models[0], Provider: "teste", InputTokens: 10, OutputTokens: 5, CostUSD: f.cost}, err
}

type item map[string]any // any: JSON que o modelo devolveria

func says(t *testing.T, items ...item) func(llm.Request) (string, error) {
	t.Helper()
	list := []item{}
	for _, change := range items {
		full := item{"op": "ADD", "target_ref": nil, "kind": "BUSINESS_RULE", "topic_key": "cobranca.multa", "single_value": true,
			"scope": "project", "title": "Multa a partir de R$ 100", "body": "Multa de 2% a partir de R$ 100.", "reason": nil,
			"valid_from": nil, "confidence": 0.9, "anchors": []any{},
			"evidence": []any{map[string]any{"source": "pedido", "quote": "a multa vale a partir de 100"}}}
		for k, v := range change {
			full[k] = v
		}
		list = append(list, full)
	}
	raw, err := json.Marshal(map[string]any{"discard_reason": nil, "items": list})
	if err != nil {
		t.Fatal(err)
	}
	return func(llm.Request) (string, error) { return string(raw), nil }
}

func quote(source, text string) []any { return []any{map[string]any{"source": source, "quote": text}} }

func setup(t *testing.T) (*storetest.Fixture, *fake, *Worker) {
	t.Helper()
	f := storetest.Open(t)
	model := &fake{}
	return f, model, New(f.Store, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

var turn = store.Episode{UserIntent: "a multa vale a partir de 100", Diff: "+const banco = 'postgres'", AssistantFinal: "feito, tudo aprovado"}

const summary = `SELECT string_agg(ref || ':' || status || ':' || origin || ':' || kind, ' ' ORDER BY ref) FROM memory_items WHERE upper_inf(recorded_during)`

func TestQuarantine(t *testing.T) {
	f, model, w := setup(t)
	model.answer = says(t,
		item{"confidence": 0.55},
		item{"kind": "ARCHITECTURE", "topic_key": "banco.motor", "title": "Banco é Postgres", "body": "Usa Postgres.", "evidence": quote("diff", "const banco = 'postgres'")},
		item{"kind": "FEATURE", "topic_key": "agente.diz", "title": "Tudo aprovado", "body": "O agente disse.", "evidence": quote("resposta_do_agente", "feito, tudo aprovado")},
		item{"topic_key": "inventada.citacao", "title": "Regra inventada", "evidence": quote("pedido", "isto nunca foi dito")},
		item{"kind": "ARCHITECTURE", "op": "SUPERSEDE", "target_ref": 99, "topic_key": "alvo.falso", "title": "Troca de um alvo falso", "evidence": quote("diff", "const banco = 'postgres'")},
	)
	id := f.Turn(t, turn)
	if wait := w.step(t.Context()); wait != 0 {
		t.Fatalf("espera %v, pausa %q", wait, w.Paused())
	}
	want := "1:pending_approval:user_prompt:BUSINESS_RULE 2:active:code_diff:ARCHITECTURE 3:pending_approval:assistant_claim:FEATURE 4:pending_approval:code_diff:ARCHITECTURE"
	if got := f.Text(t, summary); got != want {
		t.Errorf("itens = %s", got)
	}
	if note := f.Text(t, `SELECT state || ' ' || extraction_note FROM episodes WHERE id = $1`, id); !strings.HasPrefix(note, "extracted item 3: sem citação válida") {
		t.Errorf("nota = %q", note)
	}
	if got := f.Text(t, `SELECT count(*) || ' ' || (SELECT count(*) FROM llm_calls) FROM item_evidence`); got != "4 1" {
		t.Errorf("citações e chamadas = %s", got)
	}
	if w.step(t.Context()) != idleWait || len(model.requests) != 1 {
		t.Error("o mesmo episódio foi extraído de novo")
	}
}

// O que foi construído entra por uma segunda leitura, sem aprovação. Ela não cria regra nem mexe em uma, e não derruba a primeira.
func TestConstructionIsKept(t *testing.T) {
	f, model, w := setup(t)
	rules := says(t, item{"title": "Multa a partir de R$ 100", "body": "Multa a partir de R$ 100."})
	code := quote("diff", "app.get('/clientes', listar)")
	built := says(t,
		item{"kind": "ARCHITECTURE", "topic_key": "api.persistencia", "title": "Banco é Postgres", "body": "Usa Postgres.", "evidence": quote("diff", "const banco = 'postgres'")},
		item{"kind": "FEATURE", "topic_key": "clientes.cadastro", "single_value": false, "title": "Cadastro de clientes em /clientes", "body": "Lista em /clientes.",
			"evidence": append(quote("pedido", "crie o cadastro de clientes"), code...)},
		item{"kind": "FEATURE", "topic_key": "clientes.cadastro-tela", "single_value": false, "title": "Tela de clientes", "body": "Mostra a lista.", "evidence": code},
		item{"title": "Multa a partir de R$ 200", "evidence": code},
		item{"kind": "FEATURE", "topic_key": "clientes.exporta", "title": "Exporta clientes", "evidence": quote("resposta_do_agente", "também exporta clientes")},
		item{"kind": "FEATURE", "op": "SUPERSEDE", "target_ref": 1, "title": "Multa em /clientes", "evidence": code},
	)
	answer := built
	model.answer = func(r llm.Request) (string, error) {
		if r.System == extractor.BuiltPrompt {
			return answer(r)
		}
		return rules(r)
	}
	turn := store.Episode{UserIntent: "crie o cadastro de clientes, a multa vale a partir de 100", AssistantFinal: "feito, também exporta clientes",
		Diff:     "+const banco = 'postgres'\n+app.get('/clientes', listar)\n" + strings.Repeat("+linha()\n", 10),
		DiffStat: json.RawMessage(`{"files":[{"path":"api.js","status":"added","added":12,"removed":0,"diff":true},{"path":"tela.jsx","status":"added","added":900,"removed":0,"diff":false}]}`)}
	f.Turn(t, turn)
	w.step(t.Context())
	want := "1:active:user_prompt:BUSINESS_RULE 2:active:code_diff:ARCHITECTURE 3:active:code_diff:FEATURE 4:active:code_diff:FEATURE"
	if got := f.Text(t, summary); got != want {
		t.Errorf("itens = %s", got)
	}
	if got := f.Text(t, `SELECT string_agg(coalesce(approved_by, '-'), ' ' ORDER BY ref) FROM memory_items`); got != "ditado - - -" {
		t.Errorf("o inventário entrou como palavra do usuário: %s", got)
	}
	second := model.requests[1].User
	for _, part := range []string{"<arquivos_alterados>\nadded api.js +12 -0\nadded tela.jsx +900 -0\n</arquivos_alterados>", "<registrado_neste_turno>\ncobranca.multa | Multa a partir de R$ 100"} {
		if !strings.Contains(second, part) {
			t.Errorf("falta %q em %s", part, second)
		}
	}

	// Com a regra já gravada, a segunda leitura também não pode apontar para ela.
	f.Turn(t, turn)
	w.step(t.Context())
	if got := f.Text(t, summary); got != want {
		t.Errorf("o segundo turno mexeu no que existia: %s", got)
	}

	// A segunda leitura inútil não perde a regra; turno sem código nem chega a fazê-la.
	answer = func(llm.Request) (string, error) { return "isto não é JSON", nil }
	rules = says(t, item{"topic_key": "cobranca.juros", "title": "Juros a partir de R$ 300", "body": "Juros a partir de R$ 300.", "evidence": quote("pedido", "juros a partir de 300")})
	turn.UserIntent = "juros a partir de 300"
	id := f.Turn(t, turn)
	w.step(t.Context())
	if got := f.Text(t, `SELECT state || ' ' || extraction_note FROM episodes WHERE id = $1`, id); !strings.HasPrefix(got, "extracted construção não lida") {
		t.Errorf("nota = %s", got)
	}
	if got := f.Text(t, `SELECT status::text FROM memory_items WHERE title LIKE 'Juros%'`); got != "active" {
		t.Errorf("regra com a segunda leitura perdida = %s", got)
	}
	before := len(model.requests)
	f.Turn(t, store.Episode{UserIntent: "juros a partir de 300", AssistantFinal: "feito"})
	w.step(t.Context())
	if got := len(model.requests) - before; got != 1 {
		t.Errorf("turno sem código fez %d leituras", got)
	}
}

// A regra muda, a pessoa aprova, e o valor antigo sai do índice mas fica na linha do tempo.
func TestRuleChange(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	model.answer = says(t, item{"title": "Multa acima de R$ 100", "body": "Multa só acima de R$ 100.", "confidence": 0.55})
	f.Turn(t, turn)
	w.step(ctx)
	approveAll(t, f)
	model.answer = says(t, item{"op": "SUPERSEDE", "target_ref": 1, "kind": "FEATURE", "topic_key": "outro.nome", "scope": "module", "confidence": 0.55})
	f.Turn(t, turn)
	w.step(ctx)
	if !strings.Contains(model.requests[1].User, "[1] cobranca.multa | Multa acima de R$ 100") {
		t.Error("o fato ativo não foi enviado ao modelo")
	}
	if got := f.Text(t, summary); got != "1:active:user_prompt:BUSINESS_RULE 2:pending_approval:user_prompt:BUSINESS_RULE" {
		t.Fatalf("a troca não respeitou o tipo do alvo: %s", got)
	}
	approveAll(t, f)
	sess, err := f.Store.Session(ctx, f.ID, f.Session.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	index, err := f.Store.Index(ctx, sess)
	if err != nil || len(index.Rules) != 1 || index.Rules[0].Text != "Multa de 2% a partir de R$ 100." || len(index.Alerts) != 0 {
		t.Errorf("índice = %+v, %v", index, err)
	}
	line, _, err := f.Store.Timeline(ctx, sess, "cobranca.multa", time.Time{})
	if err != nil || len(line) != 2 || line[0].SupersededBy == nil || *line[0].SupersededBy != 2 {
		t.Errorf("linha do tempo = %+v, %v", line, err)
	}
}

// O que a pessoa ditou vale na hora e pode ser desfeito; o que chegou colado, atrasado ou sem o valor no pedido espera.
func TestDictatedRule(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	next := func(e store.Episode, change item) {
		t.Helper()
		model.answer = says(t, change)
		f.Turn(t, e)
		if w.step(ctx) != 0 {
			t.Fatalf("não extraiu: %s", w.Paused())
		}
	}
	rule := func(op string, value, said string) item {
		out := item{"op": op, "title": "Multa a partir de R$ " + value, "body": "Multa a partir de R$ " + value + ".", "evidence": quote("pedido", said)}
		if op != "ADD" {
			out["target_ref"] = 1
		}
		return out
	}
	says := func(text string) store.Episode { return store.Episode{UserIntent: text, AssistantFinal: "feito"} }
	const current = `SELECT string_agg(ref || ':' || title || ':' || coalesce(approved_by, '-'), ' | ' ORDER BY ref) FROM memory_items
		WHERE status = 'active' AND upper_inf(recorded_during) AND upper_inf(valid_during)`
	const waiting = `SELECT count(*)::text FROM memory_items WHERE status = 'pending_approval'`
	check := func(when, active, pending string) {
		t.Helper()
		if got := f.Text(t, current); got != active {
			t.Errorf("%s: vigente = %s", when, got)
		}
		if got := f.Text(t, waiting); got != pending {
			t.Errorf("%s: esperando = %s", when, got)
		}
	}

	next(says("a multa vale a partir de 100"), rule("ADD", "100", "a multa vale a partir de 100"))
	const first = "1:Multa a partir de R$ 100:ditado"
	check("regra nova", first, "0")

	pasted := says("a multa vale a partir de 150")
	pasted.IntentPasted = true
	next(pasted, rule("SUPERSEDE", "150", "a multa vale a partir de 150"))
	check("texto colado", first, "1")
	next(says("corrige o alinhamento da multa"), rule("SUPERSEDE", "180", "corrige o alinhamento da multa"))
	check("valor fora do pedido", first, "2")
	late := says("a multa vale a partir de 90")
	late.OccurredAt = time.Now().Add(-48 * time.Hour)
	next(late, rule("SUPERSEDE", "90", "a multa vale a partir de 90"))
	check("turno atrasado", first, "3")

	next(says("a multa agora vale a partir de 200"), rule("SUPERSEDE", "200", "a multa agora vale a partir de 200"))
	id := f.Text(t, `SELECT id::text FROM memory_items WHERE title = 'Multa a partir de R$ 200'`)
	ref := f.Text(t, `SELECT ref::text FROM memory_items WHERE id = $1`, id)
	check("troca ditada", ref+":Multa a partir de R$ 200:ditado", "0")
	if got := f.Text(t, `SELECT count(*)::text FROM memory_items WHERE title = 'Multa a partir de R$ 100' AND upper_inf(recorded_during) AND NOT upper_inf(valid_during)`); got != "1" {
		t.Errorf("o valor antigo sumiu da linha do tempo: %s", got)
	}
	active, err := f.Store.ActiveItems(ctx)
	if err != nil || len(active) != 1 || !active[0].Recent || active[0].Previous == nil || *active[0].Previous != "Multa a partir de R$ 100" || active[0].Said == nil {
		t.Fatalf("itens do painel = %+v, %v", active, err)
	}

	if err := f.Store.Undo(ctx, id); err != nil {
		t.Fatal(err)
	}
	check("depois de desfazer", first, "0")
	if err := f.Store.Undo(ctx, id); err != store.ErrStale {
		t.Errorf("desfazer duas vezes = %v", err)
	}
	if got := f.Text(t, `SELECT count(*)::text FROM memory_items WHERE status = 'retracted' AND title = 'Multa a partir de R$ 200'`); got != "1" {
		t.Errorf("a regra desfeita não ficou no histórico: %s", got)
	}

	next(says("a multa vale a partir de 300"), rule("CONTRADICTS", "300", "a multa vale a partir de 300"))
	check("contradição", first, "1")
	approveAll(t, f)
	approved := f.Text(t, `SELECT id::text FROM memory_items WHERE title = 'Multa a partir de R$ 300' AND upper_inf(recorded_during)`)
	if err := f.Store.Undo(ctx, approved); err != store.ErrStale {
		t.Errorf("desfez uma regra revisada: %v", err)
	}

	stated := rule("CONTRADICTS", "400", "a multa passa a valer a partir de 400")
	target, err := strconv.Atoi(f.Text(t, `SELECT ref::text FROM memory_items WHERE id = $1`, approved))
	if err != nil {
		t.Fatal(err)
	}
	stated["target_ref"] = target
	next(says("a multa passa a valer a partir de 400"), stated)
	if got := f.Text(t, current); !strings.HasSuffix(got, ":Multa a partir de R$ 400:ditado") || strings.Contains(got, "|") {
		t.Errorf("mudança dita, chamada de contradição: vigente = %s", got)
	}
}

// O modelo dá a duas regras o mesmo assunto, sem apontar alvo: a segunda não pode encerrar a primeira sozinha.
func TestDictatedKeepsOtherRule(t *testing.T) {
	f, model, w := setup(t)
	for _, c := range []struct{ title, said string }{
		{"Pedido mínimo de gaita de 12 unidades", "o pedido mínimo de gaita é de 12 unidades"},
		{"Reposição de gaita abaixo de 49 unidades", "o estoque de gaita dispara reposição abaixo de 49 unidades"},
	} {
		model.answer = says(t, item{"topic_key": "estoque.gaita", "title": c.title, "body": c.title + ".", "evidence": quote("pedido", c.said)})
		f.Turn(t, store.Episode{UserIntent: c.said, AssistantFinal: "feito"})
		if w.step(t.Context()) != 0 {
			t.Fatalf("não extraiu: %s", w.Paused())
		}
	}
	if got := f.Text(t, summary); got != "1:active:user_prompt:BUSINESS_RULE 2:pending_approval:user_prompt:BUSINESS_RULE" {
		t.Errorf("itens = %s", got)
	}
}

// O modelo dá outro nome ao assunto de uma regra que já existe. Sem a pessoa, os dois valores ficariam valendo.
func TestDictatedWaitsOnSimilarTopic(t *testing.T) {
	f, model, w := setup(t)
	for _, c := range []struct{ topic, title, said, want string }{
		{"cobranca.multa", "Multa por atraso de 2%", "a multa por atraso é de 2%", "1"},
		{"cobranca.multas", "Multa por atraso de 5%", "a multa por atraso agora é 5%", "1"},
		{"estoque.reposicao-iogurte", "Reposição de iogurte abaixo de 5 unidades", "a reposição de iogurte é abaixo de 5 unidades", "2"},
		{"estoque.reposicao-iogurtes", "Reposição de mel abaixo de 9 unidades", "a reposição de mel é abaixo de 9 unidades", "3"},
		{"cobranca.multa-b", "Boleto vence em 10 dias", "o boleto vence em 10 dias", "4"},
	} {
		model.answer = says(t, item{"topic_key": c.topic, "title": c.title, "body": c.title + ".", "evidence": quote("pedido", c.said)})
		f.Turn(t, store.Episode{UserIntent: c.said, AssistantFinal: "feito"})
		w.step(t.Context())
		if got := f.Text(t, `SELECT count(*)::text FROM memory_items WHERE status = 'active' AND upper_inf(recorded_during)`); got != c.want {
			t.Errorf("%s: %s valendo", c.title, got)
		}
	}
}

// Decisão de 31/12/2026: a pessoa mandou mudar e o número está no código. Entra valendo e pode ser desfeita; sem a ordem, espera.
func TestOrderedChange(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	const active = `SELECT string_agg(title, ' | ') FROM memory_items WHERE status = 'active' AND upper_inf(recorded_during) AND valid_during @> now()`
	model.answer = says(t, item{"title": "Taxa de serviço de 5%", "body": "Taxa de serviço de 5%.", "evidence": quote("pedido", "a taxa de serviço é de 5%")})
	f.Turn(t, store.Episode{UserIntent: "a taxa de serviço é de 5%", AssistantFinal: "feito"})
	w.step(ctx)
	diff := "--- a/t.ts\n+++ b/t.ts\n@@ -1 +1 @@\n-const TAXA = 0.05\n+const TAXA = 0.07\n"
	model.answer = says(t, item{"op": "CONTRADICTS", "target_ref": 1, "title": "Taxa de serviço de 7%", "body": "Taxa de serviço de 7%.", "confidence": 0.7, "evidence": quote("diff", "const TAXA = 0.07")})
	for _, c := range []struct {
		said, want string
		pasted     bool
	}{
		{"melhora a tela da taxa de serviço", "Taxa de serviço de 5%", false},
		{"ajuste a taxa de serviço conforme o contrato novo", "Taxa de serviço de 5%", true},
		{"ajuste a taxa de serviço conforme o contrato novo", "Taxa de serviço de 7%", false},
	} {
		for _, id := range strings.Fields(strings.ReplaceAll(f.Text(t, `SELECT string_agg(id::text, ' ') FROM memory_items WHERE status = 'pending_approval'`), "NULL", "")) {
			if err := f.Store.Reject(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		f.Turn(t, store.Episode{UserIntent: c.said, IntentPasted: c.pasted, Diff: diff, AssistantFinal: "feito"})
		w.step(ctx)
		if got := f.Text(t, active); got != c.want {
			t.Errorf("%q, colado %v: vigente = %s", c.said, c.pasted, got)
		}
	}
	items, err := f.Store.ActiveItems(ctx)
	if err != nil || len(items) != 1 || !items[0].FromCode || !items[0].Recent || items[0].NeedsReview {
		t.Fatalf("painel = %+v, %v", items, err)
	}
	if err := f.Store.Undo(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := f.Text(t, active); got != "Taxa de serviço de 5%" {
		t.Errorf("depois de desfazer = %s", got)
	}
}

// Uma regra com data marcada aparece separada, e a de hoje segue como a atual até lá.
func TestScheduledRule(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	for _, c := range []item{
		{"title": "Multa de 2%", "body": "Multa de 2%.", "evidence": quote("pedido", "a multa é de 2%")},
		{"op": "SUPERSEDE", "target_ref": 1, "title": "Multa de 5%", "body": "Multa de 5%.", "valid_from": time.Now().AddDate(0, 0, 1).Format(time.DateOnly),
			"evidence": quote("pedido", "a partir de amanhã a multa passa a ser de 5%")},
	} {
		model.answer = says(t, c)
		f.Turn(t, store.Episode{UserIntent: c["evidence"].([]any)[0].(map[string]any)["quote"].(string), OccurredAt: time.Now(), AssistantFinal: "feito"})
		w.step(ctx)
	}
	items, err := f.Store.ActiveItems(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("itens = %+v, %v", items, err)
	}
	for _, it := range items {
		if it.Scheduled != (it.Title == "Multa de 5%") || (it.Until != nil) != (it.Title == "Multa de 2%") {
			t.Errorf("%s: agendada %v, até %v", it.Title, it.Scheduled, it.Until)
		}
	}
	model.answer = says(t, item{"op": "SUPERSEDE", "target_ref": 1, "title": "Multa de 3%", "body": "Multa de 3%.", "confidence": 0.55})
	f.Turn(t, turn)
	w.step(ctx)
	pending, err := f.Store.Proposals(ctx)
	if err != nil || len(pending) != 1 || len(pending[0].Replaces) != 1 || pending[0].Replaces[0].Title != "Multa de 2%" {
		t.Errorf("proposta = %+v, %v", pending, err)
	}
}

func approveAll(t *testing.T, f *storetest.Fixture) {
	t.Helper()
	pending, err := f.Store.Proposals(t.Context())
	if err != nil || len(pending) == 0 {
		t.Fatalf("propostas = %v, %v", pending, err)
	}
	for _, p := range pending {
		if err := f.Store.Approve(t.Context(), p.ID, time.Time{}, p.SimilarTopic != nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConfirmContradictAndSimilar(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	next := func(e store.Episode, items ...item) {
		t.Helper()
		model.answer = says(t, items...)
		f.Turn(t, e)
		if w.step(ctx) != 0 {
			t.Fatalf("não extraiu: %s", w.Paused())
		}
	}
	next(turn, item{"confidence": 0.55})
	approveAll(t, f)
	const counted = `SELECT confirmations || ' ' || needs_review FROM memory_items WHERE ref = 1 AND upper_inf(recorded_during)`

	confirm := item{"op": "CONFIRM", "target_ref": 1}
	next(turn, confirm)
	pasted := turn
	pasted.IntentPasted = true
	next(pasted, confirm)
	next(turn, item{"op": "CONFIRM", "target_ref": 1, "evidence": quote("resposta_do_agente", "feito, tudo aprovado")})
	if got := f.Text(t, counted); got != "1 false" {
		t.Errorf("só o pedido digitado confirma: %s", got)
	}
	next(turn, item{}) // o modelo repete como novo o que já existe
	if got := f.Text(t, summary); got != "1:active:user_prompt:BUSINESS_RULE" {
		t.Errorf("duplicou: %s", got)
	}

	next(turn, item{"op": "CONTRADICTS", "target_ref": 1, "title": "Multa de 5%", "body": "Multa de 5%."})
	if got := f.Text(t, counted); got != "2 true" {
		t.Errorf("depois da contradição = %s", got)
	}
	pending, err := f.Store.Proposals(ctx)
	if err != nil || len(pending) != 1 || !pending[0].Contradicts || len(pending[0].Replaces) != 1 || pending[0].Replaces[0].Ref != 1 {
		t.Fatalf("propostas = %+v, %v", pending, err)
	}
	if err := f.Store.Reject(ctx, pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := f.Text(t, counted); got != "2 false" {
		t.Errorf("a dúvida não saiu com a recusa: %s", got)
	}
	if err := f.Store.Reject(ctx, pending[0].ID); err != store.ErrStale {
		t.Errorf("recusar duas vezes = %v", err)
	}

	next(turn, item{"topic_key": "cobranca.multas", "title": "Multa de 7%", "body": "Multa de 7%."})
	pending, err = f.Store.Proposals(ctx)
	if err != nil || len(pending) != 1 || pending[0].SimilarTopic == nil || !pending[0].Replaces[0].Similar {
		t.Fatalf("assunto parecido = %+v, %v", pending, err)
	}
	approveAll(t, f)
	if got := f.Text(t, `SELECT string_agg(title, ',') FROM memory_items WHERE status = 'active' AND upper_inf(recorded_during) AND upper_inf(valid_during)`); got != "Multa de 7%" {
		t.Errorf("vigente = %s", got)
	}
	next(turn, item{"topic_key": "cobranca.multas", "title": "Multa de 8%", "body": "Multa de 8%."})
	if got := f.Text(t, `SELECT t.key FROM memory_items m JOIN topics t ON t.id = m.topic_id WHERE m.title = 'Multa de 8%'`); got != "cobranca.multa" {
		t.Errorf("o nome unido criou outro assunto: %s", got)
	}
}

// A âncora acompanha o item. Só uma confirmação vinda do usuário troca a referência que já não batia.
func TestAnchorsFollowTheItem(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	diff := func(line string) string {
		return "--- a/src/multa.ts\n+++ b/src/multa.ts\n@@ -1 +1 @@\n-antes\n+" + line + "\n"
	}
	snippet := func(line string) []any { return []any{map[string]any{"path": "src/multa.ts", "snippet": line}} }
	const old, now = "if (valor >= 100) cobrar()", "if (valor >= 100) cobrarMulta(valor)"
	const anchors = `SELECT string_agg(snippet || ':' || state || ':' || (machine_id IS NOT NULL), ' | ') FROM code_anchors`

	model.answer = says(t, item{"anchors": snippet(old), "confidence": 0.55})
	e := turn
	e.Diff = diff(old)
	f.Turn(t, e)
	w.step(ctx)
	approveAll(t, f)
	if got := f.Text(t, anchors); got != "if ( valor > = 100 ) cobrar ( ):ok:true" {
		t.Fatalf("âncora = %s", got)
	}
	report := func(state string) {
		t.Helper()
		id := f.Text(t, `SELECT id::text FROM code_anchors`)
		if err := f.Store.ReportAnchors(ctx, f.Session, f.ID, []store.AnchorReport{{ID: id, State: state, Path: "src/multa.ts"}}); err != nil {
			t.Fatal(err)
		}
	}
	report("missing")
	confirm := item{"op": "CONFIRM", "target_ref": 1, "anchors": snippet(now), "evidence": quote("diff", now)}
	model.answer = says(t, confirm)
	e.Diff = diff(now)
	f.Turn(t, e)
	w.step(ctx)
	if got := f.Text(t, `SELECT needs_review::text FROM memory_items`); got != "true" {
		t.Error("o diff sozinho calou o alerta")
	}
	confirm["evidence"] = quote("pedido", "a multa vale a partir de 100")
	model.answer = says(t, confirm)
	f.Turn(t, e)
	w.step(ctx)
	if got := f.Text(t, anchors) + " " + f.Text(t, `SELECT needs_review::text FROM memory_items`); got != "if ( valor > = 100 ) cobrarMulta ( valor ):ok:true false" {
		t.Errorf("depois de o usuário confirmar: %s", got)
	}
}

func TestFailures(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	state := func(id string) string {
		return f.Text(t, `SELECT state || ' ' || attempts || ' ' || (next_attempt_at > now()) FROM episodes WHERE id = $1`, id)
	}
	again := func() {
		f.Text(t, `WITH u AS (UPDATE episodes SET next_attempt_at = now() RETURNING 1) SELECT count(*)::text FROM u`)
	}
	fails := func(status int) func(llm.Request) (string, error) {
		return func(llm.Request) (string, error) {
			return "", &llm.APIError{Service: "teste", Status: status, Message: "erro"}
		}
	}

	first := f.Turn(t, turn)
	second := f.Turn(t, turn)
	model.answer = fails(503)
	w.step(ctx)
	if got := state(first); got != "queued 1 true" {
		t.Errorf("depois do 503 = %s", got)
	}
	if w.step(ctx) != idleWait || state(second) != "queued 0 false" {
		t.Error("o segundo turno passou na frente do primeiro")
	}
	for range maxAttempts - 1 {
		again()
		w.step(ctx)
	}
	if got := state(first); !strings.HasPrefix(got, "failed 8") {
		t.Errorf("depois de 8 falhas = %s", got)
	}

	model.answer = fails(402)
	for range 3 {
		again()
		w.step(ctx)
	}
	if got := state(second); got != "queued 0 true" {
		t.Errorf("falta de saldo descontou tentativa: %s", got)
	}

	// 403 pode ser a moderação recusando só este texto: ele sai da frente depois do limite.
	model.answer = fails(403)
	for range maxAttempts - 1 {
		again()
		w.step(ctx)
	}
	if got := state(second); got != "queued 7 true" {
		t.Errorf("403 antes do limite = %s", got)
	}
	again()
	w.step(ctx)
	if got := state(second); !strings.HasPrefix(got, "failed 8") {
		t.Errorf("403 no limite = %s", got)
	}
	if err := f.Store.RetryEpisode(ctx, second); err != nil {
		t.Fatal(err)
	}

	// Resposta inutilizável: uma nova chance só com a reserva, e depois falha.
	model.requests = nil
	model.answer = func(llm.Request) (string, error) { return `{"items": "não é lista"}`, nil }
	again()
	w.step(ctx)
	if got := state(second); !strings.HasPrefix(got, "failed") || len(model.requests) != 2 || len(model.requests[1].Models) != 1 || model.requests[1].Models[0] != extractor.Models[1] {
		t.Errorf("fora do schema = %s, pedidos %d", got, len(model.requests))
	}
	if err := f.Store.RetryEpisode(ctx, first); err != nil {
		t.Fatal(err)
	}
	model.answer = says(t, item{})
	w.step(ctx)
	if got := state(first); !strings.HasPrefix(got, "extracted") {
		t.Errorf("depois de tentar de novo = %s", got)
	}
}

func TestPausesBeforeSending(t *testing.T) {
	f, model, w := setup(t)
	f.Turn(t, turn)
	f.Turn(t, turn)
	model.answer, model.cost, model.noZDR = says(t), DailyBudget, true
	if w.step(t.Context()) != pausedWait || len(model.requests) != 0 || !strings.Contains(w.Paused(), "sem retenção") {
		t.Errorf("enviou sem garantia de privacidade: %q", w.Paused())
	}
	model.noZDR = false
	w.step(t.Context())
	if w.step(t.Context()) != pausedWait || len(model.requests) != 1 || !strings.Contains(w.Paused(), "teto") {
		t.Errorf("passou do teto: %d pedidos, %q", len(model.requests), w.Paused())
	}
}

func TestRunWakesUpAndStops(t *testing.T) {
	f, model, w := setup(t)
	model.answer = says(t, item{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond) // o worker já está esperando
	f.Turn(t, turn)
	deadline := time.Now().Add(10 * time.Second)
	for f.Text(t, `SELECT state::text FROM episodes`) != "extracted" {
		if time.Now().After(deadline) {
			t.Fatal("o episódio novo não acordou o worker")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("o worker não parou")
	}
}

// Nem com SQL livre o papel do servidor escreve direto na memória ou desfaz a quarentena.
func TestAppRoleCannotBypass(t *testing.T) {
	f, model, w := setup(t)
	model.answer = says(t, item{})
	f.Turn(t, turn)
	w.step(t.Context())
	conn := f.AppConn(t)
	for _, sql := range []string{
		`UPDATE memory_items SET status = 'active', approved_by = 'x'`,
		`INSERT INTO item_evidence SELECT lineage_id, episode_id, 'user_prompt', 'citação falsa' FROM item_evidence`,
		`DELETE FROM review_events`,
		`SELECT clear_contradictions(uuidv7(), 'x')`,
		`SELECT refresh_needs_review(uuidv7(), 'x')`,
		`UPDATE code_anchors SET state = 'ok'`,
		`SELECT * FROM purge_episode(uuidv7())`,
		`CREATE OR REPLACE FUNCTION initial_status(p_kind item_kind, p_origin trust_origin, p_changes_existing boolean) RETURNS item_status LANGUAGE sql AS $$ SELECT 'active'::item_status $$`,
	} {
		if _, err := conn.Exec(t.Context(), sql); err == nil {
			t.Errorf("deveria ser negado: %s", sql)
		}
	}
}

// Aprovar a regra de um produto não pode encerrar a de outro que o modelo pôs no mesmo assunto.
func TestApprovalKeepsOtherProduct(t *testing.T) {
	f, model, w := setup(t)
	ctx := t.Context()
	const said = "a devolução de flauta é aceita até 22 dias"
	first := item{"topic_key": "devolucao.prazo-flauta", "title": "Devolução de flauta aceita em até 22 dias", "body": "Até 22 dias.",
		"evidence": quote("pedido", said)}
	for i, step := range []struct {
		said string
		item item
	}{
		{said, first},
		{"a devolução de pandeiro é aceita até 22 dias depois da compra", item{"op": "CONFIRM", "target_ref": 1, "topic_key": "devolucao.prazo-flauta", "title": first["title"], "body": "Até 22 dias.",
			"evidence": quote("pedido", "a devolução de pandeiro é aceita até 22 dias depois da compra")}},
	} {
		e := turn
		e.Key, e.UserIntent, e.OccurredAt = "produto-"+strings.Repeat("x", i+1), step.said, turn.OccurredAt.Add(time.Duration(i)*time.Hour)
		model.answer = says(t, step.item)
		f.Turn(t, e)
		w.step(ctx)
	}
	pending, err := f.Store.Proposals(ctx)
	if err != nil || len(pending) != 1 || pending[0].SimilarTopic == nil {
		t.Fatalf("propostas = %+v, %v", pending, err)
	}
	if err := f.Store.Approve(ctx, pending[0].ID, time.Time{}, false); err != nil {
		t.Fatal(err)
	}
	items, err := f.Store.ActiveItems(ctx)
	if err != nil || len(items) != 2 || items[0].Until != nil || items[1].Until != nil {
		t.Errorf("itens = %+v, %v", items, err)
	}
}

// claudeFake não tem ZDREndpoints, como a API do Claude.
type claudeFake struct{ answer func() error }

func (c *claudeFake) CompleteJSON(_ context.Context, r llm.Request) (llm.Completion, error) {
	return llm.Completion{Content: `{"discard_reason":"nada","items":[]}`, Model: r.Models[0], Provider: "teste", CostUSD: 0.3}, c.answer()
}

func TestClaudeProvider(t *testing.T) {
	f := storetest.Open(t)
	model := &claudeFake{}
	w := NewClaude(f.Store, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	id := f.Turn(t, turn)
	state := func() string {
		return f.Text(t, `SELECT state || ' ' || attempts FROM episodes WHERE id = $1`, id)
	}
	for _, c := range []struct {
		err  *llm.APIError
		want string
	}{
		{&llm.APIError{Status: 429, Code: "enforced_spend_limit_reached"}, "queued 0"}, // a conta parou: não desconta tentativa
		{&llm.APIError{Status: 400}, "queued 1"},                                       // pode ser a conta: não descarta de primeira
	} {
		model.answer = func() error { return c.err }
		f.Text(t, `WITH u AS (UPDATE episodes SET next_attempt_at = now() RETURNING 1) SELECT count(*)::text FROM u`)
		w.step(t.Context())
		if got := state(); got != c.want {
			t.Errorf("%d %s = %s, esperado %s", c.err.Status, c.err.Code, got, c.want)
		}
	}

	model.answer = func() error { return nil }
	f.Text(t, `WITH u AS (UPDATE episodes SET next_attempt_at = now() RETURNING 1) SELECT count(*)::text FROM u`)
	w.step(t.Context())
	if got := f.Text(t, `SELECT state || ' ' || (SELECT string_agg(model, ',') FROM llm_calls) FROM episodes WHERE id = $1`, id); got != "extracted "+llm.ClaudeModel {
		t.Errorf("extração = %s", got)
	}
	f.Turn(t, turn)
	w.step(t.Context()) // 0,30 + 0,30 passa do teto
	if w.step(t.Context()); !strings.Contains(w.Paused(), "teto") {
		t.Errorf("pausa = %q", w.Paused())
	}
}

// O que aconteceu no primeiro uso real: o agente registrou pelo MCP a regra que o usuário tinha acabado de ditar.
func TestAgentRecordsWhatUserDictated(t *testing.T) {
	const said = "a partir de agora, a multa por atraso é de 2%"
	today := time.Now().Format("02/01/2006")
	claim := item{"topic_key": "financeiro.multa-atraso", "title": "Multa por atraso de 2%", "body": "A multa por atraso de pagamento é de 2%.", "evidence": quote("pedido", said)}
	own := item{"topic_key": "financeiro.multa-atraso", "title": "Multa por atraso de 2%", "body": "A multa por atraso é de 2%. O valor passa a valer a partir de " + today + ". A regra foi informada pelo usuário no pedido, mas não há implementação no repositório até o momento.",
		"valid_from": time.Now().Format(time.DateOnly), "evidence": quote("pedido", said)}
	record := func(t *testing.T, f *storetest.Fixture, key string) {
		t.Helper()
		if _, _, err := f.Store.RecordDecision(t.Context(), f.Session, f.ID, key, "Multa por atraso passa a ser de 2%", said); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, f *storetest.Fixture) {
		t.Helper()
		pending, err := f.Store.Proposals(t.Context())
		if err != nil || len(pending) != 0 {
			t.Errorf("para decidir: %+v, %v", pending, err)
		}
		items, err := f.Store.ActiveItems(t.Context())
		if err != nil || len(items) != 1 || !items[0].Recent || items[0].FromCode {
			t.Errorf("valendo: %+v, %v", items, err)
		}
	}
	for name, skew := range map[string]time.Duration{"relógio certo": 0, "relógio da máquina atrasado": -3 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			f, model, w := setup(t)
			model.answer = says(t, claim)
			record(t, f, "decisao-1")
			w.step(t.Context())
			model.answer = says(t, own)
			f.Turn(t, store.Episode{UserIntent: said, AssistantFinal: "Anotado.", OccurredAt: time.Now().Add(skew)})
			w.step(t.Context())
			check(t, f)
			model.answer = says(t, claim) // em outro turno, o agente registra de novo
			record(t, f, "decisao-2")
			w.step(t.Context())
			check(t, f)
		})
	}
	t.Run("texto igual", func(t *testing.T) {
		f, model, w := setup(t)
		model.answer = says(t, claim)
		record(t, f, "decisao-1")
		w.step(t.Context())
		f.Turn(t, store.Episode{UserIntent: said, OccurredAt: time.Now()})
		w.step(t.Context())
		check(t, f)
	})
	t.Run("decisão que não está no pedido", func(t *testing.T) {
		f, model, w := setup(t)
		model.answer = says(t, item{"topic_key": "financeiro.multa-atraso", "title": "Multa por atraso de 2%", "body": "Multa de 2%.", "evidence": quote("pedido", "vamos de 2% na multa por atraso")})
		if _, _, err := f.Store.RecordDecision(t.Context(), f.Session, f.ID, "d", "Multa de 2%", "vamos de 2% na multa por atraso"); err != nil {
			t.Fatal(err)
		}
		w.step(t.Context())
		if pending, err := f.Store.Proposals(t.Context()); err != nil || len(pending) != 1 {
			t.Errorf("deveria esperar a pessoa: %+v, %v", pending, err)
		}
	})
}
