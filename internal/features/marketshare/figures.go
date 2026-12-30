package marketshare

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/filings"
	"norviq-api/internal/platform/marketdata"

	"golang.org/x/sync/errgroup"
)

// CompanySource prices and describes a company (marketdata.Service).
type CompanySource interface {
	Quote(ctx context.Context, symbol string) (marketdata.QuoteResponse, error)
	Profile(ctx context.Context, symbol string) (marketdata.CompanyProfileResponse, error)
	BasicFinancials(ctx context.Context, symbol string) (marketdata.BasicFinancialsResponse, error)
}

// ReportSource is what a company reported (filings.Client).
type ReportSource interface {
	Annualized(ctx context.Context, symbol string) (filings.Company, error)
}

// figures are one company's column. Amounts are US dollars; OperatingIncome
// and ForwardPE are nil when there is none.
type figures struct {
	symbol, name, logo string
	pricedAt           time.Time
	end                string // of the twelve months, yyyy-MM-dd

	marketValue, revenue, netIncome float64
	operatingIncome, forwardPE      *float64
}

// errNotCovered says that a company cannot be compared: a figure is missing or
// two sources disagree about it. The reason is for the log.
type errNotCovered struct{ symbol, reason string }

func (e *errNotCovered) Error() string { return e.symbol + " is not covered: " + e.reason }

const (
	// sameAmount is how far two sources may differ on a figure.
	sameAmount = 0.05
	// sameValue is the same for a market value, whose price moves in between.
	sameValue = 0.10
	// providerLag is how long after a report the provider may still show the
	// quarter before.
	providerLag = 21 * 24 * time.Hour
)

// sharesPerUnit is for a class of shares that is a fixed part of the one the
// provider counts: 1,500 Berkshire Hathaway B shares are one A share.
var sharesPerUnit = map[string]float64{"BRK.B": 1500}

// companyFigures collects one company's column. The filings come first: they
// refuse an unknown symbol without asking the market data provider.
func companyFigures(ctx context.Context, symbol string, reports ReportSource, companies CompanySource, now time.Time) (figures, error) {
	refuse := func(reason string) (figures, error) { return figures{}, &errNotCovered{symbol, reason} }
	report, err := reports.Annualized(ctx, symbol)
	if errors.Is(err, filings.ErrNotCovered) {
		return refuse("no twelve months in the filings")
	}
	if err != nil {
		return figures{}, err
	}
	var (
		quote   marketdata.QuoteResponse
		profile marketdata.CompanyProfileResponse
		basics  marketdata.BasicFinancialsResponse
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { quote, err = companies.Quote(gctx, symbol); return err })
	g.Go(func() (err error) { profile, err = companies.Profile(gctx, symbol); return err })
	g.Go(func() (err error) { basics, err = companies.BasicFinancials(gctx, symbol); return err })
	if err := g.Wait(); err != nil {
		if e, ok := errors.AsType[*httpx.Error](err); ok && e.Status == http.StatusNotFound {
			return refuse(e.Reason)
		}
		return figures{}, err
	}

	if profile.Currency == nil || *profile.Currency != "USD" {
		return refuse("not in US dollars")
	}
	if profile.Name == nil || strings.TrimSpace(*profile.Name) == "" || profile.ShareOutstanding == nil || profile.MarketCapitalization == nil {
		return refuse("the profile has a gap")
	}
	f := figures{
		symbol: symbol, name: shortName(*profile.Name), end: report.End, operatingIncome: report.OperatingIncome,
		pricedAt: time.UnixMicro(int64(quote.Timestamp * 1e6)),
	}
	if profile.Logo != nil {
		f.logo = *profile.Logo
	}
	metric := func(key string) float64 { v, _ := basics.Metric[key].Number(); return v }
	// Shares and values are in millions.
	shares := *profile.ShareOutstanding * 1e6
	if n, ok := sharesPerUnit[symbol]; ok {
		shares *= n
	}
	f.marketValue = quote.CurrentPrice * shares
	if !plausibleValue(quote, shares, *profile.MarketCapitalization*1e6, metric("marketCapitalization")*1e6) {
		return refuse("price times shares is not the stated market value")
	}

	// The provider's own revenue and profit, from ratios of one day.
	implied := func(ratio string) float64 {
		if r := metric(ratio); r > 0 {
			return metric("marketCapitalization") * 1e6 / r
		}
		return 0
	}
	industry := ""
	if profile.FinnhubIndustry != nil {
		industry = *profile.FinnhubIndustry
	}
	filed, err := time.Parse(time.DateOnly, report.Filed)
	fresh := err == nil && now.Sub(filed) < providerLag
	var ok bool
	if f.revenue, ok = pickRevenue(report.Revenue, implied("psTTM"), industry, fresh); !ok {
		return refuse("the sources disagree about revenue")
	}
	if f.netIncome, ok = pickNetIncome(report.NetIncome, implied("peTTM"), fresh); !ok {
		return refuse("the sources disagree about net income")
	}
	if pe := metric("forwardPE"); pe > 0 {
		f.forwardPE = &pe
	}
	return f, nil
}

func within(v, reference, share float64) bool {
	return reference > 0 && math.Abs(v/reference-1) <= share
}

// plausibleValue reports that price times shares is the market value one of
// the stated ones says. Those may be a day old, so the previous close may fit
// in place of the price. After a move that looks like a split that proves
// nothing: the shares may be those from before it.
func plausibleValue(q marketdata.QuoteResponse, shares float64, stated ...float64) bool {
	if q.CurrentPrice <= 0 || shares <= 0 {
		return false
	}
	fits := func(price float64) bool {
		return slices.ContainsFunc(stated, func(value float64) bool { return within(price*shares, value, sameValue) })
	}
	return fits(q.CurrentPrice) ||
		q.PreviousClose != nil && !likeSplit(q.CurrentPrice, *q.PreviousClose) && fits(*q.PreviousClose)
}

// likeSplit reports a move of more than 40%, or one that fits a split of three
// for two, four for three or five for four.
func likeSplit(price, previous float64) bool {
	return !within(price, previous, 0.4) || slices.ContainsFunc([]float64{2.0 / 3, 3.0 / 4, 4.0 / 5}, func(ratio float64) bool {
		return within(price, previous*ratio, 0.02)
	})
}

// Banks and brokers state their revenue after the interest they pay, the
// provider before it. Theirs was between half of the provider's and all of it
// for the ones measured (Goldman Sachs 0.50, American Express 0.94).
const financeLeast = 0.4

// pickRevenue finds a company's total revenue among the tags it uses. The
// reference is the market data provider's revenue, 0 when unknown: then nothing
// is certain. fresh says that the provider may not know the newest report yet,
// so that the figure of a quarter earlier may fit in place of the newest.
func pickRevenue(amounts []filings.Amount, reference float64, industry string, fresh bool) (float64, bool) {
	same := func(_ filings.Amount, v float64) bool { return within(v, reference, sameAmount) }
	afterInterest := func(_ filings.Amount, v float64) bool {
		return v >= financeLeast*reference && v <= (1+sameAmount)*reference
	}
	tagged := func(tag string, fits func(filings.Amount, float64) bool) func(filings.Amount, float64) bool {
		return func(a filings.Amount, v float64) bool { return a.Tag == tag && fits(a, v) }
	}
	rules := []func(filings.Amount, float64) bool{same}
	if industry == "Banking" || industry == "Financial Services" {
		rules = []func(filings.Amount, float64) bool{
			tagged(filings.TagNetOfInterest, afterInterest), same, tagged(filings.TagRevenues, afterInterest),
		}
	}
	if reference <= 0 {
		return 0, false
	}
	for _, fits := range rules {
		// The preferred tag first, with either figure: a part of the revenue
		// may be as large now as the whole was a quarter earlier.
		for _, a := range amounts {
			// One quarter does not change a year's revenue by more than 30%.
			if a.Value > 0 && (fits(a, a.Value) || fresh && a.Before != nil && fits(a, *a.Before) && within(a.Value, *a.Before, 0.3)) {
				return a.Value, true
			}
		}
	}
	return 0, false
}

// pickNetIncome finds the profit that belongs to the shareholders. The
// reference is the provider's, 0 when it has none: that is a loss, now or, for
// a fresh report, a quarter earlier.
func pickNetIncome(amounts []filings.Amount, reference float64, fresh bool) (float64, bool) {
	fits := func(a filings.Amount, v float64) bool {
		if reference > 0 {
			return within(v, reference, sameAmount)
		}
		return v <= 0 && a.Tag != filings.TagProfitLoss
	}
	for _, a := range amounts {
		if fits(a, a.Value) || fresh && a.Before != nil && fits(a, *a.Before) {
			return a.Value, true
		}
	}
	return 0, false
}

// shortName drops the article and the legal form: "The Coca-Cola Co" is
// "Coca-Cola".
func shortName(name string) string {
	words := strings.Fields(name)
	if len(words) > 1 && strings.EqualFold(words[0], "the") {
		words = words[1:]
	}
	for len(words) > 1 {
		switch strings.ToLower(strings.Trim(words[len(words)-1], ".,")) {
		case "inc", "corp", "corporation", "co", "company", "ltd", "limited", "plc", "nv", "sa", "llc", "lp", "pbc", "&", "and", "the", "/the":
			words = words[:len(words)-1]
			continue
		}
		break
	}
	return strings.TrimRight(strings.Join(words, " "), ",")
}
