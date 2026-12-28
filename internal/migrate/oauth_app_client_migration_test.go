package migrate_test

import (
	"context"
	"testing"
)

// 00019 on a table that already has flows: they read NULL, the default return
// address, and an insert that does not name the column still works.
func TestOAuthFlowsAppClientMigration(t *testing.T) {
	ctx := context.Background()
	pool, conn := freshDB(t)
	p := gooseProvider(t, conn)
	if _, err := p.UpTo(ctx, 18); err != nil {
		t.Fatal(err)
	}
	insert := func(state string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO oauth_flows (id, provider, state, nonce, code_verifier, redirect_uri, expires_at, created_at)
			VALUES (gen_random_uuid(), 'google', $1, 'n', 'v', 'norviqa://oauth/callback', now() + interval '10 minutes', now())`, state); err != nil {
			t.Fatal(err)
		}
	}
	insert("before")

	// Up, down and up again.
	if _, err := p.UpTo(ctx, 19); err != nil {
		t.Fatal(err)
	}
	insert("after")
	if _, err := p.DownTo(ctx, 18); err != nil {
		t.Fatal(err)
	}
	var columns int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'oauth_flows' AND column_name = 'app_client'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("after down: %d columns, %v", columns, err)
	}
	if _, err := p.UpTo(ctx, 19); err != nil {
		t.Fatal(err)
	}

	var typ, nullable string
	var def *string
	if err := pool.QueryRow(ctx, `SELECT data_type, is_nullable, column_default FROM information_schema.columns
		WHERE table_name = 'oauth_flows' AND column_name = 'app_client'`).Scan(&typ, &nullable, &def); err != nil {
		t.Fatal(err)
	}
	if typ != "text" || nullable != "YES" || def != nil {
		t.Fatalf("app_client is %s, nullable %s, default %v", typ, nullable, def)
	}
	var rows, set int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(app_client) FROM oauth_flows`).Scan(&rows, &set); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || set != 0 {
		t.Fatalf("%d flows, %d with an app client; want 2 and 0", rows, set)
	}
}
