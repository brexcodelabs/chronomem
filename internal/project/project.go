// Package project trata caminhos, remotos Git e âncoras. Não acessa rede nem banco: cliente e servidor usam as mesmas regras.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const (
	AnchorFile    = ".chronomem.json"
	maxPathLength = 1024
	maxAnchorSize = 4096
)

var (
	drivePath  = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	homeDir    = regexp.MustCompile(`(?i)^(?:[a-z]:)?/(?:home|users)(?:/[^/]+)?$|^/root$`)
	tempDir    = regexp.MustCompile(`(?i)^(?:/private)?/(?:tmp|var/tmp|var/folders)(?:/|$)|/appdata/local/temp(?:/|$)`)
	driveRoot  = regexp.MustCompile(`^[a-z]:/?$`)
	scpRemote  = regexp.MustCompile(`^(?:[^@/\s]+@)?([^:/\s]+):([^\s]+)$`)
	uuidFormat = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// Anchor é o conteúdo de .chronomem.json. Usa o id, e não o nome, porque um repositório de terceiros
// poderia trazer uma âncora com o nome de outro projeto.
type Anchor struct {
	Project string `json:"project"`
	Module  string `json:"module"`
}

func (a Anchor) Validate() error {
	if !uuidFormat.MatchString(a.Project) {
		return errors.New("project precisa ser o id do projeto")
	}
	return ValidateModule(a.Module)
}

func ValidateModule(name string) error {
	if name == "" || len(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return errors.New("nome de módulo inválido: use de 1 a 100 bytes, sem caracteres de controle")
	}
	return nil
}

// CleanPath devolve o caminho absoluto com barras normais e sem barra final.
func CleanPath(raw string) (string, error) {
	if len(raw) > maxPathLength || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", errors.New("caminho longo demais ou com caracteres de controle")
	}
	if drivePath.MatchString(raw) {
		raw = strings.ToLower(raw[:1]) + strings.ReplaceAll(raw[1:], `\`, "/")
	} else if !strings.HasPrefix(raw, "/") {
		return "", errors.New("o caminho precisa ser absoluto")
	}
	return path.Clean(raw), nil
}

// Registrable recusa pastas que juntariam projetos sem relação. Recebe um caminho já limpo.
func Registrable(clean string) error {
	switch {
	case clean == "/" || driveRoot.MatchString(clean):
		return errors.New("a raiz do disco não pode virar projeto")
	case homeDir.MatchString(clean):
		return errors.New("a pasta pessoal não pode virar projeto")
	case tempDir.MatchString(clean):
		return errors.New("uma pasta temporária não pode virar projeto")
	case strings.EqualFold(path.Base(clean), "downloads"):
		return errors.New("a pasta Downloads não pode virar projeto")
	}
	return nil
}

// NormalizeRemote reduz as várias escritas do mesmo remoto a host/caminho. Usuário e senha nunca passam.
// Devolve vazio quando o remoto é local ou não é reconhecido.
func NormalizeRemote(raw string) string {
	raw = strings.TrimSpace(raw)
	var host, repo string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "file" {
			return ""
		}
		host, repo = u.Hostname(), u.Path
	} else if m := scpRemote.FindStringSubmatch(raw); m != nil && !drivePath.MatchString(raw) {
		host, repo = m[1], m[2]
	}
	repo = strings.TrimSuffix(strings.Trim(repo, "/"), ".git")
	if host == "" || repo == "" || len(repo) > 500 || strings.ContainsFunc(repo, unicode.IsControl) {
		return ""
	}
	return strings.ToLower(host + "/" + repo)
}

// FindAnchor sobe as pastas até achar a âncora. Devolve dir vazio se não houver nenhuma.
func FindAnchor(dir string) (anchor Anchor, anchorDir string, err error) {
	for {
		file := filepath.Join(dir, AnchorFile)
		info, statErr := os.Stat(file)
		if statErr == nil {
			if !info.Mode().IsRegular() || info.Size() > maxAnchorSize {
				return Anchor{}, "", fmt.Errorf("%s: não é um arquivo pequeno comum", file)
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return Anchor{}, "", err
			}
			if err := json.Unmarshal(raw, &anchor); err != nil {
				return Anchor{}, "", fmt.Errorf("%s: %w", file, err)
			}
			if err := anchor.Validate(); err != nil {
				return Anchor{}, "", fmt.Errorf("%s: %w", file, err)
			}
			return anchor, dir, nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return Anchor{}, "", statErr
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return Anchor{}, "", nil
		}
		dir = parent
	}
}
