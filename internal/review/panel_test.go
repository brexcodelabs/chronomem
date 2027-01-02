package review

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/store"
	"github.com/brexcodelabs/chronomem/internal/storetest"
)

const password = "uma senha bem longa"

// Vetores do apêndice B da RFC 6238, com os 6 últimos dígitos.
func TestCodeMatchesRFC6238(t *testing.T) {
	k := &Key{TOTP: []byte("12345678901234567890")}
	for at, want := range map[uint64]string{59: "287082", 1111111109: "081804", 20000000000: "353130"} {
		if got := k.code(at / totpStep); got != want {
			t.Errorf("em %d = %s, esperado %s", at, got, want)
		}
	}
}

func newKey(t *testing.T) *Key {
	t.Helper()
	created, uri, err := NewKey(password, "revisor")
	if err != nil || !strings.HasPrefix(uri, "otpauth://totp/ChronoMem:revisor?") {
		t.Fatal(uri, err)
	}
	raw, err := json.Marshal(created)
	if err != nil || strings.Contains(string(raw), password) {
		t.Fatal("a senha apareceu no arquivo", err)
	}
	k, err := ParseKey(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKey(t *testing.T) {
	k, now := newKey(t), time.Unix(1_800_000_000, 0)
	code := k.code(uint64(now.Unix()) / totpStep)
	for _, c := range []struct {
		name, password, code string
		at                   time.Time
		want                 bool
	}{
		{"senha errada", "outra senha longa", code, now, false},
		{"código errado", password, "abcdef", now, false},
		{"código vazio", password, "", now, false},
		{"código velho", password, k.code(uint64(now.Unix())/totpStep - 3), now, false},
		{"certo", password, code[:3] + " " + code[3:], now, true},
		{"código repetido", password, code, now, false},
	} {
		if ok, err := k.Check(c.password, c.code, c.at); err != nil || ok != c.want {
			t.Errorf("%s = %v, %v", c.name, ok, err)
		}
	}
	if _, _, err := NewKey("curta", "x"); err == nil {
		t.Error("senha curta aceita")
	}
	for _, raw := range []string{"", "{}", `{"salt":"AAAA","iterations":1}`} {
		if _, err := ParseKey(raw); err == nil {
			t.Errorf("chave aceita: %q", raw)
		}
	}
}

type browser struct {
	*http.Client
	url string
}

const api = Home + "api/"

func (b browser) get(t *testing.T, route string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.url+route, nil)
	if err != nil {
		t.Fatal(err)
	}
	return b.do(t, req)
}

func (b browser) post(t *testing.T, route, body, origin string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.url+api+route, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	return b.do(t, req)
}

func (b browser) do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	res, err := b.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func loginBody(k *Key) string {
	return fmt.Sprintf(`{"password":%q,"code":%q}`, password, k.code(uint64(time.Now().Unix())/totpStep))
}

func (b browser) login(t *testing.T, k *Key) {
	t.Helper()
	if code, body := b.post(t, "login", loginBody(k), b.url); code != http.StatusNoContent {
		t.Fatalf("entrar = %d %s", code, body)
	}
}

func openPanel(t *testing.T) (*storetest.Fixture, *Key, browser) {
	t.Helper()
	f, k := storetest.Open(t), newKey(t)
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	site := fstest.MapFS{"index.html": {Data: []byte("<title>painel</title>")}, "assets/app-1.js": {Data: []byte("1")}}
	h, err := New(f.Store, k, srv.URL, site, func() string { return "" }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = h
	c := srv.Client()
	if c.Jar, err = cookiejar.New(nil); err != nil {
		t.Fatal(err)
	}
	return f, k, browser{c, srv.URL}
}

func propose(t *testing.T, f *storetest.Fixture, title string) string {
	t.Helper()
	f.Turn(t, store.Episode{UserIntent: "a multa vale a partir de 100"})
	job, err := f.Store.ClaimEpisode(t.Context())
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	if err := f.Store.ApplyExtraction(t.Context(), job, []extractor.Item{{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "cobranca.multa",
		SingleValue: true, Scope: "project", Title: title, Body: "<script>alert(1)</script> multa de 2%", Confidence: 0.9,
		Evidence: []extractor.Evidence{{Source: "pedido", Quote: "a multa vale a partir de 100"}}}}, ""); err != nil {
		t.Fatal(err)
	}
	return f.Text(t, `SELECT id::text FROM memory_items WHERE title = $1`, title)
}

func TestPanel(t *testing.T) {
	f, k, b := openPanel(t)
	id := propose(t, f, "Multa de 2%")
	status := func() string {
		return f.Text(t, `SELECT status || ' ' || coalesce(approved_by, '-') FROM memory_items WHERE id = $1`, id)
	}
	approve := "items/" + id + "/approve"

	if code, _ := b.post(t, approve, "{}", b.url); code != http.StatusUnauthorized || status() != "pending_approval -" {
		t.Fatalf("aprovou sem entrar: %d %s", code, status())
	}
	req, _ := http.NewRequest(http.MethodGet, b.url+api+"decisions", nil)
	req.Header.Set("Authorization", "Bearer cmk_"+strings.Repeat("a", 52))
	if code, _ := b.do(t, req); code != http.StatusUnauthorized {
		t.Errorf("token de agente = %d", code)
	}
	for _, route := range []string{"overview", "connections", "connections/" + id + "/code", "projects", "memory", "decisions"} {
		if code, body := b.get(t, api+route); code != http.StatusUnauthorized || strings.Contains(body, "Multa") {
			t.Errorf("%s sem entrar = %d %s", route, code, body)
		}
	}

	if code, _ := b.post(t, "login", loginBody(k), "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("entrada por outro site = %d", code)
	}
	b.login(t, k)
	if _, body := b.get(t, api+"session"); !strings.Contains(body, "true") {
		t.Errorf("sessão = %s", body)
	}
	for _, route := range []string{"overview", "connections", "projects", "memory", "decisions"} {
		if code, body := b.get(t, api+route); code != http.StatusOK || strings.Contains(body, ":null") && route == "projects" {
			t.Errorf("%s = %d %s", route, code, body)
		}
	}
	if _, body := b.get(t, api+"decisions"); !strings.Contains(body, "Multa de 2%") || !strings.Contains(body, "a multa vale a partir de 100") || strings.Contains(body, "<script>") {
		t.Errorf("propostas = %s", body)
	}
	if code, _ := b.post(t, approve, "{}", "https://golpe.example"); code != http.StatusForbidden || status() != "pending_approval -" {
		t.Errorf("outro site aprovou: %d", code)
	}
	if code, body := b.post(t, approve, `{"valid_from":"ontem"}`, b.url); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Data inválida") {
		t.Error("data inválida aceita")
	}
	if code, _ := b.post(t, approve, `{"valid_from":"2026-03-05"}`, b.url); code != http.StatusNoContent {
		t.Errorf("aprovar = %d", code)
	}
	want := fmt.Sprintf("active %d", time.Date(2026, 3, 5, 0, 0, 0, 0, time.Local).Unix())
	if got := f.Text(t, `SELECT status || ' ' || extract(epoch FROM lower(valid_during))::bigint FROM memory_items WHERE id = $1`, id); got != want {
		t.Errorf("aprovado = %s", got)
	}
	if code, body := b.post(t, approve, "{}", b.url); code != http.StatusConflict || !strings.Contains(body, "já tinha sido decidido") {
		t.Error("segunda aprovação sem aviso")
	}
	if _, body := b.get(t, api+"projects"); !strings.Contains(body, `"memories":1,"pending":0,"turns":1`) || !strings.Contains(body, `"path":"/work/loja"`) {
		t.Errorf("projetos = %s", body)
	}
	if code, _ := b.post(t, "items/"+id+"/retract", "", b.url); code != http.StatusNoContent {
		t.Errorf("retirar = %d", code)
	}
	if got := f.Text(t, `SELECT string_agg(status || ':' || upper_inf(recorded_during), ' ' ORDER BY lower(recorded_during)) FROM memory_items`); got != "active:false retracted:true" {
		t.Errorf("depois de retirar = %s", got)
	}
	if code, _ := b.post(t, "items/nao-e-uuid/reject", "", b.url); code != http.StatusConflict {
		t.Errorf("id inválido = %d", code)
	}
	b.post(t, "logout", "", b.url)
	if code, _ := b.post(t, approve, "{}", b.url); code != http.StatusUnauthorized {
		t.Errorf("depois de sair = %d", code)
	}
}

func TestInterfaceFiles(t *testing.T) {
	_, _, b := openPanel(t)
	for route, want := range map[string]int{"/painel/": 200, "/painel/conexoes": 200, "/review": 200, "/painel/assets/app-1.js": 200,
		"/painel/assets/nada.js": 404, "/painel/api/nada": 404} {
		if code, body := b.get(t, route); code != want || (want == 200 && !strings.Contains(route, "assets") && !strings.Contains(body, "painel")) {
			t.Errorf("%s = %d %s", route, code, body)
		}
	}
}

func TestConnectionCodes(t *testing.T) {
	f, k, b := openPanel(t)
	connect := `{"machine":"  PC do  João ","agent":"claude_code"}`
	if code, _ := b.post(t, "connections", connect, b.url); code != http.StatusUnauthorized {
		t.Fatalf("gerou código sem entrar: %d", code)
	}
	b.login(t, k)
	if code, _ := b.post(t, "connections", connect, "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("outro site gerou código: %d", code)
	}
	issue := func(route, body string) codeResponse {
		t.Helper()
		var out codeResponse
		if code, raw := b.post(t, route, body, b.url); code != http.StatusOK || json.Unmarshal([]byte(raw), &out) != nil {
			t.Fatalf("%s = %d %s", route, code, raw)
		}
		return out
	}
	works := func(token string) bool {
		_, err := f.Store.Authenticate(t.Context(), token)
		return err == nil
	}
	first := issue("connections", connect)
	if _, raw := b.get(t, api+"connections"); !strings.Contains(raw, `"machine":"PC do João"`) || !strings.Contains(raw, `"last_used":null`) || strings.Contains(raw, "cmk_") {
		t.Errorf("lista antes do uso = %s", raw)
	}
	if !works(first.Code) {
		t.Fatal("o código não funciona")
	}
	if got := f.Text(t, `SELECT (last_used_at IS NOT NULL)::text FROM api_tokens WHERE id = $1`, first.ID); got != "true" {
		t.Error("o primeiro uso não apareceu")
	}
	if got := f.Text(t, `SELECT (position(convert_to($1, 'UTF8') IN token_sealed) > 0)::text FROM api_tokens WHERE id = $2`, first.Code, first.ID); got != "false" {
		t.Error("o código foi parar em claro no banco")
	}
	if _, raw := b.get(t, api+"connections/"+first.ID+"/code"); !strings.Contains(raw, first.Code) {
		t.Errorf("ver de novo = %s", raw)
	}
	if code, raw := b.post(t, "connections", connect, b.url); code != http.StatusConflict || !strings.Contains(raw, "já tem um código") {
		t.Errorf("repetido = %d %s", code, raw)
	}
	for _, bad := range []string{`{"machine":"","agent":"codex"}`, `{"machine":"x","agent":"human"}`, `{"machine":"` + strings.Repeat("a", 61) + `","agent":"codex"}`} {
		if code, _ := b.post(t, "connections", bad, b.url); code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d", bad, code)
		}
	}

	second := issue("connections/"+first.ID+"/renew", "")
	if works(first.Code) || !works(second.Code) {
		t.Error("a troca não valeu na hora")
	}
	if code, _ := b.get(t, api+"connections/"+first.ID+"/code"); code != http.StatusConflict {
		t.Errorf("código antigo ainda aparece: %d", code)
	}
	if code, _ := b.post(t, "connections/"+first.ID+"/renew", "", b.url); code != http.StatusConflict || !works(second.Code) {
		t.Errorf("trocar uma conexão encerrada = %d", code)
	}
	sealed, sum, err := f.Store.SealedToken(t.Context(), second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newKey(t).unseal(sealed, sum); err == nil {
		t.Error("outra chave abriu o código")
	}
	if _, err := k.unseal(sealed, make([]byte, 32)); err == nil {
		t.Error("o código abriu em outra linha")
	}
	if code, _ := b.post(t, "connections/"+second.ID+"/revoke", "", b.url); code != http.StatusNoContent || works(second.Code) {
		t.Errorf("encerrar = %d", code)
	}
	if got := f.Text(t, `SELECT count(*)::text FROM api_tokens WHERE token_sealed IS NOT NULL`); got != "0" {
		t.Error("sobrou código guardado depois de encerrar")
	}
	// Criado pela linha de comando, sem cifra: funciona, mas o painel não mostra.
	cli := f.Text(t, `SELECT id::text FROM api_tokens WHERE revoked_at IS NULL`)
	if code, _ := b.get(t, api+"connections/"+cli+"/code"); code != http.StatusConflict {
		t.Errorf("código da linha de comando = %d", code)
	}
}

func TestLoginLimitAndSessionExpiry(t *testing.T) {
	now := time.Now()
	p := &Panel{now: func() time.Time { return now }, attempts: map[string]bucket{}}
	for range attemptsBurst {
		if !p.allowAttempt("a") {
			t.Fatal("bloqueou cedo demais")
		}
	}
	if p.allowAttempt("a") {
		t.Error("não bloqueou")
	}
	if !p.allowAttempt("b") {
		t.Error("um endereço bloqueou o outro")
	}
	if now = now.Add(3 * time.Minute); !p.allowAttempt("a") {
		t.Error("não liberou depois de 3 minutos")
	}
	blocked := false
	for i := range attemptsBurst * totalFactor {
		blocked = blocked || !p.allowAttempt(strconv.Itoa(i))
	}
	if !blocked {
		t.Error("trocar de endereço a cada tentativa escapou do limite total")
	}
}

func TestSessionLastsAcrossRestart(t *testing.T) {
	f, k, b := openPanel(t)
	b.login(t, k)
	address, err := url.Parse(b.url)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/review", nil)
	for _, cookie := range b.Jar.Cookies(address) {
		r.AddCookie(cookie)
	}
	raw := r.Cookies()[0].Value
	if got := f.Text(t, `SELECT count(*)::text FROM review_sessions WHERE position(convert_to($1, 'UTF8') IN token_mac) > 0`, raw); got != "0" {
		t.Error("o token da sessão foi parar no banco")
	}

	valid := func(key *Key, at time.Time) bool {
		t.Helper()
		// Um painel novo, sem nada em memória, é o que existe depois de atualizar o servidor.
		ok, err := (&Panel{store: f.Store, key: key, now: func() time.Time { return at }}).authenticated(r)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	now := time.Now()
	if !valid(k, now) || !valid(k, now.Add(sessionTTL-time.Hour)) {
		t.Error("a sessão não durou")
	}
	if valid(k, now.Add(sessionTTL)) {
		t.Error("a sessão não venceu")
	}
	if valid(newKey(t), now) {
		t.Error("trocar a senha não encerrou a sessão")
	}
	b.post(t, "logout", "", b.url)
	if valid(k, now) {
		t.Error("sair não encerrou a sessão no servidor")
	}
}

func TestPanelDrift(t *testing.T) {
	f, k, b := openPanel(t)
	id := propose(t, f, "Multa de 2%")
	if err := f.Store.Approve(t.Context(), id, time.Time{}, false); err != nil {
		t.Fatal(err)
	}
	f.Text(t, `INSERT INTO code_anchors (lineage_id, module_id, rel_path, snippet, candidate, state)
		SELECT $1::uuid, id, 'src/<b>.ts', 'taxa = 2', 'taxa = 5', 'changed' FROM project_modules RETURNING state::text`, id)
	b.login(t, k)
	_, body := b.get(t, api+"decisions")
	for _, want := range []string{`"was":"taxa = 2"`, `"now":"taxa = 5"`} {
		if !strings.Contains(body, want) {
			t.Errorf("falta %q em %s", want, body)
		}
	}
	reanchor := "items/" + id + "/reanchor"
	if code, _ := b.post(t, reanchor, "", "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("outro site reancorou: %d", code)
	}
	if code, _ := b.post(t, reanchor, "", b.url); code != http.StatusNoContent {
		t.Errorf("manter a regra = %d", code)
	}
	if _, body := b.get(t, api+"decisions"); !strings.Contains(body, `"drifted":[]`) {
		t.Error("o alerta continuou depois de manter a regra")
	}
	if got := f.Text(t, `SELECT snippet || ' ' || state FROM code_anchors`); got != "taxa = 5 ok" {
		t.Errorf("âncora = %s", got)
	}
	if code, _ := b.post(t, reanchor, "", b.url); code != http.StatusConflict {
		t.Error("segundo clique sem aviso")
	}
}

func TestPanelUndo(t *testing.T) {
	f, k, b := openPanel(t)
	job := func(said string) *store.Job {
		f.Turn(t, store.Episode{UserIntent: said})
		j, err := f.Store.ClaimEpisode(t.Context())
		if err != nil || j == nil {
			t.Fatalf("episódio = %v, %v", j, err)
		}
		return j
	}
	for _, value := range []string{"100", "200"} {
		said := "a multa <b>vale</b> a partir de " + value
		change := extractor.Item{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "cobranca.multa", SingleValue: true, Scope: "project",
			Title: "Multa a partir de R$ " + value, Body: "Multa a partir de R$ " + value + ".", Confidence: 0.9,
			Evidence: []extractor.Evidence{{Source: extractor.SourceRequest, Quote: said}}}
		if value == "200" {
			one := 1
			change.Op, change.TargetRef = "SUPERSEDE", &one
		}
		if err := f.Store.ApplyExtraction(t.Context(), job(said), []extractor.Item{change}, ""); err != nil {
			t.Fatal(err)
		}
	}
	id := f.Text(t, `SELECT id::text FROM memory_items WHERE title LIKE '%200' AND upper_inf(recorded_during)`)
	undo := "items/" + id + "/undo"
	if code, _ := b.post(t, undo, "", b.url); code != http.StatusUnauthorized {
		t.Errorf("desfez sem entrar: %d", code)
	}
	b.login(t, k)
	if _, body := b.get(t, api+"decisions"); !strings.Contains(body, `"previous":"Multa a partir de R$ 100"`) {
		t.Errorf("ditadas = %s", body)
	}
	if _, body := b.get(t, api+"memory"); !strings.Contains(body, `"past":[{`) {
		t.Errorf("valor anterior fora da memória: %s", body)
	}
	if code, _ := b.post(t, undo, "", "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("outro site desfez: %d", code)
	}
	if code, _ := b.post(t, undo, "", b.url); code != http.StatusNoContent {
		t.Errorf("desfazer = %d", code)
	}
	if _, body := b.get(t, api+"memory"); !strings.Contains(body, "R$ 100") || strings.Contains(body, "R$ 200") {
		t.Error("o valor anterior não voltou")
	}
	if code, _ := b.post(t, undo, "", b.url); code != http.StatusConflict {
		t.Error("segundo clique sem aviso")
	}
}
