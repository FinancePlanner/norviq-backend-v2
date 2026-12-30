package marketshare

import (
	"context"
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/httpx"

	"github.com/labstack/echo/v5"
	"golang.org/x/sync/errgroup"
)

const (
	cardComparison = "comparison"

	minCompanies = 2
	maxCompanies = 3
	// comparisonTimeout is how long a caller waits. The filings go on being
	// read after it, so the next try is likely to find them.
	comparisonTimeout = 20 * time.Second
)

var symbolPattern = regexp.MustCompile(`^[A-Z]{1,6}(\.[A-Z]{1,2})?$`)

// parseSymbols reads "NVDA,AMD", in the caller's order. "BRK-B" is "BRK.B".
func parseSymbols(raw string) ([]string, error) {
	refuse := func(reason string) error {
		return httpx.CodedAbort(http.StatusBadRequest, "comparison_symbols", reason)
	}
	if len(raw) > 100 {
		return nil, refuse("Choose two or three companies.")
	}
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		symbol := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(part)), "-", ".")
		if symbol == "" {
			continue
		}
		if !symbolPattern.MatchString(symbol) {
			return nil, refuse("That is not a stock symbol.")
		}
		if slices.Contains(out, symbol) {
			return nil, refuse("Choose different companies.")
		}
		out = append(out, symbol)
	}
	if len(out) < minCompanies || len(out) > maxCompanies {
		return nil, refuse("Choose two or three companies.")
	}
	return out, nil
}

// GET /v1/market/share/comparison?symbols=&lang=
//
// Two or three companies side by side. It is drawn whole or not at all: a
// company whose figures are missing or in doubt is a 422 that names it.
func (h *handlers) comparison(c *echo.Context) error {
	raw := ""
	if v := httpx.QueryString(c, "symbols"); v != nil {
		raw = *v
	}
	symbols, err := parseSymbols(raw)
	if err != nil {
		return err
	}
	lang := marketbrief.ResolveLanguage(httpx.QueryString(c, "lang"))
	ctx, cancel := context.WithTimeout(c.Request().Context(), comparisonTimeout)
	defer cancel()

	data, err := h.src.compare(ctx, symbols, h.now)
	if err := c.Request().Context().Err(); err != nil {
		return err
	}
	if err != nil {
		if e, ok := errors.AsType[*errNotCovered](err); ok {
			h.logger.Info("comparison refused", "symbol", e.symbol, "reason", e.reason)
			return httpx.CodedAbort(http.StatusUnprocessableEntity, "comparison_not_covered",
				"We do not have complete figures for "+e.symbol+".").WithDetails(map[string]string{"symbol": e.symbol})
		}
		h.logger.Warn("comparison failed", "symbols", symbols, "error", err)
		return httpx.Abort(http.StatusBadGateway, "Company figures are temporarily unavailable.")
	}
	// Before the answer: whoever sees the image may post its link at once.
	if err := saveComparison(ctx, h.d.DB, symbols, data, h.now()); err != nil {
		h.logger.Error("comparison not stored", "error", err)
	}
	img := buildComparison(data.columns, h.logos.all(ctx, data.columns, h.logos.get), data.session, lang)
	return h.image(c, h.comparisons, cardComparison, fileName(symbols), data.session.day, lang, img)
}

// sources are where a comparison's figures come from.
type sources struct {
	companies CompanySource
	reports   ReportSource
}

// compare collects the figures of every company, or fails as a whole.
func (s sources) compare(ctx context.Context, symbols []string, now func() time.Time) (comparisonData, error) {
	columns := make([]figures, len(symbols))
	g, gctx := errgroup.WithContext(ctx)
	for i, symbol := range symbols {
		g.Go(func() (err error) {
			columns[i], err = companyFigures(gctx, symbol, s.reports, s.companies, now())
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return comparisonData{}, err
	}
	priced, err := pricedSession(columns, now())
	return comparisonData{columns, priced}, err
}

// pricedSession is the trading day all prices are of, as of the oldest one.
// Prices of different days are an error, and so are those from before the last
// session that has ended: the market data service answers with old ones when
// its provider fails.
func pricedSession(columns []figures, now time.Time) (session, error) {
	ny := newYork()
	from, to := columns[0].pricedAt, columns[0].pricedAt
	for i := range columns {
		if t := columns[i].pricedAt; t.Before(from) {
			from = t
		} else if t.After(to) {
			to = t
		}
	}
	from, to = from.In(ny), to.In(ny)
	s := session{day: from.Format(time.DateOnly), fetched: from}
	if s.day != to.Format(time.DateOnly) {
		return session{}, errors.New("prices are of different days")
	}
	if s.day < lastSession(now) {
		return session{}, errors.New("prices are old: " + s.day)
	}
	end := marketbrief.NYSEClose(s.day)
	s.over = !now.Before(end.Add(settleTime))
	// A price of the last minutes, read well after them, is the close. An
	// older one is shown with its own time.
	if s.over && !from.Before(end.Add(-5*time.Minute)) {
		s.fetched = now.In(ny)
	}
	return s, nil
}

// lastSession is the newest trading day that has ended by now.
func lastSession(now time.Time) string {
	day := now.In(newYork())
	for {
		d := day.Format(time.DateOnly)
		if marketbrief.NYSETradingDay(d) && !now.Before(marketbrief.NYSEClose(d).Add(settleTime)) {
			return d
		}
		day = day.AddDate(0, 0, -1)
	}
}

func buildComparison(columns []figures, logos [][]byte, s session, lang string) export.MarketImage {
	w := wordsFor(lang)
	c := &w.comparison
	var symbols, ends []string
	body := &export.ComparisonBody{}
	for i := range columns {
		f := &columns[i]
		symbols = append(symbols, f.symbol)
		ends = append(ends, c.to+" "+w.shortDate(f.end))
		initial := "?"
		for _, r := range f.name {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				initial = strings.ToUpper(string(r))
				break
			}
		}
		body.Companies = append(body.Companies, export.ComparisonCompany{
			Symbol: f.symbol, Name: f.name, Value: w.dollars(f.marketValue), ValueLabel: c.marketValue, Logo: logos[i], Initial: initial,
		})
	}
	row := func(label, detail string, higherIsBetter bool, text func(float64) string, value func(*figures) *float64) export.ComparisonRow {
		values := make([]*float64, len(columns))
		for i := range columns {
			values[i] = value(&columns[i])
		}
		return export.ComparisonRow{Label: label, Detail: detail, Cells: compare(values, higherIsBetter, text)}
	}
	body.Groups = []export.ComparisonGroup{
		{Title: c.lastTwelveMonths, Details: ends, Rows: []export.ComparisonRow{
			row(c.revenue, "", true, w.dollars, func(f *figures) *float64 { return &f.revenue }),
			row(c.netIncome, c.netIncomeDetail, true, w.dollars, func(f *figures) *float64 { return &f.netIncome }),
			row(c.operatingProfit, "", true, w.dollars, func(f *figures) *float64 { return f.operatingIncome }),
		}},
		{Title: c.valuation, Rows: []export.ComparisonRow{
			row(c.forwardPE, c.forwardPEDetail, false, w.multiple, func(f *figures) *float64 { return f.forwardPE }),
			row(c.priceToSales, c.lastTwelveMonths, false, w.multiple, func(f *figures) *float64 {
				v := f.marketValue / f.revenue
				return &v
			}),
		}},
	}
	return export.MarketImage{
		Edition: w.edition, Date: s.dateLine(w), Title: strings.Join(symbols, " vs "), Note: c.note, URL: siteURL, Comparison: body,
	}
}

// compare prints a row and marks its best and worst values. A missing value is
// a dash and takes no part. Values that print the same are the same, and a row
// with nothing to tell apart has no marks.
func compare(values []*float64, higherIsBetter bool, text func(float64) string) []export.ComparisonCell {
	cells := make([]export.ComparisonCell, len(values))
	low, high := -1, -1
	for i, v := range values {
		if v == nil {
			cells[i].Text = "–"
			continue
		}
		cells[i].Text = text(*v)
		if low < 0 || *v < *values[low] {
			low = i
		}
		if high < 0 || *v > *values[high] {
			high = i
		}
	}
	if low < 0 || cells[low].Text == cells[high].Text {
		return cells
	}
	best, worst := cells[high].Text, cells[low].Text
	if !higherIsBetter {
		best, worst = worst, best
	}
	for i := range cells {
		switch cells[i].Text {
		case best:
			cells[i].Tone = export.ToneBest
		case worst:
			cells[i].Tone = export.ToneWorst
		}
	}
	return cells
}

// decimal prints v with the language's decimal mark.
func (w words) decimal(v float64, decimals int) string {
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	if w.lang == marketbrief.LanguagePtPT {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

// dollars is "$361.81B" in English and "$361,81 mil M" (thousand million) in
// Portuguese, where a billion is a million million.
func (w words) dollars(v float64) string {
	sign := ""
	if v < 0 {
		sign = "−"
	}
	v = math.Abs(v)
	pt := w.lang == marketbrief.LanguagePtPT
	const (
		million  = 1e6
		billion  = 1e9
		trillion = 1e12
	)
	// Each limit is where the smaller unit would round up to 1000.00.
	switch {
	case v < billion-5e3:
		if pt {
			return sign + "$" + w.decimal(v/million, 2) + " M"
		}
		return sign + "$" + w.decimal(v/million, 2) + "M"
	case v < trillion-5e6:
		if pt {
			return sign + "$" + w.decimal(v/billion, 2) + " mil M"
		}
		return sign + "$" + w.decimal(v/billion, 2) + "B"
	case pt:
		whole := strconv.FormatFloat(v/billion, 'f', 0, 64)
		return sign + "$" + whole[:len(whole)-3] + " " + whole[len(whole)-3:] + " mil M"
	}
	return sign + "$" + w.decimal(v/trillion, 2) + "T"
}

// multiple is "14.5×", with a second decimal below one.
func (w words) multiple(v float64) string {
	decimals := 1
	if v < 0.995 {
		decimals = 2
	}
	return w.decimal(v, decimals) + "×"
}

// shortDate is "25 Oct 2026" or "25 out. 2026".
func (w words) shortDate(day string) string {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return day
	}
	return strconv.Itoa(t.Day()) + " " + w.comparison.months[t.Month()-1] + " " + strconv.Itoa(t.Year())
}

// comparisonWords are the comparison's texts in one language.
type comparisonWords struct {
	marketValue, lastTwelveMonths, to string
	revenue, operatingProfit          string
	netIncome, netIncomeDetail        string
	valuation, priceToSales           string
	forwardPE, forwardPEDetail        string
	note                              string
	months                            [12]string
}

var comparisonEN = comparisonWords{
	marketValue: "Market value", lastTwelveMonths: "Last 12 months", to: "to",
	revenue: "Revenue", operatingProfit: "Operating profit",
	netIncome: "Net income", netIncomeDetail: "Profit after all costs",
	valuation: "Valuation", priceToSales: "Price to sales",
	forwardPE: "Forward P/E", forwardPEDetail: "Analyst estimates",
	note:   "Green: more revenue and profit, or a lower multiple. Not a rating. Sources: SEC filings, Finnhub. Not financial advice.",
	months: [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
}

var comparisonPT = comparisonWords{
	marketValue: "Valor de mercado", lastTwelveMonths: "Últimos 12 meses", to: "até",
	revenue: "Receita", operatingProfit: "Resultado operacional", //nolint:misspell // Portuguese
	netIncome: "Resultado líquido", netIncomeDetail: "Após todos os custos",
	valuation: "Avaliação", priceToSales: "Preço/receita",
	forwardPE: "P/E previsto", forwardPEDetail: "Estimativas de analistas",
	note:   "Verde: mais receita e lucro, ou múltiplo mais baixo. Não é uma classificação. Fontes: SEC, Finnhub. Não é aconselhamento financeiro.",
	months: [12]string{"jan.", "fev.", "mar.", "abr.", "mai.", "jun.", "jul.", "ago.", "set.", "out.", "nov.", "dez."},
}
