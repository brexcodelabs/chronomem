// Package purge apaga do banco o texto de um episódio que não devia ter sido gravado, como uma senha que passou pelo filtro.
package purge

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxFound = 200

var idFormat = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type Found struct {
	ID         string
	OccurredAt time.Time
	Project    string
	Agent      string
}

// Find procura o texto exato no episódio, nas citações, nos itens e nas âncoras que saíram dele.
func Find(ctx context.Context, conn *pgx.Conn, text string) ([]Found, error) {
	rows, err := conn.Query(ctx, `
		SELECT e.id::text, e.occurred_at, p.slug, e.agent::text
		  FROM episodes e JOIN projects p ON p.id = e.project_id
		 WHERE strpos(e.user_intent, $1) > 0 OR strpos(e.assistant_final, $1) > 0 OR strpos(e.diff, $1) > 0
		    OR EXISTS (SELECT 1 FROM item_evidence v WHERE v.episode_id = e.id AND strpos(v.quote, $1) > 0)
		    OR EXISTS (SELECT 1 FROM item_evidence v JOIN memory_items m ON m.lineage_id = v.lineage_id
		                WHERE v.episode_id = e.id AND strpos(concat_ws(' ', m.title, m.body, m.reason), $1) > 0)
		    OR EXISTS (SELECT 1 FROM code_anchors c WHERE c.episode_id = e.id AND strpos(concat_ws(' ', c.snippet, c.candidate), $1) > 0)
		 ORDER BY e.occurred_at DESC LIMIT $2`, text, maxFound)
	if err != nil {
		return nil, fmt.Errorf("procurar texto: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Found])
	if err != nil {
		return nil, fmt.Errorf("procurar texto: %w", err)
	}
	return found, nil
}

type Item struct {
	Ref    int
	Erased bool // falso: outro episódio também sustenta o item, e ele fica
}

type Report struct {
	Project    string
	IngestedAt time.Time
	Items      []Item
}

var errRehearsal = errors.New("só ensaio")

// Episode apaga o episódio. Sem confirm, faz tudo dentro de uma transação e desfaz: o relatório é o que aconteceria de verdade.
func Episode(ctx context.Context, conn *pgx.Conn, id string, confirm bool) (Report, error) {
	if !idFormat.MatchString(id) {
		return Report{}, errors.New("id de episódio inválido; use --find para achar o certo")
	}
	var out Report
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT p.slug, e.ingested_at FROM episodes e JOIN projects p ON p.id = e.project_id WHERE e.id = $1`, id).
			Scan(&out.Project, &out.IngestedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("não existe episódio com esse id")
		}
		if err != nil {
			return fmt.Errorf("ler episódio: %w", err)
		}
		rows, err := tx.Query(ctx, `SELECT ref, erased FROM purge_episode($1)`, id)
		if err != nil {
			return fmt.Errorf("apagar episódio: %w", err)
		}
		if out.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Item]); err != nil {
			return fmt.Errorf("apagar episódio: %w", err)
		}
		if !confirm {
			return errRehearsal
		}
		return nil
	})
	if errors.Is(err, errRehearsal) {
		err = nil
	}
	return out, err
}
