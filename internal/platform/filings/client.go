// Package filings reads what US companies reported to the SEC for their last
// twelve months, from the public companyfacts files.
package filings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/edgar"

	"golang.org/x/sync/singleflight"
)

// ErrNotCovered says that the SEC has no usable twelve months for a company:
// it does not report there, not in US dollars, or not in a way we can add up.
var ErrNotCovered = errors.New("filings: no usable twelve months")

const (
	defaultTickersURL = "https://www.sec.gov/files/company_tickers.json"
	defaultFactsURL   = "https://data.sec.gov/api/xbrl/companyfacts"

	cacheTTL    = 6 * 60 * 60 // seconds
	tickersTTL  = 24 * time.Hour
	loadTimeout = time.Minute
	// maxFile is far above the largest file today (9 MB).
	maxFile = 64 << 20
)

// predecessors are companies that moved to a new SEC number, whose older
// reports are still under the former one.
var predecessors = map[int]int{
	2115436: 34088, // Exxon Mobil
}

// Settings configures a Client. Zero values take the defaults.
type Settings struct {
	SEC    *edgar.Client
	Cache  cache.Cache
	Logger *slog.Logger
	// TickersURL and FactsURL point at a stub in tests.
	TickersURL, FactsURL string
	Now                  func() time.Time
}

// Client answers what companies reported. It is safe for concurrent use, and
// reads one file at a time: they are large, and the server is small.
type Client struct {
	s      Settings
	turn   chan struct{}
	flight singleflight.Group

	mu        sync.Mutex
	tickers   map[string]int
	tickersAt time.Time
}

// New builds a Client.
func New(s Settings) *Client {
	if s.SEC == nil {
		s.SEC = edgar.New(edgar.Settings{})
	}
	if s.Cache == nil {
		s.Cache = cache.New(nil, "filings", s.Logger)
	}
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.TickersURL == "" {
		s.TickersURL = defaultTickersURL
	}
	if s.FactsURL == "" {
		s.FactsURL = defaultFactsURL
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	return &Client{s: s, turn: make(chan struct{}, 1)}
}

// stored is a cached answer; a nil Company is ErrNotCovered.
type stored struct {
	Company *Company `json:"company,omitempty"`
}

// Annualized is the last twelve months of the company that trades as symbol
// ("BRK.B" and "BRK-B" are the same). The answer is kept for six hours, and so is
// ErrNotCovered. Any other error is a failure to read and is not kept.
func (c *Client) Annualized(ctx context.Context, symbol string) (Company, error) {
	// The work is shared, so one caller hanging up must not fail the others.
	ch := c.flight.DoChan(strings.ReplaceAll(strings.ToUpper(symbol), ".", "-"), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()
		return c.load(ctx, strings.ReplaceAll(strings.ToUpper(symbol), ".", "-"))
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return Company{}, res.Err
		}
		return res.Val.(Company), nil
	case <-ctx.Done():
		return Company{}, ctx.Err()
	}
}

func (c *Client) load(ctx context.Context, ticker string) (company Company, err error) {
	// DoChan re-raises a panic where nothing can recover it.
	defer func() {
		if p := recover(); p != nil {
			c.s.Logger.Error("filings load panicked", "symbol", ticker, "panic", p, "stack", string(debug.Stack()))
			company, err = Company{}, fmt.Errorf("filings: panic: %v", p)
		}
	}()
	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-ctx.Done():
		return Company{}, ctx.Err()
	}
	cik, err := c.cik(ctx, ticker)
	if err != nil {
		return Company{}, err
	}
	key := "filings:annualized:v1:" + strconv.Itoa(cik)
	var hit stored
	if c.s.Cache.Get(ctx, key, &hit) {
		if hit.Company == nil {
			return Company{}, ErrNotCovered
		}
		return *hit.Company, nil
	}
	facts, err := c.facts(ctx, cik)
	if err != nil {
		return Company{}, err
	}
	company, ok := annualize(facts, c.s.Now())
	if !ok {
		c.s.Cache.Set(ctx, key, stored{}, cacheTTL)
		return Company{}, ErrNotCovered
	}
	c.s.Cache.Set(ctx, key, stored{Company: &company}, cacheTTL)
	return company, nil
}

// cik is the SEC's number for ticker, from its own list. An older list is used
// when a new one cannot be read. Callers hold the turn.
func (c *Client) cik(ctx context.Context, ticker string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tickers == nil || c.s.Now().Sub(c.tickersAt) > tickersTTL {
		list, err := c.readTickers(ctx)
		switch {
		case err == nil:
			c.tickers, c.tickersAt = list, c.s.Now()
		case c.tickers == nil:
			return 0, err
		default:
			c.s.Logger.Warn("filings ticker list is old", "read_at", c.tickersAt, "error", err)
		}
	}
	cik, ok := c.tickers[ticker]
	if !ok {
		return 0, ErrNotCovered
	}
	return cik, nil
}

func (c *Client) readTickers(ctx context.Context) (list map[string]int, err error) {
	err = c.s.SEC.Read(ctx, c.s.TickersURL, func(r io.Reader) error {
		var rows map[string]struct {
			CIK    int    `json:"cik_str"`
			Ticker string `json:"ticker"`
		}
		if err := json.NewDecoder(io.LimitReader(r, maxFile)).Decode(&rows); err != nil {
			return err
		}
		list = make(map[string]int, len(rows))
		for _, row := range rows {
			list[strings.ToUpper(row.Ticker)] = row.CIK
		}
		return nil
	})
	if err == nil && len(list) == 0 {
		err = errors.New("filings: the SEC's ticker list is empty")
	}
	return list, err
}

// facts reads the tags we use, and those of a predecessor with them.
func (c *Client) facts(ctx context.Context, cik int) (map[string][]fact, error) {
	facts, err := c.readFacts(ctx, cik)
	if err != nil {
		return nil, err
	}
	if former, ok := predecessors[cik]; ok {
		older, err := c.readFacts(ctx, former)
		if err != nil {
			return nil, err
		}
		for tag, f := range older {
			facts[tag] = append(facts[tag], f...)
		}
	}
	return facts, nil
}

func (c *Client) readFacts(ctx context.Context, cik int) (out map[string][]fact, err error) {
	url := fmt.Sprintf("%s/CIK%010d.json", c.s.FactsURL, cik)
	err = c.s.SEC.Read(ctx, url, func(r io.Reader) (err error) {
		out, err = parseFacts(io.LimitReader(r, maxFile))
		return err
	})
	// A fund or a new company has no file.
	var status *edgar.StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return map[string][]fact{}, nil
	}
	return out, err
}

// parseFacts walks a companyfacts file and keeps only the US-dollar amounts of
// the tags we use, so a 9 MB file never sits in memory.
func parseFacts(r io.Reader) (map[string][]fact, error) {
	out := map[string][]fact{}
	d := json.NewDecoder(r)
	err := eachKey(d, func(key string) error {
		if key != "facts" {
			return skip(d)
		}
		return eachKey(d, func(taxonomy string) error {
			if taxonomy != "us-gaap" {
				return skip(d)
			}
			return eachKey(d, func(tag string) error {
				if !slices.Contains(revenueTags, tag) && !slices.Contains(netIncomeTags, tag) && !slices.Contains(operatingTags, tag) {
					return skip(d)
				}
				var concept struct {
					Units struct {
						USD []fact `json:"USD"`
					} `json:"units"`
				}
				if err := d.Decode(&concept); err != nil {
					return err
				}
				out[tag] = concept.Units.USD
				return nil
			})
		})
	})
	return out, err
}

// eachKey calls f at each value of the object that comes next; f must read it.
func eachKey(d *json.Decoder, f func(key string) error) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	if t != json.Delim('{') {
		return fmt.Errorf("filings: want an object, got %v", t)
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		if err := f(key.(string)); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

// skip reads past the next value.
func skip(d *json.Decoder) error {
	depth := 0
	for {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}
