package stocks_test

import (
	"context"
	"encoding/json"
	"testing"

	"norviq-api/internal/features/stocks"

	"github.com/google/uuid"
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
