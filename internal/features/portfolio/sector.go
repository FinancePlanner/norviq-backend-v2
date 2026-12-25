package portfolio

import (
	"context"
	"regexp"
	"strings"

	"norviq-api/internal/store/portfoliodb"
)

// UnknownSector is the sector of a holding nothing is known about.
const UnknownSector = "Unknown"

// FundsSector groups the funds that belong to no single sector.
const FundsSector = "Funds"

// Company is what is stored about a symbol that says which sector it is in.
type Company struct {
	Industry *string
	Fund     bool
}

// ResolveSector is the sector of a holding: its company's industry when that
// maps to one, else a guess from the user's research notes, else the sector
// ETF prefixes, else FundsSector for a fund. notes is all the text of the
// user's notes on the symbol.
func ResolveSector(symbol string, company Company, notes string) string {
	if company.Industry != nil {
		if s, ok := SectorFromIndustry(*company.Industry); ok {
			return s
		}
	}
	s := sectorFromNotes(symbol, notes)
	if s == UnknownSector && company.Fund {
		return FundsSector
	}
	return s
}

// Companies reads the stored industry and fund type of each normalized
// symbol. It never asks a provider: a symbol nobody has looked up yet has no
// entry.
func Companies(ctx context.Context, q *portfoliodb.Queries, symbols []string) (map[string]Company, error) {
	out := make(map[string]Company, len(symbols))
	if len(symbols) == 0 {
		return out, nil
	}
	profiles, err := q.IndustriesForSymbols(ctx, symbols)
	if err != nil {
		return nil, err
	}
	for i := range profiles {
		out[NormalizeSymbol(profiles[i].Symbol)] = Company{Industry: profiles[i].FinnhubIndustry}
	}
	funds, err := q.FundsAmongSymbols(ctx, symbols)
	if err != nil {
		return nil, err
	}
	for _, s := range funds {
		c := out[s]
		c.Fund = true
		out[s] = c
	}
	return out, nil
}

// industrySectors maps a word in a Finnhub industry to its sector. The first
// match wins, so the order matters: "Biotechnology" contains "technology", and
// "Diversified Consumer Services" would otherwise read as a business service.
var industrySectors = []struct {
	sector string
	words  []string
}{
	{"Healthcare", []string{"health", "pharmaceutical", "biotechnology", "medical", "life sciences"}},
	{"Technology", []string{"technology", "software", "semiconductor", "electronic", "computer"}},
	{"Utilities", []string{"utilit"}},
	{"Energy", []string{"energy", "oil", "gas", "coal"}},
	{"Financials", []string{"financial", "bank", "insurance", "capital markets", "mortgage"}},
	{"Communication Services", []string{"communication", "telecom", "media", "entertainment"}},
	{"Consumer", []string{
		"consumer", "retail", "apparel", "auto", "restaurant", "leisure", "household",
		"food", "beverage", "tobacco",
	}},
	{"Industrials", []string{
		"industrial", "aerospace", "defense", "machinery", "transport", "manufacturing",
		"electrical equipment", "rail", "airline", "marine", "building", "construction",
		"professional services", "commercial services", "distributors",
	}},
	{"Materials", []string{"material", "chemical", "metal", "mining", "paper", "packaging"}},
	{"Real Estate", []string{"real estate", "reit"}},
}

// SectorFromIndustry maps a Finnhub industry name to a sector.
func SectorFromIndustry(raw string) (string, bool) {
	industry := strings.ToLower(strings.TrimSpace(raw))
	for _, m := range industrySectors {
		for _, w := range m.words {
			if strings.Contains(industry, w) {
				return m.sector, true
			}
		}
	}
	return "", false
}

// aiWord matches "ai" as a whole word. Vapor matched it inside any word, so
// notes mentioning "retail", "maintain" or "said" made a stock Technology.
var aiWord = regexp.MustCompile(`\bai\b`)

func sectorFromNotes(symbol, notes string) string {
	notes = strings.ToLower(notes)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(notes, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("bank", "insurance", "financial"):
		return "Financials"
	case has("semiconductor", "software", "cloud") || aiWord.MatchString(notes):
		return "Technology"
	case has("oil", "gas", "energy"):
		return "Energy"
	case has("health", "pharma", "biotech"):
		return "Healthcare"
	case has("retail", "consumer"):
		return "Consumer"
	case has("industrial", "manufacturing"):
		return "Industrials"
	case strings.HasPrefix(symbol, "XLE"):
		return "Energy"
	case strings.HasPrefix(symbol, "XLK"):
		return "Technology"
	case strings.HasPrefix(symbol, "XLF"):
		return "Financials"
	case strings.HasPrefix(symbol, "XLV"):
		return "Healthcare"
	}
	return UnknownSector
}

// NoteText joins the parts of a research note ResolveSector reads.
func NoteText(title *string, thesis string, risks, catalysts *string) string {
	parts := []string{thesis}
	for _, p := range []*string{title, risks, catalysts} {
		if p != nil {
			parts = append(parts, *p)
		}
	}
	return strings.Join(parts, " ")
}

// holdingSectors is the sector of each symbol, from what is stored about it
// and the user's research notes.
func holdingSectors(ctx context.Context, q *portfoliodb.Queries, params portfoliodb.ResearchNotesForSymbolsParams) (map[string]string, error) {
	out := make(map[string]string, len(params.Symbols))
	if len(params.Symbols) == 0 {
		return out, nil
	}
	rows, err := q.ResearchNotesForSymbols(ctx, params)
	if err != nil {
		return nil, err
	}
	notes := map[string]string{}
	for i := range rows {
		n := &rows[i]
		notes[NormalizeSymbol(n.Symbol)] += " " + NoteText(n.Title, n.Thesis, n.Risks, n.Catalysts)
	}
	companies, err := Companies(ctx, q, params.Symbols)
	if err != nil {
		return nil, err
	}
	for _, s := range params.Symbols {
		out[s] = ResolveSector(s, companies[s], notes[s])
	}
	return out, nil
}
