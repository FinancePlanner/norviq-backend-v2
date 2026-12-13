package assistant

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"norviq-api/internal/server"
	"norviq-api/internal/store/assistantdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// linkDB answers ConversationHasMessagingLink without a database.
type linkDB struct {
	bound   bool
	err     error
	queries *int
}

type linkRow struct {
	bound bool
	err   error
}

func (r linkRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*bool) = r.bound
	return nil
}

func (linkDB) Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (linkDB) Query(context.Context, string, ...interface{}) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d linkDB) QueryRow(context.Context, string, ...interface{}) pgx.Row {
	if d.queries != nil {
		*d.queries++
	}
	return linkRow{bound: d.bound, err: d.err}
}

func gateHandlers(db linkDB, allow map[uuid.UUID]bool) *handlers {
	return &handlers{
		q:                assistantdb.New(db),
		d:                &server.Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		qChartsAllowlist: allow,
	}
}

// sentiment is the shared gate, charts the same one plus the messaging link.
func TestQToolGatesMatrix(t *testing.T) {
	user, other := uuid.New(), uuid.New()
	cases := []struct {
		name      string
		db        linkDB
		allow     map[uuid.UUID]bool
		flag      bool
		scoped    bool
		sentiment bool
		charts    bool
	}{
		{"flag on", linkDB{}, nil, true, false, true, true},
		{"flag off allowlisted", linkDB{}, map[uuid.UUID]bool{user: true}, false, false, true, true},
		{"flag off other user allowlisted", linkDB{}, map[uuid.UUID]bool{other: true}, false, false, false, false},
		{"flag off empty allowlist", linkDB{}, nil, false, false, false, false},
		{"scoped", linkDB{}, map[uuid.UUID]bool{user: true}, true, true, false, false},
		{"messaging linked", linkDB{bound: true}, map[uuid.UUID]bool{user: true}, true, false, true, false},
		{"link lookup error", linkDB{err: errors.New("boom")}, map[uuid.UUID]bool{user: true}, true, false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := gateHandlers(c.db, c.allow)
			h.chartTool = c.flag
			if got := h.qToolsAllowed(c.flag, user, c.scoped); got != c.sentiment {
				t.Fatalf("qToolsAllowed = %v, want %v", got, c.sentiment)
			}
			if got := h.chartToolAllowed(context.Background(), user, c.scoped, uuid.New()); got != c.charts {
				t.Fatalf("chartToolAllowed = %v, want %v", got, c.charts)
			}
		})
	}
}

func TestParseUUIDAllowlist(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	got, invalid := parseUUIDAllowlist(" " + a.String() + " , ,bad, " + b.String() + " ")
	if invalid != 1 || len(got) != 2 || !got[a] || !got[b] {
		t.Fatalf("got %v invalid %d", got, invalid)
	}
	got, invalid = parseUUIDAllowlist("")
	if invalid != 0 || len(got) != 0 {
		t.Fatalf("empty: got %v invalid %d", got, invalid)
	}
}

func TestChartToolAllowedSkipsLookupWhenOff(t *testing.T) {
	queries := 0
	h := gateHandlers(linkDB{queries: &queries}, map[uuid.UUID]bool{uuid.New(): true})
	if h.chartToolAllowed(context.Background(), uuid.New(), false, uuid.New()) {
		t.Fatal("flag off and not allowlisted must deny")
	}
	if queries != 0 {
		t.Fatalf("queries = %d, want 0", queries)
	}
	h.chartTool = true
	if h.chartToolAllowed(context.Background(), uuid.New(), true, uuid.New()); queries != 0 {
		t.Fatalf("scoped queried: %d", queries)
	}
}
