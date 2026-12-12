package marketdata

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"norviq-api/internal/platform/cache"
)

func TestFMPGetLogsEachUpstreamCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stable/limit" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	var buf bytes.Buffer
	mem := cache.NewMemory()
	f := &FMP{BaseURL: srv.URL, APIKey: "secret-key", Client: srv.Client(), Cache: mem, Logger: slog.New(slog.NewTextHandler(&buf, nil))}

	var out []any
	if err := f.Get(context.Background(), "/stable/ok", nil, &out); err != nil {
		t.Fatal(err)
	}
	_ = f.Get(context.Background(), "/stable/limit", nil, &out)
	// In cooldown now: refused before any upstream call, so not logged.
	_ = f.Get(context.Background(), "/stable/ok", nil, &out)

	logs := buf.String()
	if n := strings.Count(logs, "msg=fmp_call"); n != 2 {
		t.Fatalf("want 2 fmp_call lines, got %d:\n%s", n, logs)
	}
	if !strings.Contains(logs, "msg=fmp_call path=/stable/ok status=200") || !strings.Contains(logs, "msg=fmp_call path=/stable/limit status=429") {
		t.Fatalf("lines:\n%s", logs)
	}
	if strings.Contains(logs, "secret-key") {
		t.Fatal("the API key leaked into the logs")
	}
}
