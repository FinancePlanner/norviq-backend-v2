package stocks_test

import (
	"context"
	"math"
	"strings"
	"testing"

	"norviq-api/internal/features/stocks"

	"github.com/google/uuid"
)

// pairRow is one stored row of a currency pair.
type pairRow struct {
	ID       string
	Shares   float64
	BuyPrice float64
}

// currencyPair seeds one list holding AAA twice: DKK 5 @ 10 (the older buy
// date) and SEK 5 @ 30, the pair a portfolio deletion can leave. It returns
// both ids and the list.
func (e *env) currencyPair(t *testing.T, prefix string) (user uuid.UUID, token, dkkID, sekID, listID string) {
	t.Helper()
	user, token = e.user(uniqueEmail(prefix))
	body := stockBody("AAA", 5, 10, "2024-05-06")
	body["currency"] = "DKK"
	dkk := e.createStock(t, token, body)
	sek := uuid.New()
	if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES ($1, $2, 'AAA', 5, 30, '2024-05-07', now(), $3, 'SEK')`, sek, user, *dkk.PortfolioListID); err != nil {
		t.Fatal(err)
	}
	return user, token, strings.ToUpper(dkk.ID), strings.ToUpper(sek.String()), *dkk.PortfolioListID
}

// pairRows is the user's AAA rows keyed by stored currency ("NULL" for none).
func (e *env) pairRows(t *testing.T, user uuid.UUID) map[string]pairRow {
	t.Helper()
	rows, err := e.app.Deps.DB.Query(context.Background(),
		`SELECT upper(id::text), shares, buy_price, coalesce(currency, 'NULL') FROM stocks WHERE user_id = $1 AND symbol = 'AAA'`, user)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]pairRow{}
	for rows.Next() {
		var r pairRow
		var c string
		if err := rows.Scan(&r.ID, &r.Shares, &r.BuyPrice, &c); err != nil {
			t.Fatal(err)
		}
		if _, dup := out[c]; dup {
			t.Fatalf("two %s rows", c)
		}
		out[c] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func checkPairRow(t *testing.T, label string, got map[string]pairRow, currency string, want pairRow) {
	t.Helper()
	r, ok := got[currency]
	if !ok || r.ID != want.ID || r.Shares != want.Shares || math.Abs(r.BuyPrice-want.BuyPrice) > 1e-9 {
		t.Errorf("%s: %s row = %+v (present %v), want %+v", label, currency, r, ok, want)
	}
}

// A list holding one symbol in two currencies keeps them apart on create: the
// new lot merges only into rows whose currency fits the one it carries (the
// oldest fitting row by buy date takes it), and a code that fits no row is
// the usual 400 with nothing written.
func TestCreateKeepsATwoCurrencyPairApart(t *testing.T) {
	t.Run("no currency merges into the older DKK row", func(t *testing.T) {
		e := newEnv(t)
		user, token, dkkID, sekID, _ := e.currencyPair(t, "pair-create-none")
		r := e.app.Do("POST", "/v1/stocks", token, stockBody("AAA", 10, 20, "2024-05-08"))
		if r.Status != 201 {
			t.Fatalf("create: %d %s", r.Status, r.Body)
		}
		var s stocks.StockResponse
		r.JSON(t, &s)
		if !strings.EqualFold(s.ID, dkkID) {
			t.Errorf("response id %s, want the DKK row %s", s.ID, dkkID)
		}
		rows := e.pairRows(t, user)
		if len(rows) != 2 {
			t.Fatalf("rows %+v, want 2", rows)
		}
		// 5 × 10 + 10 × 20 over 15 shares.
		checkPairRow(t, "no currency", rows, "DKK", pairRow{dkkID, 15, (50.0 + 200.0) / 15})
		checkPairRow(t, "no currency", rows, "SEK", pairRow{sekID, 5, 30})
	})
	t.Run("SEK merges into the SEK row only", func(t *testing.T) {
		e := newEnv(t)
		user, token, dkkID, sekID, _ := e.currencyPair(t, "pair-create-sek")
		body := stockBody("AAA", 10, 20, "2024-05-08")
		body["currency"] = "SEK"
		r := e.app.Do("POST", "/v1/stocks", token, body)
		if r.Status != 201 {
			t.Fatalf("create: %d %s", r.Status, r.Body)
		}
		var s stocks.StockResponse
		r.JSON(t, &s)
		if !strings.EqualFold(s.ID, sekID) {
			t.Errorf("response id %s, want the SEK row %s", s.ID, sekID)
		}
		rows := e.pairRows(t, user)
		if len(rows) != 2 {
			t.Fatalf("rows %+v, want 2", rows)
		}
		// 5 × 30 + 10 × 20 over 15 shares.
		checkPairRow(t, "SEK", rows, "SEK", pairRow{sekID, 15, (150.0 + 200.0) / 15})
		checkPairRow(t, "SEK", rows, "DKK", pairRow{dkkID, 5, 10})
	})
	t.Run("a code that fits no row is a 400", func(t *testing.T) {
		e := newEnv(t)
		user, token, dkkID, sekID, _ := e.currencyPair(t, "pair-create-eur")
		body := stockBody("AAA", 10, 20, "2024-05-08")
		body["currency"] = "EUR"
		r := e.app.Do("POST", "/v1/stocks", token, body)
		if r.Status != 400 || reason(t, r) != "Invalid currency code." {
			t.Fatalf("create: %d %s", r.Status, r.Body)
		}
		rows := e.pairRows(t, user)
		if len(rows) != 2 {
			t.Fatalf("rows %+v, want 2", rows)
		}
		checkPairRow(t, "EUR", rows, "DKK", pairRow{dkkID, 5, 10})
		checkPairRow(t, "EUR", rows, "SEK", pairRow{sekID, 5, 30})
	})
}

// An edit of one row of such a pair that neither moves nor renames it edits
// that row in place, with or without its own currency echoed back, and
// answers with that row's id; the other row is untouched.
func TestInPlaceEditOfAPairRowEditsOnlyThatRow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		currency any // nil: omitted
		shares   float64
	}{
		{"without currency", nil, 7},
		{"with its own currency", "DKK", 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			user, token, dkkID, sekID, listID := e.currencyPair(t, "pair-edit")
			body := stockBody("AAA", tc.shares, 10, "2024-05-06")
			body["portfolioListId"] = listID
			if tc.currency != nil {
				body["currency"] = tc.currency
			}
			r := e.app.Do("PUT", "/v1/stocks/id/"+dkkID, token, body)
			if r.Status != 200 {
				t.Fatalf("edit: %d %s", r.Status, r.Body)
			}
			var s stocks.StockResponse
			r.JSON(t, &s)
			if !strings.EqualFold(s.ID, dkkID) {
				t.Errorf("response id %s, want the edited DKK row %s", s.ID, dkkID)
			}
			rows := e.pairRows(t, user)
			if len(rows) != 2 {
				t.Fatalf("rows %+v, want 2", rows)
			}
			checkPairRow(t, tc.name, rows, "DKK", pairRow{dkkID, tc.shares, 10})
			checkPairRow(t, tc.name, rows, "SEK", pairRow{sekID, 5, 30})
		})
	}
}

// Edge cases of the pair rules: an explicit null on a move or an in-place
// edit, and a create into a list holding a row with no currency beside a
// DKK one.
func TestPairCurrencyEdgeCases(t *testing.T) {
	// seedUnset puts AAA with no currency (buy date unsetDate) and AAA in DKK
	// (2024-05-06) in one list, and returns both ids.
	seedUnset := func(t *testing.T, e *env, prefix, unsetDate string) (user uuid.UUID, token, unsetID, dkkID string) {
		t.Helper()
		user, token = e.user(uniqueEmail(prefix))
		unset := e.createStock(t, token, stockBody("AAA", 5, 10, unsetDate))
		// Inserted directly: a create carrying DKK would merge into the unset row.
		dkk := uuid.New()
		if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
			VALUES ($1, $2, 'AAA', 5, 30, '2024-05-06', now(), $3, 'DKK')`, dkk, user, *unset.PortfolioListID); err != nil {
			t.Fatal(err)
		}
		return user, token, strings.ToUpper(unset.ID), strings.ToUpper(dkk.String())
	}

	t.Run("S2 a SEK row moved with null merges into the SEK row", func(t *testing.T) {
		e := newEnv(t)
		user, token, dkkID, sekID, listID := e.currencyPair(t, "pair-s2")
		other := uuid.New()
		if _, err := e.app.Deps.DB.Exec(context.Background(),
			`INSERT INTO portfolio_lists (id, user_id, name, mode, created_at) VALUES ($1, $2, 'Other', 'actual', now())`, other, user); err != nil {
			t.Fatal(err)
		}
		moved := uuid.New()
		if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
			VALUES ($1, $2, 'AAA', 3, 50, '2024-05-09', now(), $3, 'SEK')`, moved, user, other); err != nil {
			t.Fatal(err)
		}
		body := stockBody("AAA", 3, 50, "2024-05-09")
		body["portfolioListId"] = listID
		body["currency"] = nil
		r := e.app.Do("PUT", "/v1/stocks/id/"+strings.ToUpper(moved.String()), token, body)
		if r.Status != 200 {
			t.Fatalf("move: %d %s", r.Status, r.Body)
		}
		rows := e.pairRows(t, user)
		if len(rows) != 2 {
			t.Fatalf("rows %+v, want the DKK row and the merged row", rows)
		}
		// 5 × 30 + 3 × 50 over 8 shares; the two SEK rows agree, so the code clears.
		checkPairRow(t, "S2", rows, "NULL", pairRow{sekID, 8, (150.0 + 150.0) / 8})
		checkPairRow(t, "S2", rows, "DKK", pairRow{dkkID, 5, 10})
		if n := e.count(t, `SELECT count(*) FROM stocks WHERE id = $1`, moved); n != 0 {
			t.Errorf("the moved row is still stored")
		}
	})

	t.Run("S1 an in-place null on a two-currency pair is a 400", func(t *testing.T) {
		e := newEnv(t)
		user, token, dkkID, sekID, listID := e.currencyPair(t, "pair-s1")
		body := stockBody("AAA", 7, 10, "2024-05-06")
		body["portfolioListId"] = listID
		body["currency"] = nil
		r := e.app.Do("PUT", "/v1/stocks/id/"+dkkID, token, body)
		if r.Status != 400 {
			t.Fatalf("edit: %d %s", r.Status, r.Body)
		}
		rows := e.pairRows(t, user)
		if len(rows) != 2 {
			t.Fatalf("rows %+v, want 2", rows)
		}
		checkPairRow(t, "S1", rows, "DKK", pairRow{dkkID, 5, 10})
		checkPairRow(t, "S1", rows, "SEK", pairRow{sekID, 5, 30})
	})

	for _, tc := range []struct{ name, unsetDate string }{
		{"S3 a create with SEK goes to the unset row (older)", "2024-05-05"},
		{"S4 a create with SEK goes to the unset row (newer)", "2024-05-07"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			user, token, unsetID, dkkID := seedUnset(t, e, "pair-s3s4", tc.unsetDate)
			body := stockBody("AAA", 10, 20, "2024-05-08")
			body["currency"] = "SEK"
			r := e.app.Do("POST", "/v1/stocks", token, body)
			if r.Status != 201 {
				t.Fatalf("create: %d %s", r.Status, r.Body)
			}
			rows := e.pairRows(t, user)
			if len(rows) != 2 {
				t.Fatalf("rows %+v, want 2", rows)
			}
			// 5 × 10 + 10 × 20 over 15 shares; the unset row gains SEK.
			checkPairRow(t, tc.name, rows, "SEK", pairRow{unsetID, 15, (50.0 + 200.0) / 15})
			checkPairRow(t, tc.name, rows, "DKK", pairRow{dkkID, 5, 30})
		})
	}
}
