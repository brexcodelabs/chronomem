package store

import (
	"fmt"
	"strings"
	"testing"
)

func TestPackIndexRespectsBudgetAndOrder(t *testing.T) {
	var rows []indexRow
	for i := range 10 {
		rows = append(rows, indexRow{Entry{Ref: i + 1, Title: fmt.Sprintf("Regra %d", i+1), Kind: "BUSINESS_RULE"}, strings.Repeat("texto longo ", 40)})
	}
	for i := range 200 {
		rows = append(rows, indexRow{Entry{Ref: i + 11, Title: fmt.Sprintf("Lição %d sobre o webhook do banco", i), Kind: "BUGFIX_LESSON"}, "corpo"})
	}
	out := packIndex(rows, []Alert{{"drift", "cobranca.multa", 1}}, 230)
	if len(out.Rules) != 10 || out.Rules[0].Text != "Regra 1" {
		t.Errorf("regras acima de 700 tokens deveriam virar títulos: %+v", out.Rules)
	}
	if len(out.Alerts) != 1 || len(out.Items) == 0 || len(out.Items) == 200 {
		t.Errorf("alertas %d, itens %d", len(out.Alerts), len(out.Items))
	}
	used := 0
	for _, r := range out.Rules {
		used += tokens(r.Text)
	}
	for _, e := range out.Items {
		used += tokens(e.Title)
	}
	if used > indexBudget || out.Omitted != 230-10-len(out.Items) {
		t.Errorf("usados %d tokens, omitidos %d", used, out.Omitted)
	}
}

func TestPackIndexKeepsPendingAlerts(t *testing.T) {
	var rows []indexRow
	var alerts []Alert
	for i := range 80 {
		rows = append(rows, indexRow{Entry{Ref: i + 1, Title: fmt.Sprintf("Regra número %d sobre o produto", i), Kind: "BUSINESS_RULE", PendingChange: i == 3}, "corpo longo da regra do produto"})
		alerts = append(alerts, Alert{"drift", fmt.Sprintf("estoque.produto-%d", i), i + 1})
	}
	out := packIndex(rows, append(alerts, Alert{"pending_change", "viagem.bagagem", 90}), 80)
	if len(out.Alerts) == 0 || out.Alerts[0].Type != "pending_change" || !out.Rules[3].PendingChange {
		t.Errorf("a mudança pendente sumiu: %+v", out.Alerts)
	}
	used := 0
	for _, r := range out.Rules {
		used += tokens(r.Text)
	}
	for _, a := range out.Alerts {
		used += tokens(a.Topic)
	}
	if used > indexBudget {
		t.Errorf("%d tokens", used)
	}
}

func TestCutKeepsFirstItem(t *testing.T) {
	cost := func(n int) int { return n }
	if kept, omitted := cut([]int{900, 1}, 500, cost); len(kept) != 1 || omitted != 1 {
		t.Errorf("mantidos %v, omitidos %d", kept, omitted)
	}
	if kept, omitted := cut([]int{200, 200, 200}, 500, cost); len(kept) != 2 || omitted != 1 {
		t.Errorf("mantidos %v, omitidos %d", kept, omitted)
	}
}
