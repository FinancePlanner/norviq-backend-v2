package marketshare

import (
	"context"
	"errors"
	"math"
	"net/http"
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
)

// sharesPerUnit is for a class of shares that is a fixed part of the one the
// provider counts: 1,500 Berkshire Hathaway B shares are one A share.
var sharesPerUnit = map[string]float64{"BRK.B": 1500}

// companyFigures collects one company's column. The filings come first: they
// refuse an unknown symbol without asking the market data provider.
func companyFigures(ctx context.Context, symbol string, reports ReportSource, companies CompanySource) (figures, error) {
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
	// Shares and value are in millions. The profile may be a day old, so the
	// value may also fit the previous close.
	shares, stated := *profile.ShareOutstanding*1e6, *profile.MarketCapitalization*1e6
	if n, ok := sharesPerUnit[symbol]; ok {
		shares *= n
	}
	f.marketValue = quote.CurrentPrice * shares
	if f.marketValue <= 0 || !within(f.marketValue, stated, sameValue) &&
		(quote.PreviousClose == nil || !within(*quote.PreviousClose*shares, stated, sameValue)) {
		return refuse("price times shares is not the stated market value")
	}

	metric := func(key string) float64 { v, _ := basics.Metric[key].Number(); return v }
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
	var ok bool
	if f.revenue, ok = pickRevenue(report.Revenue, implied("psTTM"), industry); !ok {
		return refuse("the sources disagree about revenue")
	}
	if f.netIncome, ok = pickNetIncome(report.NetIncome, implied("peTTM")); !ok {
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

// distance is how far a is from reference, as a share of it. Just after a
// report the reference may still be a quarter behind, so the nearer counts.
func distance(a filings.Amount, reference float64) float64 {
	d := math.Abs(a.Value/reference - 1)
	if a.Before != nil {
		d = min(d, math.Abs(*a.Before/reference-1))
	}
	return d
}

// pickRevenue finds a company's total revenue among the tags it uses. The
// reference is the market data provider's revenue, 0 when unknown. For banks
// and brokers it includes the interest they pay, so their own total is lower.
func pickRevenue(amounts []filings.Amount, reference float64, industry string) (float64, bool) {
	finance := industry == "Banking" || industry == "Financial Services"
	best, bestDistance := -1, math.Inf(1)
	for i, a := range amounts {
		if a.Value <= 0 {
			continue
		}
		if finance && a.Tag == filings.TagNetOfInterest {
			return a.Value, true
		}
		if reference <= 0 {
			if a.Tag == filings.TagRevenues {
				return a.Value, true
			}
			continue
		}
		if d := distance(a, reference); d < bestDistance {
			best, bestDistance = i, d
		}
	}
	if best < 0 {
		return 0, false
	}
	a := amounts[best]
	ok := bestDistance <= sameAmount || finance && a.Tag == filings.TagRevenues && a.Value < reference
	return a.Value, ok
}

// pickNetIncome finds the profit that belongs to the shareholders. The
// reference is the provider's, 0 when it has none, as for a loss.
func pickNetIncome(amounts []filings.Amount, reference float64) (float64, bool) {
	for _, a := range amounts {
		switch {
		case reference > 0 && distance(a, reference) <= sameAmount,
			reference <= 0 && a.Tag != filings.TagProfitLoss:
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
		case "inc", "corp", "corporation", "co", "company", "ltd", "limited", "plc", "nv", "sa", "llc", "lp", "&", "and", "the", "/the":
			words = words[:len(words)-1]
			continue
		}
		break
	}
	return strings.TrimRight(strings.Join(words, " "), ",")
}
