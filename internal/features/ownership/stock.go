package ownership

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"norviq-api/internal/store/ownershipdb"
)

// unequalClasses are the companies (CIK) whose share classes are not worth the
// same, so that their shares cannot be added up: Berkshire Hathaway.
var unequalClasses = []int64{1067983}

// readStock is a stock's answer without meta and price.
func readStock(ctx context.Context, q *ownershipdb.Queries, a asked, in *filings) (stockDTO, error) {
	covered, coverage, err := lookUp(ctx, q, []asked{a}, in)
	if err != nil {
		return stockDTO{}, err
	}
	symbol := a.symbol
	out := stockDTO{Symbol: a.written, Coverage: coverage[symbol]}
	stock, ok := covered[symbol]
	if !ok || in == nil {
		return out, nil
	}
	quarters, err := q.QuartersOf(ctx, symbol)
	if err != nil {
		return stockDTO{}, err
	}
	newest, err := newestQuarter(symbol, quarters, in)
	if err != nil {
		return stockDTO{}, err
	}
	company := companyOf(&stock)
	var held int64 // of the company, in all its classes
	if company != nil {
		if held, err = addClasses(ctx, q, company, *stock.Cik, in); err != nil {
			return stockDTO{}, err
		}
	}
	institutions := &institutionsDTO{
		Shares: *newest.Shares, Filers: *newest.Filers, ChangePercent: percent(newest.ChangePercent),
		Added: newest.Added, Reduced: newest.Reduced, Opened: newest.Opened, Exited: newest.Exited, DidNotReport: newest.DidNotReport,
		History: inNewestUnits(quarters),
	}
	if newest.Price != nil {
		institutions.ValueUSD = finite(math.Round(float64(*newest.Shares) * *newest.Price))
	}
	out.Note = noteOf(&stock, company)
	if out.Note == "" {
		institutions.PercentOfCompany = shareOf(held, company)
		if p := institutions.PercentOfCompany; p != nil && *p > 100 {
			out.Note = noteAbove100
		}
	}
	out.Symbol, out.Name = symbol, stock.Name
	out.Period, out.Institutions, out.Company = in.newest().Format(time.DateOnly), institutions, company
	return out, nil
}

// newestQuarter is the row of the newest period. Its shares and filers are set.
func newestQuarter(symbol string, quarters []ownershipdb.OwnStockQuarter, in *filings) (*ownershipdb.OwnStockQuarter, error) {
	if len(quarters) > 0 {
		if q := &quarters[len(quarters)-1]; q.Period.Equal(in.newest()) && q.Shares != nil && q.Filers != nil {
			return q, nil
		}
	}
	return nil, fmt.Errorf("ownership: %s has no numbers for the newest quarter", symbol)
}

// inNewestUnits is the shares held in each quarter. They are stored as
// reported then, so every later split is applied.
func inNewestUnits(quarters []ownershipdb.OwnStockQuarter) []periodShares {
	out := make([]periodShares, 0, len(quarters))
	units := 1.0
	for i := len(quarters) - 1; i >= 0; i-- {
		q := &quarters[i]
		if q.Shares != nil {
			out = append(out, periodShares{q.Period.Format(time.DateOnly), int64(math.Round(float64(*q.Shares) * units))})
		}
		units *= q.SplitFactor
	}
	slices.Reverse(out)
	return out
}

// companyOf is the company behind a common stock, without its classes, or nil
// when its shares are unknown or cannot be added up.
func companyOf(stock *ownershipdb.OwnStock) *companyDTO {
	if stock.Kind != KindCommon || stock.Cik == nil || slices.Contains(unequalClasses, *stock.Cik) ||
		stock.SharesOutstanding == nil || *stock.SharesOutstanding <= 0 {
		return nil
	}
	company := &companyDTO{SharesOutstanding: *stock.SharesOutstanding, Symbols: []string{}}
	if stock.SharesAsOf != nil {
		company.AsOf = stock.SharesAsOf.Format(time.DateOnly)
	}
	if stock.SourceUrl != nil {
		company.SourceURL = *stock.SourceUrl
	}
	return company
}

// addClasses names the company's share classes, and returns how many shares
// institutions hold in all of them together.
func addClasses(ctx context.Context, q *ownershipdb.Queries, company *companyDTO, cik int64, in *filings) (held int64, err error) {
	classes, err := q.CompanyShares(ctx, ownershipdb.CompanySharesParams{Period: in.newest(), Cik: cik})
	if err != nil {
		return 0, err
	}
	for _, c := range classes {
		company.Symbols = append(company.Symbols, c.Symbol)
		if c.Shares != nil {
			held += *c.Shares
		}
	}
	return held, nil
}

// noteOf says why a stock has no percentage of its company, or is empty.
func noteOf(stock *ownershipdb.OwnStock, company *companyDTO) string {
	switch {
	case stock.Cik != nil && slices.Contains(unequalClasses, *stock.Cik):
		return noteUnequalClasses
	case stock.Kind != KindCommon:
		return noteUnitsDiffer // an ADR's or a fund's units are not the company's shares
	case company == nil:
		return noteShareCountMissing
	}
	return ""
}

// shareOf is shares as a percentage of all the company's shares.
func shareOf(shares int64, company *companyDTO) *float64 {
	if company == nil {
		return nil
	}
	p := float64(shares) / float64(company.SharesOutstanding) * 100
	return percent(&p)
}

// insightOf compares what institutions did with what the price did. It is
// empty unless both moved by at least 1%.
func insightOf(holdings, price *float64) string {
	if holdings == nil || price == nil || math.Abs(*holdings) < 1 || math.Abs(*price) < 1 {
		return ""
	}
	switch {
	case *holdings > 0 && *price < 0:
		return insightAddedPriceFell
	case *holdings > 0:
		return insightAddedPriceRose
	case *price < 0:
		return insightReducedPriceFell
	}
	return insightReducedPriceRose
}

// percent rounds percentage points to 2 decimals.
func percent(v *float64) *float64 {
	if v == nil {
		return nil
	}
	return finite(math.Round(*v*100) / 100)
}

// finite is v, or nil when JSON cannot hold it.
func finite(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	if v == 0 {
		v = 0 // not -0
	}
	return &v
}
