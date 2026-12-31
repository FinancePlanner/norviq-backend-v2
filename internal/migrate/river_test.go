package migrate_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

func riverMigrator(t *testing.T, pool *pgxpool.Pool) *rivermigrate.Migrator[pgx.Tx] {
	t.Helper()
	m, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// riverSchema is everything in public that belongs to River, as one line of
// text per fact. Names count too: River's migrations refer to them.
func riverSchema(t *testing.T, pool *pgxpool.Pool) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for what, query := range map[string]string{
		"relations": `SELECT concat_ws(' ', relname, relkind, relpersistence) FROM pg_class
			WHERE relnamespace = 'public'::regnamespace AND relname LIKE 'river%' ORDER BY 1`,
		// Counted, because attnum has gaps where a column was dropped.
		"columns": `SELECT concat_ws(' ', c.relname, row_number() OVER (PARTITION BY c.oid ORDER BY a.attnum), a.attname,
				format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid))
			FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
			LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
			WHERE c.relnamespace = 'public'::regnamespace AND c.relname LIKE 'river%' AND c.relkind = 'r'
				AND a.attnum > 0 AND NOT a.attisdropped ORDER BY c.relname, a.attnum`,
		"constraints": `SELECT concat_ws(' ', conrelid::regclass, conname, pg_get_constraintdef(oid)) FROM pg_constraint
			WHERE conrelid::regclass::text LIKE 'river%' ORDER BY 1`,
		"indexes": `SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename LIKE 'river%' ORDER BY 1`,
		"triggers": `SELECT pg_get_triggerdef(oid) FROM pg_trigger
			WHERE NOT tgisinternal AND tgrelid::regclass::text LIKE 'river%' ORDER BY 1`,
		"functions": `SELECT pg_get_functiondef(oid) FROM pg_proc
			WHERE pronamespace = 'public'::regnamespace AND proname LIKE 'river%' ORDER BY 1`,
		"enums": `SELECT concat_ws(' ', t.typname, row_number() OVER (PARTITION BY t.oid ORDER BY e.enumsortorder), e.enumlabel)
			FROM pg_enum e JOIN pg_type t ON t.oid = e.enumtypid
			WHERE t.typname LIKE 'river%' ORDER BY t.typname, e.enumsortorder`,
	} {
		rows, err := pool.Query(context.Background(), query)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if len(lines) > 0 {
			out[what] = lines
		}
	}
	return out
}

// 00028 holds River's own migrations. On a database goose built, River's
// migrator must find them all applied, and the schema must be the one it builds
// itself, so that a later River version's migrations continue from here.
func TestRiverSchemaMatchesRiver(t *testing.T) {
	ctx := context.Background()
	ours, conn := freshDB(t)
	p := gooseProvider(t, conn)
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	applied, err := riverMigrator(t, ours).Migrate(ctx, rivermigrate.DirectionUp, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied.Versions) != 0 {
		t.Errorf("River still had %d migrations to apply, the first is %q", len(applied.Versions), applied.Versions[0].Name)
	}

	rivers, _ := freshDB(t)
	if _, err := riverMigrator(t, rivers).Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	want, got := riverSchema(t, rivers), riverSchema(t, ours)
	// No triggers: River's fourth migration drops its only one.
	if kinds := slices.Sorted(maps.Keys(want)); !slices.Equal(kinds, []string{"columns", "constraints", "enums", "functions", "indexes", "relations"}) {
		t.Fatalf("River's own schema has %v", kinds)
	}
	for _, what := range slices.Sorted(maps.Keys(want)) {
		if !slices.Equal(got[what], want[what]) {
			t.Errorf("%s\n got %q\nwant %q", what, got[what], want[what])
		}
	}
	if len(got["triggers"]) != 0 {
		t.Errorf("triggers %q, River has none", got["triggers"])
	}
}

func TestRiverMigrationGoesDownAndUp(t *testing.T) {
	ctx := context.Background()
	pool, conn := freshDB(t)
	p := gooseProvider(t, conn)
	if _, err := p.UpTo(ctx, 28); err != nil {
		t.Fatal(err)
	}
	before := riverSchema(t, pool)
	if len(before) == 0 {
		t.Fatal("no River schema after 00028")
	}
	if _, err := p.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if left := riverSchema(t, pool); len(left) != 0 {
		t.Fatalf("left after down: %v", left)
	}
	if _, err := p.UpTo(ctx, 28); err != nil {
		t.Fatal(err)
	}
	if after := riverSchema(t, pool); !maps.EqualFunc(before, after, slices.Equal) {
		t.Fatalf("after down and up\n got %v\nwant %v", after, before)
	}
}
