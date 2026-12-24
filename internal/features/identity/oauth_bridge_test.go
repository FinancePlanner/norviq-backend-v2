package identity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// The pages every client got before app clients existed, byte for byte.
const legacyGetPage = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>OAuth callback</title></head>
<body>
<script>
(function () {
  var search = window.location.search || "";
  if (search.length > 0) {
    window.location.replace("norviqa://oauth/callback" + search);
  }
})();
</script>
</body></html>`

func legacyPostPage(query string) string {
	return `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>OAuth callback</title></head>
<body>
<script>
window.location.replace("norviqa://oauth/callback` + query + `");
</script>
</body></html>`
}

func expectLegacy(t *testing.T, r *testutil.Response, page string) {
	t.Helper()
	if r.Status != 200 || string(r.Body) != page || r.Header.Get("Location") != "" ||
		r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("not today's page: %d %v\n%s", r.Status, r.Header, r.Body)
	}
}

var hrefPattern = regexp.MustCompile(`<a href="([^"]*)">`)

// expectReturn checks a 303 to location whose page links to the same address.
func expectReturn(t *testing.T, r *testutil.Response, location string) {
	t.Helper()
	if got := r.Header.Values("Location"); r.Status != 303 || len(got) != 1 || got[0] != location {
		t.Fatalf("got %d to %q, want 303 to %q\n%s", r.Status, got, location, r.Body)
	}
	if r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("headers %v", r.Header)
	}
	body := string(r.Body)
	href := hrefPattern.FindStringSubmatch(body)
	if len(href) != 2 || html.UnescapeString(href[1]) != location {
		t.Fatalf("link %q, want %q", href, location)
	}
	if strings.Contains(strings.ToLower(body), "<script") || strings.Count(body, "<a ") != 1 ||
		!strings.Contains(body, "<title>Return to Norviq</title>") || !strings.Contains(body, "Tap to return to the Norviq app.") {
		t.Fatalf("page %s", body)
	}
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newLoggedHarness is newHarness with everything the server logs captured.
func newLoggedHarness(t *testing.T, opts ...option) (*harness, *logBuffer) {
	t.Helper()
	h, logs := newHarness(t, opts...), &logBuffer{}
	h.App = testutil.NewApp(t, []server.Feature{*h.svc}, func(d *server.Deps) {
		d.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	return h, logs
}

// startApp starts a flow that comes back through the HTTPS bridge, for an app
// client unless client is "", and primes the stub with its nonce.
func (h *harness) startApp(provider, client, token string) (flowID, state string) {
	h.t.Helper()
	path := "/v1/auth/oauth/" + provider + "/start"
	if token != "" {
		path = "/v1/auth/oauth/" + provider + "/link/start"
	}
	body := map[string]any{"redirectURI": bridgeURI(provider)}
	if client != "" {
		body["appClient"] = client
	}
	r := h.req("POST", path, token, body, nil)
	expect(h.t, r, 200, "")
	var out struct {
		FlowID string `json:"flowId"`
	}
	r.JSON(h.t, &out)
	var nonce string
	if err := h.Deps.DB.QueryRow(context.Background(), `SELECT state, nonce FROM oauth_flows WHERE id = $1`, out.FlowID).Scan(&state, &nonce); err != nil {
		h.t.Fatal(err)
	}
	h.stub.mu.Lock()
	h.stub.nonce = nonce
	h.stub.mu.Unlock()
	return out.FlowID, state
}

// rawGet sends a query to the Google bridge exactly as given: no client-side check or escaping.
func (h *harness) rawGet(query string) *testutil.Response {
	h.t.Helper()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", h.Server.Listener.Addr().String())
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /v1/auth/oauth/google/callback?"+query+" HTTP/1.1\r\nHost: api.test\r\nConnection: close\r\n\r\n"); err != nil {
		h.t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return &testutil.Response{Status: resp.StatusCode, Header: resp.Header, Body: body}
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		h.t.Fatal(err)
	}
}

func TestOAuthBridgeReturnsToApp(t *testing.T) {
	h := newHarness(t, withAppClients())
	_, s := h.startApp("google", "android", "")
	query := "?code=a%2Fb&state=" + s + "&scope=email%20openid"
	r := h.req("GET", "/v1/auth/oauth/google/callback"+query, "", nil, nil)
	expectReturn(t, r, androidReturn+query)
	if want := `<a href="org.norviq.app://oauth/callback?code=a%2Fb&amp;state=`; !strings.Contains(string(r.Body), want) {
		t.Fatalf("link is not HTML-escaped: %s", r.Body)
	}
	// The path is case-insensitive, as it is on start.
	expectReturn(t, h.req("GET", "/v1/auth/oauth/Google/callback"+query, "", nil, nil), androidReturn+query)
	// A sign-in the user calls off goes back too.
	query = "?error=access_denied&state=" + s
	expectReturn(t, h.req("GET", "/v1/auth/oauth/google/callback"+query, "", nil, nil), androidReturn+query)

	// Apple posts the answer.
	_, s = h.startApp("apple", "android", "")
	want := androidReturn + "?code=c1&state=" + s + "&user=%7B%22name%22%3A%22x%22%7D"
	expectReturn(t, h.req("POST", "/v1/auth/oauth/apple/callback", "", `ignored=1&user={"name":"x"}&state=`+s+`&code=c1`, nil), want)
	expectReturn(t, h.req("POST", "/v1/auth/oauth/apple/callback", "", map[string]any{"code": "c1", "state": s, "user": `{"name":"x"}`, "ignored": "1"}, nil), want)
	expectReturn(t, h.req("POST", "/v1/auth/oauth/apple/callback", "", "error=access_denied&state="+s, nil),
		androidReturn+"?state="+s+"&error=access_denied")

	// Linking an account returns the same way.
	a := h.register("linker", "linker@example.com")
	_, s = h.startApp("x", "android", a.Token)
	expectReturn(t, h.req("GET", "/v1/auth/oauth/x/callback?state="+s+"&code=c", "", nil, nil), androidReturn+"?state="+s+"&code=c")
}

// Everything that is not an open flow of a configured app client gets today's
// page, on both bridges.
func TestOAuthBridgeFallsBackToTodaysPage(t *testing.T) {
	h := newHarness(t, withAppClients())
	both := func(name, provider, state string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			expectLegacy(t, h.req("GET", "/v1/auth/oauth/"+provider+"/callback?code=c&state="+state, "", nil, nil), legacyGetPage)
			expectLegacy(t, h.req("POST", "/v1/auth/oauth/"+provider+"/callback", "", "code=c&state="+state, nil), legacyPostPage("?code=c&state="+state))
		})
	}
	expectLegacy(t, h.req("GET", "/v1/auth/oauth/google/callback", "", nil, nil), legacyGetPage)
	expectLegacy(t, h.req("GET", "/v1/auth/oauth/google/callback?code=c", "", nil, nil), legacyGetPage)
	expectLegacy(t, h.req("POST", "/v1/auth/oauth/apple/callback", "", "", nil), legacyPostPage(""))
	both("unknown state", "google", randomURLSafeString(32))

	_, s := h.startApp("google", "", "")
	both("no app client", "google", s)

	_, s = h.startApp("google", "android", "")
	both("another provider", "x", s)
	both("unsupported provider", "foo", s)
	both("part of a state", "google", s[:31])
	both("state with more behind it", "google", s+"A")
	h.exec(`UPDATE oauth_flows SET expires_at = now() - interval '1 second' WHERE state = $1`, s)
	both("expired", "google", s)

	_, s = h.startApp("google", "android", "")
	h.exec(`UPDATE oauth_flows SET used_at = now() WHERE state = $1`, s)
	both("used", "google", s)

	// An address in the request is never a target.
	_, s = h.startApp("google", "", "")
	expectLegacy(t, h.req("GET", "/v1/auth/oauth/google/callback?state="+s+"&appClient=android&app_client=android&redirect_uri=https://evil.example/", "", nil, nil), legacyGetPage)
}

// Whatever the query or form holds, the answer has one Location, no header of
// the caller's and one link that decodes to that Location.
func TestOAuthBridgeInjection(t *testing.T) {
	h := newHarness(t, withAppClients())
	clean := func(r *testutil.Response) {
		t.Helper()
		if r.Header.Get("Set-Cookie") != "" || r.Header.Get("X-Evil") != "" {
			t.Fatalf("header injected: %v", r.Header)
		}
	}
	_, s := h.startApp("google", "android", "")
	for _, c := range []struct{ sent, want string }{
		{"code=a%0d%0aSet-Cookie:%20x=1%0d%0aX-Evil:%201", "code=a%0d%0aSet-Cookie:%20x=1%0d%0aX-Evil:%201"},
		{`code="><script>alert(1)</script>`, "code=%22%3E%3Cscript%3Ealert(1)%3C/script%3E"},
		{"code='onmouseover='alert(1)", "code='onmouseover='alert(1)"},
		{"code=\\`{|}^", "code=%5C%60%7B%7C%7D%5E"},
		{"code=\u00e9\xff", "code=%C3%A9%FF"},
		{"code=%", "code=%"},
		{"code=a#b", "code=a%23b"},
		{"redirect_uri=https://evil.example/&appClient=evil", "redirect_uri=https://evil.example/&appClient=evil"},
	} {
		// url.Parse would refuse some of these; the wire does not.
		r := h.rawGet(c.sent + "&state=" + s)
		expectReturn(t, r, androidReturn+"?"+c.want+"&state="+s)
		clean(r)
	}
	// Only the first state counts, and it decides nothing but which client.
	expectReturn(t, h.rawGet("state="+s+"&state=other"), androidReturn+"?state="+s+"&state=other")
	expectLegacy(t, h.rawGet("state=other&state="+s), legacyGetPage)

	_, s = h.startApp("apple", "android", "")
	r := h.req("POST", "/v1/auth/oauth/apple/callback", "", url.Values{
		"code": {"a\r\nSet-Cookie: x=1"}, "state": {s}, "user": {`"><script>alert('1')</script>`},
	}.Encode(), nil)
	expectReturn(t, r, androidReturn+"?code=a%0D%0ASet-Cookie%3A%20x%3D1&state="+s+"&user=%22%3E%3Cscript%3Ealert%28%271%27%29%3C%2Fscript%3E")
	clean(r)
}

// The query ends up in a header, escaped, up to three times its size. Past the
// limit the answer is today's page, and the flow is not even looked up.
func TestOAuthBridgeQueryLimit(t *testing.T) {
	h, logs := newLoggedHarness(t, withAppClients())
	const path = "/v1/auth/oauth/google/callback"
	_, s := h.startApp("google", "android", "")
	fill := func(n int) string { return strings.Repeat("a", n-len("code=&state="+s)) }
	fits := "code=" + fill(16<<10) + "&state=" + s
	expectReturn(t, h.req("GET", path+"?"+fits, "", nil, nil), androidReturn+"?"+fits)
	expectReturn(t, h.req("POST", path, "", fits, nil), androidReturn+"?"+fits)

	// A lookup would now fail and say so.
	h.exec(`ALTER TABLE oauth_flows RENAME TO oauth_flows_gone`)
	over := "code=" + fill(16<<10+1) + "&state=" + s
	expectLegacy(t, h.req("GET", path+"?"+over, "", nil, nil), legacyGetPage)
	expectLegacy(t, h.req("POST", path, "", over, nil), legacyPostPage("?"+over))
	// The escaped size counts, not the size sent.
	quotes, escaped := strings.Repeat(`"`, 6000), strings.Repeat("%22", 6000)
	expectLegacy(t, h.rawGet("code="+quotes+"&state="+s), legacyGetPage)
	expectLegacy(t, h.req("POST", path, "", "code="+quotes+"&state="+s, nil), legacyPostPage("?code="+escaped+"&state="+s))
	if out := logs.String(); strings.Contains(out, "app_client_lookup_failed") {
		t.Fatalf("an oversized query was looked up: %s", out)
	}
}

func TestOAuthBridgeLogsNoSecrets(t *testing.T) {
	h, logs := newLoggedHarness(t, withAppClients())
	h.cfg.AppClients["other"] = "org.other.app://oauth/callback"
	const code, user = "sekret-code", "sekret-user"
	var states []string
	visit := func(state string, check func(get, post *testutil.Response)) {
		t.Helper()
		states = append(states, state)
		q := "code=" + code + "&state=" + url.QueryEscape(state) + "&user=" + user
		check(h.req("GET", "/v1/auth/oauth/google/callback?"+q, "", nil, nil), h.req("POST", "/v1/auth/oauth/google/callback", "", q, nil))
	}
	legacy := func(get, post *testutil.Response) {
		t.Helper()
		expectLegacy(t, get, legacyGetPage)
		if post.Status != 200 || post.Header.Get("Location") != "" {
			t.Fatalf("%d %s", post.Status, post.Body)
		}
	}

	_, s := h.startApp("google", "android", "")
	visit(s, func(get, post *testutil.Response) {
		if get.Status != 303 || post.Status != 303 {
			t.Fatalf("%d %d", get.Status, post.Status)
		}
	})
	visit(randomURLSafeString(32), legacy)
	// Bytes Postgres refuses never reach it: no error to log, no way to fill it.
	visit("nul\x00and\xffmore-sekret-state-bytes", legacy)
	if out := logs.String(); strings.Contains(out, "app_client_") || strings.Contains(out, `"level":"ERROR"`) {
		t.Fatalf("unexpected log: %s", out)
	}

	// A client taken out of the configuration while its flow is open.
	delete(h.cfg.AppClients, "android")
	visit(s, legacy)
	if out := logs.String(); strings.Count(out, `"msg":"auth.oauth app_client_unmapped"`) != 2 || !strings.Contains(out, `"app_client":"android"`) {
		t.Fatalf("removed client not logged: %s", out)
	}

	// A lookup that fails costs the app its return, not everyone the page.
	h.cfg.AppClients["android"] = androidReturn
	h.exec(`ALTER TABLE oauth_flows RENAME TO oauth_flows_gone`)
	visit(s, legacy)
	if strings.Count(logs.String(), `"msg":"auth.oauth app_client_lookup_failed"`) != 2 {
		t.Fatalf("failed lookup not logged: %s", logs.String())
	}

	out := logs.String()
	if !strings.Contains(out, `"http_path":"/v1/auth/oauth/google/callback"`) {
		t.Fatal("the request log was not captured")
	}
	secrets := []string{code, user, "sekret"}
	for _, s := range states {
		quoted, _ := json.Marshal(s)
		secrets = append(secrets, s, url.QueryEscape(s), strings.Trim(string(quoted), `"`))
	}
	for _, secret := range secrets {
		if strings.Contains(out, secret) {
			t.Fatalf("the log contains %q", secret)
		}
	}
}

func TestOAuthAppClientSignIn(t *testing.T) {
	h := newHarness(t, withAppClients())
	flow, state := h.startApp("google", "android", "")
	h.stub.set("google", map[string]any{"sub": "g-1", "email": "android@example.com", "email_verified": true, "aud": "google-web"})
	r := h.req("GET", "/v1/auth/oauth/google/callback?code=auth-code&state="+state, "", nil, nil)
	loc, err := url.Parse(r.Header.Get("Location"))
	if err != nil || r.Status != 303 {
		t.Fatalf("%d %v", r.Status, err)
	}
	// The app exchanges what the bridge handed it.
	r = h.req("POST", "/v1/auth/oauth/google/exchange", "", map[string]any{
		"flowId": flow, "code": loc.Query().Get("code"), "state": loc.Query().Get("state"), "redirectURI": bridgeURI("google"),
	}, nil)
	expect(t, r, 200, "")
	var out AuthResponse
	r.JSON(t, &out)
	if out.Token == "" || out.Email != "android@example.com" {
		t.Fatalf("%s", r.Body)
	}
	// The flow is spent, so a replayed callback goes nowhere new.
	expectLegacy(t, h.req("GET", "/v1/auth/oauth/google/callback?code=auth-code&state="+state, "", nil, nil), legacyGetPage)
}

// Another app can claim the custom scheme and read code and state off the
// return address. For a flow it did not start, it still lacks the flow id, and
// its own flow sends its own PKCE verifier.
func TestOAuthInterceptedCodeNeedsItsFlow(t *testing.T) {
	h := newHarness(t, withAppClients())
	bridge := bridgeURI("google")
	h.stub.set("google", map[string]any{"sub": "g-1", "email": "owner@example.com", "email_verified": true, "aud": "google-web"})
	exchange := func(flow, state string) *testutil.Response {
		t.Helper()
		body := map[string]any{"code": "stolen-code", "state": state, "redirectURI": bridge}
		if flow != "" {
			body["flowId"] = flow
		}
		return h.req("POST", "/v1/auth/oauth/google/exchange", "", body, nil)
	}
	verifier := func(flow string) (v string) {
		t.Helper()
		if err := h.Deps.DB.QueryRow(context.Background(), `SELECT code_verifier FROM oauth_flows WHERE id = $1`, flow).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	thief, thiefState := h.startApp("google", "android", "")
	owner, ownerState := h.startApp("google", "android", "")

	expect(t, exchange("", ownerState), 400, "No such key 'flowId' at path ''. Missing flowId.")
	expect(t, exchange(uuid.NewString(), ownerState), 401, "OAuth flow is invalid or expired")
	expect(t, exchange(thief, ownerState), 401, "OAuth state mismatch")
	if len(h.stub.forms) != 0 {
		t.Fatal("a refused exchange reached the provider")
	}
	// Through its own flow the code goes out with the wrong verifier, which the
	// provider checks against the challenge the owner's flow sent it.
	h.stub.mu.Lock()
	h.stub.tokenStatus = 400
	h.stub.mu.Unlock()
	expect(t, exchange(thief, thiefState), 502, "Google token exchange failed (400)")
	if form := h.stub.forms[0]; !strings.Contains(form, "code_verifier="+verifier(thief)) || strings.Contains(form, verifier(owner)) {
		t.Fatal("the exchange did not use the verifier of the flow it names")
	}
	// None of that spent the owner's flow.
	h.stub.mu.Lock()
	h.stub.tokenStatus = 0
	h.stub.mu.Unlock()
	expect(t, exchange(owner, ownerState), 200, "")
}

// The bridge never needed the database. For the clients it always served, a
// stuck one may delay the page but not lose it, and a server with no app
// clients does not ask it at all.
func TestOAuthBridgeSurvivesTheDatabase(t *testing.T) {
	h, logs := newLoggedHarness(t, withAppClients())
	_, s := h.startApp("google", "", "")
	tx, err := h.Deps.DB.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `LOCK TABLE oauth_flows IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	path := "/v1/auth/oauth/google/callback?code=c&state=" + s
	begin := time.Now()
	expectLegacy(t, h.req("GET", path, "", nil, nil), legacyGetPage)
	if took := time.Since(begin); took < appReturnLookupTimeout || took > appReturnLookupTimeout+5*time.Second {
		t.Fatalf("the page took %s", took)
	}
	if n := strings.Count(logs.String(), "app_client_lookup_failed"); n != 1 {
		t.Fatalf("%d failed lookups logged, want 1", n)
	}

	clear(h.cfg.AppClients)
	begin = time.Now()
	expectLegacy(t, h.req("GET", path, "", nil, nil), legacyGetPage)
	if took := time.Since(begin); took >= appReturnLookupTimeout || strings.Count(logs.String(), "app_client_lookup_failed") != 1 {
		t.Fatalf("a server with no app clients queried the database (%s)", took)
	}
}
