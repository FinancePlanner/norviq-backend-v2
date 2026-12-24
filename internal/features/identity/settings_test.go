package identity

import (
	"bytes"
	"log/slog"
	"maps"
	"strings"
	"testing"
)

func TestParseAppClients(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	got := parseAppClients(" android=org.norviq.app://oauth/callback , android-beta=org.norviq.app.beta://oauth/callback,"+
		"ios-beta=norviqa-beta://oauth/callback,release-link=https://norviq.org/oauth/android-return,", log)
	want := map[string]string{
		"android":      "org.norviq.app://oauth/callback",
		"android-beta": "org.norviq.app.beta://oauth/callback",
		"ios-beta":     "norviqa-beta://oauth/callback",
		"release-link": "https://norviq.org/oauth/android-return",
	}
	if !maps.Equal(got, want) || logs.Len() != 0 {
		t.Fatalf("got %v, logs %s", got, logs.String())
	}
	if got := parseAppClients("", log); got == nil || len(got) != 0 || logs.Len() != 0 {
		t.Fatalf("empty value: %v, logs %s", got, logs.String())
	}
}

// A bad entry is skipped with one warning that names it; the good ones around
// it still work.
func TestParseAppClientsSkipsBadEntries(t *testing.T) {
	const good = "org.norviq.app://oauth/callback"
	for name, c := range map[string]struct{ entry, key string }{
		"no equals sign":    {"bad", "bad"},
		"no address":        {"empty=", "empty"},
		"upper-case key":    {"Upper=" + good, "Upper"},
		"empty key":         {"=" + good, ""},
		"key too long":      {strings.Repeat("k", 33) + "=" + good, strings.Repeat("k", 33)},
		"javascript":        {"evil=javascript:alert(1)", "evil"},
		"javascript host":   {"evil=javascript://oauth/callback", "evil"},
		"mixed case scheme": {"evil=JavaScript://oauth/callback", "evil"},
		"vbscript":          {"evil=vbscript://oauth/callback", "evil"},
		"data":              {"evil=data://oauth/callback", "evil"},
		"file":              {"evil=file://oauth/callback", "evil"},
		"about":             {"evil=about://oauth/callback", "evil"},
		"plain http":        {"web=http://x.example/cb", "web"},
		"query":             {"q=" + good + "?x=1", "q"},
		"bare question":     {"q=" + good + "?", "q"},
		"fragment":          {"f=" + good + "#x", "f"},
		"bare fragment":     {"f=" + good + "#", "f"},
		"no scheme":         {"r=//norviq.org/cb", "r"},
		"no host":           {"h=org.norviq.app:/oauth/callback", "h"},
		"opaque":            {"o=org.norviq.app:callback", "o"},
		"user info":         {"u=https://norviq.org@evil.example/cb", "u"},
		"quote":             {`x=org.norviq.app://oauth/"cb`, "x"},
		"angle bracket":     {"x=org.norviq.app://oauth/<cb", "x"},
		"line break":        {"x=org.norviq.app://oauth/\r\ncb", "x"},
		"non-ASCII":         {"x=org.norviq.app://oauth/\u00e9", "x"},
		"no https host":     {"h=https://:443/cb", "h"},
		"intent":            {"evil=intent://oauth/callback", "evil"},
		"content":           {"evil=content://oauth/callback", "evil"},
		"blob":              {"evil=blob://oauth/callback", "evil"},
		"filesystem":        {"evil=filesystem://oauth/callback", "evil"},
		"unknown scheme":    {"evil=otherapp://oauth/callback", "evil"},
		"semicolon":         {"s=" + good + ";t=" + good, "s"},
		"semicolon alone":   {"s=" + good + ";", "s"},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			got := parseAppClients("android="+good+","+c.entry+",last="+good, slog.New(slog.NewJSONHandler(&logs, nil)))
			if want := map[string]string{"android": good, "last": good}; !maps.Equal(got, want) {
				t.Fatalf("got %v", got)
			}
			if out := logs.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, `"key":"`+c.key+`"`) {
				t.Fatalf("want one warning naming %q, got %s", c.key, out)
			}
		})
	}
}

// Two entries with one key: neither is taken, whichever of them is valid, and
// the key is named once.
func TestParseAppClientsDuplicateKey(t *testing.T) {
	const good, other = "org.norviq.app://oauth/callback", "org.other.app://oauth/callback"
	for name, entries := range map[string]string{
		"both valid":     "android=" + good + ",android=" + other,
		"same address":   "android=" + good + ",android=" + good,
		"first rejected": "android=http://x.example/cb,android=" + other,
		"last rejected":  "android=" + good + ",android=http://x.example/cb",
		"apart":          "android=" + good + ",first=" + good + ", android = " + other,
		"three times":    "android=" + good + ",android=" + other + ",android=" + good,
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			got := parseAppClients(entries+",last="+good, slog.New(slog.NewJSONHandler(&logs, nil)))
			want := map[string]string{"last": good}
			if name == "apart" {
				want["first"] = good
			}
			if !maps.Equal(got, want) {
				t.Fatalf("got %v", got)
			}
			if out := logs.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, `"key":"android"`) {
				t.Fatalf("want one warning naming android, got %s", out)
			}
		})
	}
}

func TestLoadSettingsReadsAppClients(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	if got := LoadSettings(false, true, log).AppClients; len(got) != 0 {
		t.Fatalf("unset: %v", got)
	}
	t.Setenv("OAUTH_APP_CLIENTS", "android=org.norviq.app://oauth/callback")
	if got := LoadSettings(false, true, log).AppClients["android"]; got != "org.norviq.app://oauth/callback" {
		t.Fatalf("got %q", got)
	}
}
