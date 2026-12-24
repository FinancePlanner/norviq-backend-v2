package identity

import (
	"strings"
	"testing"

	"norviq-api/internal/testutil"
)

func (h *harness) login(email string) AuthResponse {
	h.t.Helper()
	r := h.Do("POST", "/v1/auth/login", "", map[string]any{"email": email, "password": goodPassword})
	expect(h.t, r, 200, "")
	var a AuthResponse
	r.JSON(h.t, &a)
	return a
}

func (h *harness) refresh(refreshToken string) *testutil.Response {
	h.t.Helper()
	return h.Do("POST", "/v1/auth/refresh", "", map[string]any{"refreshToken": refreshToken})
}

func (h *harness) expectLogout(path string, body any, headers map[string]string) {
	h.t.Helper()
	r := h.req("POST", path, "", body, headers)
	if r.Status != 204 || len(r.Body) != 0 {
		h.t.Fatalf("%s: %d %q, want an empty 204", path, r.Status, r.Body)
	}
}

func TestLogoutRevokesOnlyThePresentedSession(t *testing.T) {
	h := newHarness(t)
	h.register("leaver", "leaver@example.com")
	other := h.register("bystander", "bystander@example.com")
	phone, tablet := h.login("leaver@example.com"), h.login("leaver@example.com")

	h.expectLogout("/v1/auth/logout", map[string]any{"refreshToken": phone.RefreshToken}, nil)
	expect(t, h.refresh(phone.RefreshToken), 401, "Invalid refresh token")
	// The access token is a JWT and outlives the logout until it expires.
	expect(t, h.Do("GET", "/v1/auth/me", phone.Token, nil), 200, "")

	// The same user's other device and another user are untouched.
	r := h.refresh(tablet.RefreshToken)
	expect(t, r, 200, "")
	r.JSON(t, &tablet)
	expect(t, h.refresh(other.RefreshToken), 200, "")

	// Always 204, so the answer never says whether a token exists.
	h.expectLogout("/v1/auth/logout", map[string]any{"refreshToken": phone.RefreshToken}, nil)
	h.expectLogout("/v1/auth/logout", map[string]any{"refreshToken": "nonsense"}, nil)

	h.expectLogout("/v1/auth/logout", map[string]any{"refresh_token": tablet.RefreshToken}, nil)
	expect(t, h.refresh(tablet.RefreshToken), 401, "Invalid refresh token")
}

func TestLogoutRequiresTheTokenAndNoSession(t *testing.T) {
	h := newHarness(t)
	a := h.register("anon", "anon@example.com")
	r := h.Do("POST", "/v1/auth/logout", "", map[string]any{})
	if r.Status != 400 || !strings.HasPrefix(reason(t, r), "No such key 'refreshToken' at path ''.") {
		t.Fatalf("missing key: %d %s", r.Status, r.Body)
	}
	expect(t, h.refresh(a.RefreshToken), 200, "")

	b := h.login("anon@example.com")
	h.expectLogout("/v1/auth/logout", map[string]any{"refreshToken": b.RefreshToken}, map[string]string{"Authorization": "Bearer garbage"})
	expect(t, h.refresh(b.RefreshToken), 401, "Invalid refresh token")
}

// Shipped iOS builds post to /v2/logout first and fall back to /auth/logout
// only on a 404, so the alias alone makes their sign-out revoke the token.
func TestLogoutV2Alias(t *testing.T) {
	h := newHarness(t)
	a := h.register("iosuser", "ios@example.com")
	h.expectLogout("/v2/logout", map[string]any{"refreshToken": a.RefreshToken}, map[string]string{"Authorization": "Bearer " + a.Token})
	expect(t, h.refresh(a.RefreshToken), 401, "Invalid refresh token")
	expect(t, h.Do("POST", "/auth/logout", "", map[string]any{"refreshToken": a.RefreshToken}), 404, "")
}
