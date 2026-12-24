package identity

import (
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"norviq-api/internal/config"
	"norviq-api/internal/httpx"

	"github.com/labstack/echo/v5"
)

type echoMW = echo.MiddlewareFunc

// MFASettings is AuthMFAConfig.
type MFASettings struct {
	Enabled               bool
	AllowLegacyBypass     bool
	CodeTTLSeconds        int
	MaxVerifyAttempts     int
	ResendCooldownSeconds int
	MaxResends            int
	BypassEmails          map[string]bool
}

// OAuthClientSettings is one provider client's credentials.
type OAuthClientSettings struct {
	ClientID     string
	ClientSecret string // optional
}

// AppleSettings is AppleOAuthProviderClient.Config.
type AppleSettings struct {
	ClientID, TeamID, KeyID, PrivateKeyPEM string
}

// Settings holds every environment value the identity routes read, under
// Vapor's variable names. Vapor parses integers leniently (a bad value falls
// back to the default), so they are read as strings.
type Settings struct {
	Production bool
	Testing    bool

	JWTExpiresIn        int // JWT_EXPIRES_IN_SECONDS, default 7 days
	RefreshExpiresIn    int // JWT_REFRESH_EXPIRES_IN_SECONDS, default 30 days
	DefaultTrialDaysRaw string
	MFA                 MFASettings
	TestFlightBypass    bool // TESTFLIGHT_BYPASS_ENABLED=true outside production
	ResetReturnCode     bool // AUTH_RESET_RETURN_CODE=true under APP_ENV=testing

	AllowedRedirectURIs map[string]bool // OAUTH_ALLOWED_REDIRECT_URIS
	AppCallbackScheme   string          // OAUTH_APP_CALLBACK_SCHEME, default norviqa
	// AppClients maps an app build's key to the address its sign-ins return to
	// (OAUTH_APP_CLIENTS). Empty means no client may name one.
	AppClients map[string]string
	Google     *OAuthClientSettings
	GoogleWeb  *OAuthClientSettings
	Apple      *AppleSettings
	X          *OAuthClientSettings
	XScopes    string

	WebAuthn *webAuthnConfig

	IntrospectionSecret string // MCP_INTROSPECTION_SECRET
	IssuerURL           string // OAUTH_ISSUER_URL
	ConsentURL          string // OAUTH_CONSENT_URL
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

func envTrimmed(key string) string { return strings.TrimSpace(os.Getenv(key)) }

// envBoolDefault is Vapor's envBool: unset or unrecognized keeps the default.
func envBoolDefault(key string, def bool) bool {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	return config.Bool(raw, def)
}

func envSet(key string, lower bool) map[string]bool {
	out := map[string]bool{}
	for _, p := range strings.Split(os.Getenv(key), ",") {
		p = strings.TrimSpace(p)
		if lower {
			p = strings.ToLower(p)
		}
		if p != "" {
			out[p] = true
		}
	}
	return out
}

func oauthClientFromEnv(idKey, secretKey string) *OAuthClientSettings {
	id := envTrimmed(idKey)
	if id == "" {
		return nil
	}
	return &OAuthClientSettings{ClientID: id, ClientSecret: envTrimmed(secretKey)}
}

var appClientKey = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// parseAppClients reads OAUTH_APP_CLIENTS: comma-separated key=address pairs.
// A bad entry is skipped with a warning, so a typo takes out one app build and
// not everyone's sign-in. A key used twice is ambiguous and gets no entry.
func parseAppClients(raw string, log *slog.Logger) map[string]string {
	type entry struct{ key, uri string }
	var entries []entry
	uses := map[string]int{}
	for _, e := range strings.Split(raw, ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		key, uri, _ := strings.Cut(e, "=")
		key = strings.TrimSpace(key)
		entries = append(entries, entry{key, strings.TrimSpace(uri)})
		uses[key]++
	}
	out := map[string]string{}
	warned := map[string]bool{}
	for _, e := range entries {
		problem := appReturnURIProblem(e.uri)
		if !appClientKey.MatchString(e.key) {
			problem = "the key must be 1 to 32 of a-z, 0-9 and -"
		}
		if uses[e.key] > 1 {
			if warned[e.key] {
				continue
			}
			warned[e.key] = true
			problem = "the key is used more than once, so none of its entries count"
		}
		if problem != "" {
			log.Warn("OAUTH_APP_CLIENTS entry skipped", "key", e.key, "problem", problem)
			continue
		}
		out[e.key] = e.uri
	}
	return out
}

// appReturnURIProblem says why uri cannot be an app's return address, or "".
// An accepted address is plain ASCII with a host and no query or fragment, so
// the bridge can append "?" and an escaped query to it and nothing else.
func appReturnURIProblem(uri string) string {
	// Checked first: it is most likely a comma typed wrong, which would hide the
	// next entry inside this address.
	if strings.Contains(uri, ";") {
		return "the address has a semicolon; entries are separated by commas"
	}
	u, err := url.Parse(uri)
	switch {
	case err != nil || u.Scheme == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil:
		return "the address must look like scheme://host/path"
	case strings.ContainsAny(uri, "?#"):
		return "the address must not have a query or a fragment"
	case strings.ContainsFunc(uri, unsafeInURL):
		return "the address has a character that is not allowed"
	}
	// An app's own scheme is a reverse domain name or one of ours. That keeps out
	// what a browser or Android gives a meaning, such as javascript or intent.
	if u.Scheme != "https" && !strings.Contains(u.Scheme, ".") && !strings.HasPrefix(u.Scheme, "norviqa") {
		return "the scheme must be https, contain a dot or start with norviqa"
	}
	return ""
}

// unsafeInURL reports the characters that have no place unescaped in a URL:
// everything normalizeRedirectURI rejects, control characters and non-ASCII.
func unsafeInURL(r rune) bool {
	return r <= ' ' || r >= 0x7f || strings.ContainsRune("\"<>\\^`{|}", r)
}

// LoadSettings reads the environment once at startup.
func LoadSettings(production, testing bool, log *slog.Logger) Settings {
	s := Settings{
		Production:          production,
		Testing:             testing,
		JWTExpiresIn:        envInt("JWT_EXPIRES_IN_SECONDS", 60*60*24*7),
		RefreshExpiresIn:    envInt("JWT_REFRESH_EXPIRES_IN_SECONDS", 60*60*24*30),
		DefaultTrialDaysRaw: os.Getenv("AUTH_DEFAULT_TRIAL_DAYS"),
		MFA: MFASettings{
			Enabled:               envBoolDefault("AUTH_MFA_ENABLED", production),
			AllowLegacyBypass:     envBoolDefault("AUTH_MFA_ALLOW_LEGACY_BYPASS", !production),
			CodeTTLSeconds:        envInt("AUTH_MFA_CODE_TTL_SECONDS", 300),
			MaxVerifyAttempts:     envInt("AUTH_MFA_MAX_VERIFY_ATTEMPTS", 5),
			ResendCooldownSeconds: envInt("AUTH_MFA_RESEND_COOLDOWN_SECONDS", 30),
			MaxResends:            envInt("AUTH_MFA_MAX_RESENDS", 3),
			BypassEmails:          envSet("AUTH_MFA_BYPASS_EMAILS", true),
		},
		TestFlightBypass:    !production && strings.ToLower(os.Getenv("TESTFLIGHT_BYPASS_ENABLED")) == "true",
		ResetReturnCode:     testing && strings.ToLower(os.Getenv("AUTH_RESET_RETURN_CODE")) == "true",
		AllowedRedirectURIs: envSet("OAUTH_ALLOWED_REDIRECT_URIS", false),
		AppCallbackScheme:   envTrimmed("OAUTH_APP_CALLBACK_SCHEME"),
		AppClients:          parseAppClients(os.Getenv("OAUTH_APP_CLIENTS"), log),
		Google:              oauthClientFromEnv("OAUTH_GOOGLE_CLIENT_ID", "OAUTH_GOOGLE_CLIENT_SECRET"),
		GoogleWeb:           oauthClientFromEnv("OAUTH_GOOGLE_WEB_CLIENT_ID", "OAUTH_GOOGLE_WEB_CLIENT_SECRET"),
		X:                   oauthClientFromEnv("OAUTH_X_CLIENT_ID", "OAUTH_X_CLIENT_SECRET"),
		XScopes:             envTrimmed("OAUTH_X_SCOPES"),
		WebAuthn:            webAuthnFromEnv(),
		IntrospectionSecret: envTrimmed("MCP_INTROSPECTION_SECRET"),
		IssuerURL:           envTrimmed("OAUTH_ISSUER_URL"),
		ConsentURL:          envTrimmed("OAUTH_CONSENT_URL"),
	}
	if s.AppCallbackScheme == "" {
		s.AppCallbackScheme = "norviqa"
	}
	if s.XScopes == "" {
		s.XScopes = "tweet.read users.read offline.access"
	}
	apple := AppleSettings{
		ClientID: envTrimmed("OAUTH_APPLE_CLIENT_ID"), TeamID: envTrimmed("OAUTH_APPLE_TEAM_ID"),
		KeyID: envTrimmed("OAUTH_APPLE_KEY_ID"), PrivateKeyPEM: envTrimmed("OAUTH_APPLE_PRIVATE_KEY"),
	}
	if apple.ClientID != "" && apple.TeamID != "" && apple.KeyID != "" && apple.PrivateKeyPEM != "" {
		apple.PrivateKeyPEM = strings.ReplaceAll(apple.PrivateKeyPEM, `\n`, "\n")
		s.Apple = &apple
	}
	return s
}

// defaultTrialDays clamps AUTH_DEFAULT_TRIAL_DAYS to 7...14 (7 when invalid).
func (s *Settings) defaultTrialDays() int {
	v, err := strconv.Atoi(s.DefaultTrialDaysRaw)
	if err != nil || v <= 0 {
		return 7
	}
	return min(max(v, 7), 14)
}

func unauthorized(reason string) *httpx.Error { return httpx.Abort(401, reason) }
