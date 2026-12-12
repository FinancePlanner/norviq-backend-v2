package stocks_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/features/stocks"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestCashLegMinorUnits(t *testing.T) {
	for _, c := range []struct {
		in     string
		amount float64
		code   string
		want   float64
	}{
		{"GBX", 25000, "GBP", 250},
		{"GBp", 25000, "GBP", 250},
		{"ZAc", 1000, "ZAR", 10},
		{"ILA", 500, "ILS", 5},
		{"USD", 20, "USD", 20},
		{"EUR", 20, "EUR", 20},
	} {
		code, amount := stocks.CashLeg(c.in, c.amount)
		if code != c.code || amount != c.want {
			t.Errorf("cashLeg(%q, %v) = %q, %v; want %q, %v", c.in, c.amount, code, amount, c.code, c.want)
		}
	}
}

// Sale proceeds land in a cash row in the sale's own currency: the holding's
// stored currency (minor units scaled to the major one), else (with no cached
// quote) the portfolio base. The account's old USD row is left alone.
func TestSellProceedsLandInSaleCurrency(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	db := e.app.Deps.DB
	userID, token := e.user(uniqueEmail("sell-currency"))
	eurStock := e.createStock(t, token, stockBody("EURX", 5, 8, "2024-05-06"))
	gbxStock := e.createStock(t, token, stockBody("GBXX", 200, 200, "2024-05-06"))
	nullStock := e.createStock(t, token, stockBody("NULX", 3, 5, "2024-05-06"))
	listID := uuid.MustParse(*eurStock.PortfolioListID)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, listID)
	exec(`UPDATE stocks SET currency = 'EUR' WHERE id = $1`, eurStock.ID)
	exec(`UPDATE stocks SET currency = 'GBX' WHERE id = $1`, gbxStock.ID)
	account, err := portfolios.FindOrCreateManualAccount(ctx, db, userID, listID)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', 50, current_date, now())`,
		uuid.New(), account.ID)

	sell := func(id string, shares, price float64) {
		t.Helper()
		if r := e.app.Do("POST", "/v1/stocks/id/"+id+"/sell", token, sellBody(shares, price, "2026-04-10")); r.Status != 200 {
			t.Fatalf("sell %s: %d %s", id, r.Status, r.Body)
		}
	}
	row := func(currency string) float64 {
		t.Helper()
		return e.float(t, `SELECT balance FROM cash_balances WHERE account_id = $1 AND currency = $2`, account.ID, currency)
	}

	sell(eurStock.ID, 2, 10)
	if c := row("EUR"); c != 20 {
		t.Fatalf("EUR row after the EUR sale = %v, want 20", c)
	}
	sell(gbxStock.ID, 100, 250)
	if c := row("GBP"); c != 250 {
		t.Fatalf("GBP row after the GBX sale = %v, want 250", c)
	}
	if n := e.count(t, `SELECT count(*) FROM cash_balances WHERE account_id = $1 AND currency = 'GBX'`, account.ID); n != 0 {
		t.Fatalf("a GBX cash row was written")
	}
	sell(nullStock.ID, 1, 7)
	if c := row("EUR"); c != 27 {
		t.Fatalf("EUR row after the NULL-currency sale = %v, want 27", c)
	}
	if c := row("USD"); c != 50 {
		t.Fatalf("USD row = %v, want 50 untouched", c)
	}
	// Each sale's transaction carries the sale's currency, as quoted.
	for symbol, want := range map[string]string{"EURX": "EUR", "GBXX": "GBX", "NULX": "EUR"} {
		if got := saleTxCurrency(t, e, account.ID, symbol); got != want {
			t.Errorf("%s sale transaction currency %q, want %q", symbol, got, want)
		}
	}
}

// A holding with no stored currency is sold in the currency the valuation
// gives it: its latest cached quote's (read from the quote cache, never the
// provider), kept as quoted so a GBp sale lands scaled in GBP, else the
// portfolio's base. The sale's transaction carries the same code.
func TestSellNullCurrencyFollowsCachedQuote(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	db := e.app.Deps.DB
	userID, token := e.user(uniqueEmail("sell-quote-currency"))
	usdStock := e.createStock(t, token, stockBody("USQX", 4, 20, "2024-05-06"))
	gbpStock := e.createStock(t, token, stockBody("LSEX", 300, 180, "2024-05-06"))
	bareStock := e.createStock(t, token, stockBody("BARX", 2, 5, "2024-05-06"))
	listID := uuid.MustParse(*usdStock.PortfolioListID)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, listID)
	quote := func(provider, symbol, currency string, price float64, asOf string) {
		t.Helper()
		exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, $2, $3, $4, $5, $6, now())`,
			uuid.New(), provider, symbol, currency, price, asOf)
	}
	// The latest quote wins, whichever provider wrote it.
	quote("old", "USQX", "EUR", 19, "2026-04-01T10:00:00Z")
	quote("new", "USQX", "USD", 21, "2026-04-09T10:00:00Z")
	quote("new", "LSEX", "GBp", 240, "2026-04-09T10:00:00Z")
	account, err := portfolios.FindOrCreateManualAccount(ctx, db, userID, listID)
	if err != nil {
		t.Fatal(err)
	}
	sell := func(id string, shares, price float64) {
		t.Helper()
		if r := e.app.Do("POST", "/v1/stocks/id/"+id+"/sell", token, sellBody(shares, price, "2026-04-10")); r.Status != 200 {
			t.Fatalf("sell %s: %d %s", id, r.Status, r.Body)
		}
	}
	row := func(currency string) float64 {
		t.Helper()
		return e.float(t, `SELECT coalesce(sum(balance), 0) FROM cash_balances WHERE account_id = $1 AND currency = $2`, account.ID, currency)
	}

	sell(usdStock.ID, 2, 25)
	if c := row("USD"); c != 50 {
		t.Fatalf("USD row after the USD-quoted sale = %v, want 50", c)
	}
	sell(gbpStock.ID, 100, 250)
	if c := row("GBP"); c != 250 {
		t.Fatalf("GBP row after the GBp-quoted sale = %v, want 250", c)
	}
	sell(bareStock.ID, 1, 6)
	if c := row("EUR"); c != 6 {
		t.Fatalf("EUR row after the unquoted sale = %v, want 6", c)
	}
	if n := e.count(t, `SELECT count(*) FROM cash_balances WHERE account_id = $1 AND currency NOT IN ('USD', 'GBP', 'EUR')`, account.ID); n != 0 {
		t.Fatalf("%d cash rows in another currency", n)
	}
	for symbol, want := range map[string]string{"USQX": "USD", "LSEX": "GBp", "BARX": "EUR"} {
		if got := saleTxCurrency(t, e, account.ID, symbol); got != want {
			t.Errorf("%s sale transaction currency %q, want %q", symbol, got, want)
		}
	}
}

// When the portfolio's base is not a currency code, a sale with no currency
// of its own lands in the manual account's currency (USD), from the sell
// route and from the ledger alike, never in a row named after that base.
func TestSaleBaseFallbackIsManualAccountCurrency(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	db := e.app.Deps.DB
	userID, token := e.user(uniqueEmail("sell-odd-base"))
	held := e.createStock(t, token, stockBody("ODDX", 3, 10, "2024-05-06"))
	listID := uuid.MustParse(*held.PortfolioListID)
	if _, err := db.Exec(ctx, `UPDATE portfolio_lists SET base_currency = 'EURO' WHERE id = $1`, listID); err != nil {
		t.Fatal(err)
	}
	account, err := portfolios.FindOrCreateManualAccount(ctx, db, userID, listID)
	if err != nil {
		t.Fatal(err)
	}
	if r := e.app.Do("POST", "/v1/stocks/id/"+held.ID+"/sell", token, sellBody(1, 12, "2026-04-10")); r.Status != 200 {
		t.Fatalf("sell: %d %s", r.Status, r.Body)
	}
	if got := saleTxCurrency(t, e, account.ID, "ODDX"); got != "USD" {
		t.Fatalf("sale transaction currency %q, want USD", got)
	}

	// The ledger's own fallback, for a trade that names no currency.
	instrument := uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, $2, 'ODDY', 'NASDAQ', 'USD', now())`,
		instrument, "test-"+instrument.String()); err != nil {
		t.Fatal(err)
	}
	day := time.Unix(1_790_812_800, 0)
	record := func(rec stocks.LedgerTradeRecorder, trade stocks.LedgerTrade) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			_, err := rec.Record(ctx, tx, []stocks.LedgerTrade{trade}, userID, listID, nil, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(stocks.LedgerTradeRecorder{SkipCash: true}, stocks.LedgerTrade{
		Symbol: "ODDY", Side: stocks.LedgerBuy, Quantity: 2, Price: 5,
		TradeDate: day, InstrumentID: &instrument, ExternalID: "manual:odd-buy",
	})
	record(stocks.LedgerTradeRecorder{}, stocks.LedgerTrade{
		Symbol: "ODDY", Side: stocks.LedgerSell, Quantity: 1, Price: 8,
		TradeDate: day, InstrumentID: &instrument, ExternalID: "manual:odd-sell",
	})

	if c := e.float(t, `SELECT coalesce(sum(balance), 0) FROM cash_balances WHERE account_id = $1 AND currency = 'USD'`, account.ID); c != 20 {
		t.Fatalf("USD cash = %v, want 20 (12 from the route, 8 from the ledger)", c)
	}
	if n := e.count(t, `SELECT count(*) FROM cash_balances WHERE account_id = $1 AND currency <> 'USD'`, account.ID); n != 0 {
		t.Fatalf("%d cash rows not in USD", n)
	}
}

// saleTxCurrency is the currency of the account's one sell transaction of symbol.
func saleTxCurrency(t *testing.T, e *env, accountID uuid.UUID, symbol string) string {
	t.Helper()
	var currency string
	if err := e.app.Deps.DB.QueryRow(context.Background(), `SELECT t.currency FROM transactions t
		JOIN instruments i ON i.id = t.instrument_id
		WHERE t.account_id = $1 AND t.type = 'sell' AND i.symbol = $2`, accountID, symbol).Scan(&currency); err != nil {
		t.Fatalf("%s sale transaction: %v", symbol, err)
	}
	return currency
}

type noQuotes struct{}

func (noQuotes) QuoteBatch(context.Context, []string) (marketdata.QuoteBatchResponse, error) {
	return marketdata.QuoteBatchResponse{}, errors.New("no quotes in this test")
}

// recordingFx answers the legacy realized-P&L conversion from a fixed table
// and records the pairs asked for.
type recordingFx struct {
	rates map[string]float64
	mu    sync.Mutex
	asked []string
}

func (f *recordingFx) Fx(_ context.Context, pair string) (marketdata.FxRateResponse, error) {
	f.mu.Lock()
	f.asked = append(f.asked, pair)
	f.mu.Unlock()
	rate, ok := f.rates[pair]
	if !ok {
		return marketdata.FxRateResponse{}, errors.New("no rate")
	}
	return marketdata.FxRateResponse{Base: pair[:3], Quote: pair[3:], Rate: rate}, nil
}

// With FX valuation disabled, a manual sale's realized P&L converts from the
// sale's transaction currency through the legacy FX source: a USD-base
// portfolio selling an EUR-stored holding counts EUR->USD, not 1:1.
func TestRealizedPnlFlagOffConvertsSaleCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "")
	t.Setenv("BILLING_PREMIUM_EMAILS", "")
	t.Setenv("BYPASS_BILLING", "")
	fxSrc := &recordingFx{rates: map[string]float64{"EURUSD": 1.1}}
	e := &env{app: testutil.NewApp(t, []server.Feature{
		stocks.Feature{Market: &fakeMarket{}},
		portfolio.Feature{Quotes: noQuotes{}, Fx: fxSrc},
	})}
	_, token := e.user(uniqueEmail("realized-flag-off"))
	held := e.createStock(t, token, stockBody("EURX", 5, 8, "2024-05-06"))
	listID := uuid.MustParse(*held.PortfolioListID)
	ctx := context.Background()
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE portfolio_lists SET base_currency = 'USD' WHERE id = $1`, listID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE stocks SET currency = 'EUR' WHERE id = $1`, held.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.app.Do("POST", "/v1/stocks/id/"+held.ID+"/sell", token, sellBody(2, 10, "2026-04-10")); r.Status != 200 {
		t.Fatalf("sell: %d %s", r.Status, r.Body)
	}

	r := e.app.Do("GET", "/v1/portfolio/summary?portfolioId="+listID.String(), token, nil)
	if r.Status != 200 {
		t.Fatalf("summary: %d %s", r.Status, r.Body)
	}
	var s struct {
		RealizedPnl float64 `json:"realizedPnl"`
	}
	r.JSON(t, &s)
	// (10 - 8) x 2 = 4 EUR, at 1.1.
	if math.Abs(s.RealizedPnl-4.4) > 1e-9 {
		t.Fatalf("realizedPnl = %v, want 4.4: %s", s.RealizedPnl, r.Body)
	}
	fxSrc.mu.Lock()
	defer fxSrc.mu.Unlock()
	if !slices.Contains(fxSrc.asked, "EURUSD") {
		t.Fatalf("legacy FX pairs asked: %v", fxSrc.asked)
	}
}

// Owner decision 2026-12-10 ("Normalise now"): flag-off realized P&L
// normalises minor units. A holding stored in GBp (pence) sells with currency
// GBp, and its realized P&L reaches the summary in pounds, converted GBP->USD;
// the FX source is never asked for a pence pair.
func TestRealizedPnlFlagOffNormalisesPenceSale(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "")
	t.Setenv("BILLING_PREMIUM_EMAILS", "")
	t.Setenv("BYPASS_BILLING", "")
	fxSrc := &recordingFx{rates: map[string]float64{"GBPUSD": 1.25}}
	e := &env{app: testutil.NewApp(t, []server.Feature{
		stocks.Feature{Market: &fakeMarket{}},
		portfolio.Feature{Quotes: noQuotes{}, Fx: fxSrc},
	})}
	_, token := e.user(uniqueEmail("realized-pence"))
	held := e.createStock(t, token, stockBody("PENX", 5, 800, "2024-05-06"))
	listID := uuid.MustParse(*held.PortfolioListID)
	ctx := context.Background()
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE portfolio_lists SET base_currency = 'USD' WHERE id = $1`, listID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE stocks SET currency = 'GBp' WHERE id = $1`, held.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.app.Do("POST", "/v1/stocks/id/"+held.ID+"/sell", token, sellBody(2, 1000, "2026-04-10")); r.Status != 200 {
		t.Fatalf("sell: %d %s", r.Status, r.Body)
	}

	r := e.app.Do("GET", "/v1/portfolio/summary?portfolioId="+listID.String(), token, nil)
	if r.Status != 200 {
		t.Fatalf("summary: %d %s", r.Status, r.Body)
	}
	var s struct {
		RealizedPnl float64 `json:"realizedPnl"`
	}
	r.JSON(t, &s)
	// (1000 - 800) x 2 = 400 pence = 4 GBP, at 1.25.
	if math.Abs(s.RealizedPnl-5) > 1e-9 {
		t.Fatalf("realizedPnl = %v, want 5: %s", s.RealizedPnl, r.Body)
	}
	fxSrc.mu.Lock()
	defer fxSrc.mu.Unlock()
	if !slices.Equal(fxSrc.asked, []string{"GBPUSD"}) {
		t.Fatalf("legacy FX pairs asked: %v", fxSrc.asked)
	}
}

// The same normalisation reaches a holding with no stored currency whose
// latest cached quote is GBp: its sale is labeled GBp (the rule of
// TestSellNullCurrencyFollowsCachedQuote), so with the flag off its realized
// P&L is read as pence and converted GBP->USD.
func TestRealizedPnlFlagOffNormalisesCachedQuotePenceSale(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "")
	t.Setenv("BILLING_PREMIUM_EMAILS", "")
	t.Setenv("BYPASS_BILLING", "")
	fxSrc := &recordingFx{rates: map[string]float64{"GBPUSD": 1.25}}
	e := &env{app: testutil.NewApp(t, []server.Feature{
		stocks.Feature{Market: &fakeMarket{}},
		portfolio.Feature{Quotes: noQuotes{}, Fx: fxSrc},
	})}
	userID, token := e.user(uniqueEmail("realized-quote-pence"))
	held := e.createStock(t, token, stockBody("QPNX", 5, 800, "2024-05-06"))
	if held.Currency != nil {
		t.Fatalf("fixture: stored currency %v, want none", *held.Currency)
	}
	listID := uuid.MustParse(*held.PortfolioListID)
	ctx := context.Background()
	db := e.app.Deps.DB
	if _, err := db.Exec(ctx, `UPDATE portfolio_lists SET base_currency = 'USD' WHERE id = $1`, listID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'new', 'QPNX', 'GBp', 900, '2026-04-09T10:00:00Z', now())`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if r := e.app.Do("POST", "/v1/stocks/id/"+held.ID+"/sell", token, sellBody(2, 1000, "2026-04-10")); r.Status != 200 {
		t.Fatalf("sell: %d %s", r.Status, r.Body)
	}
	account, err := portfolios.FindOrCreateManualAccount(ctx, db, userID, listID)
	if err != nil {
		t.Fatal(err)
	}
	if got := saleTxCurrency(t, e, account.ID, "QPNX"); got != "GBp" {
		t.Fatalf("sale transaction currency %q, want GBp", got)
	}

	r := e.app.Do("GET", "/v1/portfolio/summary?portfolioId="+listID.String(), token, nil)
	if r.Status != 200 {
		t.Fatalf("summary: %d %s", r.Status, r.Body)
	}
	var s struct {
		RealizedPnl float64 `json:"realizedPnl"`
	}
	r.JSON(t, &s)
	// (1000 - 800) x 2 = 400 pence = 4 GBP, at 1.25.
	if math.Abs(s.RealizedPnl-5) > 1e-9 {
		t.Fatalf("realizedPnl = %v, want 5: %s", s.RealizedPnl, r.Body)
	}
	fxSrc.mu.Lock()
	defer fxSrc.mu.Unlock()
	if !slices.Equal(fxSrc.asked, []string{"GBPUSD"}) {
		t.Fatalf("legacy FX pairs asked: %v", fxSrc.asked)
	}
}

// Before the first save, the preview warns against the currency that save
// opens the manual account in: the portfolio's base. After the save, the
// account's currency gives the same warnings.
func TestPreviewWithoutAccountUsesPortfolioBase(t *testing.T) {
	e := newTradesEnv(t)
	ctx := context.Background()
	seedInstruments(t, e, "AAA")
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, e.listID); err != nil {
		t.Fatal(err)
	}
	eur, usd := "EUR", "USD"
	row := func(c *string) stocks.TradeInput {
		r := buy("AAA", 1, 100, "2024-03-10")
		r.Currency = c
		return r
	}
	check := func(label string, p stocks.TradesPreview) {
		t.Helper()
		if len(issueCodes(p.Issues, 0)) != 0 || !hasIssue(p.Issues, 1, stocks.TradeIssueCurrencyMismatch) || len(issueCodes(p.Issues, 2)) != 0 {
			t.Fatalf("%s: %+v", label, p)
		}
	}

	p := e.preview(t, row(&eur), row(&usd), row(nil))
	check("no account", p)
	if c, err := portfolios.ManualAccountCurrency(ctx, e.app.Deps.DB, e.listID); err != nil || c != "EUR" {
		t.Fatalf("currency the save will open the account in: %q %v", c, err)
	}

	opening := buy("AAA", 2, 90, "2024-03-01")
	opening.Currency = &eur
	e.record(t, opening)
	if c := e.float(t, `SELECT count(*) FROM accounts WHERE user_id = $1 AND broker = 'manual' AND base_currency = 'EUR'`, e.userID); c != 1 {
		t.Fatalf("the save opened %v EUR manual accounts, want 1", c)
	}
	p = e.preview(t, row(&eur), row(&usd), row(nil))
	if p.BaseCurrency != "EUR" {
		t.Fatalf("after the save: base %q, want EUR", p.BaseCurrency)
	}
	check("after the save", p)
}

// One portfolio holding the same symbol in two currencies (reachable by a
// deletion merge that keeps them apart) is two rows. A sale is addressed by
// stock id: it reduces that row only and books its proceeds in that row's
// currency. An edit is addressed by id too: one that neither moves nor
// renames the row, and whose currency fits no other row, edits that row in
// place and answers with its id; the other row is untouched.
func TestTwoCurrencyRowsOfOneSymbolAreAddressedById(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	db := e.app.Deps.DB
	userID, token := e.user(uniqueEmail("two-currency-rows"))
	seed := e.createStock(t, token, stockBody("AAA", 5, 10, "2024-05-06"))
	listID := uuid.MustParse(*seed.PortfolioListID)
	sek := uuid.New()
	if _, err := db.Exec(ctx, `UPDATE stocks SET currency = 'DKK' WHERE id = $1`, seed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES ($1, $2, 'AAA', 8, 20, '2024-05-07', now(), $3, 'SEK')`, sek, userID, listID); err != nil {
		t.Fatal(err)
	}
	account, err := portfolios.FindOrCreateManualAccount(ctx, db, userID, listID)
	if err != nil {
		t.Fatal(err)
	}

	if r := e.app.Do("POST", "/v1/stocks/id/"+sek.String()+"/sell", token, sellBody(3, 30, "2026-04-10")); r.Status != 200 {
		t.Fatalf("sell: %d %s", r.Status, r.Body)
	}
	rows := e.storedRows(t, userID, "AAA")
	if len(rows) != 2 || !strings.Contains(strings.Join(rows, " "), "|5|10|DKK|") || !strings.Contains(strings.Join(rows, " "), "|5|20|SEK|") {
		t.Fatalf("rows after the SEK sale: %v", rows)
	}
	if c := e.float(t, `SELECT balance FROM cash_balances WHERE account_id = $1 AND currency = 'SEK'`, account.ID); c != 90 {
		t.Fatalf("SEK row = %v, want 90", c)
	}
	if n := e.count(t, `SELECT count(*) FROM cash_balances WHERE account_id = $1 AND currency = 'DKK'`, account.ID); n != 0 {
		t.Fatalf("DKK cash row written by a SEK sale")
	}

	before := e.storedRows(t, userID, "AAA")
	body := stockBody("AAA", 5, 10, "2024-05-06")
	body["portfolioListId"] = listID.String()
	r := e.app.Do("PUT", "/v1/stocks/id/"+seed.ID, token, body)
	if r.Status != 200 {
		t.Fatalf("edit without a currency: %d %s", r.Status, r.Body)
	}
	var edited stocks.StockResponse
	r.JSON(t, &edited)
	if !strings.EqualFold(edited.ID, seed.ID) {
		t.Fatalf("edit answered with row %s, want the edited row %s", edited.ID, seed.ID)
	}
	if after := e.storedRows(t, userID, "AAA"); !slices.Equal(before, after) {
		t.Fatalf("rows changed: %v -> %v", before, after)
	}
}
