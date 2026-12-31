package review

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/brexcodelabs/chronomem/internal/store"
)

const (
	sessionTTL      = 30 * 24 * time.Hour
	attemptsPerHour = 20
	attemptsBurst   = 5
	totalFactor     = 10 // o limite de todos os endereços juntos
	maxClients      = 10_000
	cookieName      = "__Host-chronomem-review"
	maxForm         = 16 << 10
	home            = "/review"
)

//go:embed panel.html
var panelHTML string

//go:embed style.css
var styleCSS []byte

var labels = map[string]string{
	"BUSINESS_RULE": "Regra de negócio", "ARCHITECTURE": "Arquitetura", "FEATURE": "Funcionalidade", "BUGFIX_LESSON": "Lição de erro",
	"user_prompt": "o seu pedido", "code_diff": "o código alterado", "assistant_claim": "o que o agente afirmou",
	"claude_code": "Claude Code", "codex": "Codex", "antigravity": "Antigravity", "human": "Pessoa",
}

var templates = template.Must(template.New("panel").Funcs(template.FuncMap{
	"label": func(key string) string {
		if text, ok := labels[key]; ok {
			return text
		}
		return key
	},
	"money":   func(usd float64) string { return strings.Replace(fmt.Sprintf("%.4f", usd), ".", ",", 1) },
	"day":     func(t time.Time) string { return t.Local().Format("02/01/2006") },
	"isoDay":  func(t time.Time) string { return t.Local().Format(time.DateOnly) },
	"minutes": func(t time.Time) string { return t.Local().Format("02/01/2006 15:04") },
}).Parse(panelHTML))

// Mensagens fixas: a URL só carrega o código, então ninguém consegue escrever texto nesta página por um link.
var notices = map[string]string{
	"aprovada":   "Proposta aprovada. Os agentes recebem o novo valor na próxima sessão.",
	"recusada":   "Proposta recusada. Nada mudou na memória.",
	"retirada":   "Item retirado da memória.",
	"desfeita":   "Regra desfeita. Se ela tinha trocado um valor, o anterior voltou a valer.",
	"reancorada": "Regra mantida. O código atual passou a ser a referência.",
	"reenvio":    "Episódio devolvido à fila de extração.",
	"decidida":   "Esse item já tinha sido decidido. A lista abaixo está atualizada.",
	"data":       "Data inválida. A proposta continua pendente.",
}

type Panel struct {
	store  *store.Store
	key    *Key
	paused func() string
	log    *slog.Logger
	now    func() time.Time

	mu       sync.Mutex
	attempts map[string]bucket // por endereço; a chave vazia é o total
}

// New monta o painel. origin é o endereço público, a única origem aceita nos formulários.
func New(st *store.Store, key *Key, origin string, paused func() string, log *slog.Logger) (http.Handler, error) {
	p := &Panel{store: st, key: key, paused: paused, log: log, now: time.Now,
		attempts: map[string]bucket{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /review", p.list)
	mux.HandleFunc("GET /review/style.css", p.style)
	mux.HandleFunc("POST /review/login", p.login)
	mux.HandleFunc("POST /review/logout", p.logout)
	mux.HandleFunc("POST /review/items/{id}/approve", p.act("aprovada", p.approve))
	mux.HandleFunc("POST /review/items/{id}/reject", p.act("recusada", func(r *http.Request) error {
		return p.store.Reject(r.Context(), r.PathValue("id"))
	}))
	mux.HandleFunc("POST /review/items/{id}/retract", p.act("retirada", func(r *http.Request) error {
		return p.store.Retract(r.Context(), r.PathValue("id"))
	}))
	mux.HandleFunc("POST /review/items/{id}/undo", p.act("desfeita", func(r *http.Request) error {
		return p.store.Undo(r.Context(), r.PathValue("id"))
	}))
	mux.HandleFunc("POST /review/items/{id}/reanchor", p.act("reancorada", func(r *http.Request) error {
		return p.store.Reanchor(r.Context(), r.PathValue("id"))
	}))
	mux.HandleFunc("POST /review/episodes/{id}/retry", p.act("reenvio", func(r *http.Request) error {
		return p.store.RetryEpisode(r.Context(), r.PathValue("id"))
	}))
	guard := http.NewCrossOriginProtection()
	if err := guard.AddTrustedOrigin(origin); err != nil {
		return nil, fmt.Errorf("origem do painel: %w", err)
	}
	return headers(guard.Handler(mux)), nil
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		next.ServeHTTP(w, r)
	})
}

func (p *Panel) style(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(styleCSS) // só falha se o navegador já desconectou
}

type page struct {
	LoggedIn  bool
	Error     string
	Notice    string
	Paused    string
	Queue     store.QueueStatus
	Proposals []store.Proposal
	Active    []store.ActiveItem
	Scheduled []store.ActiveItem // aprovados, mas ainda sem valer
	Drifted   []store.ActiveItem // os de Active cujo código mudou
	Recent    []store.ActiveItem // os de Active que entraram sozinhos, ditados no pedido
}

func (p *Panel) render(w http.ResponseWriter, r *http.Request, status int, data page) {
	var b bytes.Buffer
	if err := templates.Execute(&b, data); err != nil {
		p.log.ErrorContext(r.Context(), "montar painel", "erro", err)
		http.Error(w, "falha interna", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes()) // só falha se o navegador já desconectou
}

func (p *Panel) list(w http.ResponseWriter, r *http.Request) {
	in, err := p.authenticated(r)
	if err != nil {
		p.log.ErrorContext(r.Context(), "conferir sessão", "erro", err)
		http.Error(w, "falha ao ler o banco", http.StatusInternalServerError)
		return
	}
	if !in {
		p.render(w, r, http.StatusOK, page{})
		return
	}
	data, err := p.load(r.Context())
	if err != nil {
		p.log.ErrorContext(r.Context(), "ler painel", "erro", err)
		http.Error(w, "falha ao ler o banco", http.StatusInternalServerError)
		return
	}
	data.Notice = notices[r.URL.Query().Get("aviso")]
	p.render(w, r, http.StatusOK, data)
}

func (p *Panel) load(ctx context.Context) (page, error) {
	data := page{LoggedIn: true, Paused: p.paused()}
	var err error
	if data.Queue, err = p.store.QueueStatus(ctx); err != nil {
		return page{}, err
	}
	if data.Proposals, err = p.store.Proposals(ctx); err != nil {
		return page{}, err
	}
	items, err := p.store.ActiveItems(ctx)
	if err != nil {
		return page{}, err
	}
	for _, item := range items {
		if item.Scheduled {
			data.Scheduled = append(data.Scheduled, item)
		} else {
			data.Active = append(data.Active, item)
		}
		if len(item.Drift) > 0 {
			data.Drifted = append(data.Drifted, item)
		}
		if item.Recent {
			data.Recent = append(data.Recent, item)
		}
	}
	return data, nil
}

func (p *Panel) login(w http.ResponseWriter, r *http.Request) {
	client := clientAddress(r)
	if !p.allowAttempt(client) {
		w.Header().Set("Retry-After", "180")
		p.render(w, r, http.StatusTooManyRequests, page{Error: "Muitas tentativas. Espere 3 minutos e tente de novo."})
		return
	}
	ok, err := p.key.Check(r.PostFormValue("password"), r.PostFormValue("code"), p.now())
	if err != nil {
		p.log.ErrorContext(r.Context(), "entrar no painel", "erro", err)
		http.Error(w, "falha interna", http.StatusInternalServerError)
		return
	}
	if !ok {
		p.log.WarnContext(r.Context(), "entrada recusada no painel")
		p.render(w, r, http.StatusUnauthorized, page{Error: "Senha ou código incorreto. Cada código vale uma vez; se acabou de usar este, espere o próximo."})
		return
	}
	token := rand.Text()
	if err := p.store.CreateReviewSession(r.Context(), p.key.sessionMAC(token), p.now().Add(sessionTTL)); err != nil {
		p.log.ErrorContext(r.Context(), "entrar no painel", "erro", err)
		http.Error(w, "falha interna", http.StatusInternalServerError)
		return
	}
	p.mu.Lock()
	delete(p.attempts, client)
	p.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, home, http.StatusSeeOther)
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
			http.Error(w, "falha ao sair; a sessão continua aberta", http.StatusInternalServerError)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, home, http.StatusSeeOther)
}

var errDate = errors.New("data inválida")

func (p *Panel) approve(r *http.Request) error {
	var from time.Time
	// A data só substitui a proposta se a pessoa mexeu nela; senão, vale o instante exato do turno.
	if day := r.PostFormValue("valid_from"); day != r.PostFormValue("proposed_from") {
		var err error
		if from, err = time.ParseInLocation(time.DateOnly, day, time.Local); err != nil {
			return errDate
		}
	}
	return p.store.Approve(r.Context(), r.PathValue("id"), from, r.PostFormValue("same_topic") == "1")
}

func (p *Panel) act(done string, do func(*http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, err := p.authenticated(r)
		if err != nil {
			p.log.ErrorContext(r.Context(), "conferir sessão", "erro", err)
			http.Error(w, "falha ao ler o banco; nada foi alterado", http.StatusInternalServerError)
			return
		}
		if !in {
			p.render(w, r, http.StatusForbidden, page{Error: "A sessão terminou. Entre de novo; nada foi alterado."})
			return
		}
		notice := done
		switch err := do(r); {
		case errors.Is(err, store.ErrStale), errors.Is(err, store.ErrNotFound):
			notice = "decidida"
		case errors.Is(err, errDate):
			notice = "data"
		case err != nil:
			p.log.ErrorContext(r.Context(), "decidir item", "erro", err)
			http.Error(w, "falha ao gravar; nada foi alterado", http.StatusInternalServerError)
			return
		default:
			p.log.InfoContext(r.Context(), "decisão no painel", "acao", done, "id", r.PathValue("id"))
		}
		http.Redirect(w, r, home+"?aviso="+notice, http.StatusSeeOther)
	}
}
