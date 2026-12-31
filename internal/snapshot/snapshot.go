// Package snapshot guarda o estado dos arquivos de texto de um projeto e mostra o que mudou. Git é opcional.
package snapshot

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	maxContent = 256 << 10
	maxFiles   = 50_000
	bigPrefix  = "big-"          // no lugar do hash de um arquivo grande demais para ler
	racyWindow = 2 * time.Second // sistemas de arquivos com data de baixa precisão
)

var (
	ErrTooLarge = fmt.Errorf("a pasta tem mais de %d arquivos", maxFiles)

	skippedDirs = map[string]bool{".git": true, ".hg": true, ".svn": true, "node_modules": true, "dist": true, "build": true,
		"target": true, "coverage": true, "vendor": true, ".venv": true, "venv": true, ".next": true, "__pycache__": true,
		".cache": true, ".gradle": true, ".idea": true, ".terraform": true}
	secretFile = regexp.MustCompile(`(?i)^(\.env.*|.*\.(pem|key|p12|pfx|jks)|credentials(\.(json|ya?ml|toml|ini|xml|txt|csv))?|id_(rsa|dsa|ecdsa|ed25519).*|\.npmrc|\.pypirc|\.netrc)$`)
)

type Entry struct {
	Size  int64  `json:"s"`
	MTime int64  `json:"m"`
	Hash  string `json:"h,omitempty"` // vazio: conteúdo ainda não lido
	Text  bool   `json:"t,omitempty"` // conteúdo guardado no Store
}

type Manifest struct {
	ScannedAt int64            `json:"at"`
	Partial   bool             `json:"partial,omitempty"` // o prazo acabou antes de ler todos os arquivos
	Files     map[string]Entry `json:"files"`
}

// Store guarda conteúdo por hash, comprimido.
type Store struct{ dir string }

func NewStore(dir string) *Store { return &Store{dir} }

// List devolve tamanho e data de cada arquivo, sem ler conteúdo.
func (s *Store) List(ctx context.Context, root string) (*Manifest, error) {
	paths, err := list(ctx, root)
	if err != nil {
		return nil, err
	}
	out := &Manifest{ScannedAt: time.Now().UnixNano(), Partial: true, Files: make(map[string]Entry, len(paths))}
	for _, rel := range paths {
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err == nil && info.Mode().IsRegular() {
			out.Files[rel] = Entry{Size: info.Size(), MTime: info.ModTime().UnixNano()}
		}
	}
	return out, nil
}

// Scan lê só o que mudou desde prev. Com o prazo vencido devolve o que conseguiu, marcado como Partial;
// a próxima chamada continua de onde parou.
func (s *Store) Scan(ctx context.Context, root string, prev *Manifest) (*Manifest, error) {
	started := time.Now()
	paths, err := list(ctx, root)
	if err != nil {
		return nil, err
	}
	out := &Manifest{ScannedAt: started.UnixNano(), Files: make(map[string]Entry, len(paths))}
	for _, rel := range paths {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !info.Mode().IsRegular() {
			continue // apagado durante a leitura, link simbólico ou arquivo especial
		}
		entry := Entry{Size: info.Size(), MTime: info.ModTime().UnixNano()}
		if prev != nil {
			old, ok := prev.Files[rel]
			settled := old.MTime < prev.ScannedAt-int64(racyWindow)
			if ok && old.Hash != "" && old.Size == entry.Size && old.MTime == entry.MTime && settled {
				out.Files[rel] = old
				continue
			}
		}
		if ctx.Err() == nil {
			if err := s.read(root, rel, &entry); err != nil {
				return nil, err
			}
		} else {
			out.Partial = true
		}
		out.Files[rel] = entry
	}
	return out, nil
}

func (s *Store) read(root, rel string, entry *Entry) error {
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil // sem permissão ou apagado agora: fica sem hash e é tentado de novo
	}
	defer file.Close()
	if entry.Size > maxContent {
		// Hash de tamanho e data basta para saber que mudou; ler gigabytes a cada turno não se paga.
		entry.Hash = fmt.Sprintf(bigPrefix+"%d-%d", entry.Size, entry.MTime)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(file, maxContent+1))
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(body)
	entry.Hash = hex.EncodeToString(sum[:])
	if len(body) > maxContent || bytes.IndexByte(body[:min(len(body), 8000)], 0) >= 0 {
		return nil
	}
	if err := s.put(entry.Hash, body); err != nil {
		return err
	}
	entry.Text = true
	return nil
}

func (s *Store) blob(hash string) string { return filepath.Join(s.dir, hash[:2], hash+".gz") }

func (s *Store) put(hash string, body []byte) error {
	file := s.blob(hash)
	if _, err := os.Stat(file); err == nil {
		// A data renovada protege o conteúdo reaproveitado da limpeza que pode estar rodando em outro processo.
		_ = os.Chtimes(file, time.Now(), time.Now())
		return nil
	}
	var packed bytes.Buffer
	z, err := gzip.NewWriterLevel(&packed, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := z.Write(body); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return WriteFile(file, packed.Bytes(), false)
}

// Text devolve o conteúdo guardado de um arquivo. false: binário, grande demais ou já limpo do disco.
func (s *Store) Text(e Entry) (string, bool) {
	if !e.Text {
		return "", false
	}
	raw, err := os.ReadFile(s.blob(e.Hash))
	if err != nil {
		return "", false
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(z, maxContent+1))
	return string(body), err == nil
}

// Collect apaga conteúdo que nenhum manifesto usa e que não foi tocado no último dia.
func (s *Store) Collect(keep []*Manifest, now time.Time) error {
	used := map[string]bool{}
	for _, m := range keep {
		for _, e := range m.Files {
			used[e.Hash] = true
		}
	}
	err := filepath.WalkDir(s.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || used[strings.TrimSuffix(d.Name(), ".gz")] {
			return err
		}
		info, err := d.Info()
		if err == nil && now.Sub(info.ModTime()) > 24*time.Hour {
			err = os.Remove(p)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Change é um arquivo que mudou. Known diz se o texto dos dois lados estava disponível para comparar.
type Change struct {
	Path    string
	From    string // caminho anterior, em renomeação sem edição
	Status  string // added, deleted, modified ou renamed
	Known   bool
	Binary  bool // não tem texto para comparar
	Removed []string
	Added   []string
	Diff    string
}

func (s *Store) Diff(before, after *Manifest) []Change {
	var out []Change
	gone := map[string]string{} // hash -> caminho apagado
	for p, e := range before.Files {
		if _, ok := after.Files[p]; !ok && e.Hash != "" {
			if old, taken := gone[e.Hash]; !taken || p < old {
				gone[e.Hash] = p
			}
		}
	}
	renamed := map[string]bool{}
	for _, p := range sortedKeys(after.Files) {
		now := after.Files[p]
		old, existed := before.Files[p]
		switch {
		case existed && old.Hash != "" && now.Hash != "" && old.Hash == now.Hash:
			continue
		case existed && (old.Hash == "" || now.Hash == "") && old.Size == now.Size && old.MTime == now.MTime:
			continue // um dos lados não foi lido a tempo, mas nada indica mudança
		case existed:
			change := s.change(p, "modified", old, now)
			if change.Known && len(change.Removed)+len(change.Added) == 0 {
				continue // só o fim de linha mudou
			}
			out = append(out, change)
		case now.Hash != "" && gone[now.Hash] != "" && !renamed[gone[now.Hash]]:
			from := gone[now.Hash]
			renamed[from] = true
			out = append(out, Change{Path: p, From: from, Status: "renamed", Known: true})
		default:
			out = append(out, s.change(p, "added", Entry{Text: true}, now))
		}
	}
	for _, p := range sortedKeys(before.Files) {
		if _, ok := after.Files[p]; !ok && !renamed[p] {
			out = append(out, s.change(p, "deleted", before.Files[p], Entry{Text: true}))
		}
	}
	slices.SortFunc(out, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func (s *Store) change(p, status string, old, now Entry) Change {
	c := Change{Path: p, Status: status}
	read := func(e Entry) (string, bool) {
		if e.Text && e.Hash == "" {
			return "", true // o lado que não existe
		}
		return s.Text(e)
	}
	oldText, okOld := read(old)
	newText, okNew := read(now)
	if !okOld || !okNew {
		c.Binary = binary(old) || binary(now)
		if okNew && status == "modified" {
			c.Added = lines(newText)
		}
		return c
	}
	c.Known = true
	edits := compare(lines(oldText), lines(newText))
	for _, e := range edits {
		switch e.op {
		case '-':
			c.Removed = append(c.Removed, e.line)
		case '+':
			c.Added = append(c.Added, e.line)
		}
	}
	oldName, newName := "a/"+p, "b/"+p
	if status == "added" {
		oldName = "/dev/null"
	} else if status == "deleted" {
		newName = "/dev/null"
	}
	c.Diff = unified(oldName, newName, edits)
	return c
}

func binary(e Entry) bool { return e.Hash != "" && !e.Text && !strings.HasPrefix(e.Hash, bigPrefix) }

func sortedKeys(m map[string]Entry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func inRepository(dir string) bool {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// list usa o Git quando existe, para respeitar o .gitignore, e a lista fixa de pastas ignoradas nos outros casos.
// Dentro de um repositório, uma falha do Git é erro: ler a pasta sem o .gitignore poderia enviar o que ele protege.
func list(ctx context.Context, root string) ([]string, error) {
	if inRepository(root) {
		out, err := exec.CommandContext(ctx, "git", "-C", root, "-c", "core.quotepath=off", "ls-files", "-z",
			"--cached", "--others", "--exclude-standard").Output()
		if err != nil {
			return nil, fmt.Errorf("listar arquivos com o Git: %w", err)
		}
		var paths []string
		for p := range strings.SplitSeq(string(out), "\x00") {
			if p != "" && !ignored(p) {
				paths = append(paths, p)
			}
		}
		if len(paths) > maxFiles {
			return nil, ErrTooLarge
		}
		slices.Sort(paths)
		return slices.Compact(paths), nil // um conflito de merge repete o caminho
	}
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil // pasta sem permissão não impede o resto
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if p != root && skippedDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); !ignored(rel) {
			paths = append(paths, rel)
		}
		if len(paths) > maxFiles {
			return ErrTooLarge
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listar arquivos: %w", err)
	}
	return paths, nil
}

func ignored(rel string) bool {
	if secretFile.MatchString(path.Base(rel)) {
		return true
	}
	for dir := range strings.SplitSeq(path.Dir(rel), "/") {
		if skippedDirs[dir] {
			return true
		}
	}
	return false
}

// Save grava o manifesto comprimido.
func (m *Manifest) Save(file string) error {
	var packed bytes.Buffer
	z, err := gzip.NewWriterLevel(&packed, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(z).Encode(m); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return WriteFile(file, packed.Bytes(), false)
}

// Load devolve nil sem erro quando o manifesto não existe ou está corrompido: o próximo Scan o refaz.
func Load(file string) *Manifest {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	var m Manifest
	if json.NewDecoder(z).Decode(&m) != nil || m.Files == nil {
		return nil
	}
	return &m
}

// WriteFile grava por arquivo temporário e troca. Com sync, só volta depois de o dado estar no disco.
func WriteFile(file string, body []byte, sync bool) (err error) {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(body); err == nil && sync {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
