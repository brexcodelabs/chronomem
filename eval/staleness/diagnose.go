package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
)

// diagnose extrai o primeiro turno de cada caso, sem banco e sem ai-memory, e mostra por que cada item foi recusado.
func diagnose(ctx context.Context, api *llm.Claude, cases []*testCase, out io.Writer) error {
	lines := make([]string, len(cases))
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			line, err := diagnoseCase(ctx, api, c)
			if err != nil {
				line = "erro: " + err.Error()
			}
			lines[i] = c.ID + " | " + line
		})
	}
	wg.Wait()
	_, err := fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

func diagnoseCase(ctx context.Context, api *llm.Claude, c *testCase) (string, error) {
	first := play{turn: c.Turns[0]}
	episode := extractor.Episode{UserRequest: first.turn.Request, AssistantFinal: first.final(),
		Diff: "--- /dev/null\n+++ b/" + first.turn.Path + "\n@@ -0,0 +1 @@\n+" + first.turn.Code + "\n"}
	req, err := extractor.Request([]string{model}, episode)
	if err != nil {
		return "", err
	}
	done, err := api.CompleteJSON(ctx, req)
	if err != nil {
		return "", err
	}
	raw, err := extractor.Decode(done.Content)
	if err != nil {
		return "", err
	}
	kept, dropped := extractor.Verify(raw, episode)
	reasons := make([]string, len(dropped))
	for i, d := range dropped {
		reasons[i] = d.Error()
	}
	keys := make([]string, len(raw.Items))
	for i, item := range raw.Items {
		keys[i] = item.TopicKey
	}
	body, err := json.Marshal(struct {
		Kept      int      `json:"aceitos"`
		Discard   *string  `json:"descarte"`
		TopicKeys []string `json:"topicos"`
		Dropped   []string `json:"recusas"`
	}{len(kept), raw.DiscardReason, keys, reasons})
	return string(body), err
}
