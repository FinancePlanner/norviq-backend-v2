package cadence

import (
	"slices"
	"strings"
	"testing"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/portfoliodb"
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
			"Low against its own price trend. Lower than 94% of the last 15 years.",
			"Baixo face à sua própria tendência do preço. Abaixo de 94% dos últimos 15 anos.",
		},
		"valuation": {
			ZoneDTO{Zone: "very_extended", CappedZone: "very_extended", Basis: "valuation", Percentile: fp(0.985), SampleCount: 119},
			"Very high against its own past valuation. Higher than 99% of the last 10 years.",
			"Muito alto face à sua própria avaliação passada. Acima de 99% dos últimos 10 anos.",
		},
		"lowest": {
			ZoneDTO{Zone: "x4", CappedZone: "x4", Basis: "trend", Percentile: fp(0), SampleCount: 60},
			"Very low against its own price trend. Lowest of the last 5 years.",
			"Muito baixo face à sua própria tendência do preço. O mais baixo dos últimos 5 anos.",
		},
		"one year": {
			ZoneDTO{Zone: "steady", CappedZone: "steady", Basis: "trend", Percentile: fp(1), SampleCount: 12},
			"In its usual range. Highest of the last year against its price trend.",
			"No seu intervalo habitual. O mais alto do último ano face à tendência do preço.",
		},
		"short history": {
			ZoneDTO{Zone: "x2", CappedZone: "x2", Basis: "trend", Percentile: fp(0.2), SampleCount: 20, ShortHistory: true, HistoryMonths: 30},
			"A little low against its own price trend. Lower than 80% of its 2.5 years of history.",
			"Um pouco baixo face à sua própria tendência do preço. Abaixo de 80% dos seus 2,5 anos de histórico.",
		},
		// The user's own bull case is theirs: both guards read the same.
		"held by the bull case": {
			ZoneDTO{Zone: "x3", CappedZone: "steady", GuardReason: &bull, Basis: "trend", Percentile: fp(0.06), SampleCount: 180},
			"Held at Steady by a safety check. Lower than 94% of the last 15 years against its price trend.",
			"Mantido em Estável por uma verificação de segurança. Abaixo de 94% dos últimos 15 anos face à tendência do preço.",
		},
		"held by the fundamentals": {
			ZoneDTO{Zone: "x3", CappedZone: "steady", GuardReason: &fund, Basis: "trend", Percentile: fp(0.06), SampleCount: 180},
			"Held at Steady by a safety check. Lower than 94% of the last 15 years against its price trend.",
			"Mantido em Estável por uma verificação de segurança. Abaixo de 94% dos últimos 15 anos face à tendência do preço.",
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

func lot(symbol string, currency *string, shares, price float64) portfoliodb.Stock {
	return portfoliodb.Stock{Symbol: symbol, Currency: currency, Shares: shares, BuyPrice: price}
}

func TestCloseCurrency(t *testing.T) {
	for _, tc := range []struct{ symbol, stored, listed, want string }{
		{"AAPL", "USD", "USD", "USD"},
		{"AAPL", "USD", "", "USD"},
		{"TSM", "USD", "TWD", "USD"}, // the profile names the currency of the accounts
		{"SAP.DE", "EUR", "", "EUR"},
		{"SAP.DE", "USD", "EUR", ""}, // a default, not a fact
		{"SAP.DE", "USD", "", ""},
		{"BRK.B", "USD", "USD", "USD"},
		{"HEI.A", "USD", "EUR", "USD"}, // a share class is a US listing
		{"AAPL", "", "USD", ""},
	} {
		if got := closeCurrency(tc.symbol, tc.stored, tc.listed); got != tc.want {
			t.Errorf("%+v = %q", tc, got)
		}
	}
}

func TestSharePositionLines(t *testing.T) {
	usd, eur, pence, pounds := ptrTo("USD"), ptrTo("EUR"), ptrTo("GBX"), ptrTo("GBP")
	known := map[string]string{"AAPL": "USD", "SAP.DE": "", "BP.L": "GBP"}
	for name, tc := range map[string]struct {
		lots   []portfoliodb.Stock
		symbol string
		share  float64
		want   string
	}{
		"two lots":                    {[]portfoliodb.Stock{lot("aapl", usd, 5, 100), lot("AAPL", nil, 5, 200)}, "AAPL", 0.125, "Amount invested: $1,500.00 | Portfolio share: 12.5% | Average price: $150.00"},
		"no share":                    {[]portfoliodb.Stock{lot("AAPL", usd, 10, 150)}, "AAPL", 0, "Amount invested: $1,500.00 | Average price: $150.00"},
		"two currencies":              {[]portfoliodb.Stock{lot("AAPL", usd, 10, 100), lot("AAPL", eur, 10, 80)}, "AAPL", 0, ""},
		"currency not known":          {[]portfoliodb.Stock{lot("SAP.DE", nil, 1, 100)}, "SAP.DE", 0, ""},
		"one lot known, one not":      {[]portfoliodb.Stock{lot("SAP.DE", eur, 1, 100), lot("SAP.DE", nil, 1, 100)}, "SAP.DE", 0, ""},
		"pence and pounds are pounds": {[]portfoliodb.Stock{lot("VOD.L", pence, 10, 7000), lot("VOD.L", pounds, 10, 70)}, "VOD.L", 0, "Amount invested: £1,400.00 | Average price: £70.00"},
		"pounds or pence, not said":   {[]portfoliodb.Stock{lot("BP.L", nil, 10, 400)}, "BP.L", 0, ""},
		"a closed lot does not count": {[]portfoliodb.Stock{lot("AAPL", eur, 0, 80), lot("AAPL", usd, 1, 100)}, "AAPL", 0, "Amount invested: $100.00 | Average price: $100.00"},
	} {
		if got := lineTexts(wordsFor("en").position(positionsOf(tc.lots, known)[tc.symbol], tc.share)); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
	got := lineTexts(wordsFor("pt-PT").position(positionsOf([]portfoliodb.Stock{lot("AAPL", usd, 10, 150)}, known)["AAPL"], 0.125))
	if strings.ReplaceAll(got, nbsp, " ") != "Valor investido: 1500,00 US$ | Peso na carteira: 12,5% | Preço médio: 150,00 US$" {
		t.Errorf("pt-PT: %q", got)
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

// The share is a part of a total: one uncertain holding makes every one wrong.
func TestPortfolioShares(t *testing.T) {
	usd, eur := ptrTo("USD"), ptrTo("EUR")
	type input struct {
		v    portfolio.Valuation
		lots []portfoliodb.Stock
	}
	for name, tc := range map[string]struct {
		change func(in *input)
		want   float64
	}{
		"whole":                {func(*input) {}, 0.125},
		"a rate is missing":    {func(in *input) { in.v.FxMissing = []string{"SEK"} }, 0},
		"a stock has no price": {func(in *input) { in.v.Unpriced = []string{"XYZ"} }, 0},
		"no conversion":        {func(in *input) { in.v.Holdings[1].MarketValueInBase = nil }, 0},
		"nothing of value":     {func(in *input) { in.v.TotalValue = 0 }, 0},
		"another stock's lots in two currencies": {func(in *input) {
			in.lots = append(in.lots, lot("SAP.DE", usd, 1, 1))
		}, 0},
		"another stock's currency may be a default": {func(in *input) {
			in.lots[1].Currency, in.v.Holdings[1].Currency = nil, "USD"
		}, 0},
	} {
		in := input{
			v: portfolio.Valuation{TotalValue: 10000, Holdings: []portfolio.HoldingValuation{
				{Symbol: "AAPL", Currency: "USD", MarketValueInBase: fp(1250)}, {Symbol: "SAP.DE", Currency: "EUR", MarketValueInBase: fp(6250)},
			}},
			lots: []portfoliodb.Stock{lot("AAPL", usd, 10, 150), lot("SAP.DE", eur, 1, 1)},
		}
		tc.change(&in)
		if got := sharesOf(in.v, in.lots, positionsOf(in.lots, nil))["AAPL"]; got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// The sweep also runs while the market is open, so the newest price may not be
// a close. The image and the post must name it the same way.
func TestImageDoesNotCallAnOpenDayAClose(t *testing.T) {
	r := &shareReading{symbol: "ACME", name: "Acme", currency: "USD", zone: &ZoneDTO{
		Zone: "steady", CappedZone: "steady", Basis: "trend", Close: 342.745, AsOf: "2026-12-30",
	}}
	for lang, want := range map[string]string{"en": "Price", "pt-PT": "Preço"} {
		w := wordsFor(lang)
		if got := w.stockBody(r, nil, nil).PriceTitle; got != want {
			t.Errorf("%s image names the price %q, want %q", lang, got, want)
		}
		if post := w.post(r, nil); !slices.ContainsFunc(post, func(l ShareLineDTO) bool { return strings.HasPrefix(l.Text, want+": ") }) {
			t.Errorf("%s post does not name the price %q: %v", lang, want, post)
		}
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
