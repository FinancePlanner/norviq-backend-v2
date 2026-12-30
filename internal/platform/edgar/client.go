// Package edgar reads public files from the SEC's EDGAR site the way the SEC
// asks automated clients to: a descriptive User-Agent, a slow steady pace and
// a pause when it says it is busy.
package edgar

import (
	"context"
	"errors"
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
	// A longer Retry-After is an error, so that a run fails instead of hanging.
	maxRetryAfter   = 5 * time.Minute
	getTimeout      = 30 * time.Second
	downloadTimeout = 10 * time.Minute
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
	// next one. Production must not lower it: the SEC blocks an address that
	// asks too often, and the API and the import share one. Only tests set it.
	MinGap time.Duration
	// RetryWait is the first wait after a failure without Retry-After; it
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

// Read hands the body of url to read as it arrives. After a network failure
// the file is asked for again and read is called again, so it must start over
// each time.
func (c *Client) Read(ctx context.Context, url string, read func(io.Reader) error) error {
	return c.fetch(ctx, url, getTimeout, read)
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

// fetch asks for url up to `attempts` times while EDGAR is busy or failing or
// the network is, and hands the body of a 200 to read. timeout covers one
// attempt, not the waits. An error of read's own is not tried again.
func (c *Client) fetch(ctx context.Context, url string, timeout time.Duration, read func(io.Reader) error) error {
	backoff := c.s.RetryWait
	for attempt := 1; ; attempt++ {
		if err := c.turn(ctx); err != nil {
			return err
		}
		again, retryAfter, err := c.once(ctx, url, timeout, read)
		if err == nil {
			return nil
		}
		// Only the caller's own context: an attempt that timed out is tried again.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !again || attempt == attempts {
			return err
		}
		wait, named := askedWait(retryAfter)
		if !named {
			wait = backoff
		} else if wait > maxRetryAfter {
			return fmt.Errorf("%w, which asks to wait %v", err, wait)
		}
		if err := sleep(ctx, wait); err != nil {
			return err
		}
		backoff *= 2
	}
}

// askedWait reads a Retry-After header, in seconds or as a date.
func askedWait(header string) (wait time.Duration, ok bool) {
	if seconds, err := strconv.Atoi(header); err == nil {
		return time.Duration(min(seconds, 1e6)) * time.Second, true
	}
	if at, err := http.ParseTime(header); err == nil {
		return time.Until(at), true
	}
	return 0, false
}

// once makes one attempt. again says that another one may succeed.
func (c *Client) once(ctx context.Context, url string, timeout time.Duration, read func(io.Reader) error) (again bool, retryAfter string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, "", err
	}
	req.Header.Set("User-Agent", c.s.UserAgent)
	resp, err := c.s.HTTP.Do(req)
	if err != nil {
		return true, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // keeps the connection
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			again = true
		}
		return again, resp.Header.Get("Retry-After"), &StatusError{Code: resp.StatusCode, URL: url}
	}
	b := &body{r: resp.Body}
	err = read(b)
	return b.failed, "", err
}

// body remembers that the network, and not its reader, failed.
type body struct {
	r      io.Reader
	failed bool
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.failed = true
	}
	return n, err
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
