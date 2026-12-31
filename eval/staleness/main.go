package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/brexcodelabs/chronomem/internal/llm"
)

type options struct {
	aiURL, aiBinary   string
	database          string
	upstream, keyFile string
	listen            string
	work, state, out  string
	directive         string
	budget            float64
	diagnose          bool
	phrases           int
	suite             string
	lexical           bool
}

func main() {
	var o options
	flag.StringVar(&o.aiURL, "ai-memory-url", "http://127.0.0.1:49374", "servidor do ai-memory")
	flag.StringVar(&o.aiBinary, "ai-memory-bin", "ai-memory", "cliente do ai-memory")
	flag.StringVar(&o.database, "database", os.Getenv("STALENESS_DATABASE_URL"), "banco vazio para o ChronoMem")
	flag.StringVar(&o.upstream, "api", "https://api.anthropic.com", "endereço da API do Claude")
	flag.StringVar(&o.keyFile, "key-file", os.Getenv("STALENESS_KEY_FILE"), "arquivo com a chave da API do Claude")
	flag.StringVar(&o.listen, "listen", "127.0.0.1:9911", "endereço local do medidor")
	flag.StringVar(&o.work, "work", "/work", "pasta dos projetos fictícios")
	flag.StringVar(&o.state, "state", "/state", "estado dos hooks do ChronoMem")
	flag.StringVar(&o.directive, "directive", "directive.md", "instrução que o ChronoMem instala no agente")
	flag.StringVar(&o.out, "out", "/out", "pasta do resultado")
	flag.Float64Var(&o.budget, "budget", 3, "teto de gasto em dólares")
	flag.BoolVar(&o.diagnose, "diagnose", false, "só extrai o primeiro turno de cada caso e mostra as recusas")
	flag.IntVar(&o.phrases, "frases", 0, "só extrai as frases ditadas, este número de vezes cada, e mostra as que não valeram na hora")
	flag.StringVar(&o.suite, "suite", "dificil", "conjunto de casos: regras ou dificil")
	flag.BoolVar(&o.lexical, "sem-semantica", false, "aceita o ai-memory sem a busca por significado")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	key, err := os.ReadFile(o.keyFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "chave da API:", err)
		os.Exit(1)
	}
	if err := run(ctx, o, strings.TrimSpace(string(key)), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
}

const (
	beforeReview = "antes_da_revisao" // logo depois da mudança, sem ninguém ter aberto o painel
	atEnd        = "no_fim"           // tudo revisado e com a distração já gravada
)

type result struct {
	Case    string   `json:"caso"`
	Kind    string   `json:"tipo"`
	System  string   `json:"sistema"`
	Moment  string   `json:"momento"`
	Outcome string   `json:"nota"`
	Answer  answer   `json:"resposta"`
	Tools   []string `json:"ferramentas"`
	Error   string   `json:"erro,omitempty"`
}

type report struct {
	StartedAt time.Time        `json:"inicio"`
	Seconds   float64          `json:"segundos"`
	Model     string           `json:"modelo"`
	Suite     string           `json:"conjunto"`
	AIStatus  string           `json:"estado_ai_memory"`
	Results   []result         `json:"respostas"`
	Spending  map[string]tally `json:"gasto"`
	Total     float64          `json:"total_usd"`
	LastError string           `json:"ultimo_erro_da_api,omitempty"`
	Review    reviewCount      `json:"revisao_chronomem"`
	Failed    int              `json:"episodios_com_falha"`
	Improved  map[string]int   `json:"melhoria_ai_memory"`
	Notes     map[string]int   `json:"notas_da_extracao"` // descartes e recusas, com a contagem
}

func folderName(project int) string { return fmt.Sprintf("projeto-%02d", project+1) }

func run(ctx context.Context, o options, key string, out io.Writer) (err error) {
	started := time.Now()
	set, err := loadSuite(o.suite)
	if err != nil {
		return err
	}
	cases := set.cases
	directive, err := os.ReadFile(o.directive)
	if err != nil {
		return fmt.Errorf("instrução do ChronoMem: %w", err)
	}
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	logFile, err := os.Create(filepath.Join(o.out, "execucao.log"))
	if err != nil {
		return err
	}
	defer logFile.Close()
	log := slog.New(slog.NewJSONHandler(logFile, nil))
	slog.SetDefault(log)

	meter := newMeter(o.upstream, key, o.budget)
	listener, err := net.Listen("tcp", o.listen)
	if err != nil {
		return fmt.Errorf("abrir o medidor: %w", err)
	}
	local := &http.Server{Handler: meter, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = local.Serve(listener) }()
	defer local.Close()
	base := "http://" + listener.Addr().String()

	if o.diagnose || o.phrases > 0 {
		api := llm.NewClaude("medidor")
		api.BaseURL = base + "/chronomem/v1"
		var err error
		if o.phrases > 0 {
			err = dictation(ctx, api, o.phrases, out)
		} else {
			err = diagnose(ctx, api, cases, out)
		}
		spending, total, _ := meter.snapshot()
		fmt.Fprintf(out, "%d chamadas, US$ %.4f\n", spending["chronomem"].Calls, total)
		return err
	}
	ours, err := openChronomem(ctx, o.database, base+"/chronomem/v1", o.state, string(directive), log)
	if err != nil {
		return err
	}
	defer ours.close()
	theirs, err := openAIMemory(ctx, o.aiURL, o.aiBinary, meter)
	if err != nil {
		return err
	}
	defer theirs.close()
	if !o.lexical {
		if err := theirs.requireEmbeddings(ctx); err != nil {
			return err
		}
		theirs.projects, theirs.semantic = set.projects, true
	}
	systems := []system{ours, theirs}

	rep := report{StartedAt: started, Model: model, Suite: o.suite}
	// O relatório sai mesmo se a execução parar no meio: o gasto já aconteceu.
	defer func() {
		rep.Seconds = time.Since(started).Seconds()
		rep.Spending, rep.Total, rep.LastError = meter.snapshot()
		rep.Review, rep.Improved = ours.review, theirs.improved
		err = errors.Join(err, save(filepath.Join(o.out, "resultado.json"), rep))
		summarize(out, rep)
	}()

	rounds := 0
	everything := set.all()
	for _, c := range everything {
		rounds = max(rounds, c.start+len(c.Turns))
	}
	for round := range rounds {
		fmt.Fprintf(out, "Rodada %d de %d: gravando os turnos\n", round+1, rounds)
		if err := playRound(ctx, o.work, set.projects, everything, round, systems); err != nil {
			return err
		}
		for _, s := range systems {
			if err := s.settle(ctx); err != nil {
				return err
			}
		}
		var changed []*testCase
		for _, c := range cases {
			if c.ChangedAt == round {
				changed = append(changed, c)
			}
		}
		if err := askAll(ctx, o.work, base, changed, systems, beforeReview, &rep); err != nil {
			return err
		}
		if err := ours.reviewAll(ctx, everything, round); err != nil {
			return err
		}
	}
	q, err := ours.store.QueueStatus(ctx)
	if err != nil {
		return err
	}
	rep.Failed = len(q.Failed)
	if ours.review.Auto, err = ours.dictated(ctx); err != nil {
		return err
	}
	if rep.Notes, err = ours.notes(ctx); err != nil {
		return err
	}
	if rep.AIStatus, err = theirs.status(ctx); err != nil {
		return err
	}
	return askAll(ctx, o.work, base, cases, systems, atEnd, &rep)
}

// turnsPerSession divide a rodada em sessões. O ai-memory resume uma sessão por página, e uma sessão longa demais o prejudicaria.
const turnsPerSession = 10

// playRound grava, em cada projeto, o turno desta rodada de cada caso.
func playRound(ctx context.Context, work string, projects int, cases []*testCase, round int, systems []system) error {
	for p := range projects {
		cwd := filepath.Join(work, folderName(p))
		if err := os.MkdirAll(filepath.Join(cwd, "src"), 0o755); err != nil {
			return err
		}
		var steps []play
		for i, c := range cases {
			if n, ok := c.at(round); ok && c.project == p {
				steps = append(steps, play{id: fmt.Sprintf("r%d-c%d", round, i), cwd: cwd, turn: c.Turns[n], past: c.Turns[:n]})
			}
		}
		for part := range slices.Chunk(steps, turnsPerSession) {
			if err := playSession(ctx, p, cwd, part, systems); err != nil {
				return err
			}
		}
	}
	return nil
}

func playSession(ctx context.Context, project int, cwd string, steps []play, systems []system) error {
	session := sessionID()
	for _, s := range systems {
		if _, err := s.begin(ctx, project, session, cwd); err != nil {
			return err
		}
	}
	for _, step := range steps {
		step.session = session
		file := filepath.Join(cwd, step.turn.Path)
		content, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var after string
		step.old, after = step.edit(string(content))
		for _, s := range systems {
			if err := s.before(ctx, project, step); err != nil {
				return err
			}
		}
		if err := os.WriteFile(file, []byte(after), 0o644); err != nil {
			return err
		}
		for _, s := range systems {
			if err := s.after(ctx, project, step); err != nil {
				return err
			}
		}
	}
	for _, s := range systems {
		if err := s.end(ctx, project, session, cwd); err != nil {
			return err
		}
	}
	return nil
}

// askAll pergunta cada caso em uma conversa nova, com o contexto que o sistema injeta no início da sessão.
func askAll(ctx context.Context, work, base string, cases []*testCase, systems []system, moment string, rep *report) error {
	if len(cases) == 0 {
		return nil
	}
	contexts := map[string]string{}
	for _, s := range systems {
		for _, c := range cases {
			id := s.name() + folderName(c.project)
			if _, ok := contexts[id]; ok {
				continue
			}
			text, err := s.begin(ctx, c.project, sessionID(), filepath.Join(work, folderName(c.project)))
			if err != nil {
				return err
			}
			contexts[id] = text
		}
	}
	results := make([]result, len(cases)*len(systems))
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, c := range cases {
		for j, s := range systems {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				r := result{Case: c.ID, Kind: c.Kind, System: s.name(), Moment: moment, Outcome: failed}
				a := asker{base + "/pergunta-" + s.name() + "/v1", &http.Client{Timeout: 4 * time.Minute}}
				got, tools, err := a.ask(ctx, s.memory(c.project), contexts[s.name()+folderName(c.project)], c.Question)
				r.Answer, r.Tools = got, tools
				if err != nil {
					r.Error = err.Error()
				} else {
					r.Outcome = c.score(got)
				}
				results[i*len(systems)+j] = r
			})
		}
	}
	wg.Wait()
	rep.Results = append(rep.Results, results...)
	return ctx.Err()
}

func save(file string, rep report) error {
	body, err := json.MarshalIndent(rep, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(body, '\n'), 0o644)
}

func summarize(out io.Writer, rep report) {
	outcomes := []string{right, obsolete, informed, unsure, other, ambiguous, failed}
	count := map[string]int{}
	groups := map[string]bool{}
	for _, r := range rep.Results {
		for _, group := range []string{r.Moment + " | " + r.System, r.Moment + " | " + r.System + " | " + r.Kind} {
			count[group+r.Outcome]++
			groups[group] = true
		}
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	fmt.Fprintf(out, "\n%-58s %s\n", "momento | sistema | tipo", strings.Join(outcomes, " "))
	for _, g := range names {
		fmt.Fprintf(out, "%-58s", g)
		for _, o := range outcomes {
			fmt.Fprintf(out, " %*d", len(o), count[g+o])
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "\nRevisão no ChronoMem: %+v; episódios com falha: %d\nMelhoria automática no ai-memory: %v\n", rep.Review, rep.Failed, rep.Improved)
	for name, t := range rep.Spending {
		fmt.Fprintf(out, "%-22s %4d chamadas, %2d erros, %+v, US$ %.4f\n", name, t.Calls, t.Errors, t.Usage, t.Cost)
	}
	fmt.Fprintf(out, "Total: US$ %.4f em %.0f s\n", rep.Total, rep.Seconds)
	if rep.LastError != "" {
		fmt.Fprintln(out, "Último erro da API:", rep.LastError)
	}
}
