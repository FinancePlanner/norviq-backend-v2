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
	bound bool
	err   error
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
	return linkRow{bound: d.bound, err: d.err}
}

func gateHandlers(db linkDB, allow map[uuid.UUID]bool) *handlers {
	return &handlers{
		q:                assistantdb.New(db),
		d:                &server.Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		qChartsAllowlist: allow,
	}
}

func TestQToolsAllowedMatrix(t *testing.T) {
	user, other := uuid.New(), uuid.New()
	present := clientContext{present: true}
	cases := []struct {
		name   string
		db     linkDB
		allow  map[uuid.UUID]bool
		flag   bool
		scoped bool
		client clientContext
		want   bool
	}{
		{"flag on", linkDB{}, nil, true, false, present, true},
		{"flag off allowlisted", linkDB{}, map[uuid.UUID]bool{user: true}, false, false, present, true},
		{"flag off other user allowlisted", linkDB{}, map[uuid.UUID]bool{other: true}, false, false, present, false},
		{"flag off empty allowlist", linkDB{}, nil, false, false, present, false},
		{"scoped", linkDB{}, map[uuid.UUID]bool{user: true}, true, true, present, false},
		{"no client context", linkDB{}, map[uuid.UUID]bool{user: true}, true, false, clientContext{}, false},
		{"messaging linked", linkDB{bound: true}, map[uuid.UUID]bool{user: true}, true, false, present, false},
		{"link lookup error", linkDB{err: errors.New("boom")}, map[uuid.UUID]bool{user: true}, true, false, present, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := gateHandlers(c.db, c.allow)
			if got := h.qToolsAllowed(context.Background(), c.flag, user, c.scoped, c.client, uuid.New()); got != c.want {
				t.Fatalf("qToolsAllowed = %v, want %v", got, c.want)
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
