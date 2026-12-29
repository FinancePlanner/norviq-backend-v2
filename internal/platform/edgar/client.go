// Package edgar reads public files from the SEC's EDGAR site the way the SEC
// asks automated clients to: a descriptive User-Agent, a slow steady pace and
// a pause when it says it is busy.
package edgar

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

// DefaultUserAgent is sent when Settings.UserAgent is empty.
const DefaultUserAgent = "Norviq ops@norviq.org"

const (
	defaultMinGap    = 500 * time.Millisecond
	defaultRetryWait = 2 * time.Second
	attempts         = 4
	getTimeout       = 30 * time.Second
	downloadTimeout  = 10 * time.Minute
)

// last is when the latest request of any Client was let through: the SEC
// counts the requests of the whole process, not of one client.
var (
	mu   sync.Mutex
	last time.Time
)

// Settings configures a Client. Zero values take the defaults.
type Settings struct {
	UserAgent string
	HTTP      *http.Client
	// MinGap is the least time between the previous request and this client's
	// next one.
	MinGap time.Duration
	// RetryWait is the first wait after a busy answer without Retry-After; it
	// doubles with each attempt.
	RetryWait time.Duration
}

// Client is a paced EDGAR reader, safe for concurrent use.
type Client struct{ s Settings }

// New builds a Client.
func New(s Settings) *Client {
	if s.UserAgent == "" {
		s.UserAgent = DefaultUserAgent
	}
	if s.HTTP == nil {
		s.HTTP = &http.Client{}
	}
	if s.MinGap == 0 {
		s.MinGap = defaultMinGap
	}
	if s.RetryWait == 0 {
		s.RetryWait = defaultRetryWait
	}
	return &Client{s: s}
}

// StatusError is an answer other than 200.
type StatusError struct {
	Code int
	URL  string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("EDGAR returned %d for %s", e.Code, e.URL)
}

// Get returns the body of url.
func (c *Client) Get(ctx context.Context, url string) ([]byte, error) {
	var body []byte
	err := c.fetch(ctx, url, getTimeout, func(r io.Reader) (err error) {
		body, err = io.ReadAll(r)
		return err
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

// Download saves url to path. path appears only once the whole body has
// arrived; until then it is written to path+".part".
func (c *Client) Download(ctx context.Context, url, path string) (err error) {
	part := path + ".part"
	defer func() {
		if err != nil {
			_ = os.Remove(part)
		}
	}()
	err = c.fetch(ctx, url, downloadTimeout, func(r io.Reader) error {
		f, err := os.Create(part)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, r); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	})
	if err != nil {
		return err
	}
	return os.Rename(part, path)
}

// fetch asks for url up to `attempts` times while EDGAR answers 429 or 503, and
// hands the body of a 200 to read. timeout covers one attempt, not the waits.
func (c *Client) fetch(ctx context.Context, url string, timeout time.Duration, read func(io.Reader) error) error {
	backoff := c.s.RetryWait
	for attempt := 1; ; attempt++ {
		if err := c.turn(ctx); err != nil {
			return err
		}
		retryAfter, err := c.once(ctx, url, timeout, read)
		status, ok := err.(*StatusError)
		busy := ok && (status.Code == http.StatusTooManyRequests || status.Code == http.StatusServiceUnavailable)
		if !busy || attempt == attempts {
			return err
		}
		wait := backoff
		if seconds, err := strconv.Atoi(retryAfter); err == nil {
			wait = time.Duration(seconds) * time.Second
		}
		if err := sleep(ctx, wait); err != nil {
			return err
		}
		backoff *= 2
	}
}

func (c *Client) once(ctx context.Context, url string, timeout time.Duration, read func(io.Reader) error) (retryAfter string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.s.UserAgent)
	resp, err := c.s.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // keeps the connection
		return resp.Header.Get("Retry-After"), &StatusError{Code: resp.StatusCode, URL: url}
	}
	return "", read(resp.Body)
}

// turn blocks until MinGap has passed since the last request. A caller that
// gives up takes no turn.
func (c *Client) turn(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		mu.Lock()
		wait := time.Until(last.Add(c.s.MinGap))
		if wait <= 0 {
			last = time.Now()
		}
		mu.Unlock()
		if wait <= 0 {
			return nil
		}
		if err := sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
