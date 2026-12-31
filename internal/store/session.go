package store

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/internal/project"
)

// Location é o que o cliente sabe sobre a pasta. Os caminhos chegam limpos por project.CleanPath.
type Location struct {
	Cwd        string
	GitRoot    string          // vazio quando não há Git
	GitRemote  string          // já normalizado
	Anchor     *project.Anchor // nil quando não há .chronomem.json
	AnchorRoot string
}

type Place struct {
	ProjectID string
	Project   string
	ModuleID  string
	Module    string
	Epoch     int64
	Created   bool
	SimilarTo string // outro projeto com o mesmo nome de pasta; só sugestão, nunca união
}

type Session struct {
	Ctx string
	Place
}

const placeColumns = `p.id::text, p.slug, pm.id::text, pm.name, p.index_epoch`

func scanPlace(row pgx.Row) (Place, error) {
	var p Place
	err := row.Scan(&p.ProjectID, &p.Project, &p.ModuleID, &p.Module, &p.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return Place{}, ErrNotFound
	}
	return p, err
}

// StartSession acha o projeto da pasta, ou cria um, e devolve o ctx. Repetir a chamada devolve o mesmo ctx.
func (s *Store) StartSession(ctx context.Context, id Identity, nativeID string, loc Location) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var out Session
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		place, err := resolve(ctx, tx, id, loc)
		if err != nil {
			return err
		}
		out, err = openSession(ctx, tx, id, nativeID, place)
		return err
	})
	return out, err
}

// SessionForPath abre a sessão de quem só tem o caminho. Não cria projeto: quem chama é o modelo, por uma tool de leitura.
// Aqui ninguém sabe se a pasta é um repositório próprio, então uma pasta de cima ligada automaticamente não serve: poderia
// entregar as regras de outro cliente.
func (s *Store) SessionForPath(ctx context.Context, id Identity, cwd string) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	place, err := byPath(ctx, s.pool, id.MachineID, cwd, cwd)
	if err != nil {
		return Session{}, err
	}
	return openSession(ctx, s.pool, id, "mcp", place)
}

// Session confere se o ctx pertence ao token e devolve o epoch atual do projeto.
func (s *Store) Session(ctx context.Context, id Identity, ctxID string) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	out := Session{Ctx: ctxID}
	var stale bool
	err := s.pool.QueryRow(ctx, `SELECT `+placeColumns+`, a.last_seen_at < now() - interval '1 hour'
		  FROM agent_sessions a JOIN projects p ON p.id = a.project_id JOIN project_modules pm ON pm.id = a.module_id
		 WHERE a.ctx = $1 AND a.token_id = $2 AND a.last_seen_at > now() - $3::interval AND p.archived_at IS NULL`,
		ctxID, id.TokenID, sessionMaxIdle).
		Scan(&out.ProjectID, &out.Project, &out.ModuleID, &out.Module, &out.Epoch, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrSessionExpired
	}
	if err != nil {
		return Session{}, fmt.Errorf("conferir ctx: %w", err)
	}
	if stale {
		if _, err := s.pool.Exec(ctx, `UPDATE agent_sessions SET last_seen_at = now() WHERE ctx = $1`, ctxID); err != nil {
			return Session{}, fmt.Errorf("renovar ctx: %w", err)
		}
	}
	return out, nil
}

// LinkRequest é a ligação pedida pelo usuário, que vence a descoberta automática.
type LinkRequest struct {
	Root      string
	Project   string
	Module    string
	GitRemote string
	Create    bool
}

func (s *Store) Link(ctx context.Context, id Identity, req LinkRequest) (Place, error) {
	if err := project.Registrable(req.Root); err != nil {
		return Place{}, &InputError{err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var out Place
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockMachine(ctx, tx, id.MachineID); err != nil {
			return err
		}
		var projectID string
		if req.Create {
			err := tx.QueryRow(ctx, `INSERT INTO projects (slug, display_name) VALUES ($1, $1)
				ON CONFLICT (slug) DO NOTHING RETURNING id::text`, req.Project).Scan(&projectID)
			if errors.Is(err, pgx.ErrNoRows) {
				return &InputError{fmt.Sprintf("já existe um projeto %q; ligue a ele em vez de criar", req.Project)}
			}
			if err != nil {
				return fmt.Errorf("criar projeto: %w", err)
			}
		} else {
			err := tx.QueryRow(ctx, `SELECT id::text FROM projects WHERE slug = $1 AND archived_at IS NULL`, req.Project).Scan(&projectID)
			if errors.Is(err, pgx.ErrNoRows) {
				return &InputError{fmt.Sprintf("não existe projeto %q", req.Project)}
			}
			if err != nil {
				return fmt.Errorf("procurar projeto: %w", err)
			}
		}
		var err error
		if out, err = ensureModule(ctx, tx, projectID, req.Module, req.GitRemote); err != nil {
			return err
		}
		out.Created = req.Create
		return registerPath(ctx, tx, id.MachineID, req.Root, out.ModuleID, "user")
	})
	return out, err
}

// InputError é um erro que quem chamou pode corrigir; a mensagem pode ser mostrada.
type InputError struct{ Message string }

func (e *InputError) Error() string { return e.Message }

// resolve segue a ordem do blueprint: âncora, caminho registrado, remoto Git, projeto novo. Nunca une por nome.
func resolve(ctx context.Context, tx pgx.Tx, id Identity, loc Location) (Place, error) {
	if err := lockMachine(ctx, tx, id.MachineID); err != nil {
		return Place{}, err
	}
	if loc.Anchor != nil {
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1 AND archived_at IS NULL)`,
			loc.Anchor.Project).Scan(&known); err != nil {
			return Place{}, fmt.Errorf("procurar projeto da âncora: %w", err)
		}
		if !known {
			return Place{}, &InputError{"a âncora aponta para um projeto que não existe neste servidor"}
		}
		place, err := ensureModule(ctx, tx, loc.Anchor.Project, loc.Anchor.Module, loc.GitRemote)
		if err != nil {
			return Place{}, err
		}
		if project.Registrable(loc.AnchorRoot) != nil {
			return place, nil
		}
		return place, registerPath(ctx, tx, id.MachineID, loc.AnchorRoot, place.ModuleID, "anchor")
	}

	place, err := byPath(ctx, tx, id.MachineID, loc.Cwd, loc.GitRoot)
	if !errors.Is(err, ErrNotFound) {
		return place, err
	}

	root := loc.GitRoot
	if root == "" {
		root = loc.Cwd
	}
	if err := project.Registrable(root); err != nil {
		return Place{}, &InputError{err.Error()}
	}
	if loc.GitRemote != "" {
		rows, err := tx.Query(ctx, `SELECT `+placeColumns+` FROM project_modules pm JOIN projects p ON p.id = pm.project_id
			WHERE pm.git_remote = $1 AND p.archived_at IS NULL LIMIT 2`, loc.GitRemote)
		if err != nil {
			return Place{}, fmt.Errorf("procurar remoto Git: %w", err)
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Place, error) { return scanPlace(row) })
		if err != nil {
			return Place{}, fmt.Errorf("procurar remoto Git: %w", err)
		}
		if len(found) == 1 {
			return found[0], registerPath(ctx, tx, id.MachineID, root, found[0].ModuleID, "auto")
		}
	}
	return createProject(ctx, tx, id, root, loc.GitRemote)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row // any: assinatura do pgx
}

// byPath usa o maior prefixo registrado. Um repositório Git próprio dentro de uma pasta registrada automaticamente
// não herda o projeto dela: abrir o agente uma vez em /work não pode engolir todos os clientes que moram ali.
func byPath(ctx context.Context, q querier, machineID, cwd, gitRoot string) (Place, error) {
	place, err := scanPlace(q.QueryRow(ctx, `SELECT `+placeColumns+`
		  FROM module_paths mp JOIN project_modules pm ON pm.id = mp.module_id JOIN projects p ON p.id = pm.project_id
		 WHERE mp.machine_id = $1 AND p.archived_at IS NULL
		   AND ($2 = mp.abs_path OR starts_with($2, mp.abs_path || '/'))
		   AND ($3 = '' OR mp.linked_by <> 'auto' OR mp.abs_path = $3 OR starts_with(mp.abs_path, $3 || '/'))
		 ORDER BY length(mp.abs_path) DESC LIMIT 1`, machineID, cwd, gitRoot))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Place{}, fmt.Errorf("procurar caminho: %w", err)
	}
	return place, err
}

func createProject(ctx context.Context, tx pgx.Tx, id Identity, root, gitRemote string) (Place, error) {
	name := path.Base(root)
	var base string
	if err := tx.QueryRow(ctx, `SELECT coalesce(nullif(trim(BOTH '-' FROM
		left(trim(BOTH '-' FROM regexp_replace(lower(f_unaccent($1)), '[^a-z0-9]+', '-', 'g')), 50)), ''), 'projeto')`, name).
		Scan(&base); err != nil {
		return Place{}, fmt.Errorf("gerar nome do projeto: %w", err)
	}
	slug, similar := base, ""
	for attempt := 2; ; attempt++ {
		var projectID string
		err := tx.QueryRow(ctx, `INSERT INTO projects (slug, display_name) VALUES ($1, $2)
			ON CONFLICT (slug) DO NOTHING RETURNING id::text`, slug, name).Scan(&projectID)
		if errors.Is(err, pgx.ErrNoRows) && attempt <= 200 {
			similar, slug = base, fmt.Sprintf("%s-%d", base, attempt)
			continue
		}
		if err != nil {
			return Place{}, fmt.Errorf("criar projeto: %w", err)
		}
		place, err := ensureModule(ctx, tx, projectID, name, gitRemote)
		if err != nil {
			return Place{}, err
		}
		place.Created, place.SimilarTo = true, similar
		return place, registerPath(ctx, tx, id.MachineID, root, place.ModuleID, "auto")
	}
}

func ensureModule(ctx context.Context, tx pgx.Tx, projectID, name, gitRemote string) (Place, error) {
	place, err := scanPlace(tx.QueryRow(ctx, `WITH pm AS (
		INSERT INTO project_modules (project_id, name, git_remote) VALUES ($1, $2, nullif($3, ''))
		ON CONFLICT (project_id, name) DO UPDATE SET git_remote = coalesce(project_modules.git_remote, excluded.git_remote)
		RETURNING id, project_id, name)
		SELECT `+placeColumns+` FROM pm JOIN projects p ON p.id = pm.project_id`, projectID, name, gitRemote))
	if err != nil {
		return Place{}, fmt.Errorf("registrar módulo: %w", err)
	}
	return place, nil
}

// registerPath preserva a ligação feita pelo usuário: uma âncora baixada junto com um repositório não a substitui.
func registerPath(ctx context.Context, tx pgx.Tx, machineID, root, moduleID, by string) error {
	_, err := tx.Exec(ctx, `INSERT INTO module_paths (machine_id, abs_path, module_id, linked_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (machine_id, abs_path) DO UPDATE SET module_id = excluded.module_id, linked_by = excluded.linked_by
		WHERE module_paths.linked_by <> 'user' OR excluded.linked_by = 'user'`, machineID, root, moduleID, by)
	if err != nil {
		return fmt.Errorf("registrar caminho: %w", err)
	}
	return nil
}

// lockMachine impede que duas sessões abertas juntas na mesma pasta nova criem dois projetos.
func lockMachine(ctx context.Context, tx pgx.Tx, machineID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, machineID); err != nil {
		return fmt.Errorf("travar máquina: %w", err)
	}
	return nil
}

func openSession(ctx context.Context, q querier, id Identity, nativeID string, place Place) (Session, error) {
	out := Session{Place: place}
	err := q.QueryRow(ctx, `INSERT INTO agent_sessions (ctx, token_id, project_id, module_id, agent, native_session_id)
		VALUES ($1, $2, $3, $4, $5::agent_kind, $6)
		ON CONFLICT (token_id, native_session_id, module_id) DO UPDATE SET last_seen_at = now() RETURNING ctx`,
		"cx_"+randomText(10), id.TokenID, place.ProjectID, place.ModuleID, id.Agent, nativeID).Scan(&out.Ctx)
	if err != nil {
		return Session{}, fmt.Errorf("abrir sessão: %w", err)
	}
	return out, nil
}
