// Package migrate aplica as migrações SQL embutidas, uma transação por arquivo.
package migrate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Dois processos migrando ao mesmo tempo esperam nesta trava.
const lockKey int64 = 0x6368726f6e6f

var fileName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

type migration struct {
	version string
	name    string
	sql     string
	sum     [sha256.Size]byte
}

// Run aplica o que falta e devolve os nomes aplicados, em ordem.
func Run(ctx context.Context, conn *pgx.Conn, files fs.FS) (applied []string, err error) {
	wanted, err := load(files)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		return nil, fmt.Errorf("obter trava de migração: %w", err)
	}
	defer func() {
		// O contexto original pode já ter expirado; a trava precisa sair mesmo assim.
		_, unlockErr := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, lockKey)
		if unlockErr != nil && !conn.IsClosed() {
			err = errors.Join(err, fmt.Errorf("liberar trava de migração: %w", unlockErr))
		}
	}()

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, name text NOT NULL, sha256 bytea NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return nil, fmt.Errorf("criar schema_migrations: %w", err)
	}
	pending, err := pendingOf(ctx, conn, wanted)
	if err != nil {
		return nil, err
	}
	for _, m := range pending {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Conn().PgConn().Exec(ctx, m.sql).ReadAll(); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name, sha256) VALUES ($1, $2, $3)`,
				m.version, m.name, m.sum[:])
			return err
		})
		if err != nil {
			return applied, fmt.Errorf("migração %s: %w", m.name, err)
		}
		applied = append(applied, m.name)
	}
	return applied, nil
}

// Pending lista o que falta sem alterar o banco.
func Pending(ctx context.Context, conn *pgx.Conn, files fs.FS) ([]string, error) {
	wanted, err := load(files)
	if err != nil {
		return nil, err
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("procurar schema_migrations: %w", err)
	}
	pending := wanted
	if exists {
		if pending, err = pendingOf(ctx, conn, wanted); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(pending))
	for _, m := range pending {
		names = append(names, m.name)
	}
	return names, nil
}

func pendingOf(ctx context.Context, conn *pgx.Conn, wanted []migration) ([]migration, error) {
	rows, err := conn.Query(ctx, `SELECT version, sha256 FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("ler schema_migrations: %w", err)
	}
	done := map[string][]byte{}
	var version string
	var sum []byte
	if _, err := pgx.ForEachRow(rows, []any{&version, &sum}, func() error {
		done[version] = slices.Clone(sum)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("ler schema_migrations: %w", err)
	}

	var pending []migration
	for _, m := range wanted {
		got, ok := done[m.version]
		if !ok {
			pending = append(pending, m)
			continue
		}
		if !slices.Equal(got, m.sum[:]) {
			return nil, fmt.Errorf("migração %s mudou depois de aplicada; crie uma nova em vez de editar", m.name)
		}
		if len(pending) > 0 {
			return nil, fmt.Errorf("migração %s falta, mas %s já foi aplicada", pending[0].name, m.name)
		}
		delete(done, m.version)
	}
	if len(done) > 0 {
		return nil, fmt.Errorf("o banco tem %d migração(ões) que este binário não conhece; use uma versão mais nova", len(done))
	}
	return pending, nil
}

func load(files fs.FS) ([]migration, error) {
	paths, err := fs.Glob(files, "migrations/*.sql")
	if err != nil {
		return nil, fmt.Errorf("listar migrações: %w", err)
	}
	if len(paths) == 0 {
		return nil, errors.New("nenhuma migração embutida")
	}
	slices.Sort(paths)
	out := make([]migration, 0, len(paths))
	for _, p := range paths {
		match := fileName.FindStringSubmatch(path.Base(p))
		if match == nil {
			return nil, fmt.Errorf("nome de migração inválido: %s", p)
		}
		if len(out) > 0 && out[len(out)-1].version == match[1] {
			return nil, fmt.Errorf("versão de migração repetida: %s", match[1])
		}
		body, err := fs.ReadFile(files, p)
		if err != nil {
			return nil, fmt.Errorf("ler %s: %w", p, err)
		}
		out = append(out, migration{version: match[1], name: match[0], sql: string(body), sum: sha256.Sum256(body)})
	}
	return out, nil
}
