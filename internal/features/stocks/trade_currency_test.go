package stocks_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/stocks"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// in returns the trade with a currency.
func in(t stocks.TradeInput, code string) stocks.TradeInput {
	t.Currency = &code
	return t
}

// hold stores a holding directly: code "" is a row with no currency. minute
// orders the rows by creation.
func (e *tradesEnv) hold(t *testing.T, symbol string, shares, price float64, code string, minute int) {
	t.Helper()
	if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES ($1, $2, $3, $4, $5, '2024-01-02', timestamptz '2024-01-02 10:00Z' + make_interval(mins => $6), $7, NULLIF($8, ''))`,
		uuid.New(), e.userID, symbol, shares, price, minute, e.listID, code); err != nil {
		t.Fatal(err)
	}
}

// held is every stored row of symbol as shares|buy price|currency, oldest first.
func (e *tradesEnv) held(t *testing.T, symbol string) []string {
	t.Helper()
	rows, err := e.app.Deps.DB.Query(context.Background(), `SELECT shares || '|' || buy_price || '|' || coalesce(currency, 'NULL')
		FROM stocks WHERE portfolio_list_id = $1 AND symbol = $2 ORDER BY created_at, id`, e.listID, symbol)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (e *tradesEnv) wantHeld(t *testing.T, symbol string, want ...string) {
	t.Helper()
	if got := e.held(t, symbol); !slices.Equal(got, want) {
		t.Errorf("%s: holdings %v, want %v", symbol, got, want)
	}
}

// wantRefused checks that the preview and the save both refuse row index with
// code, and that the save writes nothing.
func (e *tradesEnv) wantRefused(t *testing.T, code string, index int, rows ...stocks.TradeInput) stocks.TradeRowIssue {
	t.Helper()
	count := func() int { return e.count(t, `SELECT count(*) FROM stocks WHERE user_id = $1`, e.userID) }
	before, tx := count(), e.transactions(t)
	issues := blockingIssues(e.preview(t, rows...).Issues)
	if len(issues) != 1 || issues[0].Index != index || issues[0].Code != code {
		t.Fatalf("preview issues %+v, want one %s on row %d", issues, code, index)
	}
	_, err := e.actions.RecordTrades(context.Background(), e.userID, e.list, rows)
	if re := rowsError(t, err); len(re.Issues) != 1 || re.Issues[0] != issues[0] {
		t.Fatalf("save issues %+v, preview %+v", re.Issues, issues)
	}
	if count() != before || e.transactions(t) != tx {
		t.Fatal("a refused batch wrote rows")
	}
	return issues[0]
}

func (e *tradesEnv) cachedQuote(t *testing.T, symbol, code string) {
	t.Helper()
	if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at)
		VALUES ($1, 'test', $2, $3, 100, '2026-04-09T10:00:00Z', now())`, uuid.New(), symbol, code); err != nil {
		t.Fatal(err)
	}
}

func (e *tradesEnv) wantTxCurrencies(t *testing.T, symbol string, want ...string) {
	t.Helper()
	rows, err := e.app.Deps.DB.Query(context.Background(), `SELECT tx.currency FROM transactions tx JOIN instruments i ON i.id = tx.instrument_id
		JOIN accounts a ON a.id = tx.account_id WHERE i.symbol = $1 AND a.user_id = $2 ORDER BY tx.trade_date`, symbol, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: transaction currencies %v, want %v", symbol, got, want)
	}
}

// A logged buy stores the currency it states on the holding; one that states
// none stores none, whatever the instrument says, since that code may only be
// the provider's default.
func TestLoggedBuyStoresItsCurrency(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "NEW", "BLK", "UNS", "SET", "PNC")
	e.hold(t, "UNS", 5, 10, "", 0)
	e.hold(t, "SET", 5, 10, "EUR", 0)
	e.record(t,
		in(buy("NEW", 5, 10, "2024-03-01"), "eur"),
		buy("BLK", 5, 10, "2024-03-01"),
		in(buy("UNS", 5, 30, "2024-03-01"), "SEK"),
		buy("SET", 5, 30, "2024-03-01"),
		in(buy("PNC", 5, 950, "2024-03-01"), "GBp"),
	)
	e.wantHeld(t, "NEW", "5|10|EUR")
	e.wantHeld(t, "BLK", "5|10|NULL")
	e.wantHeld(t, "UNS", "10|20|SEK")
	e.wantHeld(t, "SET", "10|20|EUR")
	e.wantHeld(t, "PNC", "5|950|GBp")
	// GBX is the same unit spelled another way.
	e.record(t, in(buy("PNC", 5, 1050, "2024-03-02"), "GBX"))
	e.wantHeld(t, "PNC", "10|1000|GBp")
}

// A trade in another currency than the holding's is refused, bought or sold:
// neither an average cost nor a realized P&L can mix two currencies. Pence
// are not pounds.
func TestLoggedTradeRefusesAnotherCurrency(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA", "PNC", "NEW")
	e.hold(t, "AAA", 5, 10, "EUR", 0)
	e.hold(t, "PNC", 5, 950, "GBp", 0)
	ok := buy("NEW", 1, 10, "2024-03-01")
	issue := e.wantRefused(t, stocks.TradeIssueCurrencyConflict, 1, ok, in(buy("AAA", 1, 10, "2024-03-02"), "USD"))
	if issue.Message != "You hold AAA in EUR, so a trade in USD can't be saved to it." {
		t.Errorf("message %q", issue.Message)
	}
	e.wantRefused(t, stocks.TradeIssueCurrencyConflict, 0, in(sell("AAA", 1, 10, "2024-03-02"), "USD"))
	e.wantRefused(t, stocks.TradeIssueCurrencyConflict, 0, in(buy("PNC", 1, 9.5, "2024-03-02"), "GBP"))
	e.wantHeld(t, "AAA", "5|10|EUR")
	e.wantHeld(t, "PNC", "5|950|GBp")
}

// A symbol held in two currencies: each trade reaches the row of its own
// currency, the share check counts that row alone, and a trade with none takes
// the oldest row.
func TestLoggedTradesOnACurrencyPair(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA")
	e.hold(t, "AAA", 5, 10, "DKK", 0)
	e.hold(t, "AAA", 8, 30, "SEK", 1)
	e.wantRefused(t, stocks.TradeIssueExceedsHolding, 0, in(sell("AAA", 6, 12, "2024-03-01"), "DKK"))
	issue := e.wantRefused(t, stocks.TradeIssueCurrencyConflict, 0, in(sell("AAA", 1, 12, "2024-03-01"), "EUR"))
	if !strings.Contains(issue.Message, "in DKK and SEK") {
		t.Errorf("message %q", issue.Message)
	}
	e.record(t, in(sell("AAA", 6, 40, "2024-03-01"), "SEK"), buy("AAA", 5, 20, "2024-03-02"))
	e.wantHeld(t, "AAA", "10|15|DKK", "2|30|SEK")
	if n := e.count(t, `SELECT count(*) FROM transactions tx JOIN accounts a ON a.id = tx.account_id
		WHERE a.user_id = $1 AND tx.type = 'sell' AND tx.currency = 'SEK' AND tx.realized_pnl = 60`, e.userID); n != 1 {
		t.Errorf("the sale did not realize 6 x (40 - 30) SEK")
	}
	// The whole DKK row goes; the SEK row is what a later sale finds.
	e.record(t, in(sell("AAA", 10, 12, "2024-03-03"), "DKK"), sell("AAA", 2, 30, "2024-03-04"))
	e.wantHeld(t, "AAA")
}

// A row with no currency beside one in the trade's currency: the trade belongs
// to the latter, however old the former is.
func TestLoggedTradePrefersItsOwnCurrencyOverNone(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA", "BBB")
	for _, symbol := range []string{"AAA", "BBB"} {
		e.hold(t, symbol, 5, 10, "", 0)
		e.hold(t, symbol, 8, 30, "SEK", 1)
	}
	e.record(t, in(sell("AAA", 6, 40, "2024-03-01"), "SEK"), in(buy("BBB", 2, 40, "2024-03-01"), "SEK"))
	e.wantHeld(t, "AAA", "5|10|NULL", "2|30|SEK")
	e.wantHeld(t, "BBB", "5|10|NULL", "10|32|SEK")
	if n := e.count(t, `SELECT count(*) FROM transactions tx JOIN accounts a ON a.id = tx.account_id
		WHERE a.user_id = $1 AND tx.type = 'sell' AND tx.realized_pnl = 60`, e.userID); n != 1 {
		t.Error("the sale did not realize 6 x (40 - 30)")
	}
	// With no row in its currency, the trade takes the one with none.
	e.record(t, in(buy("AAA", 5, 20, "2024-03-02"), "DKK"))
	e.wantHeld(t, "AAA", "10|15|DKK", "2|30|SEK")
}

// A holding with no currency is valued in its quote's, so a trade in another
// one gets a warning, and still saves (owner decision, 2026-12-13).
func TestLoggedTradeWarnsWhenAnUnsetHoldingIsQuotedElsewhere(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA", "SLD", "SAM", "SET", "NOQ", "PNC", "NEW")
	for _, symbol := range []string{"AAA", "SLD", "SAM", "NOQ", "PNC"} {
		e.hold(t, symbol, 10, 100, "", 0)
	}
	e.hold(t, "SET", 10, 100, "EUR", 0)
	for _, symbol := range []string{"AAA", "SLD", "SET", "NEW"} {
		e.cachedQuote(t, symbol, "USD")
	}
	e.cachedQuote(t, "SAM", "EUR")
	e.cachedQuote(t, "PNC", "GBp")
	rows := []stocks.TradeInput{
		in(buy("AAA", 1, 90, "2024-03-01"), "EUR"),
		in(buy("AAA", 1, 90, "2024-03-02"), "EUR"), // the first buy set the currency
		in(sell("SLD", 1, 90, "2024-03-01"), "EUR"),
		in(buy("SAM", 1, 90, "2024-03-01"), "EUR"),
		in(buy("SET", 1, 90, "2024-03-01"), "EUR"),
		in(buy("NOQ", 1, 90, "2024-03-01"), "EUR"), // no quote to disagree with
		in(buy("PNC", 1, 90, "2024-03-01"), "GBX"),
		in(buy("NEW", 1, 90, "2024-03-01"), "EUR"),
		buy("SLD", 1, 90, "2024-03-02"),
	}
	got := map[int]string{}
	for _, issue := range e.preview(t, rows...).Issues {
		if issue.Code == stocks.TradeIssueCurrencyUnset {
			got[issue.Index] = issue.Message
		}
	}
	want := map[int]string{
		0: "Your AAA holding has no currency and is quoted in USD, but this trade is in EUR. Saving it sets the holding to EUR.",
		2: "Your SLD holding has no currency and is quoted in USD, but this trade is in EUR. Its profit may be wrong.",
	}
	if !maps.Equal(got, want) {
		t.Errorf("warnings %v, want %v", got, want)
	}
	e.record(t, rows...)
	e.wantHeld(t, "AAA", "12|98.33333333333333|EUR")
	e.wantHeld(t, "SLD", "10|99|NULL")
}

// The preview walks currencies through a batch as the recorder books it: the
// first buy decides the new holding's currency, and selling everything frees
// the symbol for another one.
func TestLoggedTradeCurrencyAcrossABatch(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA", "BBB", "CCC")
	e.wantRefused(t, stocks.TradeIssueCurrencyConflict, 1,
		in(buy("AAA", 1, 10, "2024-03-01"), "EUR"), in(buy("AAA", 1, 10, "2024-03-02"), "USD"))
	e.record(t,
		in(buy("BBB", 2, 10, "2024-03-01"), "EUR"), in(sell("BBB", 2, 12, "2024-03-02"), "EUR"), in(buy("BBB", 3, 11, "2024-03-03"), "USD"),
		buy("CCC", 1, 10, "2024-03-01"), in(buy("CCC", 1, 10, "2024-03-02"), "SEK"),
	)
	e.wantHeld(t, "BBB", "3|11|USD")
	e.wantHeld(t, "CCC", "2|10|SEK")
}

// The transaction of a trade that states no currency is labeled by the rule
// a sale uses: the holding's code, else its cached quote's, else the base. The
// account's base alone would count a foreign sale's P&L 1:1.
func TestLoggedTradeWithoutCurrencyLabelsItsTransaction(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "SET", "QTD", "PNC", "NON", "EXP")
	e.hold(t, "SET", 5, 10, "DKK", 0)
	e.hold(t, "QTD", 5, 10, "", 0)
	e.hold(t, "PNC", 5, 900, "", 0)
	e.cachedQuote(t, "SET", "EUR")
	e.cachedQuote(t, "QTD", "EUR")
	e.cachedQuote(t, "PNC", "GBp")
	e.cachedQuote(t, "EXP", "EUR")
	e.record(t,
		buy("SET", 1, 10, "2024-03-01"), sell("SET", 6, 12, "2024-03-02"),
		sell("QTD", 5, 12, "2024-03-01"), buy("QTD", 1, 10, "2024-03-02"),
		sell("PNC", 1, 950, "2024-03-01"),
		buy("NON", 1, 10, "2024-03-01"),
		in(buy("EXP", 1, 10, "2024-03-01"), "SEK"),
	)
	e.wantTxCurrencies(t, "SET", "DKK", "DKK")
	e.wantTxCurrencies(t, "QTD", "EUR", "EUR")
	e.wantTxCurrencies(t, "PNC", "GBp")
	e.wantTxCurrencies(t, "NON", "USD")
	e.wantTxCurrencies(t, "EXP", "SEK")
}

// The code is stored on a holding, so it must be one a holding may have.
func TestLoggedTradeCurrencyMustBeReal(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA")
	e.wantRefused(t, stocks.TradeIssueInvalid, 0, in(buy("AAA", 1, 10, "2024-03-01"), "ZZZ"))
	for raw, want := range map[string]string{" eur ": "EUR", "GBp": "GBp", "gbx": "GBX", "gbp": "GBP", "ZAc": "ZAc", "ZAC": "ZAc", " ": ""} {
		if got := stocks.NormalizeTradeCurrency(raw); got != want {
			t.Errorf("%q = %q, want %q", raw, got, want)
		}
	}
}

// Pence belong to a pound account: no mismatch warning.
func TestPreviewMinorUnitMatchesItsMajorBase(t *testing.T) {
	e := newTradesEnv(t)
	seedInstruments(t, e, "AAA")
	if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO accounts (id, user_id, external_id, broker, base_currency, portfolio_id, created_at)
		VALUES ($1, $2, $3, 'manual', 'GBP', $4, now())`, uuid.New(), e.userID, "manual-"+e.userID.String(), e.listID); err != nil {
		t.Fatal(err)
	}
	if p := e.preview(t, in(buy("AAA", 1, 950, "2024-03-01"), "GBp"), in(buy("AAA", 1, 950, "2024-03-01"), "GBp")); len(p.Issues) != 0 {
		t.Errorf("issues %+v", p.Issues)
	}
}

// The recorder refuses on its own: the holding can change currency between the
// check and the save.
func TestRecorderRefusesAnotherCurrency(t *testing.T) {
	e := newTradesEnv(t)
	e.hold(t, "AAA", 5, 10, "EUR", 0)
	for _, side := range []stocks.LedgerTradeSide{stocks.LedgerBuy, stocks.LedgerSell} {
		err := pgx.BeginFunc(context.Background(), e.app.Deps.DB, func(tx pgx.Tx) error {
			_, err := stocks.LedgerTradeRecorder{SkipCash: true}.Record(context.Background(), tx, []stocks.LedgerTrade{{
				Symbol: "AAA", Side: side, Quantity: 1, Price: 10, TradeDate: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC), Currency: "USD",
			}}, e.userID, e.listID, nil, nil)
			return err
		})
		var le *stocks.LedgerTradeError
		if !errors.As(err, &le) || le.Kind != "currencyMismatch" || le.Symbol != "AAA" {
			t.Errorf("side %v: %v", side, err)
		}
	}
	e.wantHeld(t, "AAA", "5|10|EUR")
}
