package pricing

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// Reproduce the reported mapped-model preview from a fixed public catalog
// extract, then quote both sides of the published full-prompt boundary. The
// Batch rule must not halve either ordinary request's cost.
func TestV2BatchDiscountDoesNotBlockMappedOrdinaryPricing(t *testing.T) {
	const model = "gpt-6-luna"
	body := loadFixture(t, "models.dev.v2.openai.json")
	client := mockClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	})
	cfg := DefaultConfig()
	cfg.Mappings = []Mapping{{Model: model, Provider: "openai", CatalogModel: model}}
	s, err := NewService(cfg, "", client)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err := s.Preview([]ModelIdentity{{Model: model}})
	if err != nil || len(items) != 1 {
		t.Fatalf("preview = %+v, err = %v", items, err)
	}
	p := items[0]
	if !p.PricingSupported || p.Match != matchMapping || p.Source != "auto" ||
		p.Rates.Input != 100_000 || p.Rates.Output != 500_000 || len(p.Definition.Multipliers) != 2 ||
		!contains(p.SupportIssues, "catalog_rule_ignored") || !contains(p.SupportIssues, "region_multiplier_ignored") ||
		!contains(p.SupportIssues, "web_search_cost_not_included") {
		t.Fatalf("preview = %+v", p)
	}

	for _, tc := range []struct {
		input int64
		tier  string
		want  int64
	}{
		{270_000, "standard", 27_698},
		{270_001, "priority", 110_291},
	} {
		q, err := s.Quote(model, "openai", Tokens{
			Input: tc.input, Output: 1000, CacheRead: 1000, CacheWrite: 1000,
			CacheWriteByTTL: map[int64]int64{1800: 500, 43200: 500},
		}, time.Time{}, tc.tier)
		if err != nil || q.Source != "auto" || q.CostMicroUSD != tc.want {
			t.Fatalf("at %d input with %s tier: quote = %+v, err = %v, want %d µUSD", tc.input, tc.tier, q, err, tc.want)
		}
	}
}

// Extra cost dimensions and non-text factors are independent of a text quote.
// An unknown leaf in a nested condition must skip the whole rule even when
// another branch could match this particular request.
func TestV2CatalogKeepsTextPricesWhenOtherRulesAreIgnored(t *testing.T) {
	cost := `{
		"future_media": {"price": 42},
		"text": {
			"input": {"price": 1},
			"output": {"price": 2, "overrides": [
				{"when": {"any": [{"context": {"gt": 100}}, {"not": {"other_condition": true}}]}, "price": 50}
			]}
		},
		"multipliers": [
			{"when": {"service_tier": {"equals": "priority"}}, "factor": {"image": 10}},
			{"when": {"context": {"gt": 100}, "new_condition": {"equals": true}}, "factor": {"text": 0.5}},
			{"when": {"context": {"gt": 100}}, "factor": {"text": 2, "future_media": 3}}
		]
	}`
	def, issues, ok := parseV2Definition([]byte(cost))
	if !ok || len(def.Overrides) != 0 || len(def.Multipliers) != 1 || def.Multipliers[0].ID != "multiplier-2" ||
		!contains(issues, "catalog_cost_ignored") || !contains(issues, "non_text_multiplier_ignored") ||
		!contains(issues, "catalog_rule_ignored") {
		t.Fatalf("definition = %+v, issues = %v, ok = %v", def, issues, ok)
	}
	s := service(t, manual("m", "", def))
	q, err := s.Quote("m", "", Tokens{Input: 101, Output: 10}, time.Time{}, "")
	if err != nil || q.CostMicroUSD != 242 {
		t.Fatalf("quote without an unrelated service tier = %+v, err = %v", q, err)
	}
}
