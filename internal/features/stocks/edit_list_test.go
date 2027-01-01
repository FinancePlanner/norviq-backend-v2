package stocks_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"norviq-api/internal/features/stocks"
	"norviq-api/internal/platform/portfolios"

	"github.com/google/uuid"
)

// secondList adds a portfolio list that is not the user's default, making the
// default one first: a user's only list would be taken for it.
func (e *env) secondList(t *testing.T, user uuid.UUID) string {
	t.Helper()
	if _, err := portfolios.EnsureDefaultPortfolioListID(context.Background(), e.app.Deps.DB, user); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if _, err := e.app.Deps.DB.Exec(context.Background(),
		`INSERT INTO portfolio_lists (id, user_id, name, mode, created_at) VALUES ($1, $2, 'Second', 'actual', now())`, id, user); err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(id.String())
}

// createIn creates a holding of symbol in the list.
func (e *env) createIn(t *testing.T, token, list, symbol string, shares, price float64) stocks.StockResponse {
	t.Helper()
	body := stockBody(symbol, shares, price, "2025-01-02")
	body["portfolioListId"] = list
	return e.createStock(t, token, body)
}

// editStays updates the holding and checks that the answer is the same row in
// the same list.
func (e *env) editStays(t *testing.T, token string, held stocks.StockResponse, body map[string]any) {
	t.Helper()
	r := e.app.Do("PUT", "/v1/stocks/id/"+held.ID, token, body)
	if r.Status != 200 {
		t.Fatalf("update: %d %s", r.Status, r.Body)
	}
	var s stocks.StockResponse
	r.JSON(t, &s)
	if s.PortfolioListID == nil {
		t.Fatalf("answered no list: %s", r.Body)
	}
	if s.ID != held.ID || !strings.EqualFold(*s.PortfolioListID, *held.PortfolioListID) {
		t.Errorf("answered id %s in list %s, want %s in %s", s.ID, *s.PortfolioListID, held.ID, *held.PortfolioListID)
	}
}

// row is a holding as storedRows prints it.
func row(s stocks.StockResponse, figures, list string) string {
	return strings.ToUpper(s.ID) + "|" + figures + "|" + strings.ToUpper(list)
}

// An update that names no list (missing, null or blank) is an edit of the
// holding where it is, not a move to the default list.
func TestUpdateStockWithoutListStays(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "list")
	second := e.secondList(t, user)
	for _, tc := range []struct {
		symbol string
		list   []any // empty leaves the field out
	}{
		{"AAA", nil},
		{"BBB", []any{nil}},
		{"CCC", []any{""}},
		{"DDD", []any{" \n\t "}},
	} {
		held := e.createIn(t, token, second, tc.symbol, 3, 50)
		body := stockBody(tc.symbol, 4, 60, "2025-01-02")
		if len(tc.list) > 0 {
			body["portfolioListId"] = tc.list[0]
		}
		e.editStays(t, token, held, body)
		want := []string{row(held, "4|60|NULL", second)}
		if got := e.storedRows(t, user, tc.symbol); !slices.Equal(got, want) {
			t.Errorf("%s: stored %v, want %v", tc.symbol, got, want)
		}
	}
}

// The default list holding the same symbol is no reason to move or merge.
func TestUpdateStockWithoutListLeavesTheDefaultRow(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "list")
	def := e.createStock(t, token, stockBody("AAA", 1, 10, "2025-01-02"))
	second := e.secondList(t, user)
	held := e.createIn(t, token, second, "AAA", 3, 50)

	e.editStays(t, token, held, stockBody("AAA", 4, 60, "2025-01-02"))
	want := []string{row(def, "1|10|NULL", *def.PortfolioListID), row(held, "4|60|NULL", second)}
	if got := e.storedRows(t, user, "AAA"); !slices.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
}

// In its own list the edit follows the in-place rules: a row of the symbol in
// another currency is left alone.
func TestUpdateStockWithoutListKeepsACurrencyPair(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "list")
	second := e.secondList(t, user)
	dkk := e.createIn(t, token, second, "AAA", 1, 10)
	sek := uuid.New()
	ctx := context.Background()
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE stocks SET currency = 'DKK' WHERE id = $1`, uuid.MustParse(dkk.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Deps.DB.Exec(ctx, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES ($1, $2, 'AAA', 3, 50, '2025-01-02', now() + interval '1 minute', $3, 'SEK')`, sek, user, uuid.MustParse(second)); err != nil {
		t.Fatal(err)
	}
	held := stocks.StockResponse{ID: strings.ToUpper(sek.String()), PortfolioListID: &second}

	e.editStays(t, token, held, stockBody("AAA", 4, 60, "2025-01-02"))
	want := []string{row(dkk, "1|10|DKK", second), row(held, "4|60|SEK", second)}
	if got := e.storedRows(t, user, "AAA"); !slices.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
}

// A rename that names no list renames within the holding's list, and merges
// only with what that list holds.
func TestUpdateStockRenameWithoutList(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "list")
	def := e.createStock(t, token, stockBody("NEW", 1, 10, "2025-01-02"))
	second := e.secondList(t, user)
	target := e.createIn(t, token, second, "NEW", 1, 20)
	held := e.createIn(t, token, second, "OLD", 3, 40)

	r := e.app.Do("PUT", "/v1/stocks/id/"+held.ID, token, stockBody("NEW", 3, 40, "2025-01-02"))
	if r.Status != 200 {
		t.Fatalf("rename: %d %s", r.Status, r.Body)
	}
	// 1 × 20 and 3 × 40: 4 shares at 35.
	want := []string{row(def, "1|10|NULL", *def.PortfolioListID), row(target, "4|35|NULL", second)}
	if got := e.storedRows(t, user, "NEW"); !slices.Equal(got, want) {
		t.Errorf("stored %v, want %v", got, want)
	}
	if got := e.storedRows(t, user, "OLD"); len(got) != 0 {
		t.Errorf("old symbol still stored: %v", got)
	}

	// With the new symbol only in the default list the row is renamed in place.
	other := e.createStock(t, token, stockBody("SOLO", 1, 10, "2025-01-02"))
	lone := e.createIn(t, token, second, "LONE", 3, 40)
	e.editStays(t, token, lone, stockBody("SOLO", 3, 40, "2025-01-02"))
	want = []string{row(other, "1|10|NULL", *def.PortfolioListID), row(lone, "3|40|NULL", second)}
	if got := e.storedRows(t, user, "SOLO"); !slices.Equal(got, want) {
		t.Errorf("stored %v, want %v", got, want)
	}
}

func TestUpdateStockInTheDefaultListWithoutList(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "list")
	held := e.createStock(t, token, stockBody("AAA", 1, 10, "2025-01-02"))
	other := e.createIn(t, token, e.secondList(t, user), "AAA", 3, 50)

	e.editStays(t, token, held, stockBody("AAA", 2, 15, "2025-01-02"))
	want := []string{row(held, "2|15|NULL", *held.PortfolioListID), row(other, "3|50|NULL", *other.PortfolioListID)}
	if got := e.storedRows(t, user, "AAA"); !slices.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
}

// A list that is sent still moves the holding there and merges; a bad or
// foreign one, or a foreign holding, changes nothing.
func TestUpdateStockWithList(t *testing.T) {
	e := newEnv(t)
	user, token := e.premiumUser(t, "list")
	def := e.createStock(t, token, stockBody("AAA", 1, 10, "2025-01-02"))
	held := e.createIn(t, token, e.secondList(t, user), "AAA", 3, 50)
	stranger, strangerToken := e.premiumUser(t, "other")
	foreign := e.secondList(t, stranger)
	before := e.storedRows(t, user, "AAA")

	body := stockBody("AAA", 3, 50, "2025-01-02")
	for _, tc := range []struct {
		name, token, list string
		status            int
	}{
		{"malformed list", token, "nope", 400},
		{"foreign list", token, foreign, 404},
		{"foreign holding", strangerToken, "", 404},
	} {
		body["portfolioListId"] = tc.list
		if r := e.app.Do("PUT", "/v1/stocks/id/"+held.ID, tc.token, body); r.Status != tc.status {
			t.Errorf("%s: %d %s, want %d", tc.name, r.Status, r.Body, tc.status)
		}
	}
	if after := e.storedRows(t, user, "AAA"); !slices.Equal(before, after) {
		t.Fatalf("rows changed\nbefore %v\n after %v", before, after)
	}

	body["portfolioListId"] = *def.PortfolioListID
	e.updateStock(t, token, held.ID, body)
	want := []string{row(def, "4|40|NULL", *def.PortfolioListID)}
	if got := e.storedRows(t, user, "AAA"); !slices.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
}
