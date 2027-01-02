package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	maxPayload     = 16 << 20
	transcriptTail = 1 << 20

	// predictionPrompt abre o texto que o app do Codex manda ao modelo para sugerir a próxima mensagem do usuário.
	predictionPrompt = "Predict the human user"
)

// Event é o que os três agentes têm em comum.
type Event struct {
	Session string
	TurnID  string // vazio no Antigravity
	Prompt  string
	Final   string
	Source  string // startup, resume, clear, compact ou fork
	Cwd     string
	// Invocation conta as chamadas ao modelo no Antigravity, cujo PreInvocation dispara em todas elas.
	Invocation int
	// Subagent marca a conversa de um subagente do Antigravity: o "pedido" dela foi escrito pelo agente, não pelo usuário.
	Subagent bool
	// Waiting diz que o Antigravity parou, mas volta sozinho ao mesmo pedido quando um subagente ou comando em segundo plano acabar.
	Waiting bool
	// Ephemeral diz que o Codex não guarda a conversa. Vale para as internas dele, mas também para as que o usuário abre assim.
	Ephemeral bool
	// Internal marca o pedido que o próprio Codex escreveu, em uma cópia efêmera da conversa do usuário.
	Internal bool
}

type payload struct {
	SessionID            string `json:"session_id"`
	PromptID             string `json:"prompt_id"` // Claude Code
	TurnID               string `json:"turn_id"`   // Codex
	Cwd                  string `json:"cwd"`
	Source               string `json:"source"`
	Prompt               string `json:"prompt"`
	LastAssistantMessage string `json:"last_assistant_message"`
	Transcript           string `json:"transcript_path"` // nulo na conversa efêmera do Codex

	ConversationID   string   `json:"conversationId"` // daqui para baixo, Antigravity
	RootConversation string   `json:"rootConversationId"`
	WorkspacePaths   []string `json:"workspacePaths"`
	TranscriptPath   string   `json:"transcriptPath"`
	LastUserInput    string   `json:"lastUserInput"`
	InvocationNum    int      `json:"invocationNum"`
	FullyIdle        *bool    `json:"fullyIdle"`
}

func parseEvent(agent, kind string, in io.Reader) (Event, error) {
	raw, err := io.ReadAll(io.LimitReader(in, maxPayload+1))
	if err != nil {
		return Event{}, fmt.Errorf("ler entrada do hook: %w", err)
	}
	if len(raw) > maxPayload {
		return Event{}, fmt.Errorf("entrada do hook acima de %d bytes", maxPayload)
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Event{}, fmt.Errorf("entrada do hook: %w", err)
	}
	ev := Event{Session: p.SessionID, TurnID: p.PromptID + p.TurnID, Prompt: p.Prompt, Final: p.LastAssistantMessage, Source: p.Source, Cwd: p.Cwd}
	if agent == "codex" {
		ev.Ephemeral = p.Transcript == ""
		// Só o texto descartaria quem o colasse em uma conversa normal; só a conversa efêmera descartaria pedidos reais.
		ev.Internal = ev.Ephemeral && strings.HasPrefix(strings.TrimSpace(p.Prompt), predictionPrompt)
	}
	if agent == "antigravity" {
		ev = Event{Session: p.ConversationID, Prompt: userRequest(p.LastUserInput), Cwd: p.Cwd, Invocation: p.InvocationNum,
			Subagent: p.RootConversation != "" && p.RootConversation != p.ConversationID,
			Waiting:  p.FullyIdle != nil && !*p.FullyIdle}
		if len(p.WorkspacePaths) > 0 {
			ev.Cwd = p.WorkspacePaths[0]
		}
		if kind == "turn-end" {
			ev.Final = lastResponse(p.TranscriptPath)
		}
	}
	if ev.Session == "" || ev.Cwd == "" {
		return Event{}, fmt.Errorf("entrada do hook sem sessão ou pasta")
	}
	return ev, nil
}

// userRequest tira a moldura que o Antigravity põe em volta do pedido no transcript, caso ela apareça também no hook.
func userRequest(text string) string {
	if _, rest, ok := strings.Cut(text, "<USER_REQUEST>"); ok {
		text, _, _ = strings.Cut(rest, "</USER_REQUEST>")
	}
	return strings.TrimSpace(text)
}

// lastResponse lê o fim do transcript do Antigravity, o único lugar onde a resposta final aparece. O formato não é
// documentado; se mudar, o episódio sai sem a resposta, que é só contexto para a extração.
func lastResponse(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > transcriptTail {
		if _, err := f.Seek(-transcriptTail, io.SeekEnd); err != nil {
			return ""
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, transcriptTail))
	if err != nil {
		return ""
	}
	final := ""
	for line := range bytes.Lines(raw) {
		var step struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal(line, &step) != nil {
			continue // primeira linha cortada pelo Seek ou passo com outro formato
		}
		switch {
		case step.Type == "USER_INPUT":
			final = ""
		case step.Type == "PLANNER_RESPONSE" && strings.TrimSpace(step.Content) != "":
			final = strings.TrimSpace(step.Content)
		}
	}
	return final
}
