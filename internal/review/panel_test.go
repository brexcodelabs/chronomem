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

func (b browser) post(t *testing.T, route string, form url.Values, origin string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.url+route, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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

func openPanel(t *testing.T) (*storetest.Fixture, *Key, browser) {
	t.Helper()
	f, k := storetest.Open(t), newKey(t)
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	h, err := New(f.Store, k, srv.URL, func() string { return "" }, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	approve := "/review/items/" + id + "/approve"

	if code, _ := b.post(t, approve, nil, b.url); code != http.StatusForbidden || status() != "pending_approval -" {
		t.Fatalf("aprovou sem entrar: %d %s", code, status())
	}
	req, _ := http.NewRequest(http.MethodPost, b.url+approve, nil)
	req.Header.Set("Authorization", "Bearer cmk_"+strings.Repeat("a", 52))
	if code, _ := b.do(t, req); code != http.StatusForbidden {
		t.Errorf("token de agente = %d", code)
	}
	req, _ = http.NewRequest(http.MethodGet, b.url+"/review", nil)
	if _, body := b.do(t, req); strings.Contains(body, "Multa") {
		t.Error("a lista apareceu sem entrar")
	}

	login := url.Values{"password": {password}, "code": {k.code(uint64(time.Now().Unix()) / totpStep)}}
	if code, _ := b.post(t, "/review/login", login, "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("formulário de outro site = %d", code)
	}
	code, body := b.post(t, "/review/login", login, b.url)
	if code != http.StatusOK || !strings.Contains(body, "Multa de 2%") || !strings.Contains(body, "a multa vale a partir de 100") {
		t.Fatalf("entrar = %d\n%s", code, body)
	}
	if strings.Contains(body, "<script>") {
		t.Error("texto da memória virou HTML")
	}
	if code, _ := b.post(t, approve, nil, "https://golpe.example"); code != http.StatusForbidden || status() != "pending_approval -" {
		t.Errorf("outro site aprovou: %d", code)
	}
	if _, body := b.post(t, approve, url.Values{"valid_from": {"ontem"}, "proposed_from": {"2026-01-01"}}, b.url); !strings.Contains(body, "Data inválida") {
		t.Error("data inválida aceita")
	}
	if _, body := b.post(t, approve, url.Values{"valid_from": {"2026-03-05"}, "proposed_from": {"2026-01-01"}}, b.url); !strings.Contains(body, "Proposta aprovada") {
		t.Error("sem aviso de aprovação")
	}
	want := fmt.Sprintf("active %d", time.Date(2026, 3, 5, 0, 0, 0, 0, time.Local).Unix())
	if got := f.Text(t, `SELECT status || ' ' || extract(epoch FROM lower(valid_during))::bigint FROM memory_items WHERE id = $1`, id); got != want {
		t.Errorf("aprovado = %s", got)
	}
	if _, body := b.post(t, approve, nil, b.url); !strings.Contains(body, "já tinha sido decidido") {
		t.Error("segunda aprovação sem aviso")
	}
	if _, body := b.post(t, "/review/items/"+id+"/retract", nil, b.url); !strings.Contains(body, "Item retirado") {
		t.Error("não retirou")
	}
	if got := f.Text(t, `SELECT string_agg(status || ':' || upper_inf(recorded_during), ' ' ORDER BY lower(recorded_during)) FROM memory_items`); got != "active:false retracted:true" {
		t.Errorf("depois de retirar = %s", got)
	}
	if code, _ := b.post(t, "/review/items/nao-e-uuid/reject", nil, b.url); code != http.StatusOK {
		t.Errorf("id inválido = %d", code)
	}
	b.post(t, "/review/logout", nil, b.url)
	if code, _ := b.post(t, approve, nil, b.url); code != http.StatusForbidden {
		t.Errorf("depois de sair = %d", code)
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
	login := url.Values{"password": {password}, "code": {k.code(uint64(time.Now().Unix()) / totpStep)}}
	if code, body := b.post(t, "/review/login", login, b.url); code != http.StatusOK || !strings.Contains(body, "Sair") {
		t.Fatalf("entrar = %d", code)
	}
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
	b.post(t, "/review/logout", nil, b.url)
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
	login := url.Values{"password": {password}, "code": {k.code(uint64(time.Now().Unix()) / totpStep)}}
	_, body := b.post(t, "/review/login", login, b.url)
	for _, want := range []string{"Código mudou", "src/&lt;b&gt;.ts", "taxa = 2", "taxa = 5", "Ainda vale"} {
		if !strings.Contains(body, want) {
			t.Errorf("falta %q no painel", want)
		}
	}
	reanchor := "/review/items/" + id + "/reanchor"
	if code, _ := b.post(t, reanchor, nil, "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("outro site reancorou: %d", code)
	}
	if _, body := b.post(t, reanchor, nil, b.url); !strings.Contains(body, "Regra mantida") || strings.Contains(body, "Código mudou") {
		t.Error("o alerta continuou depois de manter a regra")
	}
	if got := f.Text(t, `SELECT snippet || ' ' || state FROM code_anchors`); got != "taxa = 5 ok" {
		t.Errorf("âncora = %s", got)
	}
	if _, body := b.post(t, reanchor, nil, b.url); !strings.Contains(body, "já tinha sido decidido") {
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
	undo := "/review/items/" + id + "/undo"
	if code, _ := b.post(t, undo, nil, b.url); code != http.StatusForbidden {
		t.Errorf("desfez sem entrar: %d", code)
	}
	login := url.Values{"password": {password}, "code": {k.code(uint64(time.Now().Unix()) / totpStep)}}
	_, body := b.post(t, "/review/login", login, b.url)
	for _, want := range []string{"Ditadas por você", "a multa &lt;b&gt;vale&lt;/b&gt; a partir de 200", "volta a valer: Multa a partir de R$ 100", "Desfazer"} {
		if !strings.Contains(body, want) {
			t.Errorf("falta %q no painel", want)
		}
	}
	if code, _ := b.post(t, undo, nil, "https://golpe.example"); code != http.StatusForbidden {
		t.Errorf("outro site desfez: %d", code)
	}
	if _, body := b.post(t, undo, nil, b.url); !strings.Contains(body, "Regra desfeita") || !strings.Contains(body, "Multa a partir de R$ 100") || strings.Contains(body, "R$ 200") {
		t.Error("o valor anterior não voltou")
	}
	if _, body := b.post(t, undo, nil, b.url); !strings.Contains(body, "já tinha sido decidido") {
		t.Error("segundo clique sem aviso")
	}
}
