package marketdata

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A transport failure must not carry the request URL's query: FMP puts the
// API key there, and the error reaches logs.
func TestDoRequestTransportErrorDropsQuery(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slow.Close()

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	cases := map[string]struct {
		base    string
		timeout time.Duration
		check   func(t *testing.T, err error)
	}{
		"timeout": {slow.URL, 20 * time.Millisecond, func(t *testing.T, err error) {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("errors.Is DeadlineExceeded lost: %v", err)
			}
			var ne net.Error
			if !errors.As(err, &ne) || !ne.Timeout() {
				t.Errorf("Timeout() lost: %v", err)
			}
		}},
		"closed listener": {"http://" + closedAddr, time.Second, func(t *testing.T, err error) {
			var op *net.OpError
			if !errors.As(err, &op) {
				t.Errorf("inner *net.OpError lost: %v", err)
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, c.base+"/stable/ratios?symbol=AAPL&apikey=SECRET", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = doRequest(context.Background(), http.DefaultClient, req, c.timeout)
			if err == nil {
				t.Fatal("want a transport error")
			}
			if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "apikey") {
				t.Fatalf("query leaked: %v", err)
			}
			var ue *url.Error
			if !errors.As(err, &ue) || ue.Op != "Get" || ue.Err == nil {
				t.Fatalf("Op or inner error lost: %#v", err)
			}
			c.check(t, err)
		})
	}
}
