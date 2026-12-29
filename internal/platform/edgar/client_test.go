package edgar

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// quick is a client whose pace and retry waits do not slow the tests down.
func quick() *Client { return New(Settings{MinGap: time.Millisecond, RetryWait: time.Millisecond}) }

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestGetSendsUserAgent(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("User-Agent")))
	})
	for setting, want := range map[string]string{"Acme a@acme.test": "Acme a@acme.test", "": DefaultUserAgent} {
		body, err := New(Settings{UserAgent: setting, MinGap: time.Millisecond}).Get(t.Context(), url)
		if err != nil || string(body) != want {
			t.Fatalf("setting %q sent %q, %v", setting, body, err)
		}
	}
}

func TestGetKeepsPace(t *testing.T) {
	url := serve(t, func(http.ResponseWriter, *http.Request) {})
	const gap = 50 * time.Millisecond
	// Two clients: the pace is the process's, not one client's.
	clients := []*Client{New(Settings{MinGap: gap}), New(Settings{MinGap: gap})}
	start := time.Now()
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			if _, err := clients[i%2].Get(t.Context(), url); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if took := time.Since(start); took < 3*gap {
		t.Fatalf("4 calls took %v", took)
	}
}

func TestDefaults(t *testing.T) {
	c := New(Settings{})
	if c.s.MinGap != 500*time.Millisecond || c.s.RetryWait != 2*time.Second {
		t.Fatalf("%+v", c.s)
	}
}

func TestGetRetriesBusy(t *testing.T) {
	var calls atomic.Int32
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	})
	body, err := quick().Get(t.Context(), url)
	if err != nil || string(body) != "ok" || calls.Load() != 3 {
		t.Fatalf("%q, %v after %d calls", body, err, calls.Load())
	}
}

func TestGetGivesUp(t *testing.T) {
	for code, want := range map[int]int32{http.StatusNotFound: 1, http.StatusServiceUnavailable: 4} {
		var calls atomic.Int32
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(code)
		})
		_, err := quick().Get(t.Context(), url)
		var status *StatusError
		if !errors.As(err, &status) || status.Code != code || status.URL != url || calls.Load() != want {
			t.Fatalf("%d: %v after %d calls", code, err, calls.Load())
		}
	}
}

func TestGetHonorsRetryAfter(t *testing.T) {
	var calls atomic.Int32
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c := New(Settings{MinGap: time.Millisecond, RetryWait: time.Hour})
	if _, err := c.Get(ctx, url); err != nil || calls.Load() != 2 {
		t.Fatalf("%v after %d calls", err, calls.Load())
	}
}

func TestGetStopsOnCancel(t *testing.T) {
	var calls atomic.Int32
	url := serve(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	mu.Lock()
	last = time.Now() // a request has just gone out
	mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := New(Settings{MinGap: time.Hour}).Get(ctx, url)
	if !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("%v after %d calls", err, calls.Load())
	}
}

func TestDownload(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("zip bytes")) })
	path := filepath.Join(t.TempDir(), "13f.zip")
	if err := quick().Download(t.Context(), url, path); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "zip bytes" {
		t.Fatalf("%q, %v", got, err)
	}
	if _, err := os.Stat(path + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("part file left behind", err)
	}
}

func TestDownloadIsAtomic(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("half"))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	path := filepath.Join(t.TempDir(), "13f.zip")
	if err := quick().Download(t.Context(), url, path); err == nil {
		t.Fatal("a cut download must fail")
	}
	for _, p := range []string{path, path + ".part"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("left behind", p, err)
		}
	}
}
