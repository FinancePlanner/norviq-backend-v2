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
	tickersKept = 30 * 24 * 60 * 60 // seconds
	// tickersRetry is the pause after a list that could not be read.
	tickersRetry = 10 * time.Minute
	loadTimeout  = time.Minute
	// queueTimeout is how long a company waits for the files before its own.
	queueTimeout = 2 * time.Minute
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

	mu             sync.Mutex
	tickers        *tickerList
	tickersRetryAt time.Time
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

// storedCompany is a cached answer; a nil Company is ErrNotCovered.
type storedCompany struct {
	Company *Company `json:"company,omitempty"`
}

// Annualized is the last twelve months of the company that trades as symbol
// ("BRK.B" and "BRK-B" are the same). The answer is kept for six hours, and so is
// ErrNotCovered. Any other error is a failure to read and is not kept.
func (c *Client) Annualized(ctx context.Context, symbol string) (Company, error) {
	// The work is shared, so one caller hanging up must not fail the others.
	ch := c.flight.DoChan(strings.ReplaceAll(strings.ToUpper(symbol), ".", "-"), func() (any, error) {
		return c.load(context.WithoutCancel(ctx), strings.ReplaceAll(strings.ToUpper(symbol), ".", "-"))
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
	cik, err := c.cik(ctx, ticker)
	if err != nil {
		return Company{}, err
	}
	key := "filings:annualized:v2:" + strconv.Itoa(cik)
	// A known company does not wait for another one's file.
	if company, err, ok := c.stored(ctx, key); ok {
		return company, err
	}
	queue, cancel := context.WithTimeout(ctx, queueTimeout)
	defer cancel()
	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-queue.Done():
		return Company{}, queue.Err()
	}
	// Two symbols of one company may have waited for the same file.
	if company, err, ok := c.stored(ctx, key); ok {
		return company, err
	}
	ctx, cancelLoad := context.WithTimeout(ctx, loadTimeout)
	defer cancelLoad()
	facts, err := c.facts(ctx, cik)
	if err != nil {
		return Company{}, err
	}
	company, ok := annualize(facts, c.s.Now())
	if !ok {
		c.s.Cache.Set(ctx, key, storedCompany{}, cacheTTL)
		return Company{}, ErrNotCovered
	}
	c.s.Cache.Set(ctx, key, storedCompany{Company: &company}, cacheTTL)
	return company, nil
}

// stored is the kept answer under key; ok is false when there is none.
func (c *Client) stored(ctx context.Context, key string) (company Company, err error, ok bool) {
	var hit storedCompany
	if !c.s.Cache.Get(ctx, key, &hit) {
		return Company{}, nil, false
	}
	if hit.Company == nil {
		return Company{}, ErrNotCovered, true
	}
	return *hit.Company, nil, true
}

// tickerList is the SEC's list of who trades under which symbol.
type tickerList struct {
	ReadAt time.Time      `json:"readAt"`
	CIK    map[string]int `json:"cik"`
}

const tickersKey = "filings:tickers:v1"

// cik is the SEC's number for ticker. Only the very first list is waited for:
// an old one answers while a new one is read.
func (c *Client) cik(ctx context.Context, ticker string) (int, error) {
	c.mu.Lock()
	list, retryAt := c.tickers, c.tickersRetryAt
	c.mu.Unlock()
	if list == nil {
		var kept tickerList
		if c.s.Cache.Get(ctx, tickersKey, &kept) && len(kept.CIK) > 0 {
			list = &kept
			c.mu.Lock()
			if c.tickers == nil {
				c.tickers = list
			}
			c.mu.Unlock()
		}
	}
	now := c.s.Now()
	switch {
	case list == nil:
		select {
		case res := <-c.refreshTickers(ctx):
			if res.Err != nil {
				return 0, res.Err
			}
			list = res.Val.(*tickerList)
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	case now.Sub(list.ReadAt) > tickersTTL && !now.Before(retryAt):
		c.refreshTickers(ctx)
	}
	cik, ok := list.CIK[ticker]
	if !ok {
		return 0, ErrNotCovered
	}
	return cik, nil
}

func (c *Client) refreshTickers(ctx context.Context) <-chan singleflight.Result {
	return c.flight.DoChan(tickersKey, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()
		cik, err := c.readTickers(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.s.Logger.Warn("filings ticker list not read", "error", err)
			c.tickersRetryAt = c.s.Now().Add(tickersRetry)
			return nil, err
		}
		c.tickers = &tickerList{ReadAt: c.s.Now(), CIK: cik}
		c.s.Cache.Set(ctx, tickersKey, c.tickers, tickersKept)
		return c.tickers, nil
	})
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

// facts reads the tags we use, and those of a predecessor and of a prospectus
// with them.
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
	for tag, f := range prospectuses[cik] {
		facts[tag] = append(facts[tag], f...)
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
