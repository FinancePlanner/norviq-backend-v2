package server_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/middleware"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

// tokenStore authenticates from memory: every user exists, and pats maps a
// token hash to its record.
type tokenStore struct {
	auth.Store
	revokedBefore map[uuid.UUID]time.Time
	pats          map[string]*auth.PATRecord
}

func (s tokenStore) SessionsValidAfter(_ context.Context, id uuid.UUID) (*time.Time, bool, error) {
	if at, ok := s.revokedBefore[id]; ok {
		return &at, true, nil
	}
	return nil, true, nil
}

func (s tokenStore) PATByHash(_ context.Context, hash string) (*auth.PATRecord, error) {
	return s.pats[hash], nil
}

// authedFeature mounts its own idempotency after the authenticator, as brokers
// and pilots do.
type authedFeature struct{ calls atomic.Int64 }

func (*authedFeature) Name() string { return "authed" }

func (f *authedFeature) Register(d *server.Deps, r *server.Routes) error {
	r.V1.POST("/follows", func(c *echo.Context) error {
		return c.String(http.StatusCreated, auth.FromContext(c).UserID.String()+" "+strconv.FormatInt(f.calls.Add(1), 10))
	}, d.Auth.Scoped(), d.Limiter.Idempotency("idempotency:follows"), auth.Guard(), auth.RequireScope(auth.ScopePortfolioWrite))
	return nil
}

func authedServer(t *testing.T, store tokenStore) (*httptest.Server, *authedFeature, *auth.Signer) {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	rdb := testutil.NewMemRedis()
	signer := auth.NewSigner("test-secret")
	f := &authedFeature{}
	srv, err := server.New(&server.Deps{
		Config: config.Base{Environment: config.Testing, AllowedOrigins: "https://example.test"},
		Logger: logger, Redis: rdb, Health: server.NewHealth(),
		Auth:    &auth.Authenticator{Signer: signer, Store: store},
		Limiter: &middleware.Limiter{Redis: rdb, ClientIP: middleware.NewClientIP("", ""), Logger: logger},
	}, []server.Feature{f})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler)
	t.Cleanup(ts.Close)
	return ts, f, signer
}

// bearer mints a session token; tokens with another lifetime differ, as they
// do before and after a refresh.
func bearer(t *testing.T, s *auth.Signer, user uuid.UUID, life time.Duration) string {
	t.Helper()
	now := time.Now()
	tok, err := s.Mint(user, now.Add(life), now)
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + tok
}

// A client that refreshes its access token between a write and its retry sends
// a new Authorization header with the same key.
func TestIdempotencyReplaysAcrossATokenRefresh(t *testing.T) {
	ts, f, signer := authedServer(t, tokenStore{})
	user := uuid.New()
	status, first := send(t, ts, http.MethodPost, "/v1/follows", bearer(t, signer, user, time.Hour), "k1")
	if status != http.StatusCreated {
		t.Fatalf("first = %d %q", status, first)
	}
	status, retry := send(t, ts, http.MethodPost, "/v1/follows", bearer(t, signer, user, 2*time.Hour), "k1")
	if status != http.StatusCreated || retry != first || f.calls.Load() != 1 {
		t.Fatalf("retry = %d %q after %d runs, want a replay of %q", status, retry, f.calls.Load(), first)
	}
}

func TestIdempotencyNeverCrossesUsersOrSkipsAuthentication(t *testing.T) {
	victim := uuid.New()
	pat := func(user uuid.UUID, scopes ...string) *auth.PATRecord {
		now := time.Now()
		return &auth.PATRecord{ID: uuid.New(), UserID: user, Scopes: scopes, LastUsedAt: &now, ExpiresAt: now.Add(time.Hour)}
	}
	readOnly := auth.PATPrefix + "read"
	revokedBefore := map[uuid.UUID]time.Time{}
	ts, f, signer := authedServer(t, tokenStore{
		revokedBefore: revokedBefore,
		pats:          map[string]*auth.PATRecord{auth.SHA256Hex(readOnly): pat(victim, "portfolio:read")},
	})
	status, first := send(t, ts, http.MethodPost, "/v1/follows", bearer(t, signer, victim, time.Hour), "k1")
	if status != http.StatusCreated {
		t.Fatalf("first = %d %q", status, first)
	}

	other := uuid.New()
	status, body := send(t, ts, http.MethodPost, "/v1/follows", bearer(t, signer, other, time.Hour), "k1")
	if status != http.StatusCreated || body != other.String()+" 2" {
		t.Errorf("another user's request = %d %q, want its own response", status, body)
	}
	for name, c := range map[string]struct {
		authorization string
		status        int
	}{
		"token signed with another secret": {bearer(t, auth.NewSigner("forged"), victim, time.Hour), http.StatusUnauthorized},
		"expired token":                    {bearer(t, signer, victim, -time.Hour), http.StatusUnauthorized},
		"no credential":                    {"", http.StatusUnauthorized},
		// The victim's own token, but without the scope the write needs: a
		// replay here would run ahead of RequireScope.
		"token without the scope": {"Bearer " + readOnly, http.StatusForbidden},
	} {
		if status, body := send(t, ts, http.MethodPost, "/v1/follows", c.authorization, "k1"); status != c.status {
			t.Errorf("%s = %d %q, want %d", name, status, body, c.status)
		}
	}
	revokedBefore[victim] = time.Now().Add(time.Hour)
	if status, body := send(t, ts, http.MethodPost, "/v1/follows", bearer(t, signer, victim, 2*time.Hour), "k1"); status != http.StatusUnauthorized {
		t.Errorf("revoked session = %d %q, want 401", status, body)
	}
	if n := f.calls.Load(); n != 2 {
		t.Errorf("handler ran %d times, want 2", n)
	}
}
