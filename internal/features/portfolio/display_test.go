package portfolio_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/store/fxdb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

func TestResolveDisplayCurrency(t *testing.T) {
	ctx := context.Background()
	type list struct {
		base      string
		isDefault bool
		age       int // hours old; larger is older
		mode      string
		archived  bool
	}
	cases := []struct {
		name       string
		chosen     string
		lists      []list
		lang       string
		wantCode   string
		wantSource string
	}{
		{"user choice wins", "CHF", []list{{"GBP", true, 1, "actual", false}}, "pt-PT", "CHF", "user"},
		{"default list base", "", []list{{"GBP", true, 1, "actual", false}}, "pt-PT", "GBP", "portfolio"},
		{"locale pt-PT", "", nil, "pt-PT,pt;q=0.9", "EUR", "locale"},
		{"locale en-CA", "", nil, "en-CA", "CAD", "locale"},
		{"language without region", "", nil, "en", "EUR", "default"},
		{"unsupported region currency", "", nil, "zh-TW", "EUR", "default"},
		{"empty header skips locale", "", nil, "", "EUR", "default"},
		{"no default list: earliest created", "", []list{{"USD", false, 1, "actual", false}, {"CHF", false, 5, "actual", false}}, "", "CHF", "portfolio"},
		{"default flag beats age", "", []list{{"USD", true, 1, "actual", false}, {"CHF", false, 5, "actual", false}}, "", "USD", "portfolio"},
		{"unsupported base falls to locale", "", []list{{"TWD", true, 1, "actual", false}}, "en-CA", "CAD", "locale"},
		{"lowercase base falls to default", "", []list{{"gbp", true, 1, "actual", false}}, "", "EUR", "default"},
		{"scenario and archived lists ignored", "", []list{{"GBP", true, 5, "scenario", false}, {"CHF", true, 4, "actual", true}}, "en-CA", "CAD", "locale"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			app := testutil.NewApp(t, nil)
			db := app.Deps.DB
			uid := app.CreateUser("display@example.com")
			if c.chosen != "" {
				if _, err := db.Exec(ctx, `UPDATE users SET display_currency = $2 WHERE id = $1`, uid, c.chosen); err != nil {
					t.Fatal(err)
				}
			}
			for _, l := range c.lists {
				var archived *time.Time
				if l.archived {
					now := time.Now()
					archived = &now
				}
				if _, err := db.Exec(ctx, `INSERT INTO portfolio_lists (id, user_id, name, is_default, mode, base_currency, archived_at, created_at)
					VALUES ($1,$2,$3,$4,$5,$6,$7,now() - make_interval(hours => $8))`,
					uuid.New(), uid, uuid.NewString(), l.isDefault, l.mode, l.base, archived, l.age); err != nil {
					t.Fatal(err)
				}
			}
			code, source, err := portfolio.ResolveDisplayCurrency(ctx, db, uid, c.lang)
			if err != nil {
				t.Fatal(err)
			}
			if code != c.wantCode || source != c.wantSource {
				t.Fatalf("got (%s, %s), want (%s, %s)", code, source, c.wantCode, c.wantSource)
			}
		})
	}
}

func TestCurrenciesInUseIncludesDisplayCurrency(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	uid := app.CreateUser("inuse@example.com")
	if _, err := app.Deps.DB.Exec(ctx, `UPDATE users SET display_currency = 'CHF' WHERE id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	got, err := fxdb.New(app.Deps.DB).CurrenciesInUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "CHF") {
		t.Fatalf("CHF missing from CurrenciesInUse: %v", got)
	}
}

// migration00010SQL reads the backfill UPDATE from the migration file itself.
func migration00010SQL(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../../db/migrations/00010_display_currency.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range strings.Split(string(b), "-- +goose StatementBegin")[1:] {
		stmt, _, ok := strings.Cut(block, "-- +goose StatementEnd")
		if ok && strings.Contains(stmt, "UPDATE public.portfolio_value_snapshots") {
			return strings.TrimSpace(stmt)
		}
	}
	t.Fatal("no backfill UPDATE block in 00010_display_currency.sql")
	return ""
}

func TestMigration00010MarksConvertedRows(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	db := app.Deps.DB
	uid := app.CreateUser("snapmig@example.com")
	list := uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO portfolio_lists (id, user_id, name, created_at) VALUES ($1,$2,'m',now())`, list, uid); err != nil {
		t.Fatal(err)
	}
	insert := func(day string, asOf *string, missing []string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := db.Exec(ctx, `INSERT INTO portfolio_value_snapshots
			(id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis, cash_balance, position_count, source, priced_symbols, missing_symbols, fx_as_of, fx_missing, fx_converted, created_at)
			VALUES ($1,$2,$3,$4::date,'USD',0,0,0,0,'test',0,0,$5::date,$6,false,now())`, id, uid, list, day, asOf, missing); err != nil {
			t.Fatalf("insert: %v", err)
		}
		return id
	}
	asOf := "2026-11-20"
	withAsOf := insert("2026-11-20", &asOf, nil)
	withMissing := insert("2026-11-21", nil, []string{"DKK"})
	neither := insert("2026-11-22", nil, nil)

	if _, err := db.Exec(ctx, migration00010SQL(t)); err != nil {
		t.Fatal(err)
	}
	conv := func(id uuid.UUID) bool {
		var v bool
		if err := db.QueryRow(ctx, `SELECT fx_converted FROM portfolio_value_snapshots WHERE id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !conv(withAsOf) || !conv(withMissing) {
		t.Fatal("rows carrying fx_as_of / fx_missing must be marked converted")
	}
	if conv(neither) {
		t.Fatal("a row with no FX facts must stay unconverted")
	}
}
