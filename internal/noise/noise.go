// Package noise descarta, sem LLM, episódios que não mudam contrato, lógica ou decisão.
package noise

import (
	"path"
	"regexp"
	"strings"
)

// FileChange traz só as linhas removidas e adicionadas de um arquivo de texto.
type FileChange struct {
	Path    string
	Removed []string
	Added   []string
}

type Verdict struct {
	Noise  bool
	Reason string
	Kept   []string // arquivos que seguem para o filtro de impacto
}

var (
	generated = regexp.MustCompile(`(?i)(^|/)(node_modules|dist|build|target|coverage|vendor|\.venv|\.next|__pycache__|__snapshots__)/|(^|/)(package-lock\.json|npm-shrinkwrap\.json|yarn\.lock|pnpm-lock\.yaml|bun\.lockb?|go\.sum|cargo\.lock|poetry\.lock|uv\.lock|composer\.lock|gemfile\.lock)$|\.(min\.(js|css)|map|snap)$`)
	styleOnly = map[string]bool{".css": true, ".scss": true, ".sass": true, ".less": true, ".styl": true, ".svg": true}
	// Nestas linguagens a indentação muda o programa.
	indentMatters = map[string]bool{".py": true, ".yml": true, ".yaml": true, ".pug": true, ".haml": true, ".mk": true}
	comment       = regexp.MustCompile(`^\s*(//|/\*|\*/|\*\s|<!--)`)
	hashComment   = regexp.MustCompile(`^\s*#`)
	hashLangs     = map[string]bool{".py": true, ".rb": true, ".sh": true, ".yml": true, ".yaml": true, ".toml": true}
	cssAttr       = regexp.MustCompile(`\b(className|class|style)=("[^"]*"|'[^']*'|\{\{[^}]*\}\})`)
	spaces        = regexp.MustCompile(`\s+`)
	decision      = regexp.MustCompile(`(?i)\b(regra|a partir de|de agora em diante|sempre que|nunca|n[ãa]o pode|deve(m|r[áa])?|obrigat[óo]ri[oa]|decid(i|imos|ido)|vamos (usar|trocar|migrar|adotar)|pol[íi]tica|contrato|limite|prazo|must|never|always|from now on|rule)\b`)
)

func Classify(intent string, files []FileChange) Verdict {
	var kept []string
	reason := "sem_mudanca"
	for _, f := range files {
		if why := trivial(f); why != "" {
			reason = why
			continue
		}
		kept = append(kept, f.Path)
	}
	// O pedido fala de regra ou decisão: o filtro barato não pode descartar.
	if decision.MatchString(intent) {
		return Verdict{Kept: kept, Reason: "intencao_de_decisao"}
	}
	if len(kept) == 0 {
		return Verdict{Noise: true, Reason: reason}
	}
	return Verdict{Kept: kept}
}

func trivial(f FileChange) string {
	ext := strings.ToLower(path.Ext(f.Path))
	switch {
	case generated.MatchString(f.Path):
		return "gerado_ou_lockfile"
	case styleOnly[ext]:
		return "estilo"
	}
	removed, added := normalize(f.Removed, ext, false), normalize(f.Added, ext, false)
	if removed == added {
		return "formatacao_ou_comentario"
	}
	if normalize(f.Removed, ext, true) == normalize(f.Added, ext, true) {
		return "atributo_visual"
	}
	return ""
}

func normalize(lines []string, ext string, dropCSS bool) string {
	var b strings.Builder
	for _, l := range lines {
		if comment.MatchString(l) || (hashLangs[ext] && hashComment.MatchString(l)) {
			continue
		}
		if dropCSS {
			l = cssAttr.ReplaceAllString(l, "$1")
		}
		if indentMatters[ext] {
			l = strings.TrimRight(l, " \t\r")
			if l != "" {
				b.WriteString(l + "\n")
			}
			continue
		}
		b.WriteString(spaces.ReplaceAllString(l, ""))
	}
	return b.String()
}
