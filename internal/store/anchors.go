package store

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/internal/anchor"
	"github.com/brexcodelabs/chronomem/internal/scrub"
)

// MaxWatched limita a lista de âncoras de uma sessão. As regras vêm primeiro.
const MaxWatched = 300

// WatchedAnchor é um trecho que a máquina confere. Mine diz que ela já viu o trecho: só quem viu pode dizer que ele sumiu,
// senão um checkout atrasado de outra máquina viraria alerta.
type WatchedAnchor struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Snippet string `json:"snippet"`
	State   string `json:"state"`
	Mine    bool   `json:"mine"`
}

type AnchorReport struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Path    string `json:"path"`
	Snippet string `json:"snippet"` // trecho atual, só quando State é changed
}

func (s *Store) WatchedAnchors(ctx context.Context, sess Session, id Identity) ([]WatchedAnchor, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT c.id::text, c.rel_path, c.snippet, c.state::text, c.machine_id IS NOT DISTINCT FROM $3::uuid
		  FROM code_anchors c JOIN memory_items m ON m.lineage_id = c.lineage_id
		 WHERE c.module_id = $2 AND m.project_id = $1 AND `+current+`
		 ORDER BY (m.kind = 'BUSINESS_RULE') DESC, m.ref, c.id LIMIT $4`, sess.ProjectID, sess.ModuleID, id.MachineID, MaxWatched)
	if err != nil {
		return nil, fmt.Errorf("ler âncoras: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[WatchedAnchor])
	if err != nil {
		return nil, fmt.Errorf("ler âncoras: %w", err)
	}
	return found, nil
}

func (r *AnchorReport) validate() error {
	switch anchor.State(r.State) {
	case anchor.OK, anchor.Moved, anchor.Missing:
		r.Snippet = ""
	case anchor.Changed:
		clean, _ := scrub.Text(withoutNUL(r.Snippet))
		if strings.Contains(clean, "REDACTED") {
			clean = "" // sem o trecho, "Ainda vale" tira a âncora em vez de guardar uma que nunca mais bateria
		}
		if n := len([]rune(clean)); (n > 0 && n < 3) || n > anchor.MaxSnippet {
			return &InputError{Message: "snippet precisa ficar vazio ou ter de 3 a 2000 caracteres"}
		}
		r.Snippet = clean
	default:
		return &InputError{Message: "state precisa ser ok, moved, changed ou missing"}
	}
	if !uuidFormat.MatchString(r.ID) {
		return &InputError{Message: "id de âncora inválido"}
	}
	if len(r.Path) > 1000 || strings.ContainsAny(r.Path, "\x00") || path.IsAbs(r.Path) || path.Clean(r.Path) != r.Path ||
		r.Path == "." || r.Path == ".." || strings.HasPrefix(r.Path, "../") {
		return &InputError{Message: "path precisa ser relativo à pasta do módulo"}
	}
	return nil
}

// ReportAnchors grava tudo ou nada: metade de uma mudança de pasta deixaria alertas falsos.
func (s *Store) ReportAnchors(ctx context.Context, sess Session, id Identity, reports []AnchorReport) error {
	if len(reports) > MaxWatched {
		return &InputError{Message: fmt.Sprintf("no máximo %d âncoras por chamada", MaxWatched)}
	}
	for i := range reports {
		if err := reports[i].validate(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, r := range reports {
			if _, err := tx.Exec(ctx, `SELECT report_anchor($1, $2, $3, $4::anchor_state, $5, nullif($6, ''))`,
				sess.ModuleID, id.MachineID, r.ID, r.State, r.Path, r.Snippet); err != nil {
				return fmt.Errorf("gravar âncora: %w", err)
			}
		}
		return nil
	})
}

func (s *Store) Reanchor(ctx context.Context, item string) error {
	return s.decide(ctx, item, `SELECT reanchor_item($1, $2)`, reviewer)
}
