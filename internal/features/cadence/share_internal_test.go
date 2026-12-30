package cadence

import (
	"strings"
	"testing"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/marketdata"
)

func words(z ZoneDTO, lang string) string { return wordsFor(lang).why(&z) }

func TestShareWhy(t *testing.T) {
	bull, fund := GuardAboveBullRange, GuardFundamentalsWeakening
	for name, tc := range map[string]struct {
		z      ZoneDTO
		en, pt string
	}{
		"trend": {
			ZoneDTO{Zone: "x3", CappedZone: "x3", Basis: "trend", Percentile: fp(0.06), SampleCount: 180},
			"Low against its own price trend. Lower than 94% of the last 15 years against its price trend.",
			"Baixo face à sua própria tendência do preço. Abaixo de 94% dos últimos 15 anos face à tendência do preço.",
		},
		"valuation": {
			ZoneDTO{Zone: "very_extended", CappedZone: "very_extended", Basis: "valuation", Percentile: fp(0.985), SampleCount: 119},
			"Very high against its own past valuation. Higher than 99% of the last 10 years on valuation.",
			"Muito alto face à sua própria avaliação passada. Acima de 99% dos últimos 10 anos pela avaliação.",
		},
		"lowest": {
			ZoneDTO{Zone: "x4", CappedZone: "x4", Basis: "trend", Percentile: fp(0), SampleCount: 60},
			"Very low against its own price trend. Lowest of the last 5 years against its price trend.",
			"Muito baixo face à sua própria tendência do preço. O mais baixo dos últimos 5 anos face à tendência do preço.",
		},
		"one year": {
			ZoneDTO{Zone: "steady", CappedZone: "steady", Basis: "trend", Percentile: fp(1), SampleCount: 12},
			"In its usual range. Highest of the last year against its price trend.",
			"No seu intervalo habitual. O mais alto do último ano face à tendência do preço.",
		},
		"short history": {
			ZoneDTO{Zone: "x2", CappedZone: "x2", Basis: "trend", Percentile: fp(0.2), SampleCount: 20, ShortHistory: true, HistoryMonths: 30},
			"A little low against its own price trend. Lower than 80% of its 2.5 years of history against its price trend.",
			"Um pouco baixo face à sua própria tendência do preço. Abaixo de 80% dos seus 2,5 anos de histórico face à tendência do preço.",
		},
		// The user's own bull case is theirs: the shared text does not name it.
		"held by the bull case": {
			ZoneDTO{Zone: "x3", CappedZone: "steady", GuardReason: &bull, Basis: "trend", Percentile: fp(0.06), SampleCount: 180},
			"Held at Steady by a safety check. Lower than 94% of the last 15 years against its price trend.",
			"Mantido em Estável por uma verificação de segurança. Abaixo de 94% dos últimos 15 anos face à tendência do preço.",
		},
		"held by the fundamentals": {
			ZoneDTO{Zone: "x3", CappedZone: "steady", GuardReason: &fund, Basis: "trend", Percentile: fp(0.06), SampleCount: 180},
			"Held at Steady: revenue and free cash flow are both falling. Lower than 94% of the last 15 years against its price trend.",
			"Mantido em Estável: as receitas e o fluxo de caixa livre estão ambos a descer. Abaixo de 94% dos últimos 15 anos face à tendência do preço.",
		},
		// A guard that fired without changing the zone is not worth a word.
		"guard without effect": {
			ZoneDTO{Zone: "steady", CappedZone: "steady", GuardReason: &fund, Basis: "trend", Percentile: fp(0.5), SampleCount: 180},
			"In its usual range. Higher than 50% of the last 15 years against its price trend.",
			"No seu intervalo habitual. Acima de 50% dos últimos 15 anos face à tendência do preço.",
		},
		"no rank": {ZoneDTO{Zone: "steady", CappedZone: "steady", Basis: "trend"}, "", ""},
	} {
		if got := words(tc.z, "en"); got != tc.en {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.en)
		}
		if got := words(tc.z, "pt-PT"); got != tc.pt {
			t.Errorf("%s pt-PT:\n got %q\nwant %q", name, got, tc.pt)
		}
	}
}

// The rows of docs/design-system-fixtures/money.json this formatter covers.
func TestSharePrice(t *testing.T) {
	for _, tc := range []struct {
		v        float64
		currency string
		en, pt   string
	}{
		{124580.42, "EUR", "€124,580.42", "124 580,42 €"},
		{48432.05, "USD", "$48,432.05", "48 432,05 US$"},
		{0, "USD", "$0.00", "0,00 US$"},
		{15000, "JPY", "¥15,000", "15 000 JP¥"},
		{1234.5, "USD", "$1,234.50", "1234,50 US$"},
		{1234567.891, "SEK", "SEK 1,234,567.89", "1 234 567,89 SEK"},
		{812.4, "GBp", "GBX 812.40", "812,40 GBX"},
		{64.09, "", "64.09", "64,09"},
		{64.09, "usd?", "64.09", "64,09"},
	} {
		spaces := func(s string) string { return strings.ReplaceAll(s, nbsp, " ") }
		if got := spaces(wordsFor("en").price(tc.v, tc.currency)); got != tc.en {
			t.Errorf("en %v %s = %q, want %q", tc.v, tc.currency, got, tc.en)
		}
		if got := spaces(wordsFor("pt-PT").price(tc.v, tc.currency)); got != tc.pt {
			t.Errorf("pt %v %s = %q, want %q", tc.v, tc.currency, got, tc.pt)
		}
	}
}

func holding(symbol, currency string, shares, average, value float64) portfolio.HoldingValuation {
	return portfolio.HoldingValuation{
		Symbol: symbol, Currency: currency, Shares: shares, CostBasis: shares * average, AverageBuyPrice: average,
		MarketValue: value, MarketValueInBase: &value, HasLiveQuote: true,
	}
}

func lineTexts(lines []ShareLineDTO) string {
	var out []string
	for _, l := range lines {
		if !l.Private {
			return "a position line is not private: " + l.Text
		}
		out = append(out, l.Text)
	}
	return strings.Join(out, " | ")
}

func TestSharePositions(t *testing.T) {
	w := wordsFor("en")
	base := func() portfolio.Valuation {
		return portfolio.Valuation{
			Holdings:    []portfolio.HoldingValuation{holding("AAPL", "USD", 10, 150, 1250), holding("MSFT", "USD", 1, 300, 6250)},
			CashBalance: 2500, TotalValue: 10000, BaseCurrency: "USD",
		}
	}
	const cost, avg = "Amount invested: $1,500.00", "Average price: $150.00"
	full := cost + " | Portfolio share: 12.5% | " + avg
	for name, tc := range map[string]struct {
		change     func(v *portfolio.Valuation)
		converting bool
		want       string
	}{
		"all three":            {func(*portfolio.Valuation) {}, true, full},
		"not converting":       {func(*portfolio.Valuation) {}, false, full},
		"a rate is missing":    {func(v *portfolio.Valuation) { v.FxMissing = []string{"SEK"} }, true, cost + " | " + avg},
		"a stock has no price": {func(v *portfolio.Valuation) { v.Unpriced = []string{"XYZ"} }, true, cost + " | " + avg},
		"raw sum of two currencies": {func(v *portfolio.Valuation) {
			v.Holdings[1].Currency = "EUR"
		}, false, cost + " | " + avg},
		"raw cash in another currency": {func(v *portfolio.Valuation) { v.BaseCurrency = "EUR" }, false, cost + " | " + avg},
		"another stock at cost":        {func(v *portfolio.Valuation) { v.Holdings[1].HasLiveQuote = false }, false, cost + " | " + avg},
		"currency only assumed":        {func(v *portfolio.Valuation) { v.Holdings[0].HasLiveQuote = false }, false, ""},
		"no currency":                  {func(v *portfolio.Valuation) { v.Holdings[0].Currency = "" }, true, "Portfolio share: 12.5%"},
		"held in two currencies": {func(v *portfolio.Valuation) {
			v.Holdings = append(v.Holdings, holding("AAPL", "EUR", 1, 140, 1250))
		}, true, ""},
		"empty portfolio value": {func(v *portfolio.Valuation) { v.TotalValue = 0 }, true, cost + " | " + avg},
	} {
		v := base()
		tc.change(&v)
		if got := lineTexts(w.positions(v, tc.converting)["AAPL"]); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
	if got := lineTexts(wordsFor("pt-PT").positions(base(), true)["AAPL"]); strings.ReplaceAll(got, nbsp, " ") !=
		"Valor investido: 1500,00 US$ | Peso na carteira: 12,5% | Preço médio: 150,00 US$" {
		t.Errorf("pt-PT: %q", got)
	}
}

// Every text a post or an image can carry, in both languages, never advises.
func TestShareNeverAdvises(t *testing.T) {
	banned := []string{"buy", "sell", "comprar", "compre", "vender", "venda", "strong", "trim", "bull case", "otimista"}
	reasons := []*string{nil, ptrTo(GuardAboveBullRange), ptrTo(GuardFundamentalsWeakening), ptrTo("something new")}
	for _, lang := range []string{"en", "pt-PT"} {
		w := wordsFor(lang)
		var all strings.Builder
		for _, step := range w.ladder() {
			for _, capped := range []string{step.Zone, "steady"} {
				for _, basis := range []string{"trend", "valuation"} {
					for _, reason := range reasons {
						r := &shareReading{symbol: "ACME", name: "Acme", currency: "USD", zone: &ZoneDTO{
							Zone: step.Zone, CappedZone: capped, Basis: basis, GuardReason: reason, Percentile: fp(0.3), SampleCount: 100, Close: 12, AsOf: "2026-11-16",
						}}
						for _, l := range w.post(r, nil) {
							all.WriteString(l.Text + "\n")
						}
						b := w.stockBody(r, nil, nil)
						all.WriteString(strings.Join([]string{b.Date, b.ZoneTitle, b.PriceTitle, b.Why, b.Empty, w.image("wide").Note}, "\n"))
						all.WriteString(w.overviewBody([]shareReading{*r}).Title + "\n")
					}
				}
			}
		}
		got := strings.ToLower(all.String())
		for _, word := range banned {
			if strings.Contains(got, word) {
				t.Errorf("%s says %q", lang, word)
			}
		}
	}
}

func ptrTo[T any](v T) *T { return &v }

var _ ProfileSource = (*marketdata.Service)(nil)
