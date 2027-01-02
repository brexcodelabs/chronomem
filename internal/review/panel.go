package review

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/brexcodelabs/chronomem/internal/store"
)

const (
	// Home é onde o painel mora. Old é o endereço antigo, que continua levando até ele.
	Home = "/painel/"
	Old  = "/review"

	sessionTTL      = 30 * 24 * time.Hour
	attemptsPerHour = 20
	attemptsBurst   = 5
	totalFactor     = 10 // o limite de todos os endereços juntos
	maxClients      = 10_000
	cookieName      = "__Host-chronomem-review"
	maxBody         = 16 << 10
	maxMachine      = 60
)

type Panel struct {
	store  *store.Store
	key    *Key
	paused func() string
	log    *slog.Logger
	now    func() time.Time

	mu       sync.Mutex
	attempts map[string]bucket // por endereço; a chave vazia é o total
}

// New monta o painel: a interface em site e a API que só ela usa. origin é o endereço público, a única origem aceita nas escritas.
func New(st *store.Store, key *Key, origin string, site fs.FS, paused func() string, log *slog.Logger) (http.Handler, error) {
	p := &Panel{store: st, key: key, paused: paused, log: log, now: time.Now, attempts: map[string]bucket{}}
	mux := http.NewServeMux()
	const api = Home + "api/"
	mux.HandleFunc("GET "+api+"session", p.session)
	mux.HandleFunc("POST "+api+"login", p.login)
	mux.HandleFunc("POST "+api+"logout", p.logout)
	for route, read := range map[string]reader{
		"overview": p.overview, "connections": p.connections, "projects": p.projects, "memory": p.memory, "decisions": p.decisions,
		"connections/{id}/code": p.code,
	} {
		mux.HandleFunc("GET "+api+route, p.answer(read))
	}
	for route, write := range map[string]reader{
		"connections": p.connect, "connections/{id}/renew": p.renew,
		"connections/{id}/revoke": p.decide(st.RevokeToken),
		"items/{id}/approve":      p.approve,
		"items/{id}/reject":       p.decide(st.Reject),
		"items/{id}/retract":      p.decide(st.Retract),
		"items/{id}/undo":         p.decide(st.Undo),
		"items/{id}/reanchor":     p.decide(st.Reanchor),
		"episodes/{id}/retry":     p.decide(st.RetryEpisode),
	} {
		mux.HandleFunc("POST "+api+route, p.answer(p.logged(route, write)))
	}
	mux.HandleFunc(api, func(w http.ResponseWriter, _ *http.Request) { fail(w, http.StatusNotFound, "rota desconhecida") })
	mux.Handle(Home, interfaceFiles(site))
	mux.Handle("GET "+Old, http.RedirectHandler(Home, http.StatusFound))
	mux.Handle("GET "+Old+"/", http.RedirectHandler(Home, http.StatusFound))
	guard := http.NewCrossOriginProtection()
	if err := guard.AddTrustedOrigin(origin); err != nil {
		return nil, fmt.Errorf("origem do painel: %w", err)
	}
	return headers(guard.Handler(mux)), nil
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; "+
			"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// interfaceFiles entrega os arquivos compilados. Qualquer outro endereço é uma tela, e quem a escolhe é o navegador.
func interfaceFiles(site fs.FS) http.Handler {
	files := http.StripPrefix(Home, http.FileServerFS(site))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "método não permitido", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), strings.TrimSuffix(Home, "/"))
		name = strings.TrimPrefix(name, "/")
		if strings.HasPrefix(name, "assets/") {
			if info, err := fs.Stat(site, name); err != nil || info.IsDir() {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // o nome muda quando o conteúdo muda
			files.ServeHTTP(w, r)
			return
		}
		page, err := fs.ReadFile(site, "index.html")
		if err != nil {
			http.Error(w, "a interface do painel não foi compilada nesta versão; rode npm run build em web/", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page) // só falha se o navegador já desconectou
	})
}

// reader devolve o corpo da resposta, ou nil para 204.
type reader func(r *http.Request) (any, error) // any: cada rota tem a sua resposta JSON

// problem é um erro que a pessoa pode entender e corrigir.
type problem struct {
	status  int
	message string
}

func (e *problem) Error() string { return e.message }

func (p *Panel) answer(do reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, err := p.authenticated(r)
		if err != nil {
			p.log.ErrorContext(r.Context(), "conferir sessão", "erro", err)
			fail(w, http.StatusInternalServerError, "Falha ao ler o banco. Nada foi alterado.")
			return
		}
		if !in {
			fail(w, http.StatusUnauthorized, "A sessão terminou. Entre de novo; nada foi alterado.")
			return
		}
		body, err := do(r)
		var known *problem
		var input *store.InputError
		switch {
		case err == nil && body == nil:
			w.WriteHeader(http.StatusNoContent)
		case err == nil:
			respond(w, http.StatusOK, body)
		case errors.As(err, &known):
			fail(w, known.status, known.message)
		case errors.As(err, &input):
			fail(w, http.StatusUnprocessableEntity, input.Message)
		case errors.Is(err, store.ErrStale), errors.Is(err, store.ErrNotFound):
			fail(w, http.StatusConflict, "Isso já tinha sido decidido ou encerrado. A tela foi atualizada.")
		default:
			p.log.ErrorContext(r.Context(), "painel", "rota", r.URL.Path, "erro", err)
			fail(w, http.StatusInternalServerError, "Falha interna. Nada foi alterado.")
		}
	}
}

func (p *Panel) logged(action string, do reader) reader {
	return func(r *http.Request) (any, error) {
		body, err := do(r)
		if err == nil {
			p.log.InfoContext(r.Context(), "decisão no painel", "acao", action, "id", r.PathValue("id"))
		}
		return body, err
	}
}

func (p *Panel) decide(do func(context.Context, string) error) reader {
	return func(r *http.Request) (any, error) { return nil, do(r.Context(), r.PathValue("id")) }
}

func respond(w http.ResponseWriter, status int, body any) { // any: qualquer resposta serializável
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // só falha se o navegador já desconectou
}

func fail(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]string{"error": message})
}

func decode(r *http.Request, into any) error { // any: destino do decodificador JSON
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		return &problem{http.StatusBadRequest, "Pedido inválido."}
	}
	return nil
}

func (p *Panel) session(w http.ResponseWriter, r *http.Request) {
	in, err := p.authenticated(r)
	if err != nil {
		p.log.ErrorContext(r.Context(), "conferir sessão", "erro", err)
		fail(w, http.StatusInternalServerError, "Falha ao ler o banco.")
		return
	}
	respond(w, http.StatusOK, map[string]bool{"authenticated": in})
}

func (p *Panel) overview(r *http.Request) (any, error) {
	totals, err := p.store.Totals(r.Context())
	if err != nil {
		return nil, err
	}
	turns, err := p.store.RecentTurns(r.Context())
	if err != nil {
		return nil, err
	}
	queue, err := p.store.QueueStatus(r.Context())
	if err != nil {
		return nil, err
	}
	return struct {
		store.Totals
		RecentTurns []store.Turn      `json:"recent_turns"`
		Queue       store.QueueStatus `json:"queue"`
		Paused      string            `json:"paused"`
	}{totals, turns, queue, p.paused()}, nil
}

func (p *Panel) projects(r *http.Request) (any, error) { return p.store.Projects(r.Context()) }

func (p *Panel) connections(r *http.Request) (any, error) { return p.store.Connections(r.Context()) }

func (p *Panel) memory(r *http.Request) (any, error) {
	current, err := p.store.ActiveItems(r.Context())
	if err != nil {
		return nil, err
	}
	past, err := p.store.PastItems(r.Context())
	if err != nil {
		return nil, err
	}
	return struct {
		Current []store.ActiveItem `json:"current"`
		Past    []store.PastItem   `json:"past"`
	}{current, past}, nil
}

func (p *Panel) decisions(r *http.Request) (any, error) {
	proposals, err := p.store.Proposals(r.Context())
	if err != nil {
		return nil, err
	}
	items, err := p.store.ActiveItems(r.Context())
	if err != nil {
		return nil, err
	}
	drifted, recent := []store.ActiveItem{}, []store.ActiveItem{}
	for _, item := range items {
		if len(item.Drift) > 0 {
			drifted = append(drifted, item)
		}
		if item.Recent {
			recent = append(recent, item)
		}
	}
	return struct {
		Proposals []store.Proposal   `json:"proposals"`
		Drifted   []store.ActiveItem `json:"drifted"`
		Recent    []store.ActiveItem `json:"recent"` // entraram sozinhas, ditadas no pedido
	}{proposals, drifted, recent}, nil
}

type codeResponse struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

func (p *Panel) code(r *http.Request) (any, error) {
	id := r.PathValue("id")
	sealed, sum, err := p.store.SealedToken(r.Context(), id)
	if err != nil {
		return nil, err
	}
	token, err := p.key.unseal(sealed, sum)
	if errors.Is(err, errSealed) {
		return nil, &problem{http.StatusConflict, "Este código foi guardado com a senha antiga do painel. A conexão continua funcionando; para ver um código, troque por outro."}
	}
	if err != nil {
		return nil, err
	}
	return codeResponse{id, token}, nil
}

var agents = []string{"claude_code", "codex", "antigravity"}

func (p *Panel) connect(r *http.Request) (any, error) {
	var req struct {
		Machine string `json:"machine"`
		Agent   string `json:"agent"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	name := strings.Join(strings.Fields(req.Machine), " ")
	if name == "" || len(name) > maxMachine || strings.ContainsFunc(name, unicode.IsControl) {
		return nil, &problem{http.StatusUnprocessableEntity, fmt.Sprintf("Dê um nome de até %d letras ao computador.", maxMachine)}
	}
	if !slices.Contains(agents, req.Agent) {
		return nil, &problem{http.StatusUnprocessableEntity, "Escolha um agente."}
	}
	issued, err := p.store.IssueToken(r.Context(), name, req.Agent, false, p.key.seal)
	if errors.Is(err, store.ErrActiveToken) {
		return nil, &problem{http.StatusConflict, fmt.Sprintf("“%s” já tem um código para este agente. Use outro nome, ou troque o código na lista.", name)}
	}
	if err != nil {
		return nil, err
	}
	return codeResponse{issued.ID, issued.Token}, nil
}

func (p *Panel) renew(r *http.Request) (any, error) {
	issued, err := p.store.RenewToken(r.Context(), r.PathValue("id"), p.key.seal)
	if err != nil {
		return nil, err
	}
	return codeResponse{issued.ID, issued.Token}, nil
}

func (p *Panel) approve(r *http.Request) (any, error) {
	var req struct {
		ValidFrom string `json:"valid_from"` // vazio mantém o instante exato do turno
		SameTopic bool   `json:"same_topic"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	var from time.Time
	if req.ValidFrom != "" {
		var err error
		if from, err = time.ParseInLocation(time.DateOnly, req.ValidFrom, time.Local); err != nil {
			return nil, &problem{http.StatusUnprocessableEntity, "Data inválida. A proposta continua pendente."}
		}
	}
	return nil, p.store.Approve(r.Context(), r.PathValue("id"), from, req.SameTopic)
}

func (p *Panel) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	client := clientAddress(r)
	if !p.allowAttempt(client) {
		w.Header().Set("Retry-After", "180")
		fail(w, http.StatusTooManyRequests, "Muitas tentativas. Espere 3 minutos e tente de novo.")
		return
	}
	ok, err := p.key.Check(req.Password, req.Code, p.now())
	if err != nil {
		p.log.ErrorContext(r.Context(), "entrar no painel", "erro", err)
		fail(w, http.StatusInternalServerError, "Falha interna.")
		return
	}
	if !ok {
		p.log.WarnContext(r.Context(), "entrada recusada no painel")
		fail(w, http.StatusUnauthorized, "Senha ou código incorreto. Cada código vale uma vez; se acabou de usar este, espere o próximo.")
		return
	}
	token := rand.Text()
	if err := p.store.CreateReviewSession(r.Context(), p.key.sessionMAC(token), p.now().Add(sessionTTL)); err != nil {
		p.log.ErrorContext(r.Context(), "entrar no painel", "erro", err)
		fail(w, http.StatusInternalServerError, "Falha interna.")
		return
	}
	p.mu.Lock()
	delete(p.attempts, client)
	p.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

type bucket struct {
	left float64
	at   time.Time
}

// clientAddress separa quem tenta entrar. Atrás do túnel, só o Cloudflare sabe o endereço de verdade. Quem fala direto com o
// servidor pode inventar o cabeçalho, e por isso também existe um limite para o total.
func clientAddress(r *http.Request) string {
	raw := r.Header.Get("CF-Connecting-IP")
	if raw == "" {
		raw, _, _ = net.SplitHostPort(r.RemoteAddr) // sem porta, addr fica inválido abaixo
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "desconhecido"
	}
	if addr = addr.Unmap(); addr.Is6() {
		if block, err := addr.WithZone("").Prefix(64); err == nil { // uma casa recebe um /64 inteiro
			return block.String()
		}
	}
	return addr.String()
}

func (p *Panel) allowAttempt(client string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	take := func(key string, factor float64) bool {
		b, ok := p.attempts[key]
		if !ok {
			b = bucket{attemptsBurst * factor, now}
		}
		b.left = min(attemptsBurst*factor, b.left+now.Sub(b.at).Hours()*attemptsPerHour*factor)
		b.at = now
		allowed := b.left >= 1
		if allowed {
			b.left--
		}
		p.attempts[key] = b
		return allowed
	}
	if len(p.attempts) >= maxClients {
		for key, b := range p.attempts {
			if key != "" && now.Sub(b.at) > time.Hour {
				delete(p.attempts, key)
			}
		}
	}
	if _, ok := p.attempts[client]; !ok && len(p.attempts) >= maxClients {
		client = "desconhecido" // cabeçalho inventado a cada pedido não pode encher a memória
	}
	// O endereço vem antes: quem já esgotou o próprio limite não gasta o dos outros.
	return take(client, 1) && take("", totalFactor)
}

func (p *Panel) authenticated(r *http.Request) (bool, error) {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return false, nil
	}
	return p.store.ReviewSessionValid(r.Context(), p.key.sessionMAC(cookie.Value), p.now())
}

func (p *Panel) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(cookieName); err == nil {
		if err := p.store.EndReviewSession(r.Context(), p.key.sessionMAC(cookie.Value)); err != nil {
			p.log.ErrorContext(r.Context(), "sair do painel", "erro", err)
			fail(w, http.StatusInternalServerError, "Falha ao sair; a sessão continua aberta.")
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}
