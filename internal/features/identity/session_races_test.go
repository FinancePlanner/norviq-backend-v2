package identity

import (
	"context"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/users"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5"
)

// overlap forces requests to interleave: hold keeps a row locked, and start
// lets a request run until it has either finished or queued behind a lock.
type overlap struct {
	h       *harness
	watcher *pgx.Conn
	wg      sync.WaitGroup
}

func (h *harness) overlap() *overlap {
	h.t.Helper()
	return &overlap{h: h, watcher: h.connect()}
}

// connect opens a connection outside the pool: queued requests may hold all of
// the pool's, and pg_stat_activity is frozen inside a transaction.
func (h *harness) connect() *pgx.Conn {
	h.t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), h.Deps.DB.Config().ConnConfig)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// hold locks the rows query selects until release is called.
func (o *overlap) hold(query string, args ...any) (release func()) {
	o.h.t.Helper()
	ctx := context.Background()
	tx, err := o.h.connect().Begin(ctx)
	if err != nil {
		o.h.t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		o.h.t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		o.h.t.Fatalf("%d rows held by %s", tag.RowsAffected(), query)
	}
	return func() {
		o.h.t.Helper()
		if err := tx.Rollback(ctx); err != nil {
			o.h.t.Fatal(err)
		}
	}
}

func (o *overlap) holdToken(refreshToken string) (release func()) {
	o.h.t.Helper()
	return o.hold(`SELECT 1 FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`, users.HashToken(refreshToken))
}

// blocked counts the requests waiting for a lock.
func (o *overlap) blocked() (n int) {
	o.h.t.Helper()
	if err := o.watcher.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
		o.h.t.Fatal(err)
	}
	return n
}

// waitBlocked returns once n requests wait for a lock, or done is closed.
func (o *overlap) waitBlocked(n int, done <-chan struct{}) {
	o.h.t.Helper()
	deadline := time.After(20 * time.Second)
	for o.blocked() < n {
		select {
		case <-done:
			return
		case <-deadline:
			o.h.t.Fatalf("%d requests wait for a lock, want %d", o.blocked(), n)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (o *overlap) start(call func()) {
	o.h.t.Helper()
	n := o.blocked() + 1
	done := make(chan struct{})
	o.wg.Go(func() { defer close(done); call() })
	o.waitBlocked(n, done)
}

// expectSignedOut fails when a refresh token of a's still works.
func (h *harness) expectSignedOut(a AuthResponse, refreshed *testutil.Response) {
	h.t.Helper()
	if refreshed.Status == 200 {
		var next AuthResponse
		refreshed.JSON(h.t, &next)
		if r := h.refresh(next.RefreshToken); r.Status != 401 {
			h.t.Errorf("the token rotated during the revocation still works: %d", r.Status)
		}
	}
	if _, live := h.refreshTokenCounts(a); live != 0 {
		h.t.Errorf("%d live refresh tokens, want 0", live)
	}
}

// A refresh is half-way through rotating the token when the password changes.
// Whoever held the old token must not walk away with a new one.
func TestPasswordChangeRacingRefresh(t *testing.T) {
	h := newHarness(t)
	a := h.register("changer", "changer@example.com")
	thief := h.login("changer@example.com")
	o := h.overlap()
	release := o.holdToken(thief.RefreshToken)
	var refreshed, changed *testutil.Response
	o.start(func() { refreshed = h.refresh(thief.RefreshToken) })
	o.start(func() {
		changed = h.Do("PATCH", "/v1/users/password", a.Token, map[string]any{"currentPassword": goodPassword, "newPassword": "N3w!Password"})
	})
	release()
	o.wg.Wait()
	expect(t, changed, 200, "")
	expect(t, refreshed, 200, "") // or there was no race to survive
	h.expectSignedOut(a, refreshed)
}

func TestPasswordResetRacingRefresh(t *testing.T) {
	h := newHarness(t)
	a := h.register("resetter", "resetter@example.com")
	var forgot struct{ ResetCode *string }
	r := h.Do("POST", "/v1/auth/forgot-password", "", map[string]any{"email": "resetter@example.com"})
	r.JSON(t, &forgot)
	if forgot.ResetCode == nil {
		t.Fatalf("no reset code: %d %s", r.Status, r.Body)
	}
	o := h.overlap()
	release := o.holdToken(a.RefreshToken)
	var refreshed, reset *testutil.Response
	o.start(func() { refreshed = h.refresh(a.RefreshToken) })
	o.start(func() {
		reset = h.Do("POST", "/v1/auth/reset-password", "", map[string]any{"email": "resetter@example.com", "code": *forgot.ResetCode, "newPassword": "N3w!Password"})
	})
	release()
	o.wg.Wait()
	expect(t, reset, 204, "")
	expect(t, refreshed, 200, "") // or there was no race to survive
	h.expectSignedOut(a, refreshed)
	// The access token of that refresh ends as well. It is newer than the
	// start of the reset, so the cutoff must be taken after the wait.
	var next AuthResponse
	refreshed.JSON(t, &next)
	expect(t, h.Do("GET", "/v1/auth/me", next.Token, nil), 401, "")
}

// Deleting the account cascades to the token a refresh is rotating, in either
// order. Neither request may fail on a deadlock.
func TestAccountDeletionRacingRefresh(t *testing.T) {
	h := newHarness(t)
	for _, refreshFirst := range []bool{true, false} {
		a := h.register("leaving", "leaving@example.com")
		o := h.overlap()
		release := o.holdToken(a.RefreshToken)
		var refreshed, deleted *testutil.Response
		refresh := func() { refreshed = h.refresh(a.RefreshToken) }
		remove := func() { deleted = h.Do("DELETE", "/v1/users", a.Token, nil) }
		if refreshFirst {
			o.start(refresh)
			o.start(remove)
		} else {
			o.start(remove)
			o.start(refresh)
		}
		release()
		o.wg.Wait()
		want := 401
		if refreshFirst {
			want = 200
		}
		if deleted.Status != 200 || refreshed.Status != want {
			t.Errorf("refreshFirst=%v: delete=%d %s, refresh=%d %s, want 200 and %d", refreshFirst, deleted.Status, deleted.Body, refreshed.Status, refreshed.Body, want)
		}
		if _, err := h.Deps.DB.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, a.UserID.Std()); err != nil {
			t.Fatal(err)
		}
	}
}

// Two devices of one user refresh at once, each with its own token. A lock on
// the user's row that two refreshes could share would let them deadlock as soon
// as either wrote that row.
func TestTwoDevicesRacingRefresh(t *testing.T) {
	h := newHarness(t)
	phone := h.register("devices", "devices@example.com")
	tablet := h.login("devices@example.com")
	o := h.overlap()
	releasePhone, releaseTablet := o.holdToken(phone.RefreshToken), o.holdToken(tablet.RefreshToken)
	var first, second *testutil.Response
	o.start(func() { first = h.refresh(phone.RefreshToken) })
	o.start(func() { second = h.refresh(tablet.RefreshToken) })
	releasePhone()
	releaseTablet()
	o.wg.Wait()
	expect(t, first, 200, "")
	expect(t, second, 200, "")
	if _, live := h.refreshTokenCounts(phone); live != 2 {
		t.Errorf("%d live refresh tokens, want one per device", live)
	}
}

// The cleanup deletes the spent tokens of a sign-in while a logout ends it.
// They meet the rows in different orders, so sharing any would deadlock.
func TestLogoutRacingCleanup(t *testing.T) {
	h := newHarness(t)
	a := h.register("swept", "swept@example.com")
	tokens := []string{a.RefreshToken}
	for range 2 {
		r := h.refresh(tokens[len(tokens)-1])
		expect(t, r, 200, "")
		var next AuthResponse
		r.JSON(t, &next)
		tokens = append(tokens, next.RefreshToken)
	}
	// By id the live token is between the spent ones. The updates put the
	// rows in the opposite order in the table, where the cleanup scans them,
	// and make the spent ones old enough to delete.
	live := tokens[2]
	for i, tok := range []string{tokens[0], live, tokens[1]} {
		if _, err := h.Deps.DB.Exec(t.Context(), `UPDATE refresh_tokens
			SET revoked_at = revoked_at - interval '25 hours', family_id = '00000000-0000-4000-8000-00000000ffff', id = ('00000000-0000-4000-8000-' || lpad($2::int::text, 12, '0'))::uuid
			WHERE token_hash = $1`, users.HashToken(tok), 9-i); err != nil {
			t.Fatal(err)
		}
	}
	o := h.overlap()
	release := o.holdToken(live)
	var loggedOut *testutil.Response
	var swept int64
	o.start(func() { loggedOut = h.Do("POST", "/v1/auth/logout", "", map[string]any{"refreshToken": live}) })
	o.start(func() { _, swept = CleanupOnce(context.Background(), h.Deps, time.Now()) })
	release()
	o.wg.Wait()
	if loggedOut.Status != 204 || swept != 2 {
		t.Errorf("logout=%d %s, swept=%d, want 204 and 2", loggedOut.Status, loggedOut.Body, swept)
	}
	if _, live := h.refreshTokenCounts(a); live != 0 {
		t.Errorf("%d live refresh tokens after logout", live)
	}
}
