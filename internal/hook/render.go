package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/internal/client"
)

var kindLabels = map[string]string{"ARCHITECTURE": "ARQ", "BUGFIX_LESSON": "LIÇÃO", "FEATURE": "FEAT"}

// Uma proposta sem prova nem chega aqui.
var originLabels = map[string]string{"user_prompt": "pedido do usuário", "code_diff": "visto no código"}

const unavailable = "<chronomem>\nA memória do projeto está fora do ar nesta sessão. Siga sem ela e avise o usuário.\n</chronomem>"

// plain deixa cada item em uma linha e impede que um texto gravado feche o bloco e se passe por instrução.
func plain(text string) string {
	return strings.NewReplacer("<", "‹", ">", "›").Replace(strings.Join(strings.Fields(text), " "))
}

// mark põe o aviso na própria linha da regra: a lista de alertas tem limite de tamanho, a linha não.
func mark(pending, doubt bool) string {
	switch {
	case pending:
		return " EM REVISÃO:"
	case doubt:
		return " CONFIRA NO CÓDIGO:"
	}
	return ""
}

// renderIndex escreve o bloco do início da sessão. staleSince preenchido avisa que a cópia veio do disco.
func renderIndex(p client.Place, index client.Index, staleSince time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<chronomem ctx=%q projeto=%q modulo=%q epoch=\"%d\">\n", plain(p.Ctx), plain(p.Project), plain(p.Module), p.Epoch)
	if !staleSince.IsZero() {
		fmt.Fprintf(&b, "Índice de %s; o servidor está fora do ar.\n", staleSince.Local().Format("02/01/2006 15:04"))
	}
	section := func(title string, print func()) {
		start := b.Len()
		b.WriteString(title + "\n")
		body := b.Len()
		if print(); b.Len() == body {
			text := b.String()[:start]
			b.Reset()
			b.WriteString(text)
		}
	}
	section("REGRAS APROVADAS", func() {
		for _, r := range index.Rules {
			fmt.Fprintf(&b, "[%d]%s %s\n", r.Ref, mark(r.PendingChange, r.NeedsReview), plain(r.Text))
		}
	})
	proposed := map[int]bool{}
	section("À ESPERA DE APROVAÇÃO (valor proposto, ainda não vale; ao usar, diga que não foi aprovado)", func() {
		for _, r := range index.Proposals {
			fmt.Fprintf(&b, "[%d]", r.Ref)
			if r.Replaces != nil {
				proposed[*r.Replaces] = true
				fmt.Fprintf(&b, " trocaria o [%d]:", *r.Replaces)
			}
			fmt.Fprintf(&b, " %s (%s, %s)\n", plain(r.Title), originLabels[r.Origin], r.Since.Local().Format("02/01/2006"))
		}
	})
	alerts := func(kind, message string) func() {
		return func() {
			for _, a := range index.Alerts {
				if a.Type == kind && !(kind == "pending_change" && proposed[a.Ref]) {
					fmt.Fprintf(&b, "[%d] %s: %s\n", a.Ref, plain(a.Topic), message)
				}
			}
		}
	}
	section("EM REVISÃO (não trate nenhum valor como certo)", alerts("pending_change", "há uma mudança aguardando aprovação."))
	section("DRIFT", alerts("drift", "o código ligado a este item mudou; confira antes de usar."))
	section("CONTRADIÇÃO", alerts("contradiction", "outro item vigente diz o contrário; use mem_timeline e pergunte."))
	section("MEMÓRIA ATUAL (ref, tipo, título, tokens)", func() {
		for _, i := range index.Items {
			label := kindLabels[i.Kind]
			if label == "" {
				label = plain(i.Kind)
			}
			if i.Trust == "approved" {
				label += " aprovado"
			}
			fmt.Fprintf(&b, "%d %s%s %s ~%d\n", i.Ref, label, mark(i.PendingChange, i.NeedsReview), plain(i.Title), i.TokenCost)
		}
	})
	if index.Omitted > 0 {
		fmt.Fprintf(&b, "+%d itens: use mem_search\n", index.Omitted)
	}
	if p.WaitingTurns > 0 {
		fmt.Fprintf(&b, "%d pedido(s) recente(s) ainda não processado(s): mem_search também procura neles.\n", p.WaitingTurns)
	}
	if len(index.Rules)+len(index.Items)+len(index.Alerts)+len(index.Proposals)+index.Omitted+p.WaitingTurns == 0 {
		b.WriteString("Ainda não há nada gravado sobre este projeto.\n")
	}
	b.WriteString("</chronomem>")
	return b.String()
}

type contextOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

type systemMessage struct {
	SystemMessage struct {
		SystemMessage string `json:"systemMessage"`
	} `json:"systemMessage"`
}

type stepsOutput struct {
	InjectSteps []systemMessage `json:"injectSteps"`
}

// writeOutput responde no formato de cada agente. O Stop do Codex recusa texto puro, então o vazio também é JSON.
func writeOutput(out io.Writer, agent, kind, text string) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if text == "" {
		_, err := io.WriteString(out, "{}\n")
		return err
	}
	if agent == "antigravity" {
		var step systemMessage
		step.SystemMessage.SystemMessage = text
		return enc.Encode(stepsOutput{[]systemMessage{step}})
	}
	var o contextOutput
	o.HookSpecificOutput.HookEventName = "SessionStart"
	if kind == "subagent-start" {
		o.HookSpecificOutput.HookEventName = "SubagentStart"
	}
	o.HookSpecificOutput.AdditionalContext = text
	return enc.Encode(o)
}
