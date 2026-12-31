package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/brexcodelabs/chronomem/internal/anchor"
	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/scrub"
	"github.com/brexcodelabs/chronomem/internal/snapshot"
)

const (
	renameMinFiles = 3    // pasta quase vazia não prova que é a mesma
	renameShare    = 0.90 // fração dos arquivos que precisa estar igual, com a mesma data
)

// sighting é o que esta máquina sabe de uma âncora. Seen falso: ela nunca viu o trecho aqui, então não pode dizer que ele sumiu.
type sighting struct {
	State   anchor.State `json:"state"`
	Path    string       `json:"path"`
	Snippet string       `json:"snippet,omitempty"`
	Hash    string       `json:"hash,omitempty"` // conteúdo do arquivo na última conferência
	Seen    bool         `json:"seen"`
	Edge    *string      `json:"edge,omitempty"`
}

// checkAnchors confere os trechos vigiados pelos arquivos que mudaram desde a última vez e avisa o servidor só do que mudou nesta
// máquina. Devolve true quando o índice do servidor ficou diferente.
func (r *Runner) checkAnchors(ctx context.Context, agent, root string, place client.Place, now *snapshot.Manifest) (bool, error) {
	if len(place.Anchors) == 0 || now.Partial {
		return false, nil // sem ler tudo, um arquivo que mudou de lugar pareceria apagado
	}
	base := filepath.Join(r.dir, "anchors", hash(root)[:32])
	saved, err := readJSON[map[string]sighting](base + ".json")
	if err != nil || saved == nil {
		saved = &map[string]sighting{} // perdido ou corrompido: vale como primeira conferência
	}
	before := snapshot.Load(base + ".gz")
	if before == nil {
		before = &snapshot.Manifest{}
	}
	files := &fileSet{store: r.content, parsed: map[string]*anchor.File{}}
	next := make(map[string]sighting, len(place.Anchors))
	var reports []client.AnchorReport
	for _, w := range place.Anchors {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("conferir âncoras: %w", err) // nada foi salvo: a próxima sessão repete
		}
		old, known := (*saved)[w.ID]
		if !known {
			old = sighting{State: w.State, Path: w.Path, Seen: w.Mine}
		}
		current, err := files.locate(ctx, w, old, known, before, now)
		if err != nil {
			return false, err
		}
		found := current.State == anchor.OK || current.State == anchor.Moved
		wasFound := old.State == anchor.OK || old.State == anchor.Moved
		differs := current.State != old.State && (!found || !wasFound) || current.Path != old.Path || current.Snippet != old.Snippet
		if old.Seen && differs {
			reports = append(reports, client.AnchorReport{ID: w.ID, State: current.State, Path: current.Path, Snippet: current.Snippet})
		}
		current.Seen = old.Seen || found
		next[w.ID] = current
	}
	if len(reports) > 0 {
		api, err := r.api(agent)
		if err != nil {
			return false, err
		}
		netCtx, cancel := context.WithTimeout(ctx, networkBudget)
		defer cancel()
		if err := api.ReportAnchors(netCtx, place.Ctx, reports); err != nil {
			return false, fmt.Errorf("avisar âncoras: %w", err)
		}
	}
	return len(reports) > 0, errors.Join(writeJSON(base+".json", next), now.Save(base+".gz"))
}

type fileSet struct {
	store  *snapshot.Store
	parsed map[string]*anchor.File // por hash
	others map[string]anchor.Candidate
	all    map[string]anchor.Candidate
}

func (f *fileSet) file(m *snapshot.Manifest, path string) *anchor.File {
	e, ok := m.Files[path]
	if !ok || !e.Text {
		return nil
	}
	if done, ok := f.parsed[e.Hash]; ok {
		return done
	}
	var out *anchor.File
	if text, ok := f.store.Text(e); ok {
		out = anchor.Parse(text)
	}
	f.parsed[e.Hash] = out
	return out
}

func (f *fileSet) locate(ctx context.Context, w client.WatchedAnchor, old sighting, known bool, before, now *snapshot.Manifest) (sighting, error) {
	hash := now.Files[old.Path].Hash
	found := old.State == anchor.OK || old.State == anchor.Moved
	if known && found && hash != "" && hash == old.Hash {
		return old, nil
	}
	a := anchor.New(old.Path, w.Snippet)
	own := f.file(now, old.Path)
	if _, exists := now.Files[old.Path]; exists && own == nil {
		return old, nil // binário, grande demais ou fora do disco: não dá para afirmar nada
	}
	a.Edge = old.Edge
	var others map[string]anchor.Candidate
	if own == nil || !own.Contains(a) { // ler os outros arquivos só quando faz falta
		var err error
		if others, err = f.candidates(ctx, known, before, now); err != nil {
			return sighting{}, err
		}
	}
	match := anchor.Locate(a, own, others)
	out := sighting{State: match.State, Path: match.Path, Hash: now.Files[match.Path].Hash, Edge: old.Edge}
	if match.State == anchor.Moved || (match.State == anchor.OK && old.Edge == nil) {
		edge := f.file(now, match.Path).Edge(a)
		out.Edge = &edge
	}
	if match.State == anchor.Changed {
		text, _ := f.store.Text(now.Files[match.Path])
		clean, _ := scrub.Text(text) // o trecho vai para o servidor
		out.Snippet = clip(anchor.Parse(clean).Region(a), anchor.MaxSnippet)
		if strings.Contains(out.Snippet, "[ REDACTED") || strings.Contains(out.Snippet, "[REDACTED") {
			// Aceito como referência nova, o trecho mascarado nunca mais bateria com o arquivo.
			out.Snippet = ""
		}
	}
	return out, nil
}

// candidates devolve os arquivos novos ou alterados. Para uma âncora que a máquina nunca conferiu não há "antes", e valem todos.
func (f *fileSet) candidates(ctx context.Context, known bool, before, now *snapshot.Manifest) (map[string]anchor.Candidate, error) {
	target := &f.others
	if !known {
		target = &f.all
	}
	if *target != nil {
		return *target, nil
	}
	out := map[string]anchor.Candidate{}
	for path, e := range now.Files {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("conferir âncoras: %w", ctx.Err())
		}
		if known && before.Files[path].Hash == e.Hash {
			continue
		}
		c := anchor.Candidate{Now: f.file(now, path)}
		if c.Now == nil {
			continue
		}
		if known {
			c.Before = f.file(before, path)
		}
		out[path] = c
	}
	*target = out
	return out, nil
}

func clip(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

// followRename liga ao mesmo projeto uma pasta que só mudou de nome ou de lugar nesta máquina. Sem isso, uma pasta sem Git e sem
// âncora viraria um projeto novo e as regras ficariam para trás.
func (r *Runner) followRename(ctx context.Context, agent string, folder client.Folder, root string) error {
	if folder.Anchor != nil {
		return nil
	}
	known, err := readJSON[[]string](filepath.Join(r.dir, "roots.json"))
	if err != nil || known == nil {
		return err
	}
	for _, k := range *known {
		if overlaps(k, root) {
			return nil // já conhecida, ou dentro de uma conhecida
		}
	}
	var now *snapshot.Manifest
	var match *cachedIndex
	for _, k := range *known {
		if _, err := os.Lstat(k); !errors.Is(err, fs.ErrNotExist) {
			continue // a pasta antiga ainda existe: esta é uma cópia
		}
		old := snapshot.Load(r.latestFile(k))
		if old == nil || len(old.Files) < renameMinFiles {
			continue
		}
		if now == nil {
			if now, err = r.content.List(ctx, root); err != nil {
				return err
			}
		}
		if !sameFiles(old, now) {
			continue
		}
		cache, err := r.anyIndex(agent, k)
		if err != nil {
			return err
		}
		if cache == nil {
			continue
		}
		if match != nil && match.Place.ModuleID != cache.Place.ModuleID {
			return fmt.Errorf("a pasta %s se parece com duas que sumiram; use chronomem link", root)
		}
		match = cache
	}
	if match == nil {
		return nil
	}
	api, err := r.api(agent)
	if err != nil {
		return err
	}
	netCtx, cancel := context.WithTimeout(ctx, networkBudget)
	defer cancel()
	if _, err := api.Link(netCtx, client.LinkRequest{Root: root, Project: match.Place.Project, Module: match.Place.Module}); err != nil {
		return fmt.Errorf("seguir a pasta renomeada: %w", err)
	}
	r.log.Info("pasta renomeada", "para", root)
	return nil
}

// anyIndex aceita a cópia de qualquer agente: o projeto da pasta é o mesmo para todos.
func (r *Runner) anyIndex(agent, root string) (*cachedIndex, error) {
	names := []string{agent}
	for name := range client.Agents {
		names = append(names, name)
	}
	for _, name := range names {
		cache, err := readJSON[cachedIndex](r.indexFile(name, root))
		if err != nil {
			return nil, err
		}
		if cache != nil && cache.Place.Project != "" {
			return cache, nil
		}
	}
	return nil, nil
}

func sameFiles(old, now *snapshot.Manifest) bool {
	same := 0
	for path, e := range old.Files {
		if n, ok := now.Files[path]; ok && n.Size == e.Size && n.MTime == e.MTime {
			same++
		}
	}
	return float64(same) >= renameShare*float64(max(len(old.Files), len(now.Files)))
}
