package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/internal/dbtest"
	"github.com/brexcodelabs/chronomem/internal/migrate"
	"github.com/brexcodelabs/chronomem/internal/server"
	"github.com/brexcodelabs/chronomem/internal/store"
)

type fixture struct {
	url   string
	store *store.Store
	owner *pgx.Conn
	logs  *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// start sobe o servidor com o papel restrito, como em produção; owner é o dono do banco, só para preparar dados.
func start(t testing.TB) fixture {
	t.Helper()
	role := fmt.Sprintf("chronomem_app_%d", time.Now().UnixNano())
	dbtest.DropRole(t, role)
	cfg := dbtest.New(t)
	ctx := context.Background()
	owner := dbtest.Connect(t, cfg)
	if _, err := migrate.Run(ctx, owner, db.Migrations); err != nil {
		t.Fatal(err)
	}
	for range 2 { // repetir não pode falhar
		if err := migrate.EnsureAppRole(ctx, owner, role, "senha'de teste"); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(ctx, fmt.Sprintf("postgres://%s:senha%%27de%%20teste@%s:%d/%s", role, cfg.Host, cfg.Port, cfg.Database))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	logs := &lockedBuffer{}
	h, err := server.New(st, slog.New(slog.NewJSONHandler(logs, nil)), "https://mem.exemplo.com", "teste", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return fixture{srv.URL, st, owner, logs}
}

func (f fixture) token(t testing.TB, machine, agent string) string {
	t.Helper()
	token, _, err := f.store.CreateToken(context.Background(), machine, agent, false)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (f fixture) request(t testing.TB, method, route, token, origin string, body any) (int, map[string]any) { // any: JSON livre de teste
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, f.url+route, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	_ = json.Unmarshal(text, &out) // a recusa do SDK vem em texto puro; nesses casos só o status importa
	return res.StatusCode, out
}

func (f fixture) session(t testing.TB, token, nativeID, cwd string, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"native_session_id": nativeID, "cwd": cwd}
	for k, v := range extra {
		body[k] = v
	}
	status, out := f.request(t, http.MethodPost, "/v1/sessions", token, "", body)
	if status != http.StatusOK {
		t.Fatalf("sessão em %s: %d %v", cwd, status, out)
	}
	return out
}

type withToken struct{ token string }

func (w withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+w.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (f fixture) connect(t testing.TB, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "teste", Version: "1"}, nil)
	sess, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: f.url + "/mcp",
		HTTPClient: &http.Client{Transport: withToken{token}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	if caps := sess.InitializeResult().Capabilities; caps.Tools == nil || caps.Tools.ListChanged {
		t.Error("o servidor não pode prometer aviso de mudança na lista de tools")
	}
	return sess
}

func call(t testing.TB, sess *mcp.ClientSession, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if res.IsError {
		return nil, res.Content[0].(*mcp.TextContent).Text
	}
	out, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("%s: sem structuredContent", tool)
	}
	return out, ""
}

func (f fixture) exec(t testing.TB, sql string, args ...any) { // any: argumentos do pgx
	t.Helper()
	if _, err := f.owner.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f fixture) scalar(t testing.TB, sql string, args ...any) string { // any: argumentos do pgx
	t.Helper()
	var out string
	if err := f.owner.QueryRow(context.Background(), sql, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func (f fixture) rule(t testing.TB, project, topic, title, body, from string) {
	t.Helper()
	f.exec(t, `SELECT approve_item((propose_item($1, $2, NULL, 'BUSINESS_RULE', $3, $4, 'pedido do cliente', 'user_prompt', 0.9, $5::text::timestamptz)).id, 'matheus')`,
		project, topic, title, body, from)
}

func TestAuthenticationAndOrigin(t *testing.T) {
	f := start(t)
	token := f.token(t, "notebook", "claude_code")
	bad := "cmk_" + strings.Repeat("a", 52)
	for name, c := range map[string]struct {
		token, origin string
		want          int
	}{
		"sem token":          {"", "", 401},
		"token malformado":   {"abc", "", 401},
		"token desconhecido": {bad, "", 401},
		"origem estranha":    {token, "https://malicioso.example", 403},
		"origem própria":     {token, "https://mem.exemplo.com", 200},
		"sem origem":         {token, "", 200},
	} {
		if got, _ := f.request(t, http.MethodGet, "/v1/me", c.token, c.origin, nil); got != c.want {
			t.Errorf("%s em /v1/me: %d, esperado %d", name, got, c.want)
		}
		if c.want != 200 {
			if got, _ := f.request(t, http.MethodPost, "/mcp", c.token, c.origin, map[string]any{}); got != c.want {
				t.Errorf("%s em /mcp: %d, esperado %d", name, got, c.want)
			}
		}
	}

	if _, _, err := f.store.CreateToken(context.Background(), "notebook", "claude_code", false); err == nil {
		t.Error("segundo token ativo deveria exigir rotate")
	}
	if _, _, err := f.store.CreateToken(context.Background(), "notebook", "claude_code", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.request(t, http.MethodGet, "/v1/me", token, "", nil); got != 401 {
		t.Errorf("token trocado ainda responde %d", got)
	}
	fresh := f.token(t, "vencida", "codex")
	f.exec(t, `UPDATE api_tokens SET expires_at = now() - interval '1 second' WHERE agent = 'codex'`)
	if got, _ := f.request(t, http.MethodGet, "/v1/me", fresh, "", nil); got != 401 {
		t.Errorf("token vencido responde %d", got)
	}
	if logs := f.logs.String(); strings.Contains(logs, "cmk_") {
		t.Error("o log contém um token")
	}
}

func TestRestrictedRole(t *testing.T) {
	f := start(t)
	ctx := context.Background()
	for _, sql := range []string{
		"CREATE TABLE invasao (id int)",
		"DELETE FROM projects",
		"UPDATE memory_items SET status = 'active'",
		"INSERT INTO review_events (project_id, item_id, action, actor) VALUES (uuidv7(), uuidv7(), 'approve', 'agente')",
		"UPDATE schema_migrations SET name = 'x'",
	} {
		err := f.store.WithConn(ctx, func(c *pgx.Conn) error { _, err := c.Exec(ctx, sql); return err })
		if err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%q deveria ser negado, veio %v", sql, err)
		}
	}
}

func TestProjectIdentity(t *testing.T) {
	f := start(t)
	a, b := f.token(t, "maquina-a", "claude_code"), f.token(t, "maquina-b", "claude_code")
	remote := map[string]any{"git_root": "/work/api", "git_remote": "git@github.com:acme/loja.git"}

	api := f.session(t, a, "s1", "/work/api/src", remote)
	if api["project"] != "api" || api["created"] != true || api["index"] == nil {
		t.Fatalf("projeto novo = %v", api)
	}
	if again := f.session(t, a, "s1", "/work/api", remote); again["ctx"] != api["ctx"] || again["created"] != false {
		t.Errorf("repetir a sessão mudou o ctx: %v", again)
	}
	if sub := f.session(t, a, "s2", "/work/api/src/deep", nil); sub["project_id"] != api["project_id"] {
		t.Errorf("subpasta caiu em %v", sub["project"])
	}
	if sibling := f.session(t, a, "s3", "/work/api-antiga", nil); sibling["project_id"] == api["project_id"] {
		t.Error("/work/api-antiga não pode casar com /work/api")
	}
	// Mesmo nome de pasta, outra máquina, sem Git: nunca une, só sugere.
	if other := f.session(t, b, "s1", "/home/ana/api", nil); other["project"] != "api-2" || other["similar_to"] != "api" {
		t.Errorf("homônimo = %v", other)
	}
	// Mesmo remoto em outra máquina: une.
	if clone := f.session(t, b, "s2", "/srv/loja", map[string]any{"git_root": "/srv/loja", "git_remote": "https://u:segredo@github.com/acme/loja"}); clone["project_id"] != api["project_id"] {
		t.Errorf("clone caiu em %v", clone["project"])
	}
	if leaked := f.scalar(t, `SELECT coalesce(string_agg(git_remote, ','), '') FROM project_modules`); strings.Contains(leaked, "segredo") {
		t.Error("senha do remoto foi gravada")
	}
	// Âncora une pastas diferentes sem Git e cria o módulo.
	anchor := map[string]any{"anchor": map[string]any{"project": api["project_id"], "module": "web"}, "anchor_root": "/dados/web"}
	if web := f.session(t, b, "s3", "/dados/web/src", anchor); web["project_id"] != api["project_id"] || web["module"] != "web" {
		t.Errorf("âncora = %v", web)
	}
	// Pasta-mãe registrada sozinha não engole um repositório próprio dentro dela.
	parent := f.session(t, a, "s4", "/clientes", nil)
	if child := f.session(t, a, "s5", "/clientes/novo", map[string]any{"git_root": "/clientes/novo"}); child["project_id"] == parent["project_id"] {
		t.Error("/clientes engoliu o repositório /clientes/novo")
	}
	// Remoto presente em dois projetos é ambíguo: cria outro em vez de escolher.
	f.exec(t, `UPDATE project_modules SET git_remote = 'github.com/acme/loja' WHERE name = 'clientes'`)
	if amb := f.session(t, b, "s6", "/srv/terceira", map[string]any{"git_root": "/srv/terceira", "git_remote": "https://github.com/acme/loja"}); amb["created"] != true {
		t.Errorf("remoto ambíguo caiu em %v", amb["project"])
	}
	for _, refused := range []string{"/", "/home/ana", "/tmp/x", "relativo"} {
		status, out := f.request(t, http.MethodPost, "/v1/sessions", a, "", map[string]any{"native_session_id": "x", "cwd": refused})
		if status != 422 || out["error"] == "" {
			t.Errorf("%s: %d %v", refused, status, out)
		}
	}
}

func TestLinkBeatsAnchor(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "codex")
	link := func(body map[string]any) (int, map[string]any) {
		return f.request(t, http.MethodPost, "/v1/links", token, "", body)
	}
	status, loja := link(map[string]any{"root": "/work/loja", "project": "loja", "module": "api", "create": true})
	if status != 200 || loja["created"] != true {
		t.Fatalf("criar: %d %v", status, loja)
	}
	if status, _ = link(map[string]any{"root": "/work/x", "project": "loja", "module": "api", "create": true}); status != 422 {
		t.Errorf("criar repetido: %d", status)
	}
	if status, _ = link(map[string]any{"root": "/work/x", "project": "lojja", "module": "api"}); status != 422 {
		t.Errorf("projeto inexistente: %d", status)
	}
	if status, web := link(map[string]any{"root": "/work/web", "project": "loja", "module": "web"}); status != 200 || web["project_id"] != loja["project_id"] {
		t.Errorf("segundo módulo: %d %v", status, web)
	}
	other := f.session(t, token, "s1", "/work/outro", nil)
	f.session(t, token, "s2", "/work/loja", map[string]any{"anchor_root": "/work/loja",
		"anchor": map[string]any{"project": other["project_id"], "module": "x"}})
	if back := f.session(t, token, "s3", "/work/loja", nil); back["project_id"] != loja["project_id"] {
		t.Error("a âncora substituiu a ligação feita pelo usuário")
	}
}

func TestConcurrentSessionsCreateOneProject(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			status, out := f.request(t, http.MethodPost, "/v1/sessions", token, "",
				map[string]any{"native_session_id": fmt.Sprint(i), "cwd": "/work/novo"})
			if status != 200 {
				t.Errorf("sessão %d: %d %v", i, status, out)
			}
		})
	}
	wg.Wait()
	if n := f.scalar(t, `SELECT count(*)::text FROM projects`); n != "1" {
		t.Errorf("%s projetos criados", n)
	}
}

// Com memória grande, o aviso de mudança pendente sumia do índice e a busca nunca o mostrava.
func TestPendingChangeIsVisibleInLargeMemory(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	project := f.session(t, token, "s1", "/work/loja", nil)["project_id"].(string)
	for i := range 80 {
		f.rule(t, project, fmt.Sprintf("estoque.produto-%02d", i), fmt.Sprintf("Produto %02d repõe abaixo de 40 unidades", i), "Reposição abaixo de 40 unidades.", "2026-01-10")
	}
	f.rule(t, project, "frete.prazo-expresso", "Frete expresso custa 24 reais", "O frete expresso custa 24 reais.", "2026-01-10")
	f.rule(t, project, "viagem.bagagem", "Bagagem de até 23 kg", "A bagagem vai até 23 kg.", "2026-01-10")
	f.exec(t, `UPDATE memory_items SET needs_review = true WHERE title LIKE 'Produto %'`)
	f.exec(t, `INSERT INTO code_anchors (lineage_id, module_id, rel_path, snippet, state)
		SELECT m.lineage_id, p.id, 'a.ts', 'x = 40', 'changed' FROM memory_items m JOIN project_modules p ON p.project_id = m.project_id WHERE m.title LIKE 'Produto %'`)
	propose := `SELECT propose_item($1, $2, NULL, 'BUSINESS_RULE', $3, $3, NULL, 'user_prompt', 0.9, '2026-06-01')`
	f.exec(t, propose, project, "viagem.bagagem", "Bagagem de até 28 kg")
	f.exec(t, `SELECT propose_item($1, 'frete.outro-nome', NULL, 'BUSINESS_RULE', 'Frete expresso custa 21 reais', 'O frete expresso custa 21 reais.', NULL, 'user_prompt', 0.9, '2026-06-01', true,
		(SELECT ref FROM memory_items WHERE title LIKE 'Frete expresso custa 24%'))`, project)
	f.exec(t, propose, project, "estoque.produto-077", "Produto 077 repõe abaixo de 12 unidades") // assunto só parecido

	mc := f.connect(t, token)
	index, problem := call(t, mc, "mem_index", map[string]any{"cwd": "/work/loja"})
	if problem != "" {
		t.Fatal(problem)
	}
	alerts := fmt.Sprint(index["alerts"])
	if !strings.Contains(alerts, "viagem.bagagem") || !strings.Contains(alerts, "frete.prazo-expresso") {
		t.Errorf("mudança pendente fora dos alertas: %s", alerts)
	}
	proposal := map[string]string{"bagagem": "28 kg", "frete expresso": "21 reais"}
	if shown := fmt.Sprint(index["proposals"]); !strings.Contains(shown, "28 kg") || !strings.Contains(shown, "21 reais") {
		t.Errorf("índice sem o valor proposto: %s", shown)
	}
	for query, stale := range map[string]string{"bagagem": "23 kg", "frete expresso": "24 reais"} {
		found, problem := call(t, mc, "mem_search", map[string]any{"ctx": index["ctx"], "query": query})
		items, _ := found["items"].([]any)
		if problem != "" || len(items) == 0 {
			t.Fatalf("busca %q = %v %s", query, found, problem)
		}
		first := items[0].(map[string]any)
		if !strings.Contains(first["title"].(string), stale) || first["pending_change"] != true {
			t.Errorf("busca %q sem aviso: %v", query, first)
		}
		got, _ := call(t, mc, "mem_get", map[string]any{"ctx": index["ctx"], "refs": []any{first["ref"]}})
		if !strings.Contains(fmt.Sprint(got), "pending_change:true") {
			t.Errorf("item sem aviso: %v", got)
		}
		line, _ := call(t, mc, "mem_timeline", map[string]any{"ctx": index["ctx"], "ref": first["ref"]})
		if line["pending_change"] != true {
			t.Errorf("linha do tempo sem aviso: %v", line)
		}
		for name, out := range map[string]map[string]any{"mem_search": found, "mem_get": got, "mem_timeline": line} {
			if !strings.Contains(fmt.Sprint(out["proposals"]), proposal[query]) {
				t.Errorf("%s sem o valor proposto: %v", name, out["proposals"])
			}
		}
	}
	other, _ := call(t, mc, "mem_search", map[string]any{"ctx": index["ctx"], "query": "produto 07 repõe"})
	if strings.Contains(fmt.Sprint(other), "pending_change:true") {
		t.Errorf("aviso em regra sem mudança: %v", other)
	}
}

// O agente vê o valor proposto só quando há prova dele, e nunca um mais velho que o vigente.
func TestProposalsShownToAgent(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	project := f.session(t, token, "s1", "/work/loja", nil)["project_id"].(string)
	f.rule(t, project, "frete.valor", "Frete custa 24 reais", "O frete custa 24 reais.", "2026-05-01")
	propose := `SELECT propose_item($1, $2, NULL, 'BUSINESS_RULE', $3, $3, NULL, $4::trust_origin, 0.9, $5::timestamptz)`
	f.exec(t, propose, project, "frete.valor", "Frete custa 11 reais", "user_prompt", "2026-04-01")
	f.exec(t, propose, project, "troca.prazo", "Troca em até 30 dias", "user_prompt", "2026-06-01")
	f.exec(t, propose, project, "troca.prazo", "Troca em até 45 dias", "code_diff", "2026-06-02")
	f.exec(t, propose, project, "brinde.valor", "Brinde acima de 90 reais", "assistant_claim", "2026-06-01")

	mc := f.connect(t, token)
	index, problem := call(t, mc, "mem_index", map[string]any{"cwd": "/work/loja"})
	if problem != "" {
		t.Fatal(problem)
	}
	shown := fmt.Sprint(index["proposals"])
	if !strings.Contains(shown, "45 dias") || strings.Contains(shown, "30 dias") || strings.Contains(shown, "11 reais") || strings.Contains(shown, "90 reais") {
		t.Errorf("propostas do índice: %s", shown)
	}
	if strings.Contains(fmt.Sprint(index["rules"], index["items"]), "45 dias") {
		t.Error("proposta entrou como fato vigente")
	}
	found, problem := call(t, mc, "mem_search", map[string]any{"ctx": index["ctx"], "query": "qual o prazo de troca?"})
	if problem != "" || !strings.Contains(fmt.Sprint(found["proposals"]), "45 dias") || strings.Contains(fmt.Sprint(found["items"]), "45 dias") {
		t.Errorf("busca: %v %s", found, problem)
	}
	ref := found["proposals"].([]any)[0].(map[string]any)["ref"]
	got, problem := call(t, mc, "mem_get", map[string]any{"ctx": index["ctx"], "refs": []any{ref, 99}})
	if problem != "" || fmt.Sprint(got["not_found"]) != "[99]" || len(got["items"].([]any)) != 0 || !strings.Contains(fmt.Sprint(got["proposals"]), "45 dias") {
		t.Errorf("mem_get: %v %s", got, problem)
	}
}

// Com a extração parada, o pedido do usuário continua achável, marcado como não processado.
func TestWaitingTurnsAreSearchable(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	project := f.session(t, token, "s1", "/work/loja", nil)["project_id"].(string)
	add := `INSERT INTO episodes (project_id, module_id, agent, idempotency_key, occurred_at, user_intent, intent_pasted, state)
		SELECT $1, id, 'claude_code', $2, now(), $3, $4, $5::episode_state FROM project_modules WHERE project_id = $1`
	f.exec(t, add, project, "a", strings.Repeat("ajuste o rodapé da página inicial. ", 30)+"a garantia estendida cobre 18 meses", false, "queued")
	f.exec(t, add, project, "b", "a garantia estendida cobre 99 meses", true, "queued")
	f.exec(t, add, project, "mcp:c", "a garantia estendida cobre 77 meses", false, "queued")
	f.exec(t, add, project, "d", "a garantia estendida cobre 55 meses", false, "extracted")

	if again := f.session(t, token, "s2", "/work/loja", nil); again["waiting_turns"] != 1.0 {
		t.Errorf("início da sessão = %v", again["waiting_turns"])
	}
	mc := f.connect(t, token)
	index, _ := call(t, mc, "mem_index", map[string]any{"cwd": "/work/loja"})
	found, problem := call(t, mc, "mem_search", map[string]any{"ctx": index["ctx"], "query": "garantia estendida"})
	turns, _ := found["waiting_turns"].([]any)
	if problem != "" || fmt.Sprint(index["waiting_turns"]) != "1" || len(turns) != 1 {
		t.Fatalf("índice %v, busca %v %s", index["waiting_turns"], found, problem)
	}
	if text := turns[0].(map[string]any)["request"].(string); !strings.Contains(text, "18 meses") || len([]rune(text)) > 600 {
		t.Errorf("trecho: %q", text)
	}
	if other, _ := call(t, mc, "mem_search", map[string]any{"ctx": index["ctx"], "query": "boleto"}); len(other["waiting_turns"].([]any)) != 0 {
		t.Errorf("trecho sem relação: %v", other)
	}
}

func TestToolsEndToEnd(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "antigravity")
	boot := f.session(t, token, "s1", "/work/loja", nil)
	project := boot["project_id"].(string)
	f.rule(t, project, "cobranca.multa", "Multa por atraso de 2%", "A multa por atraso é de 2% sobre o valor.", "2026-01-10")
	f.rule(t, project, "cobranca.multa", "Multa por atraso de 3%", "A multa por atraso é de 3% sobre o valor.", "2026-03-01")
	f.exec(t, `SELECT propose_item($1, 'api.framework', NULL, 'ARCHITECTURE', 'API em Fastify com Zod', 'A API usa Fastify e valida com Zod.', NULL, 'code_diff', 0.8, '2026-02-01')`, project)
	f.exec(t, `SELECT propose_item($1, 'cobranca.multa', NULL, 'BUSINESS_RULE', 'Multa por atraso de 9%', 'Valor sem aprovação.', NULL, 'assistant_claim', 0.5, '2026-06-01')`, project)

	mc := f.connect(t, token)
	tools, err := mc.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	if want := []string{"mem_evidence", "mem_get", "mem_index", "mem_record_episode", "mem_search", "mem_timeline"}; !slices.Equal(slices.Sorted(slices.Values(names)), want) {
		t.Errorf("tools = %v", names)
	}
	if tools.CacheScope != "private" {
		t.Errorf("cacheScope = %q", tools.CacheScope)
	}

	index, problem := call(t, mc, "mem_index", map[string]any{"cwd": "/work/loja"})
	if problem != "" {
		t.Fatal(problem)
	}
	ctx := index["ctx"].(string)
	text := fmt.Sprint(index)
	if !strings.Contains(text, "3%") || strings.Contains(text, "2% sobre") || strings.Contains(text, "9%") {
		t.Errorf("índice com valor errado: %v", text)
	}
	if !strings.Contains(fmt.Sprint(index["alerts"]), "pending_change") {
		t.Errorf("faltou o alerta: %v", index["alerts"])
	}

	search, problem := call(t, mc, "mem_search", map[string]any{"ctx": ctx, "query": "multa atraso"})
	if problem != "" || !strings.Contains(fmt.Sprint(search), "3%") || strings.Contains(fmt.Sprint(search), "9%") {
		t.Errorf("busca = %v %s", search, problem)
	}
	timeline, problem := call(t, mc, "mem_timeline", map[string]any{"ctx": ctx, "topic": "cobranca.multa"})
	if entries, _ := timeline["entries"].([]any); problem != "" || len(entries) != 2 {
		t.Errorf("linha do tempo = %v %s", timeline, problem)
	}
	if byRef, problem := call(t, mc, "mem_timeline", map[string]any{"ctx": ctx, "ref": 1}); problem != "" || byRef["topic"] != "cobranca.multa" {
		t.Errorf("linha do tempo por ref = %v %s", byRef, problem)
	}
	got, problem := call(t, mc, "mem_get", map[string]any{"ctx": ctx, "refs": []int{3, 1, 4, 99}})
	if items, _ := got["items"].([]any); problem != "" || len(items) != 2 || items[0].(map[string]any)["trust"] != "observed" ||
		fmt.Sprint(got["not_found"]) != "[4 99]" {
		t.Errorf("mem_get = %v %s", got, problem)
	}

	record := map[string]any{"ctx": ctx, "client_key": "decisao-1", "decision": "Usar o token cmk_" + strings.Repeat("b", 52) + " no teste",
		"user_quote": "pode usar esse token no teste"}
	first, problem := call(t, mc, "mem_record_episode", record)
	second, _ := call(t, mc, "mem_record_episode", record)
	if problem != "" || first["state"] != "queued" || second["state"] != "duplicate" || first["episode_id"] != second["episode_id"] {
		t.Errorf("registro = %v, %v %s", first, second, problem)
	}
	if saved := f.scalar(t, `SELECT assistant_final || ' ' || redactions FROM episodes`); strings.Contains(saved, "cmk_") || !strings.HasSuffix(saved, " 1") {
		t.Errorf("segredo gravado: %q", saved)
	}

	f.exec(t, `INSERT INTO item_evidence (lineage_id, episode_id, source, quote)
		SELECT lineage_id, (SELECT id FROM episodes), 'user_prompt', 'a multa agora é 3%' FROM memory_items WHERE ref = 2 LIMIT 1`)
	evidence, problem := call(t, mc, "mem_evidence", map[string]any{"ctx": ctx, "ref": 2})
	if problem != "" || !strings.Contains(fmt.Sprint(evidence), "a multa agora é 3%") {
		t.Errorf("evidência = %v %s", evidence, problem)
	}

	// Aprovar por fora do servidor muda o epoch e invalida a cópia em RAM.
	f.exec(t, `SELECT approve_item((SELECT id FROM memory_items WHERE ref = 4), 'matheus')`)
	if after, _ := call(t, mc, "mem_index", map[string]any{"ctx": ctx}); !strings.Contains(fmt.Sprint(after["rules"]), "Valor sem aprovação") {
		t.Errorf("índice velho depois da aprovação: %v", after["rules"])
	}

	for name, c := range map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"sem ctx nem cwd":     {"mem_index", map[string]any{}, "Informe ctx"},
		"pasta desconhecida":  {"mem_index", map[string]any{"cwd": "/outra/pasta"}, "chronomem link"},
		"ctx inventado":       {"mem_search", map[string]any{"ctx": "cx_aaaaaaaaaaaaaaaa", "query": "multa"}, "Chame mem_index com cwd"},
		"pasta de dentro":     {"mem_index", map[string]any{"cwd": "/work/loja/src"}, "raiz do repositório"},
		"ref e topic juntos":  {"mem_timeline", map[string]any{"ctx": ctx, "ref": 1, "topic": "x"}, "só um dos dois"},
		"assunto inexistente": {"mem_timeline", map[string]any{"ctx": ctx, "topic": "nada"}, "Assunto não encontrado"},
		"ref inexistente":     {"mem_evidence", map[string]any{"ctx": ctx, "ref": 500}, "Item não encontrado"},
		"argumento a mais":    {"mem_search", map[string]any{"ctx": ctx, "query": "multa", "projeto": "x"}, "arguments"},
	} {
		if _, problem := call(t, mc, c.tool, c.args); !strings.Contains(problem, c.want) {
			t.Errorf("%s: %q", name, problem)
		}
	}
	if _, problem := call(t, mc, "mem_search", map[string]any{"ctx": ctx, "query": "multa\x00' OR 1=1 --"}); problem != "" {
		t.Errorf("busca com byte zero: %s", problem)
	}
}

func TestCtxBelongsToToken(t *testing.T) {
	f := start(t)
	mine, other := f.token(t, "maquina-a", "claude_code"), f.token(t, "maquina-a", "codex")
	boot := f.session(t, mine, "s1", "/work/loja", nil)
	if _, problem := call(t, f.connect(t, other), "mem_index", map[string]any{"ctx": boot["ctx"]}); !strings.Contains(problem, "ctx desconhecido") {
		t.Errorf("ctx de outro token aceito: %q", problem)
	}
}

func TestIndexNotModified(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	boot := f.session(t, token, "s1", "/work/loja", nil)
	cached := map[string]any{"epoch": boot["epoch"], "project_id": boot["project_id"], "module_id": boot["module_id"], "copied_at": time.Now()}
	if same := f.session(t, token, "s1", "/work/loja", cached); same["index"] != nil {
		t.Error("índice reenviado sem mudança")
	}
	f.rule(t, boot["project_id"].(string), "prazo", "Prazo de 5 dias", "O prazo é de 5 dias.", "2026-01-01")
	if changed := f.session(t, token, "s1", "/work/loja", cached); changed["index"] == nil {
		t.Error("índice novo não foi enviado")
	}

	// Uma regra com data marcada começa a valer sem gravação nova: o epoch é o mesmo, mas a cópia antiga não serve mais.
	now := f.session(t, token, "s1", "/work/loja", nil)
	for age, sent := range map[time.Duration]bool{time.Hour: false, 48 * time.Hour: true} {
		f.scalar(t, `UPDATE memory_items SET valid_during = tstzrange(now() - interval '24 hours', NULL) RETURNING id::text`)
		known := map[string]any{"epoch": now["epoch"], "project_id": now["project_id"], "module_id": now["module_id"], "copied_at": time.Now().Add(-age)}
		if got := f.session(t, token, "s1", "/work/loja", known); (got["index"] != nil) != sent {
			t.Errorf("cópia de %v: índice enviado = %v", age, got["index"] != nil)
		}
	}
}

func TestLimits(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	if status, _ := f.request(t, http.MethodPost, "/v1/sessions", token, "", map[string]any{"cwd": strings.Repeat("a", 300<<10)}); status != 413 {
		t.Errorf("corpo grande: %d", status)
	}
	if status, _ := f.request(t, http.MethodPost, "/mcp", token, "", map[string]any{"cwd": strings.Repeat("a", 300<<10)}); status != 413 {
		t.Errorf("corpo grande em /mcp: %d", status)
	}
	refused := 0
	for range 150 {
		if status, _ := f.request(t, http.MethodGet, "/v1/me", token, "", nil); status == 429 {
			refused++
		}
	}
	if refused < 20 {
		t.Errorf("só %d recusas em 150 requisições", refused)
	}
	if status, _ := f.request(t, http.MethodGet, "/v1/me", f.token(t, "maquina-b", "claude_code"), "", nil); status != 200 {
		t.Errorf("o limite de um token afetou outro: %d", status)
	}
}

// TestIndexLatency mede a meta do M1: mem_index em até 15 ms p95 no servidor, com HTTP, autenticação e conferência do ctx.
// A folga de 10 vezes no teste evita falha por máquina de CI lenta; o número medido sai com -v.
func TestIndexLatency(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "claude_code")
	boot := f.session(t, token, "s1", "/work/loja", nil)
	f.exec(t, `SELECT propose_item($1, 'assunto.n' || n, NULL, 'BUGFIX_LESSON', 'Lição ' || n || ' sobre o webhook do banco',
		'O webhook repete o evento; confira o id antes de gravar.', NULL, 'code_diff', 0.8, now() - interval '1 day') FROM generate_series(1, 500) n`, boot["project_id"])
	sess := f.connect(t, token)
	var took []time.Duration
	for range 100 {
		start := time.Now()
		if _, problem := call(t, sess, "mem_index", map[string]any{"ctx": boot["ctx"]}); problem != "" {
			t.Fatal(problem)
		}
		took = append(took, time.Since(start))
	}
	slices.Sort(took)
	t.Logf("mem_index com 500 itens: p50 %v, p95 %v", took[50], took[95])
	if took[95] > 150*time.Millisecond {
		t.Errorf("p95 de %v", took[95])
	}
}

func TestEpisodes(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "codex")
	boot := f.session(t, token, "s1", "/work/loja", nil)
	body := func(change map[string]any) map[string]any {
		out := map[string]any{"ctx": boot["ctx"], "idempotency_key": strings.Repeat("a", 64), "occurred_at": "2099-01-01T00:00:00Z",
			"user_intent": "a multa mudou\x00", "assistant_final": "feito", "diff": "+API_KEY=abcdef123456\n", "diff_stat": map[string]any{"files": []any{}},
			"attribution": "mixed", "noise_reason": ""}
		for k, v := range change {
			out[k] = v
		}
		return out
	}
	status, first := f.request(t, http.MethodPost, "/v1/episodes", token, "", body(nil))
	again, second := f.request(t, http.MethodPost, "/v1/episodes", token, "", body(nil))
	if status != 202 || again != 202 || first["state"] != "queued" || second["state"] != "duplicate" || first["episode_id"] != second["episode_id"] {
		t.Fatalf("%d %v, %d %v", status, first, again, second)
	}
	if got := f.scalar(t, `SELECT state || ' ' || attribution || ' ' || agent || ' ' || redactions || ' ' || (occurred_at <= now()) || ' ' || user_intent || ' ' || diff FROM episodes`); got != "queued mixed codex 1 true a multa mudou +API_KEY=[REDACTED:env_assignment]\n" {
		t.Errorf("gravado = %q", got)
	}
	noise := body(map[string]any{"idempotency_key": strings.Repeat("b", 64), "noise_reason": "estilo"})
	if status, _ := f.request(t, http.MethodPost, "/v1/episodes", token, "", noise); status != 202 {
		t.Errorf("ruído: %d", status)
	}
	if got := f.scalar(t, `SELECT diff || state FROM episodes WHERE noise_reason = 'estilo'`); got != "noise" {
		t.Errorf("ruído gravado = %q", got)
	}
	for name, c := range map[string]struct {
		change map[string]any
		want   int
	}{
		"chave livre":           {map[string]any{"idempotency_key": "x"}, 422},
		"sem data":              {map[string]any{"occurred_at": "0001-01-01T00:00:00Z"}, 422},
		"atribuição inventada":  {map[string]any{"attribution": "humano"}, 422},
		"estatística não é obj": {map[string]any{"diff_stat": []any{}}, 422},
		"estatística nula":      {map[string]any{"diff_stat": nil}, 422},
		"byte zero no jsonb":    {map[string]any{"diff_stat": map[string]any{"a": "\x00"}}, 422},
		"ctx inventado":         {map[string]any{"ctx": "cx_aaaaaaaaaaaaaaaa"}, 404},
	} {
		if status, out := f.request(t, http.MethodPost, "/v1/episodes", token, "", body(c.change)); status != c.want {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
}

func TestAnchors(t *testing.T) {
	f := start(t)
	token := f.token(t, "maquina-a", "codex")
	boot := f.session(t, token, "s1", "/work/loja", nil)
	other := f.session(t, token, "s2", "/work/outro", nil)
	f.rule(t, boot["project_id"].(string), "cobranca.multa", "Multa", "Multa de 2%.", "2026-01-01")
	id := f.scalar(t, `INSERT INTO code_anchors (lineage_id, module_id, rel_path, snippet)
		SELECT lineage_id, $1::uuid, 'src/multa.ts', 'taxa = 2' FROM memory_items RETURNING id::text`, boot["module_id"])

	fresh := f.session(t, token, "s1", "/work/loja", nil)
	list, _ := fresh["anchors"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["path"] != "src/multa.ts" || list[0].(map[string]any)["mine"] != false {
		t.Fatalf("âncoras = %v", fresh["anchors"])
	}
	known := map[string]any{"epoch": fresh["epoch"], "project_id": fresh["project_id"], "module_id": fresh["module_id"], "copied_at": time.Now()}
	if same := f.session(t, token, "s1", "/work/loja", known); same["anchors"] != nil {
		t.Error("índice igual não precisa mandar as âncoras de novo")
	}
	send := func(ctx any, change map[string]any) int {
		t.Helper()
		one := map[string]any{"id": id, "state": "changed", "path": "src/multa.ts", "snippet": "taxa = 5 AKIA" + strings.Repeat("Q7", 8)}
		for k, v := range change {
			one[k] = v
		}
		status, _ := f.request(t, http.MethodPost, "/v1/anchors", token, "", map[string]any{"ctx": ctx, "anchors": []any{one}})
		return status
	}
	state := func() string {
		return f.scalar(t, `SELECT state || ' ' || rel_path || ' ' || coalesce(candidate, '-') FROM code_anchors`)
	}
	for name, change := range map[string]map[string]any{
		"estado inventado": {"state": "aprovada"}, "id inventado": {"id": "x"}, "caminho absoluto": {"path": "/etc/passwd"},
		"sobe de pasta": {"path": "../outro/a.ts"}, "caminho vazio": {"path": ""}, "trecho curto": {"snippet": "a"}, "byte zero": {"path": "a\x00b"},
		"trecho enorme": {"snippet": strings.Repeat("a b ", 1000)},
	} {
		if status := send(boot["ctx"], change); status != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d", name, status)
		}
	}
	if status := send("cx_aaaaaaaaaaaaaaaa", nil); status != http.StatusNotFound {
		t.Errorf("ctx inventado = %d", status)
	}
	if status := send(other["ctx"], nil); status != http.StatusNoContent || state() != "ok src/multa.ts -" {
		t.Errorf("outro projeto mudou a âncora: %d %s", status, state())
	}
	if status := send(boot["ctx"], nil); status != http.StatusNoContent || state() != "changed src/multa.ts -" {
		t.Errorf("trecho com segredo = %d %s", status, state())
	}
	if status := send(boot["ctx"], map[string]any{"snippet": "taxa = 5"}); status != http.StatusNoContent || state() != "changed src/multa.ts taxa = 5" {
		t.Errorf("mudança = %d %s", status, state())
	}
	index, _ := json.Marshal(f.session(t, token, "s1", "/work/loja", known)["index"])
	if !strings.Contains(string(index), `"type":"drift"`) {
		t.Errorf("índice sem alerta: %s", index)
	}
	if status := send(boot["ctx"], map[string]any{"state": "moved", "path": "app/multa.ts"}); status != http.StatusNoContent || state() != "moved app/multa.ts -" {
		t.Errorf("mudou de lugar = %d %s", status, state())
	}
}
