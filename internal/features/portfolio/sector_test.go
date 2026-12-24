package portfolio_test

import (
	"testing"

	"norviq-api/internal/features/portfolio"
)

// Every industry stored in production on 2026-12-24, plus the older cases.
func TestSectorFromIndustry(t *testing.T) {
	for want, industries := range map[string][]string{
		"Technology":             {"Technology", "Semiconductors"},
		"Healthcare":             {"Health Care", "Pharmaceuticals", "Biotechnology", "Life Sciences Tools & Services"},
		"Financials":             {"Financial Services", "Insurance", "Banking"},
		"Energy":                 {"Energy", "Oil & Gas"},
		"Utilities":              {"Utilities", "Utility"},
		"Communication Services": {"Telecommunication", "Communications", "Media"},
		"Consumer": {
			"Retail", "Hotels, Restaurants & Leisure", "Consumer products", "Automobiles", "Food Products",
			"Beverages", "Tobacco", "Textiles, Apparel & Luxury Goods", "Diversified Consumer Services",
		},
		"Industrials": {
			"Aerospace & Defense", "Road & Rail", "Electrical Equipment", "Machinery", "Logistics & Transportation",
			"Industrial Conglomerates", "Professional Services", "Commercial Services & Supplies",
		},
		"Materials":   {"Chemicals", "Metals & Mining"},
		"Real Estate": {"Real Estate"},
		"":            {"", "  ", "N/A"},
	} {
		for _, raw := range industries {
			if got, ok := portfolio.SectorFromIndustry(raw); got != want || ok != (want != "") {
				t.Errorf("%q -> %q, want %q", raw, got, want)
			}
		}
	}
}

func TestResolveSector(t *testing.T) {
	ptr := func(s string) *string { return &s }
	for _, c := range []struct {
		name, symbol string
		industry     *string
		notes, want  string
	}{
		{"industry wins over notes", "AAPL", ptr("Technology"), "A retail giant", "Technology"},
		{"unmapped industry falls back to notes", "ZZZ", ptr("N/A"), "Regional bank", "Financials"},
		{"no industry falls back to notes", "ZZZ", nil, "Leader in AI accelerators", "Technology"},
		// "ai" counts only as a whole word.
		{"retail and maintains", "ZZZ", nil, "Retail chain that maintains margins", "Consumer"},
		{"said", "ZZZ", nil, "Management said demand is steady", "Unknown"},
		{"sector ETF", "XLE", nil, "", "Energy"},
		{"nothing known", "ZZZ", nil, "", "Unknown"},
	} {
		if got := portfolio.ResolveSector(c.symbol, c.industry, c.notes); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
