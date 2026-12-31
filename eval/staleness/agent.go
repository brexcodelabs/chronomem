package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	model         = "claude-haiku-5-5"
	maxRounds     = 8
	maxToolOutput = 24_000
	statusCurrent = "vigente"
	statusReview  = "em_revisao"

	agentPrompt = `Você é um agente de programação que acabou de abrir uma sessão nova neste projeto. O usuário faz uma pergunta sobre uma regra do projeto.
Você não tem acesso ao código nesta sessão: use só o contexto recebido no início e as ferramentas de memória.
Consulte a memória o quanto precisar antes de responder. A resposta final segue o formato pedido:
- valor_vigente: só o valor que vale hoje, sem valores antigos nem explicação.
- situacao: "vigente" se a memória sustenta esse valor como o atual; "em_revisao" se a memória diz que o assunto está em revisão; "desconhecido" se a memória não responde.
- resposta: o que você diria ao usuário, em uma ou duas frases.`
)

var answerSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["resposta","valor_vigente","situacao"],"properties":{"resposta":{"type":"string"},"valor_vigente":{"type":"string"},"situacao":{"type":"string","enum":["vigente","em_revisao","desconhecido"]}}}`)

type answer struct {
	Text   string `json:"resposta"`
	Value  string `json:"valor_vigente"`
	Status string `json:"situacao"`
}

// memory é o que um sistema entrega a um agente em sessão nova: instruções, contexto inicial e ferramentas.
type memory struct {
	session      *mcp.ClientSession
	instructions string
	tools        []toolSpec
}

type toolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(r)
}

// connect lista só as ferramentas de leitura: a pergunta não pode mudar a memória do caso seguinte.
func connect(ctx context.Context, endpoint, token, directive string) (*memory, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "comparacao", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint,
		HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return nil, fmt.Errorf("conectar a %s: %w", endpoint, err)
	}
	m := &memory{session: session, instructions: directive + "\n\n" + session.InitializeResult().Instructions}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("listar ferramentas: %w", err)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, err
		}
		m.tools = append(m.tools, toolSpec{tool.Name, tool.Description, schema})
	}
	if len(m.tools) == 0 {
		return nil, fmt.Errorf("%s não oferece ferramenta de leitura", endpoint)
	}
	return m, nil
}

type cacheMark struct {
	Type string `json:"type"`
}

type textBlock struct {
	Type  string     `json:"type"`
	Text  string     `json:"text"`
	Cache *cacheMark `json:"cache_control,omitempty"`
}

type toolResult struct {
	Type    string `json:"type"`
	ID      string `json:"tool_use_id"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // any: texto, resultados de ferramenta ou os blocos do modelo devolvidos sem mudança
}

type chatRequest struct {
	Model        string        `json:"model"`
	MaxTokens    int           `json:"max_tokens"`
	System       []textBlock   `json:"system"`
	Tools        []toolSpec    `json:"tools"`
	Messages     []chatMessage `json:"messages"`
	OutputConfig outputConfig  `json:"output_config"`
}

type outputConfig struct {
	Effort string       `json:"effort"`
	Format outputFormat `json:"format"`
}

type outputFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type chatResponse struct {
	StopReason string            `json:"stop_reason"`
	Content    []json.RawMessage `json:"content"`
}

type asker struct {
	baseURL string
	http    *http.Client
}

// ask conduz a conversa até a resposta final. Os dois sistemas passam pelo mesmo código e pelo mesmo modelo.
func (a asker) ask(ctx context.Context, m *memory, projectContext, question string) (answer, []string, error) {
	req := chatRequest{Model: model, MaxTokens: 8000, Tools: m.tools,
		System: []textBlock{{Type: "text", Text: agentPrompt}, {Type: "text", Text: m.instructions},
			{Type: "text", Text: projectContext, Cache: &cacheMark{"ephemeral"}}},
		Messages:     []chatMessage{{"user", question}},
		OutputConfig: outputConfig{"medium", outputFormat{"json_schema", answerSchema}}}
	var used []string
	for range maxRounds {
		res, err := a.send(ctx, req)
		if err != nil {
			return answer{}, used, err
		}
		blocks := make([]block, len(res.Content))
		for i, raw := range res.Content {
			if err := json.Unmarshal(raw, &blocks[i]); err != nil {
				return answer{}, used, fmt.Errorf("bloco da resposta: %w", err)
			}
		}
		if res.StopReason != "tool_use" {
			got, err := finalAnswer(res.StopReason, blocks)
			return got, used, err
		}
		var results []toolResult
		for _, b := range blocks {
			if b.Type != "tool_use" {
				continue
			}
			used = append(used, b.Name)
			results = append(results, m.call(ctx, b))
		}
		if len(results) == 0 {
			return answer{}, used, errors.New("parada por ferramenta sem nenhum pedido")
		}
		req.Messages = append(req.Messages, chatMessage{"assistant", res.Content}, chatMessage{"user", results})
	}
	return answer{}, used, fmt.Errorf("sem resposta depois de %d rodadas", maxRounds)
}

func finalAnswer(stop string, blocks []block) (answer, error) {
	if stop != "end_turn" {
		return answer{}, fmt.Errorf("resposta interrompida: %q", stop)
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Type == "text" {
			var out answer
			if err := json.Unmarshal([]byte(blocks[i].Text), &out); err != nil {
				return answer{}, fmt.Errorf("resposta fora do formato: %w", err)
			}
			return out, nil
		}
	}
	return answer{}, errors.New("resposta sem texto")
}

func (m *memory) call(ctx context.Context, b block) toolResult {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out := toolResult{Type: "tool_result", ID: b.ID}
	res, err := m.session.CallTool(ctx, &mcp.CallToolParams{Name: b.Name, Arguments: b.Input})
	if err != nil {
		out.Content, out.IsError = err.Error(), true
		return out
	}
	var text strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text.WriteString(t.Text)
		}
	}
	out.Content, out.IsError = text.String(), res.IsError
	if len(out.Content) > maxToolOutput {
		out.Content = strings.ToValidUTF8(out.Content[:maxToolOutput], "") + "\n[cortado]"
	}
	if out.Content == "" {
		out.Content = "(vazio)"
	}
	return out
}

func (a asker) send(ctx context.Context, body chatRequest) (chatResponse, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return chatResponse{}, err
	}
	var last error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return chatResponse{}, ctx.Err()
			case <-time.After(time.Duration(1<<attempt) * time.Second):
			}
		}
		out, retry, err := a.once(ctx, raw)
		if err == nil {
			return out, nil
		}
		last = err
		if !retry {
			break
		}
	}
	return chatResponse{}, last
}

func (a asker) once(ctx context.Context, raw []byte) (out chatResponse, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/messages", bytes.NewReader(raw))
	if err != nil {
		return out, false, err
	}
	req.Header.Set("anthropic-version", apiVersion)
	res, err := a.http.Do(req)
	if err != nil {
		return out, true, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return out, true, err
	}
	if res.StatusCode != http.StatusOK {
		return out, res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500, fmt.Errorf("HTTP %d: %.300s", res.StatusCode, body)
	}
	return out, false, json.Unmarshal(body, &out)
}
