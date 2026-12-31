// Package llm fala com os provedores de modelo por HTTP.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

const (
	maxResponseSize = 16 << 20
	maxAttempts     = 3
)

type transport struct {
	service string
	baseURL string
	headers map[string]string
	http    *http.Client
	backoff time.Duration
}

// APIError guarda o status; o corpo da requisição nunca entra na mensagem.
type APIError struct {
	Service string
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s respondeu %d: %s", e.Service, e.Status, e.Message)
}

func (e *APIError) retryable() bool {
	return e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func (t transport) do(ctx context.Context, method, path string, body, out any) error { // any: corpo e destino de encoding/json
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("montar requisição: %w", err)
		}
	}
	wait := t.backoff
	for attempt := 1; ; attempt++ {
		err := t.once(ctx, method, path, payload, out)
		var apiErr *APIError
		if err == nil || ctx.Err() != nil || attempt == maxAttempts || (errors.As(err, &apiErr) && !apiErr.retryable()) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(wait + rand.N(wait/2+1)):
		}
		wait *= 2
	}
}

func (t transport) once(ctx context.Context, method, path string, payload []byte, out any) error { // any: destino de encoding/json
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.baseURL, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("montar requisição: %w", err)
	}
	for name, value := range t.headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		return fmt.Errorf("chamar %s: %w", t.service, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return fmt.Errorf("ler resposta: %w", err)
	}
	// O OpenRouter pode devolver 200 com um objeto error quando o provedor falha depois de aceitar.
	var failure struct {
		Error *struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
		} `json:"error"`
	}
	parseErr := json.Unmarshal(raw, &failure)
	if resp.StatusCode != http.StatusOK || failure.Error != nil {
		apiErr := &APIError{Service: t.service, Status: resp.StatusCode, Message: "sem detalhe"}
		if failure.Error != nil {
			apiErr.Message = failure.Error.Message
			var code int
			if resp.StatusCode == http.StatusOK && json.Unmarshal(failure.Error.Code, &code) == nil {
				apiErr.Status = code
			}
		}
		return apiErr
	}
	if parseErr != nil {
		return fmt.Errorf("resposta não é JSON: %w", parseErr)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("resposta em formato inesperado: %w", err)
	}
	return nil
}
