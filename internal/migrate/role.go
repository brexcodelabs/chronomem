package migrate

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// O servidor lê tudo e só grava direto identidade, sessão, episódio e custo.
var writable = []string{"machines", "api_tokens", "projects", "project_modules", "module_paths", "agent_sessions", "episodes", "llm_calls", "review_sessions"}

// A memória só muda por estas funções, que aplicam a quarentena com as permissões do dono.
var callable = []string{"propose_item", "confirm_item", "add_evidence", "approve_item", "close_pending", "expire_pending", "retract_item",
	"add_anchor", "report_anchor", "reanchor_item", "accept_dictated", "undo_dictated", "absorb_claims"}

// EnsureAppRole cria ou atualiza o papel do servidor, sem DDL, e reaplica as permissões. Pode rodar quantas vezes for preciso,
// inclusive depois de restaurar uma cópia: papéis não fazem parte do dump.
func EnsureAppRole(ctx context.Context, conn *pgx.Conn, role, password string) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// A senha vai no texto do comando; estas opções evitam que ela apareça no log do banco.
		if _, err := tx.Exec(ctx, `SET LOCAL log_statement = 'none'; SET LOCAL log_min_duration_statement = -1;
			SET LOCAL log_min_error_statement = 'panic'; SET LOCAL password_encryption = 'scram-sha-256'`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return fmt.Errorf("preparar criação do papel: %w", err)
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
			return fmt.Errorf("procurar papel: %w", err)
		}
		verb := "CREATE"
		if exists {
			verb = "ALTER"
		}
		var command string
		if err := tx.QueryRow(ctx, `SELECT format('%s ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS PASSWORD %L',
			$1::text, $2::text, $3::text)`, verb, role, password).Scan(&command); err != nil {
			return fmt.Errorf("montar papel: %w", err)
		}
		if _, err := tx.Exec(ctx, command); err != nil {
			return fmt.Errorf("gravar papel %s: %w", role, err)
		}
		name := pgx.Identifier{role}.Sanitize()
		for _, sql := range []string{
			"REVOKE ALL ON ALL TABLES IN SCHEMA public FROM " + name,
			"REVOKE CREATE ON SCHEMA public FROM PUBLIC, " + name,
			"GRANT USAGE ON SCHEMA public TO " + name,
			"GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + name,
			"GRANT INSERT, UPDATE ON " + strings.Join(writable, ", ") + " TO " + name,
			"GRANT EXECUTE ON FUNCTION " + strings.Join(callable, ", ") + " TO " + name,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return fmt.Errorf("permissões do papel %s: %w", role, err)
			}
		}
		return nil
	})
}
