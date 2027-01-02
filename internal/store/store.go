// Package store é o único lugar do servidor que fala com o banco.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	queryTimeout   = 5 * time.Second
	sessionMaxIdle = "30 days"
	tokenPrefix    = "cmk_"
)

var (
	ErrInvalidToken   = errors.New("token inválido, vencido ou revogado")
	ErrSessionExpired = errors.New("ctx desconhecido ou expirado")
	ErrNotFound       = errors.New("não encontrado")
	ErrActiveToken    = errors.New("já existe um token ativo para esta máquina e agente")

	tokenFormat = regexp.MustCompile(`^cmk_[a-z2-7]{52}$`)
	encoding    = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
)

type Store struct {
	pool   *pgxpool.Pool
	queued chan struct{}

	mu    sync.Mutex
	index map[indexKey]cachedIndex
}

// Open conecta e confere o banco. O endereço nunca entra na mensagem de erro, porque contém a senha.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("endereço do banco inválido")
	}
	cfg.MaxConns = 16
	cfg.ConnConfig.ConnectTimeout = queryTimeout
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("abrir conexões: %w", err)
	}
	s := &Store{pool: pool, queued: make(chan struct{}, 1), index: map[indexKey]cachedIndex{}}
	if err := s.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("conectar ao banco: %w", err)
	}
	return s, nil
}

// Queued avisa que chegou episódio novo para extrair.
func (s *Store) Queued() <-chan struct{} { return s.queued }

func (s *Store) notifyQueued() {
	select {
	case s.queued <- struct{}{}:
	default: // já há um aviso esperando
	}
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return s.pool.Ping(ctx)
}

// WithConn empresta uma conexão do conjunto.
func (s *Store) WithConn(ctx context.Context, use func(*pgx.Conn) error) error {
	return s.pool.AcquireFunc(ctx, func(c *pgxpool.Conn) error { return use(c.Conn()) })
}

// Identity é quem está do outro lado: uma máquina e um agente.
type Identity struct {
	TokenID   string
	MachineID string
	Machine   string
	Agent     string
	Scope     string
	ExpiresAt time.Time
}

func (s *Store) Authenticate(ctx context.Context, token string) (Identity, error) {
	if !tokenFormat.MatchString(token) {
		return Identity{}, ErrInvalidToken
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	sum := sha256.Sum256([]byte(token))
	var id Identity
	var stale bool
	err := s.pool.QueryRow(ctx, `
		SELECT t.id::text, m.id::text, m.label, t.agent::text, t.scope::text, t.expires_at,
		       coalesce(t.last_used_at < now() - interval '1 minute', true)
		  FROM api_tokens t JOIN machines m ON m.id = t.machine_id
		 WHERE t.token_sha256 = $1 AND t.revoked_at IS NULL AND m.revoked_at IS NULL AND t.expires_at > now()`, sum[:]).
		Scan(&id.TokenID, &id.MachineID, &id.Machine, &id.Agent, &id.Scope, &id.ExpiresAt, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrInvalidToken
	}
	if err != nil {
		return Identity{}, fmt.Errorf("conferir token: %w", err)
	}
	if stale {
		if _, err := s.pool.Exec(ctx, `UPDATE api_tokens SET last_used_at = now() WHERE id = $1`, id.TokenID); err != nil {
			return Identity{}, fmt.Errorf("registrar uso do token: %w", err)
		}
	}
	return id, nil
}

// Sealer cifra o código para o painel mostrar de novo. Recebe o código e o SHA-256 dele.
type Sealer func(token string, sum []byte) ([]byte, error)

type NewToken struct {
	ID        string
	Token     string
	ExpiresAt time.Time
}

// CreateToken devolve o token em claro uma única vez; o banco guarda só o SHA-256.
// Com rotate, revoga o token ativo da mesma máquina e agente.
func (s *Store) CreateToken(ctx context.Context, machine, agent string, rotate bool) (token string, expires time.Time, err error) {
	issued, err := s.IssueToken(ctx, machine, agent, rotate, nil)
	return issued.Token, issued.ExpiresAt, err
}

// IssueToken é o CreateToken que também guarda o código cifrado, quando seal existe.
func (s *Store) IssueToken(ctx context.Context, machine, agent string, rotate bool, seal Sealer) (NewToken, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	out := NewToken{Token: tokenPrefix + randomText(32)}
	sum := sha256.Sum256([]byte(out.Token))
	var sealed []byte
	if seal != nil {
		var err error
		if sealed, err = seal(out.Token, sum[:]); err != nil {
			return NewToken{}, fmt.Errorf("cifrar código: %w", err)
		}
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var machineID string
		var revoked bool
		// O UPDATE sem efeito trava a linha: duas criações simultâneas não passam juntas pela conferência abaixo.
		if err := tx.QueryRow(ctx, `INSERT INTO machines (label) VALUES ($1)
			ON CONFLICT (label) DO UPDATE SET label = excluded.label RETURNING id::text, revoked_at IS NOT NULL`, machine).
			Scan(&machineID, &revoked); err != nil {
			return fmt.Errorf("registrar máquina: %w", err)
		}
		if revoked {
			return &InputError{fmt.Sprintf("a máquina %q foi revogada; use outro nome", machine)}
		}
		if rotate {
			if _, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = now(), token_sealed = NULL
				WHERE machine_id = $1 AND agent = $2::agent_kind AND revoked_at IS NULL`, machineID, agent); err != nil {
				return fmt.Errorf("revogar token anterior: %w", err)
			}
		} else {
			var active bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM api_tokens WHERE machine_id = $1
				AND agent = $2::agent_kind AND revoked_at IS NULL AND expires_at > now())`, machineID, agent).Scan(&active); err != nil {
				return fmt.Errorf("procurar token ativo: %w", err)
			}
			if active {
				return ErrActiveToken
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO api_tokens (machine_id, agent, token_sha256, token_sealed)
			VALUES ($1, $2::agent_kind, $3, $4) RETURNING id::text, expires_at`, machineID, agent, sum[:], sealed).Scan(&out.ID, &out.ExpiresAt); err != nil {
			return fmt.Errorf("gravar token: %w", err)
		}
		return nil
	})
	if err != nil {
		return NewToken{}, err
	}
	return out, nil
}

type TokenRow struct {
	ID        string
	Machine   string
	Agent     string
	State     string
	ExpiresAt time.Time
	LastUsed  *time.Time
}

func (s *Store) ListTokens(ctx context.Context) ([]TokenRow, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT t.id::text, m.label, t.agent::text,
		       CASE WHEN t.revoked_at IS NOT NULL OR m.revoked_at IS NOT NULL THEN 'revogado'
		            WHEN t.expires_at <= now() THEN 'vencido' ELSE 'ativo' END,
		       t.expires_at, t.last_used_at
		  FROM api_tokens t JOIN machines m ON m.id = t.machine_id ORDER BY m.label, t.agent, t.created_at`)
	if err != nil {
		return nil, fmt.Errorf("listar tokens: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[TokenRow])
	if err != nil {
		return nil, fmt.Errorf("listar tokens: %w", err)
	}
	return out, nil
}

func (s *Store) RevokeToken(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	tag, err := s.pool.Exec(ctx, `UPDATE api_tokens SET revoked_at = now(), token_sealed = NULL WHERE id::text = $1 AND revoked_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("revogar token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("token ativo %s: %w", id, ErrNotFound)
	}
	return nil
}

func randomText(size int) string {
	raw := make([]byte, size)
	_, _ = rand.Read(raw) // crypto/rand encerra o processo se a fonte falhar; nunca devolve erro
	return encoding.EncodeToString(raw)
}

// withoutNUL existe porque o Postgres recusa o byte zero em text, e JSON permite enviá-lo.
func withoutNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }
