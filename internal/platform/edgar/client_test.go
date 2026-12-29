package edgar

import (
	"context"
	"errors"
	"io"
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
	for code, want := range map[int]int32{
		http.StatusNotFound: 1, http.StatusForbidden: 1,
		http.StatusTooManyRequests: 4, http.StatusInternalServerError: 4, http.StatusBadGateway: 4,
		http.StatusServiceUnavailable: 4, http.StatusGatewayTimeout: 4,
	} {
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

func TestGetGivesUpOnALongRetryAfter(t *testing.T) {
	for name, header := range map[string]string{
		"seconds":           "301",
		"more than an hour": "99999999999",
		"a date":            time.Now().Add(time.Hour).UTC().Format(http.TimeFormat),
	} {
		var calls atomic.Int32
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", header)
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, err := quick().Get(t.Context(), url)
		var status *StatusError
		if !errors.As(err, &status) || status.Code != http.StatusTooManyRequests || calls.Load() != 1 {
			t.Errorf("%s: %v after %d calls", name, err, calls.Load())
		}
	}
}

// cut answers with half of what it announced.
func cut(w http.ResponseWriter) {
	w.Header().Set("Content-Length", "100")
	_, _ = w.Write([]byte("half"))
	_ = http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

func TestRetriesNetworkErrorsAndCutBodies(t *testing.T) {
	for name, broken := range map[string]func(http.ResponseWriter){
		"no answer": func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
		"cut body":  cut,
	} {
		var calls atomic.Int32
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1)%3 != 0 {
				broken(w)
			}
			_, _ = w.Write([]byte("whole"))
		})
		body, err := quick().Get(t.Context(), url)
		if err != nil || string(body) != "whole" || calls.Load() != 3 {
			t.Errorf("%s: Get = %q, %v after %d calls", name, body, err, calls.Load())
		}
		path := filepath.Join(t.TempDir(), "13f.zip")
		if err := quick().Download(t.Context(), url, path); err != nil || calls.Load() != 6 {
			t.Errorf("%s: Download: %v after %d calls", name, err, calls.Load())
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "whole" {
			t.Errorf("%s: file = %q, %v", name, got, err)
		}
	}
}

func TestNetworkErrorsGiveUp(t *testing.T) {
	var calls atomic.Int32
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		cut(w)
	})
	if _, err := quick().Get(t.Context(), url); !errors.Is(err, io.ErrUnexpectedEOF) || calls.Load() != 4 {
		t.Fatalf("%v after %d calls", err, calls.Load())
	}
}

// A disk that cannot take the file is not the SEC's fault.
func TestDownloadDoesNotRetryAWriteError(t *testing.T) {
	var calls atomic.Int32
	url := serve(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	err := quick().Download(t.Context(), url, filepath.Join(t.TempDir(), "missing", "13f.zip"))
	if !errors.Is(err, os.ErrNotExist) || calls.Load() != 1 {
		t.Fatalf("%v after %d calls", err, calls.Load())
	}
}

func TestSlowAttemptIsRetried(t *testing.T) {
	var calls atomic.Int32
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	var body []byte
	err := quick().fetch(t.Context(), url, 200*time.Millisecond, func(r io.Reader) (err error) {
		body, err = io.ReadAll(r)
		return err
	})
	if err != nil || string(body) != "ok" || calls.Load() != 2 {
		t.Fatalf("%q, %v after %d calls", body, err, calls.Load())
	}
}

func TestCancelStopsRetrying(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"during the wait": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"during the call": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	} {
		var calls atomic.Int32
		ctx, cancel := context.WithCancel(t.Context())
		url := serve(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			time.AfterFunc(50*time.Millisecond, cancel)
			answer(w, r)
		})
		_, err := New(Settings{MinGap: time.Millisecond, RetryWait: time.Hour}).Get(ctx, url)
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Errorf("%s: %v after %d calls", name, err, calls.Load())
		}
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
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) { cut(w) })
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
