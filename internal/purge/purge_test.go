package purge

import (
	"testing"
	"time"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/store"
	"github.com/brexcodelabs/chronomem/internal/storetest"
)

// Apagar o turno que trocou um valor não traz o antigo de volta, mas avisa. O apelido de um assunto sem relação fica.
func TestPurgeOfAChange(t *testing.T) {
	f := storetest.Open(t)
	ctx := t.Context()
	one := 1
	var last string
	for _, c := range []struct {
		title, said string
		target      *int
	}{{"Multa de 2%", "a multa é de 2%", nil}, {"Multa de 5%", "a multa agora é de 5%", &one}} {
		last = f.Turn(t, store.Episode{UserIntent: c.said})
		job, err := f.Store.ClaimEpisode(ctx)
		if err != nil || job == nil {
			t.Fatal(job, err)
		}
		change := extractor.Item{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "cobranca.multa", SingleValue: true, Scope: "project", Title: c.title,
			Body: c.title + ".", Confidence: 0.9, TargetRef: c.target, Evidence: []extractor.Evidence{{Source: extractor.SourceRequest, Quote: c.said}}}
		if c.target != nil {
			change.Op = "SUPERSEDE"
		}
		if err := f.Store.ApplyExtraction(ctx, job, []extractor.Item{change}, ""); err != nil {
			t.Fatal(err)
		}
	}
	f.Text(t, `INSERT INTO topics (project_id, key, single_value, merged_into) SELECT project_id, 'cobranca.juros', true, id FROM topics RETURNING id::text`)
	report, err := Episode(ctx, f.Owner, last, true)
	if err != nil || len(report.Items) != 1 || !report.Items[0].Erased || len(report.Orphans) != 1 || report.Orphans[0] != (Orphan{1, "Multa de 2%"}) {
		t.Fatalf("relatório = %+v, %v", report, err)
	}
	if got := f.Text(t, `SELECT string_agg(key, ' ' ORDER BY key) FROM topics`); got != "cobranca.juros cobranca.multa" {
		t.Errorf("assuntos = %s", got)
	}
	items, err := f.Store.ActiveItems(ctx)
	if err != nil || len(items) != 0 {
		t.Errorf("em %v, valendo = %+v, %v", time.Now(), items, err)
	}
}
