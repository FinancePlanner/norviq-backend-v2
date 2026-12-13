package sharing

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

const (
	allSlug    = "pfxall0000000000000000"
	singleSlug = "pfxsingle00000000000000"
)

// fxShareApp seeds a EUR portfolio holding 250 USD and 1000 JPY of cash with
// a USD rate and no JPY rate, one all-portfolios share and one single share.
func fxShareApp(t *testing.T) (*testutil.App, string, uuid.UUID) {
	t.Helper()
	app := testutil.NewApp(t, []server.Feature{Feature{Quotes: noQuotes{}}, portfolio.Feature{Quotes: noQuotes{}}})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := app.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner := app.CreateUser("share_fx@example.com")
	list, account := uuid.New(), uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, is_default, base_currency, created_at, updated_at) VALUES ($1, $2, 'Main', true, 'EUR', now(), now())`, list, owner)
	exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at, portfolio_id)
		VALUES ($1, $2, $3, 'manual', 'EUR', now(), $4)`, account, owner, "ext-"+account.String(), list)
	for _, c := range []struct {
		currency string
		amount   float64
	}{{"USD", 250}, {"JPY", 1000}} {
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES (gen_random_uuid(), $1, $2, $3, current_date, now())`,
			account, c.currency, c.amount)
	}
	exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), $1, 'EUR', 'USD', 1.25)`,
		time.Now().UTC().Format("2006-01-02"))
	exec(`INSERT INTO portfolio_share_links (id, user_id, portfolio_list_id, slug, created_at) VALUES
		($1, $2, NULL, $3, now()), ($4, $2, $5, $6, now())`, uuid.New(), owner, allSlug, uuid.New(), list, singleSlug)
	token := app.Token(owner)
	return app, token, list
}

func TestShareAllPortfoliosHiddenWhenFlagOn(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	app, _, _ := fxShareApp(t)
	off := app.Do(http.MethodGet, "/v1/public/portfolio-shares/"+allSlug, "", nil)
	if off.Status != 200 || strings.Contains(string(off.Body), "fxMissing") {
		t.Fatalf("flag off: %d %s", off.Status, off.Body)
	}
	missing := app.Do(http.MethodGet, "/v1/public/portfolio-shares/pdoesnotexist0000000000", "", nil)

	t.Setenv("FX_VALUATION_ENABLED", "true")
	on := app.Do(http.MethodGet, "/v1/public/portfolio-shares/"+allSlug, "", nil)
	if on.Status != 404 || on.Status != missing.Status || errorShape(t, on.Body) != errorShape(t, missing.Body) {
		t.Fatalf("flag on: %d %s, want the unknown-slug answer %d %s", on.Status, on.Body, missing.Status, missing.Body)
	}
	// The flag-off body is unchanged: re-reading with the flag off restores it.
	t.Setenv("FX_VALUATION_ENABLED", "false")
	again := app.Do(http.MethodGet, "/v1/public/portfolio-shares/"+allSlug, "", nil)
	if again.Status != 200 || !bytes.Equal(again.Body, off.Body) {
		t.Fatalf("flag off again: %d %s vs %s", again.Status, again.Body, off.Body)
	}
}

func TestShareSingleListsFxMissing(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	app, token, list := fxShareApp(t)
	r := app.Do(http.MethodGet, "/v1/public/portfolio-shares/"+singleSlug, "", nil)
	if r.Status != 200 {
		t.Fatalf("share: %d %s", r.Status, r.Body)
	}
	var shared struct {
		FxMissing []string `json:"fxMissing"`
	}
	r.JSON(t, &shared)
	s := app.Do(http.MethodGet, "/v1/portfolio/summary?portfolioId="+list.String(), token, nil)
	if s.Status != 200 {
		t.Fatalf("summary: %d %s", s.Status, s.Body)
	}
	var summary struct {
		FxMissing []string `json:"fxMissing"`
	}
	s.JSON(t, &summary)
	if !slices.Equal(shared.FxMissing, []string{"JPY"}) || !slices.Equal(shared.FxMissing, summary.FxMissing) {
		t.Fatalf("share %v, summary %v, want [JPY] on both", shared.FxMissing, summary.FxMissing)
	}

	// Flag off: the field is absent and the body is the one it always was.
	t.Setenv("FX_VALUATION_ENABLED", "false")
	off := app.Do(http.MethodGet, "/v1/public/portfolio-shares/"+singleSlug, "", nil)
	var dto response
	off.JSON(t, &dto)
	round, _ := json.Marshal(dto)
	if off.Status != 200 || strings.Contains(string(off.Body), "fxMissing") || !bytes.Equal(round, off.Body) {
		t.Fatalf("flag off: %d %s", off.Status, off.Body)
	}
}

// errorShape is an error body without its per-request id.
func errorShape(t *testing.T, body []byte) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	delete(m, "requestId")
	out, _ := json.Marshal(m)
	return string(out)
}
