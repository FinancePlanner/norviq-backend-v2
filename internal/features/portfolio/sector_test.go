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
	industry := func(s string) portfolio.Company { return portfolio.Company{Industry: &s} }
	none, fund := portfolio.Company{}, portfolio.Company{Fund: true}
	for _, c := range []struct {
		name, symbol string
		company      portfolio.Company
		notes, want  string
	}{
		{"industry wins over notes", "AAPL", industry("Technology"), "A retail giant", "Technology"},
		{"unmapped industry falls back to notes", "ZZZ", industry("N/A"), "Regional bank", "Financials"},
		{"no industry falls back to notes", "ZZZ", none, "Leader in AI accelerators", "Technology"},
		// "ai" counts only as a whole word.
		{"retail and maintains", "ZZZ", none, "Retail chain that maintains margins", "Consumer"},
		{"said", "ZZZ", none, "Management said demand is steady", "Unknown"},
		{"sector ETF", "XLE", none, "", "Energy"},
		{"sector ETF known to be a fund", "XLE", fund, "", "Energy"},
		{"fund with a sector in its notes", "SMH", fund, "Semiconductor basket", "Technology"},
		{"fund", "VT", fund, "", "Funds"},
		{"nothing known", "ZZZ", none, "", "Unknown"},
	} {
		if got := portfolio.ResolveSector(c.symbol, c.company, c.notes); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
