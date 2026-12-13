package stocks_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"norviq-api/internal/features/stocks"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (e *env) storedCurrency(t *testing.T, id string) *string {
	t.Helper()
	var c *string
	if err := e.app.Deps.DB.QueryRow(context.Background(),
		`SELECT currency FROM stocks WHERE id = $1`, uuid.MustParse(id)).Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCreateStockWithCurrency(t *testing.T) {
	e := newEnv(t)
	_, token := e.user(uniqueEmail("cur"))
	body := stockBody("NVO", 3, 50, "2025-01-02")
	body["currency"] = "DKK"
	s := e.createStock(t, token, body)
	if s.Currency == nil || *s.Currency != "DKK" {
		t.Fatalf("response currency = %v, want DKK", s.Currency)
	}
	if got := e.storedCurrency(t, s.ID); got == nil || *got != "DKK" {
		t.Fatalf("stored currency = %v, want DKK", got)
	}

	// Any ISO 4217 code is accepted, not only ECB-published ones.
	tw := stockBody("TSM", 1, 1, "2025-01-02")
	tw["currency"] = "TWD"
	if c := e.createStock(t, token, tw); c.Currency == nil || *c.Currency != "TWD" {
		t.Fatalf("response currency = %v, want TWD", c.Currency)
	}

	// Minor-unit codes are accepted and stored raw (R22).
	raw := stockBody("VOD", 1, 1, "2025-01-02")
	raw["currency"] = "GBp"
	g := e.createStock(t, token, raw)
	if g.Currency == nil || *g.Currency != "GBp" {
		t.Fatalf("response currency = %v, want GBp", g.Currency)
	}
}

func TestCreateStockRejectsBadCurrency(t *testing.T) {
	e := newEnv(t)
	_, token := e.user(uniqueEmail("cur"))
	for _, bad := range []string{"XXX", "XTS", "ABC", "usd", "GBX ", " USD", "US", "EURO", ""} {
		body := stockBody("AAPL", 1, 1, "2025-01-02")
		body["currency"] = bad
		r := e.app.Do("POST", "/v1/stocks", token, body)
		if r.Status != 400 {
			t.Fatalf("currency %q: status %d %s, want 400", bad, r.Status, r.Body)
		}
	}
	bulk := map[string]any{"stocks": []map[string]any{
		{"symbol": "AAPL", "shares": 1, "buyPrice": 1, "buyDate": "2025-01-02", "category": "stock", "currency": "XXX"},
		{"symbol": "MSFT", "shares": 1, "buyPrice": 1, "buyDate": "2025-01-02", "category": "stock", "currency": "USD"},
	}}
	r := e.app.Do("POST", "/v1/stocks/bulk", token, bulk)
	var out struct {
		Created, Failed int
		Results         []struct {
			Stock *stocks.StockResponse
			Error *string
		}
	}
	r.JSON(t, &out)
	if r.Status != 200 || out.Created != 1 || out.Failed != 1 || out.Results[0].Error == nil || out.Results[1].Stock == nil ||
		out.Results[1].Stock.Currency == nil || *out.Results[1].Stock.Currency != "USD" {
		t.Fatalf("bulk: %d %s", r.Status, r.Body)
	}
}

func TestUpdateStockCurrencyOmittedKeeps(t *testing.T) {
	e := newEnv(t)
	_, token := e.user(uniqueEmail("cur"))
	body := stockBody("NVO", 3, 50, "2025-01-02")
	body["currency"] = "DKK"
	s := e.createStock(t, token, body)

	upd := stockBody("NVO", 4, 50, "2025-01-02")
	r := e.app.Do("PUT", "/v1/stocks/id/"+s.ID, token, upd)
	if r.Status != 200 {
		t.Fatalf("update: %d %s", r.Status, r.Body)
	}
	if got := e.storedCurrency(t, s.ID); got == nil || *got != "DKK" {
		t.Fatalf("stored currency = %v, want DKK kept", got)
	}
	var resp stocks.StockResponse
	r.JSON(t, &resp)
	if resp.Currency == nil || *resp.Currency != "DKK" {
		t.Fatalf("response currency = %v", resp.Currency)
	}

	upd["currency"] = "SEK"
	if r := e.app.Do("PUT", "/v1/stocks/id/"+s.ID, token, upd); r.Status != 200 {
		t.Fatalf("update: %d %s", r.Status, r.Body)
	}
	if got := e.storedCurrency(t, s.ID); got == nil || *got != "SEK" {
		t.Fatalf("stored currency = %v, want SEK", got)
	}
}

func TestUpdateStockCurrencyNullClears(t *testing.T) {
	e := newEnv(t)
	_, token := e.user(uniqueEmail("cur"))
	body := stockBody("NVO", 3, 50, "2025-01-02")
	body["currency"] = "DKK"
	s := e.createStock(t, token, body)

	upd := stockBody("NVO", 3, 50, "2025-01-02")
	upd["currency"] = nil
	r := e.app.Do("PUT", "/v1/stocks/id/"+s.ID, token, upd)
	if r.Status != 200 {
		t.Fatalf("update: %d %s", r.Status, r.Body)
	}
	if got := e.storedCurrency(t, s.ID); got != nil {
		t.Fatalf("stored currency = %v, want NULL", *got)
	}
	var m map[string]json.RawMessage
	r.JSON(t, &m)
	if string(m["currency"]) != "null" {
		t.Fatalf("currency on the wire = %s, want null", m["currency"])
	}
}

func TestCreateStockWithoutCurrencyIsNull(t *testing.T) {
	e := newEnv(t)
	_, token := e.user(uniqueEmail("cur"))
	r := e.app.Do("POST", "/v1/stocks", token, stockBody("AAPL", 1, 1, "2025-01-02"))
	if r.Status != 201 {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var m map[string]json.RawMessage
	r.JSON(t, &m)
	v, ok := m["currency"]
	if !ok || string(v) != "null" {
		t.Fatalf("currency on the wire = %q (present %v), want null", v, ok)
	}
	var s stocks.StockResponse
	r.JSON(t, &s)
	if got := e.storedCurrency(t, s.ID); got != nil {
		t.Fatalf("stored currency = %v, want NULL", *got)
	}
}

func TestCreateMergeCurrencyRule(t *testing.T) {
	e := newEnv(t)
	_, token := e.user(uniqueEmail("cur"))

	// Existing NULL + incoming currency -> set.
	a := e.createStock(t, token, stockBody("AAA", 1, 10, "2025-01-02"))
	body := stockBody("AAA", 1, 10, "2025-01-02")
	body["currency"] = "DKK"
	m := e.createStock(t, token, body)
	if m.ID != a.ID || m.Currency == nil || *m.Currency != "DKK" {
		t.Fatalf("null->set: %+v", m)
	}
	// Equal -> unchanged.
	if m := e.createStock(t, token, body); m.Currency == nil || *m.Currency != "DKK" || m.Shares != 3 {
		t.Fatalf("equal: %+v", m)
	}
	// Omitted never changes the existing value.
	if m := e.createStock(t, token, stockBody("AAA", 1, 10, "2025-01-02")); m.Currency == nil || *m.Currency != "DKK" || m.Shares != 4 {
		t.Fatalf("omitted: %+v", m)
	}
	// Different explicit currency -> 400 before any write.
	body["currency"] = "SEK"
	r := e.app.Do("POST", "/v1/stocks", token, body)
	if r.Status != 400 {
		t.Fatalf("conflict: %d %s", r.Status, r.Body)
	}
	if got := e.storedCurrency(t, a.ID); got == nil || *got != "DKK" {
		t.Fatalf("stored currency = %v, want DKK", got)
	}
	var shares float64
	if err := e.app.Deps.DB.QueryRow(context.Background(), `SELECT shares FROM stocks WHERE id = $1`, uuid.MustParse(a.ID)).Scan(&shares); err != nil || shares != 4 {
		t.Fatalf("merge applied despite conflict: shares=%v err=%v", shares, err)
	}
}

// mergePair creates symbol in the default list (the destination) and in a
// second list (the moved row), each with its currency ("" stores NULL), and
// returns both rows' ids and the destination list.
func (e *env) mergePair(t *testing.T, user uuid.UUID, token, symbol, dest, moved string) (destID, movedID, destList string) {
	t.Helper()
	withCurrency := func(body map[string]any, code string) map[string]any {
		if code != "" {
			body["currency"] = code
		}
		return body
	}
	d := e.createStock(t, token, withCurrency(stockBody(symbol, 1, 10, "2025-01-02"), dest))
	other := uuid.New()
	if _, err := e.app.Deps.DB.Exec(context.Background(),
		`INSERT INTO portfolio_lists (id, user_id, name, mode, created_at) VALUES ($1, $2, $3, 'actual', now())`, other, user, "Other "+symbol); err != nil {
		t.Fatal(err)
	}
	body := withCurrency(stockBody(symbol, 3, 50, "2025-01-03"), moved)
	body["portfolioListId"] = other.String()
	m := e.createStock(t, token, body)
	if m.ID == d.ID || d.PortfolioListID == nil {
		t.Fatalf("fixture: %+v %+v", d, m)
	}
	return d.ID, m.ID, *d.PortfolioListID
}

// storedRows is every stored row of symbol, as id|shares|buy price|currency|list.
func (e *env) storedRows(t *testing.T, user uuid.UUID, symbol string) []string {
	t.Helper()
	rows, err := e.app.Deps.DB.Query(context.Background(), `SELECT upper(id::text) || '|' || shares || '|' || buy_price || '|' || coalesce(currency, 'NULL') || '|' || upper(portfolio_list_id::text)
		FROM stocks WHERE user_id = $1 AND symbol = $2 ORDER BY shares`, user, symbol)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// An update that merges into another row and sends no currency keeps the
// first stored one, the destination's before the moved row's.
func TestUpdateMergeKeepsCurrency(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	for _, tc := range []struct{ symbol, dest, moved, want string }{
		{"AAA", "", "DKK", "DKK"},
		{"BBB", "DKK", "", "DKK"},
		{"CCC", "DKK", "DKK", "DKK"},
		{"DDD", "GBp", "GBp", "GBp"},
		{"EEE", "", "", "NULL"},
	} {
		destID, movedID, destList := e.mergePair(t, user, token, tc.symbol, tc.dest, tc.moved)
		body := stockBody(tc.symbol, 3, 50, "2025-01-03")
		body["portfolioListId"] = destList
		r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body)
		if r.Status != 200 {
			t.Fatalf("%s: %d %s", tc.symbol, r.Status, r.Body)
		}
		// 1 × 10 and 3 × 50: 4 shares at 40.
		want := strings.ToUpper(destID) + "|4|40|" + tc.want + "|" + strings.ToUpper(destList)
		if got := e.storedRows(t, user, tc.symbol); len(got) != 1 || got[0] != want {
			t.Errorf("%s: stored %v, want [%s]", tc.symbol, got, want)
		}
	}
}

// Two rows in different currencies have no common cost: with none sent the
// merge is a 400 and neither row changes. Pence and pounds differ too.
func TestUpdateMergeRejectsTwoCurrencies(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	for _, tc := range []struct{ symbol, dest, moved string }{{"AAA", "DKK", "SEK"}, {"BBB", "GBP", "GBp"}} {
		_, movedID, destList := e.mergePair(t, user, token, tc.symbol, tc.dest, tc.moved)
		before := e.storedRows(t, user, tc.symbol)
		body := stockBody(tc.symbol, 3, 50, "2025-01-03")
		body["portfolioListId"] = destList
		r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body)

		// The same error create-merge answers with.
		conflict := stockBody(tc.symbol, 1, 1, "2025-01-03")
		conflict["currency"] = "NOK"
		create := e.app.Do("POST", "/v1/stocks", token, conflict)
		if r.Status != 400 || create.Status != 400 || reason(t, r) != reason(t, create) {
			t.Errorf("%s: update %d %s, create %d %s", tc.symbol, r.Status, r.Body, create.Status, create.Body)
		}
		if after := e.storedRows(t, user, tc.symbol); len(before) != 2 || !slices.Equal(before, after) {
			t.Errorf("%s: rows changed\nbefore %v\n after %v", tc.symbol, before, after)
		}
	}
}

// A move that sends a currency merges only into a row of that currency or with
// none: the sent code is the moved holding's, so it wins over the stored one.
func TestUpdateMergeSentCurrencyMerges(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	for _, tc := range []struct{ symbol, dest, moved, sent string }{
		{"AAA", "SEK", "DKK", "SEK"},
		{"BBB", "", "DKK", "SEK"},
		{"CCC", "SEK", "", "SEK"},
	} {
		destID, movedID, destList := e.mergePair(t, user, token, tc.symbol, tc.dest, tc.moved)
		body := stockBody(tc.symbol, 3, 50, "2025-01-03")
		body["portfolioListId"], body["currency"] = destList, tc.sent
		if r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body); r.Status != 200 {
			t.Fatalf("%s: %d %s", tc.symbol, r.Status, r.Body)
		}
		want := strings.ToUpper(destID) + "|4|40|" + tc.sent + "|" + strings.ToUpper(destList)
		if got := e.storedRows(t, user, tc.symbol); len(got) != 1 || got[0] != want {
			t.Errorf("%s: stored %v, want [%s]", tc.symbol, got, want)
		}
	}
}

// A move or rename whose sent currency fits no row of the symbol is not a
// merge: the holding keeps its id and goes there as its own row, and the row
// already there is left alone. Two currencies are never averaged.
func TestUpdateSentCurrencyKeepsRowsApart(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	for _, tc := range []struct{ symbol, dest, moved, sent string }{
		{"AAA", "SEK", "DKK", "DKK"},
		{"BBB", "DKK", "SEK", "EUR"},
		{"CCC", "DKK", "", "SEK"},
		{"DDD", "GBP", "GBp", "GBp"},
	} {
		destID, movedID, destList := e.mergePair(t, user, token, tc.symbol, tc.dest, tc.moved)
		body := stockBody(tc.symbol, 3, 50, "2025-01-03")
		body["portfolioListId"], body["currency"] = destList, tc.sent
		r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body)
		if r.Status != 200 {
			t.Fatalf("%s: %d %s", tc.symbol, r.Status, r.Body)
		}
		var s stocks.StockResponse
		r.JSON(t, &s)
		if !strings.EqualFold(s.ID, movedID) {
			t.Errorf("%s: response id %s, want the moved row %s", tc.symbol, s.ID, movedID)
		}
		list := strings.ToUpper(destList)
		want := []string{
			strings.ToUpper(destID) + "|1|10|" + tc.dest + "|" + list,
			strings.ToUpper(movedID) + "|3|50|" + tc.sent + "|" + list,
		}
		if got := e.storedRows(t, user, tc.symbol); !slices.Equal(got, want) {
			t.Errorf("%s: stored %v, want %v", tc.symbol, got, want)
		}
	}

	// A rename within the list follows the same rule.
	dest := stockBody("EEE", 1, 10, "2025-01-02")
	dest["currency"] = "DKK"
	d := e.createStock(t, token, dest)
	other := stockBody("FFF", 3, 50, "2025-01-03")
	other["currency"] = "SEK"
	m := e.createStock(t, token, other)
	rename := stockBody("EEE", 3, 50, "2025-01-03")
	rename["currency"] = "SEK"
	if r := e.app.Do("PUT", "/v1/stocks/id/"+m.ID, token, rename); r.Status != 200 {
		t.Fatalf("rename: %d %s", r.Status, r.Body)
	}
	list := strings.ToUpper(*d.PortfolioListID)
	want := []string{strings.ToUpper(d.ID) + "|1|10|DKK|" + list, strings.ToUpper(m.ID) + "|3|50|SEK|" + list}
	if got := e.storedRows(t, user, "EEE"); !slices.Equal(got, want) {
		t.Errorf("rename: stored %v, want %v", got, want)
	}
}

// An explicit null is the user's correction of the currency, but it cannot
// pick between two different stored ones: the same 400 as sending none, and
// nothing is written.
func TestUpdateMergeExplicitNullRejectsTwoCurrencies(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	_, movedID, destList := e.mergePair(t, user, token, "AAA", "DKK", "SEK")
	before := e.storedRows(t, user, "AAA")
	omitted := stockBody("AAA", 3, 50, "2025-01-03")
	omitted["portfolioListId"] = destList
	want := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, omitted)

	body := stockBody("AAA", 3, 50, "2025-01-03")
	body["portfolioListId"], body["currency"] = destList, nil
	r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body)
	if r.Status != 400 || want.Status != 400 || reason(t, r) != reason(t, want) {
		t.Fatalf("null %d %s, omitted %d %s", r.Status, r.Body, want.Status, want.Body)
	}
	if after := e.storedRows(t, user, "AAA"); len(before) != 2 || !slices.Equal(before, after) {
		t.Fatalf("rows changed\nbefore %v\n after %v", before, after)
	}
}

// Equal currencies, or one NULL, still merge under an explicit null, which
// clears the merged row's currency.
func TestUpdateMergeExplicitNullClearsWhenRowsAgree(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	_, movedID, destList := e.mergePair(t, user, token, "AAA", "DKK", "DKK")
	body := stockBody("AAA", 3, 50, "2025-01-03")
	body["portfolioListId"], body["currency"] = destList, nil
	if r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if got := e.storedRows(t, user, "AAA"); len(got) != 1 || !strings.Contains(got[0], "|4|40|NULL|") {
		t.Fatalf("stored %v", got)
	}
}

// A list holding a symbol in two currencies: an update that carries one of
// them merges into the row of that currency, whichever row was created first,
// and leaves the other untouched.
func TestUpdateMergePicksTheMatchingCurrencyRow(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "cur")
	for _, tc := range []struct {
		symbol, first, second string
		wantUSD, wantGBP      string
	}{
		// first is created in the list first (1 @ 10), second a minute later (5 @ 70).
		{"AAA", "USD", "GBP", "|4|40|USD|", "|5|70|GBP|"},
		{"BBB", "GBP", "USD", "|8|62.5|USD|", "|1|10|GBP|"},
	} {
		_, movedID, destList := e.mergePair(t, user, token, tc.symbol, tc.first, "USD")
		if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
			VALUES ($1, $2, $3, 5, 70, '2025-01-04', now() + interval '1 minute', $4, $5)`, uuid.New(), user, tc.symbol, destList, tc.second); err != nil {
			t.Fatal(err)
		}
		body := stockBody(tc.symbol, 3, 50, "2025-01-03")
		body["portfolioListId"] = destList
		if r := e.app.Do("PUT", "/v1/stocks/id/"+movedID, token, body); r.Status != 200 {
			t.Fatalf("%s: %d %s", tc.symbol, r.Status, r.Body)
		}
		rows := e.storedRows(t, user, tc.symbol)
		joined := strings.Join(rows, " ")
		if len(rows) != 2 || !strings.Contains(joined, tc.wantUSD) || !strings.Contains(joined, tc.wantGBP) {
			t.Errorf("%s: stored %v", tc.symbol, rows)
		}
	}
}
