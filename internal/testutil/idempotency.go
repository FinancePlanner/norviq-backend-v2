package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/server"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// MemRedis implements the commands the limiter and the idempotency middleware
// use. Any other command panics on the nil embedded client, so a test cannot
// pass by reaching something it did not fake.
type MemRedis struct {
	redis.UniversalClient
	mu     sync.Mutex
	values map[string]string
}

// NewMemRedis returns an empty MemRedis.
func NewMemRedis() *MemRedis { return &MemRedis{values: map[string]string{}} }

// WithRedis is a NewApp mutation that turns on what the server only runs with
// Redis: every idempotency mount, the global one included.
func WithRedis(m *MemRedis) func(*server.Deps) {
	return func(d *server.Deps) { d.Limiter.Redis = m }
}

// Get implements redis.UniversalClient.
func (m *MemRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	cmd := redis.NewStringCmd(ctx)
	if v, ok := m.values[key]; ok {
		cmd.SetVal(v)
	} else {
		cmd.SetErr(redis.Nil)
	}
	return cmd
}

// Set implements redis.UniversalClient. Nothing expires.
func (m *MemRedis) Set(ctx context.Context, key string, value any, _ time.Duration) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[key] = value.(string)
	cmd := redis.NewStatusCmd(ctx)
	cmd.SetVal("OK")
	return cmd
}

// EvalSha implements redis.UniversalClient for the limiter's increment, the
// only script the API runs. Every request is the first of its window, so no
// limit is ever reached.
func (m *MemRedis) EvalSha(ctx context.Context, _ string, _ []string, _ ...any) *redis.Cmd {
	cmd := redis.NewCmd(ctx)
	cmd.SetVal(int64(1))
	return cmd
}

// forget drops what the server's global idempotency mount stored for a
// credential, leaving the route group's own entry.
func (m *MemRedis) forget(credential string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.values {
		if strings.HasPrefix(key, "idempotency:"+auth.SHA256Hex("Bearer " + credential)[:32]+":") {
			delete(m.values, key)
		}
	}
}

// IdempotentWrite is a route whose keyed POST must not run twice for its user.
type IdempotentWrite struct {
	// New prepares a write nobody has sent yet. Running the same one twice has
	// to answer differently the second time, or a replay cannot be told apart
	// from a second run.
	New func() (path string, body any)
	// Scopes are what a personal access token needs for the write.
	Scopes []string
	// FirstPartyOnly routes refuse a personal access token whatever its scope.
	FirstPartyOnly bool
	// ReplaysBeforeScope routes check the scope after their idempotency mount,
	// so a token that lost the scope still gets the response it stored itself.
	ReplaysBeforeScope bool
}

// CheckIdempotentWrite sends w as user and checks who may get its replay: the
// same user on a refreshed session, and nobody whose credential would not have
// been let through to the handler. The app must be running WithRedis(rdb).
func (a *App) CheckIdempotentWrite(rdb *MemRedis, user uuid.UUID, w IdempotentWrite) {
	a.T.Helper()
	path, body := w.New()
	send := func(token string) *Response { return a.keyed(path, token, body) }
	session := func(signer *auth.Signer, id uuid.UUID, life time.Duration) string {
		now := time.Now()
		tok, err := signer.Mint(id, now.Add(life), now)
		if err != nil {
			a.T.Fatalf("mint: %v", err)
		}
		return tok
	}
	signer := auth.NewSigner(JWTSecret)

	// Another lifetime makes another token. Two identical ones would be
	// replayed by the global mount and prove nothing about this route.
	before, after := session(signer, user, time.Hour), session(signer, user, 2*time.Hour)
	if before == after {
		a.T.Fatal("the refreshed token is the same token")
	}
	first := send(before)
	if first.Status < 200 || first.Status > 299 {
		a.T.Fatalf("first write = %d %s", first.Status, first.Body)
	}
	if retry := send(after); retry.Status != first.Status || !bytes.Equal(retry.Body, first.Body) {
		a.T.Errorf("retry after a token refresh = %d %s, want a replay of %d %s", retry.Status, retry.Body, first.Status, first.Body)
	}

	for name, c := range map[string]struct {
		token  string
		status int
	}{
		"no credential":             {"", http.StatusUnauthorized},
		"expired session":           {session(signer, user, -time.Hour), http.StatusUnauthorized},
		"session of another secret": {session(auth.NewSigner("forged"), user, time.Hour), http.StatusUnauthorized},
		"unknown personal token":    {auth.PATPrefix + "unknown", http.StatusUnauthorized},
		"token without the scope":   {a.personalToken(user, "goals:read"), http.StatusForbidden},
	} {
		if r := send(c.token); r.Status != c.status {
			a.T.Errorf("%s = %d %s, want %d", name, r.Status, r.Body, c.status)
		}
	}
	stranger := a.CreateUser("stranger_" + uuid.NewString()[:8] + "@example.com")
	if r := send(session(signer, stranger, time.Hour)); bytes.Equal(r.Body, first.Body) {
		a.T.Errorf("another user got the replay: %d %s", r.Status, r.Body)
	}

	// The scope is checked before the replay: a token that loses the scope loses
	// the response it stored itself.
	path, body = w.New()
	pat := a.personalToken(user, w.Scopes...)
	stored := send(pat)
	if w.FirstPartyOnly {
		if stored.Status != http.StatusForbidden {
			a.T.Errorf("personal token on a first-party route = %d %s, want 403", stored.Status, stored.Body)
		}
		return
	}
	if stored.Status < 200 || stored.Status > 299 {
		a.T.Fatalf("write with a scoped token = %d %s", stored.Status, stored.Body)
	}
	if _, err := a.Deps.DB.Exec(context.Background(),
		`UPDATE personal_access_tokens SET scopes = '{goals:read}' WHERE token_hash = $1`, auth.SHA256Hex(pat)); err != nil {
		a.T.Fatalf("narrow token: %v", err)
	}
	// The global mount runs before any authenticator and would answer first.
	rdb.forget(pat)
	want := http.StatusForbidden
	if w.ReplaysBeforeScope {
		want = stored.Status
	}
	if r := send(pat); r.Status != want {
		a.T.Errorf("token that lost the scope = %d %s, want %d", r.Status, r.Body, want)
	}
}

// personalToken stores a personal access token for user.
func (a *App) personalToken(user uuid.UUID, scopes ...string) string {
	a.T.Helper()
	token := auth.PATPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := a.Deps.DB.Exec(context.Background(),
		`INSERT INTO personal_access_tokens (id, user_id, name, token_hash, scopes, expires_at, created_at)
		 VALUES ($1, $2, 'test', $3, $4, now() + interval '1 day', now())`,
		uuid.New(), user, auth.SHA256Hex(token), scopes); err != nil {
		a.T.Fatalf("personal token: %v", err)
	}
	return token
}

// keyed POSTs body with one fixed Idempotency-Key.
func (a *App) keyed(path, token string, body any) *Response {
	a.T.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		a.T.Fatalf("encode body: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, a.Server.URL+path, bytes.NewReader(raw))
	if err != nil {
		a.T.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "retry-1")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.Server.Client().Do(req)
	if err != nil {
		a.T.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		a.T.Fatalf("read: %v", err)
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}
}
