package mailer

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"norviq-api/internal/httpx"

	"github.com/google/uuid"
)

func TestResendSendsPayload(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/emails" {
			t.Errorf("path %s", r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"id":"em_1"}`))
	}))
	defer srv.Close()
	var logs bytes.Buffer
	m := New(Settings{APIKey: "key", FromEmail: "Norviq <no-reply@norviq.org>", BaseURL: srv.URL + "/"}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := m.Send(t.Context(), Message{To: "a@b.com", Subject: "S", Body: "B", Purpose: "mfa_login"}); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer key" || got["from"] != "Norviq <no-reply@norviq.org>" || got["subject"] != "S" || got["text"] != "B" {
		t.Errorf("payload %v auth %q", got, auth)
	}
	if to, _ := got["to"].([]any); len(to) != 1 || to[0] != "a@b.com" {
		t.Errorf("to %v", got["to"])
	}
	if strings.Contains(logs.String(), "a@b.com") || !strings.Contains(logs.String(), "em_1") {
		t.Errorf("logs %s", logs.String())
	}
}

func TestResendSendsHTMLAndHeaders(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"id":"em_2"}`))
	}))
	defer srv.Close()
	m := New(Settings{APIKey: "key", FromEmail: "from@norviq.org", BaseURL: srv.URL}, slog.New(slog.DiscardHandler))
	html := "<p>Hi</p>"
	if err := m.Send(t.Context(), Message{
		To: "a@b.com", Subject: "S", Body: "B", HTMLBody: &html,
		Headers: map[string]string{"List-Unsubscribe-Post": "List-Unsubscribe=One-Click"},
	}); err != nil {
		t.Fatal(err)
	}
	h, _ := got["headers"].(map[string]any)
	if got["html"] != html || h["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Errorf("payload %v", got)
	}
	// Without them, both keys are absent, as Vapor's encoder left them out.
	got = nil
	if err := m.Send(t.Context(), Message{To: "a@b.com", Subject: "S", Body: "B"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["html"]; ok {
		t.Errorf("html present: %v", got)
	}
	if _, ok := got["headers"]; ok {
		t.Errorf("headers present: %v", got)
	}
}

func TestResendSendsAttachment(t *testing.T) {
	var got struct {
		Attachments []struct {
			Filename    string `json:"filename"`
			Content     string `json:"content"`
			ContentType string `json:"content_type"`
		} `json:"attachments"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"id":"em_3"}`))
	}))
	defer srv.Close()
	m := New(Settings{APIKey: "key", FromEmail: "from@norviq.org", BaseURL: srv.URL}, slog.New(slog.DiscardHandler))
	content := []byte{0, 1, 0xfe, 0xff}
	if err := m.Send(t.Context(), Message{
		To: "a@b.com", Subject: "S", Body: "B",
		Attachments: []Attachment{{Filename: "a.xlsx", ContentType: "application/x-test", Content: content}},
	}); err != nil {
		t.Fatal(err)
	}
	if len(got.Attachments) != 1 {
		t.Fatalf("attachments %v", got.Attachments)
	}
	a := got.Attachments[0]
	if a.Filename != "a.xlsx" || a.ContentType != "application/x-test" || a.Content != base64.StdEncoding.EncodeToString(content) {
		t.Errorf("attachment %+v", a)
	}
}

func TestResendSendsIdempotencyKey(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Idempotency-Key")
		_, _ = w.Write([]byte(`{"id":"em_4"}`))
	}))
	defer srv.Close()
	m := New(Settings{APIKey: "key", FromEmail: "from@norviq.org", BaseURL: srv.URL}, slog.New(slog.DiscardHandler))
	if err := m.Send(t.Context(), Message{To: "a@b.com", Subject: "S", Body: "B", IdempotencyKey: "report/1"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"report/1"}) {
		t.Errorf("key %q", got)
	}
}

// One key sends one message: the service refuses it a second time, and the
// message is in the inbox already.
func TestResendKeyUsedForAnotherMessage(t *testing.T) {
	for _, tc := range []struct {
		name, key, answer string
		used              bool
	}{
		{"other content", "report/1", `{"statusCode":409,"name":"invalid_idempotent_request"}`, true},
		{"being sent", "report/1", `{"statusCode":409,"name":"concurrent_idempotent_requests"}`, false},
		{"another conflict", "report/1", `{"statusCode":409,"name":"something_else"}`, false},
		{"no key", "", `{"statusCode":409,"name":"invalid_idempotent_request"}`, false},
		{"not JSON", "report/1", `conflict`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			m := Resend{APIKey: "k", FromEmail: "f@x.io", BaseURL: srv.URL, Logger: slog.New(slog.DiscardHandler)}
			if err := m.Send(t.Context(), Message{To: "a@b.com", IdempotencyKey: tc.key}); err == nil || errors.Is(err, ErrKeyUsed) != tc.used {
				t.Errorf("err %v", err)
			}
		})
	}
}

func TestResendLeavesOutWhatIsNotSet(t *testing.T) {
	var payload map[string]any
	var hasKey bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&payload)
		_, hasKey = r.Header["Idempotency-Key"]
		_, _ = w.Write([]byte(`{"id":"em_5"}`))
	}))
	defer srv.Close()
	m := New(Settings{APIKey: "key", FromEmail: "from@norviq.org", BaseURL: srv.URL}, slog.New(slog.DiscardHandler))
	if err := m.Send(t.Context(), Message{To: "a@b.com", Subject: "S", Body: "B"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["attachments"]; ok || hasKey {
		t.Errorf("attachments or key present: %v, %v", payload, hasKey)
	}
}

func TestConsoleLogsOnlyTheNumberOfAttachments(t *testing.T) {
	var logs bytes.Buffer
	m := New(Settings{}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := m.Send(t.Context(), Message{
		To: "user@example.com", Attachments: []Attachment{{Filename: "secret-name.xlsx", Content: []byte("secret-content")}},
	}); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "attachments=1") || strings.Contains(out, "secret") {
		t.Errorf("logs %s", out)
	}
}

func TestResendFailureIs503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	m := Resend{APIKey: "k", FromEmail: "f@x.io", BaseURL: srv.URL, Logger: slog.New(slog.DiscardHandler)}
	err := m.Send(t.Context(), Message{To: "a@b.com"})
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != 503 || he.Reason != "Unable to send email right now." {
		t.Errorf("err %v", err)
	}
}

// Ported from AuthTests "Console mailer logs MFA metadata without leaking code".
func TestConsoleNeverLogsBody(t *testing.T) {
	var logs bytes.Buffer
	id := uuid.MustParse("6b1c2d1e-0000-4000-8000-000000000001")
	m := New(Settings{}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := m.Send(t.Context(), Message{To: "user@example.com", Subject: "Your Norviq code is 123456", Body: "code 123456", Purpose: "mfa_login", ChallengeID: &id}); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, want := range []string{"recipient=<redacted>@<redacted>.com", "purpose=mfa_login", "challenge_id=6B1C2D1E-0000-4000-8000-000000000001"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Contains(out, "123456") || strings.Contains(out, "user@") {
		t.Errorf("leaked: %s", out)
	}
	if RedactEmail("nope") != "<redacted>" {
		t.Error("redact without @")
	}
}
