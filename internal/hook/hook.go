// Package hook é chamado pelos agentes a cada evento. Uma falha aqui nunca interrompe o agente: vai para o log local.
package hook

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/noise"
	"github.com/brexcodelabs/chronomem/internal/project"
	"github.com/brexcodelabs/chronomem/internal/scrub"
	"github.com/brexcodelabs/chronomem/internal/snapshot"
	"github.com/brexcodelabs/chronomem/internal/spool"
)

const (
	networkBudget = 800 * time.Millisecond  // atraso máximo quando o servidor está fora
	sendBudget    = 3500 * time.Millisecond // com o servidor alcançado; o agente encerra flush aos 5 s e turn-end aos 10 s
	warmBudget    = time.Second
	promptBudget  = 1800 * time.Millisecond
	endBudget     = 6 * time.Second
	cutBudget     = 1200 * time.Millisecond // o Codex encerra a interrupção e o fim de sessão aos 3 s
	lastBudget    = 2300 * time.Millisecond
	startTotal    = 2500 * time.Millisecond // o agente encerra session-start e prompt aos 3 s

	maxIntent  = 20 << 10
	maxFinal   = 4 << 10
	maxDiff    = 60 << 10
	maxStats   = 200
	pastedSize = 2000 // acima disto o pedido quase sempre traz texto colado, que vale menos como evidência

	abandoned = 12 * time.Hour
	maxLog    = 1 << 20
)

type Runner struct {
	dir     string
	creds   client.Credentials
	content *snapshot.Store
	spool   *spool.Spool
	log     *slog.Logger
	now     func() time.Time
}

// StateDir segue a convenção XDG nos três sistemas.
func StateDir(getenv func(string) string) (string, error) {
	base := getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("localizar pasta pessoal: %w", err)
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "chronomem"), nil
}

func newRunner(dir string, creds client.Credentials, log *slog.Logger) *Runner {
	return &Runner{dir: dir, creds: creds, content: snapshot.NewStore(filepath.Join(dir, "blobs")),
		spool: spool.New(filepath.Join(dir, "spool")), log: log, now: time.Now}
}

// Run atende um evento. Só devolve erro para uso errado do comando; o resto é registrado e o agente segue.
func Run(ctx context.Context, agent, kind string, getenv func(string) string, in io.Reader, out io.Writer) error {
	if _, ok := client.Agents[agent]; !ok {
		return fmt.Errorf("agente desconhecido %q", agent)
	}
	handlers := map[string]func(*Runner, context.Context, string, Event) (string, error){
		"session-start": (*Runner).sessionStart, "prompt": (*Runner).prompt, "turn-end": (*Runner).turnEnd, "flush": (*Runner).flushOnly,
		"turn-cut": (*Runner).turnCut, "session-end": (*Runner).sessionEnd, "subagent-start": (*Runner).subagentStart}
	handle, ok := handlers[kind]
	if !ok {
		return fmt.Errorf("evento desconhecido %q", kind)
	}
	dir, err := StateDir(getenv)
	if err != nil {
		return err
	}
	log, closeLog := openLog(dir)
	defer closeLog()
	start := time.Now()
	text, err := func() (text string, err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("pânico: %v", r)
			}
		}()
		path, err := client.CredentialsPath(getenv)
		if err != nil {
			return "", err
		}
		creds, err := client.Load(path)
		if err != nil {
			return "", err
		}
		ev, err := parseEvent(agent, kind, in)
		if err != nil {
			return "", err
		}
		if ev.Internal {
			return "", nil
		}
		if ev.Subagent {
			if kind != "session-start" {
				return "", nil
			}
			handle = (*Runner).subagentStart
		}
		return handle(newRunner(dir, creds, log), ctx, agent, ev)
	}()
	ms := time.Since(start).Milliseconds()
	if err != nil {
		log.Error("hook", "agente", agent, "evento", kind, "ms", ms, "erro", err)
	} else {
		log.Info("hook", "agente", agent, "evento", kind, "ms", ms)
	}
	return writeOutput(out, agent, kind, text)
}

func openLog(dir string) (*slog.Logger, func()) {
	file := filepath.Join(dir, "hook.log")
	if info, err := os.Stat(file); err == nil && info.Size() > maxLog {
		_ = os.Rename(file, file+".1")
	}
	if err := os.MkdirAll(dir, 0o700); err == nil {
		if f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			return slog.New(slog.NewJSONHandler(f, nil)), func() { _ = f.Close() }
		}
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil)), func() {}
}

// Turn é o turno aberto de uma sessão. O pedido já está mascarado quando chega ao disco.
type Turn struct {
	Agent     string        `json:"agent"`
	Session   string        `json:"session"`
	ID        string        `json:"id"`
	Seq       int           `json:"seq"` // cresce quando o mesmo turno termina mais de uma vez
	Prompt    string        `json:"prompt"`
	Pasted    bool          `json:"pasted"`
	StartedAt time.Time     `json:"started_at"`
	Folder    client.Folder `json:"folder"`
	Root      string        `json:"root"`
	Closed    bool          `json:"closed"`
	Final     string        `json:"final"` // hash da última resposta enviada
	Waiting   bool          `json:"waiting,omitempty"`
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (r *Runner) turnFile(agent, session, suffix string) string {
	return filepath.Join(r.dir, "turns", hash(agent, session)[:32]+suffix)
}

func (r *Runner) indexFile(agent, root string) string {
	return filepath.Join(r.dir, "index", hash(agent, root)[:32]+".json")
}

func (r *Runner) latestFile(root string) string {
	return filepath.Join(r.dir, "roots", hash(root)[:32]+".gz")
}

func readJSON[T any](file string) (*T, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	return &out, nil
}

func writeJSON[T any](file string, value T) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return snapshot.WriteFile(file, body, true)
}

func (r *Runner) saveTurn(t *Turn) error {
	return writeJSON(r.turnFile(t.Agent, t.Session, ".json"), t)
}

func (r *Runner) api(agent string) (*client.API, error) {
	token, err := r.creds.Token(agent)
	if err != nil {
		return nil, err
	}
	return client.NewAPI(r.creds.URL, token), nil
}

// locate acha a pasta do projeto só com o que está nesta máquina: um caminho vindo do servidor poderia mandar
// o cliente ler e enviar outra pasta.
func (r *Runner) locate(ctx context.Context, cwd string) (client.Folder, string, error) {
	folder, err := client.Inspect(ctx, cwd)
	if err != nil {
		return folder, "", err
	}
	root := folder.Root()
	if folder.Anchor == nil && folder.GitRoot == "" {
		known, err := readJSON[[]string](filepath.Join(r.dir, "roots.json"))
		if err != nil {
			return folder, "", err
		}
		if known != nil {
			for _, k := range *known {
				if k == root || strings.HasPrefix(root, k+string(filepath.Separator)) {
					root = k
					break // a lista está da mais curta para a mais longa: vale a pasta mais alta já usada
				}
			}
		}
	}
	// Só a âncora vence a ligação feita de propósito: uma parte ligada de um repositório maior não lê o resto dele.
	if folder.Anchor == nil {
		linked, err := readJSON[[]string](r.linksFile())
		if err != nil {
			return folder, "", err
		}
		if linked != nil {
			for _, k := range *linked {
				if len(k) > len(root) && (k == folder.Cwd || strings.HasPrefix(folder.Cwd, k+string(filepath.Separator))) {
					root = k
				}
			}
		}
	}
	clean, err := project.CleanPath(root)
	if err == nil {
		err = project.Registrable(clean)
	}
	if home, homeErr := os.UserHomeDir(); err == nil && homeErr == nil && root == home {
		err = errors.New("a pasta pessoal não pode virar projeto")
	}
	return folder, root, err
}

func (r *Runner) linksFile() string { return filepath.Join(r.dir, "links.json") }

func (r *Runner) rememberRoot(root string) error {
	return addPath(filepath.Join(r.dir, "roots.json"), root)
}

func addPath(file, root string) error {
	known, err := readJSON[[]string](file)
	if err != nil {
		return err
	}
	if known == nil {
		known = &[]string{}
	}
	if slices.Contains(*known, root) {
		return nil
	}
	list := append(*known, root)
	slices.SortFunc(list, func(a, b string) int { return len(a) - len(b) })
	return writeJSON(file, list)
}

func (r *Runner) scan(ctx context.Context, root string, budget time.Duration) (*snapshot.Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	m, err := r.content.Scan(ctx, root, snapshot.Load(r.latestFile(root)))
	if err != nil {
		return nil, err
	}
	return m, m.Save(r.latestFile(root))
}

type cachedIndex struct {
	Place   client.Place `json:"place"`
	SavedAt time.Time    `json:"saved_at"`
}

func (r *Runner) sessionStart(ctx context.Context, agent string, ev Event) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, startTotal)
	defer cancel()
	folder, root, err := r.locate(ctx, ev.Cwd)
	if err != nil {
		return "", err
	}
	renameErr := r.followRename(ctx, agent, folder, root)
	problems := []error{renameErr}
	text, place, reached, err := r.loadIndex(ctx, agent, ev.Session, folder, root)
	problems = append(problems, err)
	// Compactação acontece no meio de um turno: ele continua aberto.
	if ev.Source != "compact" {
		problems = append(problems, r.closeOrphans(ctx, agent, ev.Session))
	}
	if text != "" {
		if renameErr == nil { // com erro, a pasta segue desconhecida e a próxima sessão tenta de novo
			problems = append(problems, r.rememberRoot(root))
		}
		now, err := r.scan(ctx, root, warmBudget)
		problems = append(problems, err)
		if err == nil && reached {
			changed, err := r.checkAnchors(ctx, agent, root, place, now)
			problems = append(problems, err)
			if changed {
				// O alerta precisa aparecer nesta sessão, não na próxima.
				if again, _, _, err := r.loadIndex(ctx, agent, ev.Session, folder, root); err == nil {
					text = again
				}
			}
		}
		problems = append(problems, r.collect())
	}
	if reached {
		_, err := r.flush(ctx, networkBudget)
		problems = append(problems, err)
	}
	return text, errors.Join(problems...)
}

// loadIndex busca o índice ou usa a cópia em disco. A cópia é por agente porque o ctx pertence ao token.
func (r *Runner) loadIndex(ctx context.Context, agent, session string, folder client.Folder, root string) (text string, place client.Place, reached bool, err error) {
	file := r.indexFile(agent, root)
	cache, err := readJSON[cachedIndex](file)
	if err != nil {
		cache = nil // cópia corrompida: busca de novo
	}
	api, err := r.api(agent)
	if err != nil {
		return "", place, false, err
	}
	var known *client.Known
	if cache != nil && cache.Place.Index != nil {
		known = &client.Known{Epoch: cache.Place.Epoch, ProjectID: cache.Place.ProjectID, ModuleID: cache.Place.ModuleID, CopiedAt: cache.SavedAt}
	}
	netCtx, cancel := context.WithTimeout(ctx, networkBudget)
	defer cancel()
	place, err = api.StartSession(netCtx, session, folder, known)
	var status *client.StatusError
	if errors.As(err, &status) && status.Status == http.StatusUnprocessableEntity {
		return "", place, true, err // a pasta não pode ser projeto; não é queda
	}
	if err != nil {
		if known == nil {
			return unavailable, place, false, err
		}
		return renderIndex(cache.Place, *cache.Place.Index, cache.SavedAt), place, false, err
	}
	if place.Index == nil && known != nil {
		place.Index, place.Anchors = cache.Place.Index, cache.Place.Anchors
	}
	if place.Index == nil {
		return unavailable, place, true, errors.New("o servidor não enviou o índice")
	}
	return renderIndex(place, *place.Index, time.Time{}), place, true, writeJSON(file, cachedIndex{place, r.now()})
}

func (r *Runner) prompt(ctx context.Context, agent string, ev Event) (string, error) {
	if ev.Prompt == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, startTotal)
	defer cancel()
	var problems []error
	open, err := readJSON[Turn](r.turnFile(agent, ev.Session, ".json"))
	problems = append(problems, err)
	text, _ := scrub.Text(cutText(ev.Prompt, maxIntent))
	if open != nil {
		same := ev.TurnID != "" && open.ID == ev.TurnID
		if agent == "antigravity" {
			// PreInvocation dispara a cada chamada ao modelo com o mesmo pedido, e a contagem volta a zero depois de uma espera.
			same = open.Prompt == text && (!open.Closed || ev.Invocation > 0 || open.Waiting)
		}
		if same {
			if open.Closed || strings.Contains(open.Prompt, text) {
				return "", errors.Join(problems...)
			}
			// O Codex aceita texto novo dentro do mesmo turno.
			open.Prompt = cutText(open.Prompt+"\n\n"+text, maxIntent)
			return "", errors.Join(append(problems, r.saveTurn(open))...)
		}
		if !open.Closed {
			problems = append(problems, r.finish(ctx, open, "", true))
		}
	}
	folder, root, err := r.locate(ctx, ev.Cwd)
	if err != nil {
		return "", errors.Join(append(problems, err)...)
	}
	turn := &Turn{Agent: agent, Session: ev.Session, ID: ev.TurnID, Prompt: text, Pasted: looksPasted(ev.Prompt),
		StartedAt: r.now(), Folder: folder, Root: root}
	if turn.ID == "" {
		turn.ID = rand.Text()
	}
	// O estado do turno anterior não pode servir de base para este se a leitura abaixo falhar.
	base := r.turnFile(agent, ev.Session, ".base.gz")
	for _, stale := range []string{base, r.turnFile(agent, ev.Session, ".mixed")} {
		if err := os.Remove(stale); err != nil && !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, err)
		}
	}
	// O pedido vai para o disco antes de qualquer trabalho demorado.
	if err := r.saveTurn(turn); err != nil {
		return "", errors.Join(append(problems, err)...)
	}
	problems = append(problems, r.markOverlap(turn))
	before, err := r.scan(ctx, root, promptBudget)
	if err == nil {
		err = before.Save(base)
	}
	return "", errors.Join(append(problems, err)...)
}

func looksPasted(prompt string) bool {
	return len(prompt) > pastedSize || strings.Contains(prompt, "<pasted_content")
}

// markOverlap marca os turnos que correm juntos na mesma pasta. A marca é um arquivo à parte para um processo
// não sobrescrever o turno do outro.
func (r *Runner) markOverlap(turn *Turn) error {
	turns, err := r.turns()
	if err != nil {
		return err
	}
	for _, other := range turns {
		if other.Closed || (other.Agent == turn.Agent && other.Session == turn.Session) ||
			r.now().Sub(other.StartedAt) > abandoned || !overlaps(other.Root, turn.Root) {
			continue
		}
		for _, t := range []*Turn{turn, other} {
			if err := snapshot.WriteFile(r.turnFile(t.Agent, t.Session, ".mixed"), nil, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func overlaps(a, b string) bool {
	sep := string(filepath.Separator)
	return a == b || strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

func (r *Runner) turns() ([]*Turn, error) {
	files, err := filepath.Glob(filepath.Join(r.dir, "turns", "*.json"))
	if err != nil {
		return nil, err
	}
	var out []*Turn
	for _, file := range files {
		if t, err := readJSON[Turn](file); err == nil && t != nil {
			out = append(out, t)
		}
	}
	return out, nil
}

// closeOrphans fecha turnos sem aviso de fim: os desta sessão e os que ninguém toca há muito tempo.
func (r *Runner) closeOrphans(ctx context.Context, agent, session string) error {
	turns, err := r.turns()
	if err != nil {
		return err
	}
	var problems []error
	for _, t := range turns {
		mine := t.Agent == agent && t.Session == session
		if !t.Closed && (mine || r.now().Sub(t.StartedAt) > abandoned) {
			problems = append(problems, r.finish(ctx, t, "", true))
		}
	}
	return errors.Join(problems...)
}

func (r *Runner) turnEnd(ctx context.Context, agent string, ev Event) (string, error) {
	turn, err := readJSON[Turn](r.turnFile(agent, ev.Session, ".json"))
	if err != nil {
		return "", err
	}
	if turn == nil && ev.Ephemeral {
		return "", nil // fim de um pedido interno: este evento não traz o texto que o identificaria
	}
	if turn == nil {
		return "", errors.New("fim de turno sem pedido registrado; o hook de pedido está instalado?")
	}
	waited := turn.Waiting
	turn.Waiting = ev.Waiting
	err = r.finish(ctx, turn, ev.Final, false)
	if waited != turn.Waiting {
		err = errors.Join(err, r.saveTurn(turn)) // finish não grava um aviso de fim repetido
	}
	_, flushErr := r.flush(ctx, sendBudget)
	return "", errors.Join(err, flushErr)
}

// turnCut fecha o turno que o usuário interrompeu ou que caiu por erro da API. Se a pasta não couber no prazo, o turno fica
// aberto e o próximo pedido o fecha, como antes. O texto que vem no evento é do erro, não do agente, e por isso não é usado.
func (r *Runner) turnCut(ctx context.Context, agent string, ev Event) (string, error) {
	turn, err := readJSON[Turn](r.turnFile(agent, ev.Session, ".json"))
	if err != nil || turn == nil || turn.Closed {
		return "", err
	}
	now, err := r.scan(ctx, turn.Root, cutBudget)
	if err != nil || now.Partial {
		return "", err
	}
	if err := r.finish(ctx, turn, "", false); err != nil {
		return "", err
	}
	_, err = r.flush(ctx, networkBudget)
	return "", err
}

func (r *Runner) sessionEnd(ctx context.Context, _ string, _ Event) (string, error) {
	_, err := r.flush(ctx, lastBudget)
	return "", err
}

// subagentStart entrega as regras ao subagente, que não recebe o contexto da sessão. Usa a cópia em disco, sem rede.
func (r *Runner) subagentStart(ctx context.Context, agent string, ev Event) (string, error) {
	_, root, err := r.locate(ctx, ev.Cwd)
	if err != nil {
		return "", err
	}
	cache, err := readJSON[cachedIndex](r.indexFile(agent, root))
	if err != nil || cache == nil || cache.Place.Index == nil {
		return "", err
	}
	index := *cache.Place.Index
	if len(index.Rules)+len(index.Proposals)+len(index.Alerts) == 0 {
		return "", nil
	}
	index.Omitted += len(index.Items)
	index.Items = nil
	return renderIndex(cache.Place, index, time.Time{}), nil
}

func (r *Runner) flushOnly(ctx context.Context, _ string, _ Event) (string, error) {
	_, err := r.flush(ctx, sendBudget)
	return "", err
}

// flush espera pouco para alcançar o servidor e mais para enviar: um diff grande em rede lenta não cabe no prazo de uma queda.
func (r *Runner) flush(ctx context.Context, budget time.Duration) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return r.spool.Flush(ctx, func(agent string) (*client.API, error) {
		api, err := r.api(agent)
		if err != nil {
			return nil, err
		}
		api.Reach = networkBudget
		return api, nil
	})
}

// finish monta o episódio, guarda no spool e só então marca o turno como fechado. Se a máquina cair no meio,
// o turno é fechado de novo com a mesma chave e o servidor descarta a repetição.
func (r *Runner) finish(ctx context.Context, turn *Turn, final string, orphan bool) error {
	base := r.turnFile(turn.Agent, turn.Session, ".base.gz")
	before := snapshot.Load(base)
	final, _ = scrub.Text(cutText(final, maxFinal))
	stat := client.DiffStat{Orphan: orphan}
	var changes []snapshot.Change
	after, scanErr := r.scan(ctx, turn.Root, endBudget)
	switch {
	case scanErr != nil:
		stat.Unscanned = "a pasta não pôde ser lida"
	case before == nil:
		stat.Unscanned = "sem o estado do início do turno"
	default:
		changes = r.content.Diff(before, after)
		if after.Partial {
			stat.Unscanned = "leitura incompleta"
		}
	}
	finalHash := hash(final)
	if turn.Closed && len(changes) == 0 && turn.Final == finalHash {
		return scanErr // aviso de fim repetido
	}
	episode := buildEpisode(turn, changes, stat)
	episode.AssistantFinal = final
	episode.OccurredAt = r.now().UTC()
	if orphan {
		episode.OccurredAt = turn.StartedAt.UTC() // fechado horas depois, o pedido velho passaria na frente de um mais novo
	}
	if _, err := os.Stat(r.turnFile(turn.Agent, turn.Session, ".mixed")); err == nil || orphan {
		episode.Attribution = "mixed" // outro agente, ou o próprio usuário depois da interrupção, pode ter mexido
	}
	if err := r.spool.Add(spool.Entry{Agent: turn.Agent, NativeSession: turn.Session, Folder: turn.Folder, Episode: episode}); err != nil {
		return errors.Join(scanErr, err)
	}
	var saveErr error
	if after != nil {
		saveErr = after.Save(base)
	}
	turn.Closed, turn.Final, turn.Seq = true, finalHash, turn.Seq+1
	return errors.Join(scanErr, saveErr, r.saveTurn(turn))
}

func buildEpisode(turn *Turn, changes []snapshot.Change, stat client.DiffStat) client.Episode {
	files := make([]noise.FileChange, 0, len(changes))
	for _, c := range changes {
		files = append(files, noise.FileChange{Path: c.Path, Removed: c.Removed, Added: c.Added,
			Unread: !c.Known, Binary: c.Binary})
	}
	verdict := noise.Classify(turn.Prompt, files)
	if stat.Unscanned != "" {
		verdict.Noise = false // sem ver tudo, não dá para afirmar que nada mudou
	}
	for _, c := range changes {
		if !c.Known && !c.Binary && stat.Unscanned == "" && slices.Contains(verdict.Kept, c.Path) {
			stat.Unscanned = "um arquivo grande demais mudou"
		}
	}
	var diff strings.Builder
	stat.Files = []client.FileStat{}
	for _, c := range changes {
		include := false
		if !verdict.Noise && c.Diff != "" && slices.Contains(verdict.Kept, c.Path) {
			text, _ := scrub.Text(c.Diff)
			room := maxDiff - diff.Len()
			if include = len(text) <= room; !include {
				stat.Truncated = true
				// Um arquivo só, maior que o limite, entra cortado em linha inteira; os seguintes ficam só na estatística.
				if diff.Len() == 0 {
					text = text[:strings.LastIndexByte(text[:room], '\n')+1]
					include = text != ""
				}
			}
			if include {
				diff.WriteString(text)
			}
		}
		if len(stat.Files) == maxStats {
			stat.Omitted++
			continue
		}
		stat.Files = append(stat.Files, client.FileStat{Path: c.Path, From: c.From, Status: c.Status,
			Added: len(c.Added), Removed: len(c.Removed), Diff: include})
	}
	episode := client.Episode{IdempotencyKey: hash(turn.Agent, turn.Session, turn.ID, fmt.Sprint(turn.Seq)),
		UserIntent: turn.Prompt, IntentPasted: turn.Pasted, Diff: diff.String(), DiffStat: stat, Attribution: "agent"}
	if verdict.Noise {
		episode.NoiseReason = verdict.Reason
	}
	return episode
}

// cutText corta sem partir um caractere ao meio.
func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// collect limpa, uma vez por dia, turnos antigos e conteúdo sem uso.
func (r *Runner) collect() error {
	marker := filepath.Join(r.dir, "collected")
	if info, err := os.Stat(marker); err == nil && r.now().Sub(info.ModTime()) < 24*time.Hour {
		return nil
	}
	turns, err := r.turns()
	if err != nil {
		return err
	}
	for _, t := range turns {
		if t.Closed && r.now().Sub(t.StartedAt) > 7*24*time.Hour {
			for _, suffix := range []string{".json", ".base.gz", ".mixed"} {
				if err := os.Remove(r.turnFile(t.Agent, t.Session, suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
	}
	var keep []*snapshot.Manifest
	for _, pattern := range []string{"turns/*.base.gz", "roots/*.gz", "anchors/*.gz"} {
		files, err := filepath.Glob(filepath.Join(r.dir, filepath.FromSlash(pattern)))
		if err != nil {
			return err
		}
		for _, file := range files {
			if m := snapshot.Load(file); m != nil {
				keep = append(keep, m)
			}
		}
	}
	if err := r.content.Collect(keep, r.now()); err != nil {
		return err
	}
	return snapshot.WriteFile(marker, nil, false)
}

// Status e Replay atendem ao comando chronomem spool.
func Status(getenv func(string) string) (spool.Status, error) {
	dir, err := StateDir(getenv)
	if err != nil {
		return spool.Status{}, err
	}
	return spool.New(filepath.Join(dir, "spool")).Status()
}

// Replay devolve à fila o que já saiu e envia o que o limite do servidor deixar.
func Replay(ctx context.Context, getenv func(string) string, creds client.Credentials) (requeued, sent int, err error) {
	dir, err := StateDir(getenv)
	if err != nil {
		return 0, 0, err
	}
	r := newRunner(dir, creds, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if requeued, err = r.spool.Replay(); err != nil {
		return requeued, 0, err
	}
	sent, err = r.spool.Flush(ctx, r.api)
	return requeued, sent, err
}

// Prepare faz a primeira leitura da pasta sem prazo, para o primeiro turno já ter com o que comparar.
// linked diz que o usuário escolheu esta pasta, que vale mesmo dentro de um repositório maior.
func Prepare(ctx context.Context, getenv func(string) string, root string, linked bool) error {
	dir, err := StateDir(getenv)
	if err != nil {
		return err
	}
	r := newRunner(dir, client.Credentials{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := r.rememberRoot(root); err != nil {
		return err
	}
	if linked {
		if err := addPath(r.linksFile(), root); err != nil {
			return err
		}
	}
	_, err = r.scan(ctx, root, 5*time.Minute)
	return err
}
