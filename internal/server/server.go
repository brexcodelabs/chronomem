// Package server expõe a memória por HTTP: /mcp para os agentes e /v1 para o cliente instalado na máquina.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/brexcodelabs/chronomem/internal/project"
	"github.com/brexcodelabs/chronomem/internal/store"
)

const (
	maxBody           = 256 << 10
	readsPerMinute    = 120
	episodesPerMinute = 30
	identityKey       = "identity"
)

var (
	slugFormat  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	turnKey     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	noiseFormat = regexp.MustCompile(`^[a-z_]{0,60}$`)
)

type Server struct {
	store    *store.Store
	log      *slog.Logger
	origin   string
	reads    *limiter
	episodes *limiter
}

// New monta as rotas. publicURL define a única origem de navegador aceita. Sem panel, /painel não existe.
func New(st *store.Store, log *slog.Logger, publicURL, version string, panel http.Handler) (http.Handler, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("URL pública inválida: %q", publicURL)
	}
	s := &Server{store: st, log: log, origin: u.Scheme + "://" + u.Host,
		reads: newLimiter(readsPerMinute, time.Now), episodes: newLimiter(episodesPerMinute, time.Now)}
	mcpHandler, err := s.mcpHandler(version)
	if err != nil {
		return nil, err
	}
	protect := func(h http.Handler) http.Handler {
		return s.checkOrigin(auth.RequireBearerToken(s.verifyToken, nil)(s.limitReads(h)))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /ligar.sh", s.installer)
	mux.HandleFunc("GET /ligar/chronomem", s.binary)
	mux.Handle("/mcp", protect(mcpHandler))
	mux.Handle("GET /v1/me", protect(http.HandlerFunc(s.me)))
	mux.Handle("POST /v1/sessions", protect(http.HandlerFunc(s.startSession)))
	mux.Handle("POST /v1/episodes", protect(http.HandlerFunc(s.addEpisode)))
	mux.Handle("POST /v1/anchors", protect(http.HandlerFunc(s.reportAnchors)))
	mux.Handle("POST /v1/links", protect(http.HandlerFunc(s.link)))
	if panel != nil {
		mux.Handle("/painel/", panel)
		mux.Handle("/review", panel) // endereço antigo
		mux.Handle("/review/", panel)
		mux.Handle("GET /{$}", http.RedirectHandler("/painel/", http.StatusFound))
	}
	return s.logRequests(mux), nil
}

func (s *Server) checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && origin != s.origin {
			writeError(w, http.StatusForbidden, "origem não permitida")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) verifyToken(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	id, err := s.store.Authenticate(ctx, token)
	if errors.Is(err, store.ErrInvalidToken) || (err == nil && id.Scope != "agent") {
		return nil, auth.ErrInvalidToken
	}
	if err != nil {
		s.log.ErrorContext(ctx, "autenticação", "erro", err)
		return nil, errors.New("falha interna")
	}
	return &auth.TokenInfo{UserID: id.TokenID, Scopes: []string{id.Scope}, Expiration: id.ExpiresAt,
		Extra: map[string]any{identityKey: id}}, nil // any: tipo definido pelo SDK
}

func identityOf(info *auth.TokenInfo) (store.Identity, error) {
	if info != nil {
		if id, ok := info.Extra[identityKey].(store.Identity); ok {
			return id, nil
		}
	}
	return store.Identity{}, errors.New("requisição sem identidade")
}

func (s *Server) limitReads(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := identityOf(auth.TokenInfoFromContext(r.Context()))
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if !s.reads.allow(id.TokenID) {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, "limite de requisições por minuto atingido")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		s.log.ErrorContext(ctx, "saúde", "erro", err)
		writeError(w, http.StatusServiceUnavailable, "banco fora do ar")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type meResponse struct {
	Machine   string    `json:"machine"`
	Agent     string    `json:"agent"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	id, err := identityOf(auth.TokenInfoFromContext(r.Context()))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, meResponse{id.Machine, id.Agent, id.ExpiresAt})
}

type sessionRequest struct {
	NativeSessionID string          `json:"native_session_id"`
	Cwd             string          `json:"cwd"`
	GitRoot         string          `json:"git_root"`
	GitRemote       string          `json:"git_remote"`
	Anchor          *project.Anchor `json:"anchor"`
	AnchorRoot      string          `json:"anchor_root"`
	Epoch           *int64          `json:"epoch"`      // epoch do índice que o cliente tem em disco
	ProjectID       string          `json:"project_id"` // projeto a que esse índice pertence
	ModuleID        string          `json:"module_id"`
	CopiedAt        *time.Time      `json:"copied_at"` // quando o cliente gravou esse índice
}

type placeResponse struct {
	ProjectID string `json:"project_id"`
	Project   string `json:"project"`
	ModuleID  string `json:"module_id"`
	Module    string `json:"module"`
	Epoch     int64  `json:"epoch"`
	Created   bool   `json:"created"`
	SimilarTo string `json:"similar_to,omitempty"`
}

type sessionResponse struct {
	Ctx string `json:"ctx"`
	placeResponse
	// WaitingTurns vai sempre: um turno na fila não muda o epoch do índice.
	WaitingTurns int                   `json:"waiting_turns"`
	Index        *indexOutput          `json:"index,omitempty"`   // ausente quando a cópia do cliente ainda vale
	Anchors      []store.WatchedAnchor `json:"anchors,omitempty"` // trechos que a máquina confere; acompanham o índice
}

func toPlaceResponse(p store.Place) placeResponse {
	return placeResponse(p)
}

func (q sessionRequest) location() (store.Location, error) {
	if q.NativeSessionID == "" || len(q.NativeSessionID) > 200 || strings.Contains(q.NativeSessionID, "\x00") {
		return store.Location{}, &store.InputError{Message: "native_session_id precisa ter de 1 a 200 bytes"}
	}
	loc := store.Location{GitRemote: project.NormalizeRemote(q.GitRemote), Anchor: q.Anchor}
	for _, p := range []struct {
		name, raw string
		required  bool
		out       *string
	}{
		{"cwd", q.Cwd, true, &loc.Cwd},
		{"git_root", q.GitRoot, false, &loc.GitRoot},
		{"anchor_root", q.AnchorRoot, q.Anchor != nil, &loc.AnchorRoot},
	} {
		if p.raw == "" && !p.required {
			continue
		}
		clean, err := project.CleanPath(p.raw)
		if err != nil {
			return store.Location{}, &store.InputError{Message: p.name + ": " + err.Error()}
		}
		*p.out = clean
	}
	if q.Anchor != nil {
		if err := q.Anchor.Validate(); err != nil {
			return store.Location{}, &store.InputError{Message: "anchor: " + err.Error()}
		}
	}
	return loc, nil
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	var req sessionRequest
	id, ok := s.begin(w, r, &req)
	if !ok {
		return
	}
	loc, err := req.location()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sess, err := s.store.StartSession(r.Context(), id, req.NativeSessionID, loc)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := sessionResponse{Ctx: sess.Ctx, placeResponse: toPlaceResponse(sess.Place)}
	unchanged := req.Epoch != nil && *req.Epoch == sess.Epoch && req.ProjectID == sess.ProjectID && req.ModuleID == sess.ModuleID
	if unchanged {
		moved, err := s.store.ValidityMoved(r.Context(), sess, req.CopiedAt)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		unchanged = !moved
	}
	if out.WaitingTurns, err = s.store.WaitingTurns(r.Context(), sess); err != nil {
		s.fail(w, r, err)
		return
	}
	if !unchanged {
		index, err := s.store.Index(r.Context(), sess)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		full := toIndexOutput(sess, index, out.WaitingTurns)
		out.Index = &full
		if out.Anchors, err = s.store.WatchedAnchors(r.Context(), sess, id); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type anchorsRequest struct {
	Ctx     string               `json:"ctx"`
	Anchors []store.AnchorReport `json:"anchors"`
}

func (s *Server) reportAnchors(w http.ResponseWriter, r *http.Request) {
	var req anchorsRequest
	id, ok := s.begin(w, r, &req)
	if !ok {
		return
	}
	sess, err := s.store.Session(r.Context(), id, req.Ctx)
	if errors.Is(err, store.ErrSessionExpired) {
		writeError(w, http.StatusNotFound, "ctx desconhecido ou expirado")
		return
	}
	if err == nil {
		err = s.store.ReportAnchors(r.Context(), sess, id, req.Anchors)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type linkRequest struct {
	Root      string `json:"root"`
	Project   string `json:"project"`
	Module    string `json:"module"`
	GitRemote string `json:"git_remote"`
	Create    bool   `json:"create"`
}

func (s *Server) link(w http.ResponseWriter, r *http.Request) {
	var req linkRequest
	id, ok := s.begin(w, r, &req)
	if !ok {
		return
	}
	root, err := project.CleanPath(req.Root)
	if err == nil && !slugFormat.MatchString(req.Project) {
		err = errors.New("nome de projeto inválido: use letras minúsculas, números e hífen")
	}
	if err == nil {
		err = project.ValidateModule(req.Module)
	}
	if err != nil {
		s.fail(w, r, &store.InputError{Message: err.Error()})
		return
	}
	place, err := s.store.Link(r.Context(), id, store.LinkRequest{Root: root, Project: req.Project, Module: req.Module,
		GitRemote: project.NormalizeRemote(req.GitRemote), Create: req.Create})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toPlaceResponse(place))
}

type episodeRequest struct {
	Ctx            string          `json:"ctx"`
	IdempotencyKey string          `json:"idempotency_key"`
	OccurredAt     time.Time       `json:"occurred_at"`
	UserIntent     string          `json:"user_intent"`
	IntentPasted   bool            `json:"intent_pasted"`
	AssistantFinal string          `json:"assistant_final"`
	Diff           string          `json:"diff"`
	DiffStat       json.RawMessage `json:"diff_stat"`
	Attribution    string          `json:"attribution"`
	NoiseReason    string          `json:"noise_reason"`
}

func (q episodeRequest) validate() error {
	var stat map[string]json.RawMessage
	switch {
	case !turnKey.MatchString(q.IdempotencyKey):
		return &store.InputError{Message: "idempotency_key precisa ser um SHA-256 em hexadecimal"}
	case q.OccurredAt.IsZero():
		return &store.InputError{Message: "occurred_at é obrigatório"}
	case q.Attribution != "agent" && q.Attribution != "mixed" && q.Attribution != "ambient":
		return &store.InputError{Message: "attribution precisa ser agent, mixed ou ambient"}
	case !noiseFormat.MatchString(q.NoiseReason):
		return &store.InputError{Message: "noise_reason inválido"}
	case json.Unmarshal(q.DiffStat, &stat) != nil || stat == nil || bytes.Contains(q.DiffStat, []byte(`\u0000`)):
		return &store.InputError{Message: "diff_stat precisa ser um objeto JSON"}
	}
	return nil
}

func (s *Server) addEpisode(w http.ResponseWriter, r *http.Request) {
	var req episodeRequest
	id, ok := s.begin(w, r, &req)
	if !ok {
		return
	}
	if err := req.validate(); err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.episodes.allow(id.TokenID) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "limite de episódios por minuto atingido")
		return
	}
	sess, err := s.store.Session(r.Context(), id, req.Ctx)
	if errors.Is(err, store.ErrSessionExpired) {
		writeError(w, http.StatusNotFound, "ctx desconhecido ou expirado")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	episode, duplicate, err := s.store.AddEpisode(r.Context(), sess, id, store.Episode{Key: req.IdempotencyKey,
		OccurredAt: req.OccurredAt, UserIntent: req.UserIntent, IntentPasted: req.IntentPasted, AssistantFinal: req.AssistantFinal,
		Diff: req.Diff, DiffStat: req.DiffStat, Attribution: req.Attribution, NoiseReason: req.NoiseReason})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	state := "queued"
	if duplicate {
		state = "duplicate"
	}
	writeJSON(w, http.StatusAccepted, recordOutput{episode, state})
}

// begin lê a identidade e o corpo JSON; quando devolve false, a resposta já foi escrita.
func (s *Server) begin(w http.ResponseWriter, r *http.Request, body any) (store.Identity, bool) { // any: destino do decodificador JSON
	id, err := identityOf(auth.TokenInfoFromContext(r.Context()))
	if err != nil {
		s.internalError(w, r, err)
		return store.Identity{}, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "corpo acima de 256 KB")
		} else {
			writeError(w, http.StatusBadRequest, "JSON inválido")
		}
		return store.Identity{}, false
	}
	return id, true
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var input *store.InputError
	if errors.As(err, &input) {
		writeError(w, http.StatusUnprocessableEntity, input.Message)
		return
	}
	s.internalError(w, r, err)
}

func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "falha", "rota", r.URL.Path, "erro", err)
	writeError(w, http.StatusInternalServerError, "falha interna")
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{message})
}

func writeJSON(w http.ResponseWriter, status int, body any) { // any: qualquer resposta serializável
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // só falha se o cliente já desconectou
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// logRequests não registra corpo, consulta nem cabeçalho de autorização.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if r.URL.Path == "/healthz" && sw.status < 400 {
			return
		}
		s.log.InfoContext(r.Context(), "http", "metodo", r.Method, "rota", r.URL.Path, "status", sw.status,
			"ms", float64(time.Since(start).Microseconds())/1000,
			"protocolo", clip(r.Header.Get("Mcp-Protocol-Version")), "cliente", clip(r.UserAgent()))
	})
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80]
	}
	return s
}
