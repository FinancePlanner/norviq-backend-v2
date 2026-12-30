package marketshare

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/httpx"
	"norviq-api/internal/store/marketsharedb"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"
)

// publicCacheControl lets browsers and shared caches keep an answer: it is the
// same for everyone.
const publicCacheControl = "public, max-age=300"

// comparisonData is what a comparison says, in no language yet.
type comparisonData struct {
	columns []figures
	session session
}

// storedComparison is comparisonData in market_comparisons.figures. The
// session's day is the row's priced_on as well, for the job.
type storedComparison struct {
	Day       string          `json:"day"`
	Fetched   time.Time       `json:"fetched"`
	Over      bool            `json:"over"`
	Companies []storedCompany `json:"companies"`
}

type storedCompany struct {
	Symbol          string    `json:"symbol"`
	Name            string    `json:"name"`
	Logo            string    `json:"logo,omitempty"`
	PricedAt        time.Time `json:"pricedAt"`
	End             string    `json:"end"`
	MarketValue     float64   `json:"marketValue"`
	Revenue         float64   `json:"revenue"`
	NetIncome       float64   `json:"netIncome"`
	OperatingIncome *float64  `json:"operatingIncome,omitempty"`
	ForwardPE       *float64  `json:"forwardPE,omitempty"`
}

// comparisonKey is the same for every order of the same companies.
func comparisonKey(symbols []string) string {
	return strings.Join(slices.Sorted(slices.Values(symbols)), ",")
}

// saveComparison makes a comparison public: from now on anyone with its
// address can see it.
func saveComparison(ctx context.Context, db *pgxpool.Pool, symbols []string, data comparisonData, now time.Time) error {
	day, err := time.Parse(time.DateOnly, data.session.day)
	if err != nil {
		return err
	}
	s := storedComparison{Day: data.session.day, Fetched: data.session.fetched, Over: data.session.over}
	for i := range data.columns {
		f := &data.columns[i]
		s.Companies = append(s.Companies, storedCompany{
			Symbol: f.symbol, Name: f.name, Logo: f.logo, PricedAt: f.pricedAt, End: f.end, MarketValue: f.marketValue,
			Revenue: f.revenue, NetIncome: f.netIncome, OperatingIncome: f.operatingIncome, ForwardPE: f.forwardPE,
		})
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return marketsharedb.New(db).SaveComparison(ctx, marketsharedb.SaveComparisonParams{
		Symbols: comparisonKey(symbols), Figures: raw, PricedOn: day, Final: data.session.closed(), Now: now,
	})
}

// readComparison is the stored comparison with its companies in the order of
// symbols.
func readComparison(raw []byte, symbols []string) (comparisonData, error) {
	var s storedComparison
	if err := json.Unmarshal(raw, &s); err != nil {
		return comparisonData{}, err
	}
	data := comparisonData{session: session{day: s.Day, fetched: s.Fetched.In(newYork()), over: s.Over}}
	for i := range s.Companies {
		c := &s.Companies[i]
		data.columns = append(data.columns, figures{
			symbol: c.Symbol, name: c.Name, logo: c.Logo, pricedAt: c.PricedAt, end: c.End, marketValue: c.MarketValue,
			revenue: c.Revenue, netIncome: c.NetIncome, operatingIncome: c.OperatingIncome, forwardPE: c.ForwardPE,
		})
	}
	slices.SortFunc(data.columns, func(a, b figures) int {
		return cmp.Compare(slices.Index(symbols, a.symbol), slices.Index(symbols, b.symbol))
	})
	if !slices.EqualFunc(data.columns, symbols, func(f figures, symbol string) bool { return f.symbol == symbol }) {
		return comparisonData{}, errors.New("a stored comparison is of other companies")
	}
	return data, nil
}

// publicData reads the comparison an address names. One that no signed-in user
// has made is a 404, whatever the reason: nothing is looked up for a visitor.
func (h *handlers) publicData(c *echo.Context) ([]string, comparisonData, error) {
	notFound := func() error { return httpx.NotFound("There is no such comparison.") }
	// "NVDA%2CAMD" is how JavaScript writes the comma.
	raw, err := url.PathUnescape(c.Param("symbols"))
	if err != nil {
		return nil, comparisonData{}, notFound()
	}
	symbols, err := parseSymbols(raw)
	if err != nil {
		return nil, comparisonData{}, notFound()
	}
	stored, err := marketsharedb.New(h.d.DB).GetComparison(c.Request().Context(), comparisonKey(symbols))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, comparisonData{}, notFound()
	}
	if err != nil {
		return nil, comparisonData{}, err
	}
	data, err := readComparison(stored, symbols)
	return symbols, data, err
}

// publicComparison is GET /v1/public/comparisons/:symbols: the image in words,
// for the page around it and for people who cannot see it.
type publicComparison struct {
	Symbols []string `json:"symbols"`
	// Date says which prices these are, in the language asked for.
	Date      string          `json:"date"`
	Note      string          `json:"note"`
	Companies []publicCompany `json:"companies"`
	Rows      []publicRow     `json:"rows"`
}

type publicCompany struct {
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
	// Period is the end of the twelve months, as in "to 25 Oct 2026".
	Period string `json:"period"`
}

// publicRow has one value per company, as printed on the image.
type publicRow struct {
	Label  string   `json:"label"`
	Values []string `json:"values"`
}

func (h *handlers) publicShow(c *echo.Context) error {
	symbols, data, err := h.publicData(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	// The job keeps the comparisons current that people open.
	today := h.now().UTC().Truncate(24 * time.Hour)
	if err := marketsharedb.New(h.d.DB).MarkComparisonViewed(ctx, marketsharedb.MarkComparisonViewedParams{
		Symbols: comparisonKey(symbols), Today: today,
	}); err != nil {
		h.logger.Warn("comparison view not stored", "error", err)
	}
	img := buildComparison(data.columns, make([][]byte, len(data.columns)), data.session, marketbrief.ResolveLanguage(httpx.QueryString(c, "lang")))
	out := publicComparison{Symbols: symbols, Date: img.Date, Note: img.Note}
	value := publicRow{Label: img.Comparison.Companies[0].ValueLabel}
	for i := range img.Comparison.Companies {
		co := &img.Comparison.Companies[i]
		out.Companies = append(out.Companies, publicCompany{Symbol: co.Symbol, Name: co.Name, Period: img.Comparison.Groups[0].Details[i]})
		value.Values = append(value.Values, co.Value)
	}
	out.Rows = append(out.Rows, value)
	for gi := range img.Comparison.Groups {
		for ri := range img.Comparison.Groups[gi].Rows {
			r := &img.Comparison.Groups[gi].Rows[ri]
			row := publicRow{Label: r.Label}
			for _, cell := range r.Cells {
				row.Values = append(row.Values, cell.Text)
			}
			out.Rows = append(out.Rows, row)
		}
	}
	c.Response().Header().Set("Cache-Control", publicCacheControl)
	return c.JSON(http.StatusOK, out)
}

// GET /v1/public/comparisons/:symbols/image?lang=&format=
//
// format is "post", the image to share, or "preview", the wide one that a
// network shows for a link.
func (h *handlers) publicImage(c *echo.Context) error {
	format := "post"
	if v := httpx.QueryString(c, "format"); v != nil && *v != "" {
		format = *v
	}
	if format != "post" && format != "preview" {
		return httpx.BadRequest("format must be post or preview")
	}
	symbols, data, err := h.publicData(c)
	if err != nil {
		return err
	}
	lang := marketbrief.ResolveLanguage(httpx.QueryString(c, "lang"))
	img := buildComparison(data.columns, h.logos.all(c.Request().Context(), data.columns, h.logos.kept), data.session, lang)
	card, render := cardComparison, export.RenderMarket
	if format == "preview" {
		card, render = cardComparison+"-preview", export.RenderComparisonPreview
	}
	return h.imageFor(c, publicCacheControl, h.public, card, fileName(symbols), data.session.day, lang, img, render)
}

func fileName(symbols []string) string {
	return strings.ToLower(strings.ReplaceAll(strings.Join(symbols, "-"), ".", ""))
}
