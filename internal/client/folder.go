package client

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/internal/project"
)

const gitTimeout = 2 * time.Second

// Folder descreve a pasta atual para o servidor achar o projeto.
type Folder struct {
	Cwd        string          `json:"cwd"`
	GitRoot    string          `json:"git_root,omitempty"`
	GitRemote  string          `json:"git_remote,omitempty"`
	Anchor     *project.Anchor `json:"anchor,omitempty"`
	AnchorRoot string          `json:"anchor_root,omitempty"`
}

// Root é a pasta que representa o projeto: a da âncora, a do repositório Git ou a atual, nesta ordem.
func (f Folder) Root() string {
	switch {
	case f.Anchor != nil:
		return f.AnchorRoot
	case f.GitRoot != "":
		return f.GitRoot
	}
	return f.Cwd
}

// Inspect resolve links simbólicos para que a mesma pasta tenha sempre o mesmo caminho. Git é opcional.
func Inspect(ctx context.Context, dir string) (Folder, error) {
	abs, err := filepath.Abs(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return Folder{}, fmt.Errorf("resolver pasta: %w", err)
	}
	f := Folder{Cwd: abs}
	anchor, root, err := project.FindAnchor(abs)
	if err != nil {
		return Folder{}, fmt.Errorf("ler âncora: %w", err)
	}
	if root != "" {
		f.Anchor, f.AnchorRoot = &anchor, root
	}
	// A raiz vem do disco, e não do comando git: um git lento não pode mudar o projeto da pasta.
	if f.GitRoot = gitRoot(abs); f.GitRoot != "" {
		// A normalização tira usuário e senha da URL antes de ela sair da máquina.
		f.GitRemote = project.NormalizeRemote(git(ctx, abs, "config", "--get", "remote.origin.url"))
	}
	return f, nil
}

func gitRoot(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// git devolve vazio quando o Git não existe, a pasta não é um repositório ou o comando demora.
func git(ctx context.Context, dir string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// WriteAnchor cria a âncora e nunca substitui uma que aponte para outro projeto.
func WriteAnchor(root string, a project.Anchor) (string, error) {
	file := filepath.Join(root, project.AnchorFile)
	if err := a.Validate(); err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return "", err
	}
	out, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if os.IsExist(err) {
		if old, _, readErr := project.FindAnchor(root); readErr == nil && old == a {
			return file, nil
		}
		return "", fmt.Errorf("%s já existe e aponta para outro lugar; apague o arquivo antes", file)
	}
	if err != nil {
		return "", fmt.Errorf("gravar âncora: %w", err)
	}
	if _, err := out.Write(append(body, '\n')); err != nil {
		_ = out.Close()
		return "", fmt.Errorf("gravar âncora: %w", err)
	}
	return file, out.Close()
}
