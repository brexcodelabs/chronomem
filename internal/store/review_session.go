package store

import (
	"context"
	"fmt"
	"time"
)

func (s *Store) CreateReviewSession(ctx context.Context, mac []byte, expires time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if _, err := s.pool.Exec(ctx, `INSERT INTO review_sessions (token_mac, expires_at) VALUES ($1, $2)`, mac, expires); err != nil {
		return fmt.Errorf("gravar sessão: %w", err)
	}
	return nil
}

func (s *Store) ReviewSessionValid(ctx context.Context, mac []byte, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var valid bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM review_sessions WHERE token_mac = $1 AND expires_at > $2)`, mac, now).Scan(&valid); err != nil {
		return false, fmt.Errorf("ler sessão: %w", err)
	}
	return valid, nil
}

// EndReviewSession vence a sessão em vez de apagar: o papel do servidor não tem DELETE.
func (s *Store) EndReviewSession(ctx context.Context, mac []byte) error {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if _, err := s.pool.Exec(ctx, `UPDATE review_sessions SET expires_at = '-infinity' WHERE token_mac = $1`, mac); err != nil {
		return fmt.Errorf("encerrar sessão: %w", err)
	}
	return nil
}
