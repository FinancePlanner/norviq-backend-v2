package marketshare

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"norviq-api/internal/platform/cache"

	"golang.org/x/sync/errgroup"
)

const (
	logoTimeout   = 3 * time.Second
	logoMaxBytes  = 512 << 10
	logoMaxPixels = 1024 // on a side
	logoTTL       = 7 * 24 * 60 * 60
	logoFailedTTL = 60 * 60
)

// logoHosts are where the market data provider keeps its logos. The address
// comes from its answer, so nothing else is asked for.
var logoHosts = []string{"static2.finnhub.io", "static.finnhub.io"}

// logos reads company logos. A missing one is no error: the image shows the
// company's initial instead.
type logos struct {
	client *http.Client
	cache  cache.Cache
	logger *slog.Logger
}

// all is each company's logo, by read; a missing one is nil.
func (l *logos) all(ctx context.Context, columns []figures, read func(context.Context, string) []byte) [][]byte {
	out := make([][]byte, len(columns))
	var g errgroup.Group
	for i := range columns {
		g.Go(func() error {
			out[i] = read(ctx, columns[i].logo)
			return nil
		})
	}
	_ = g.Wait()
	return out
}

func newLogos(transport http.RoundTripper, c cache.Cache, logger *slog.Logger) *logos {
	return &logos{
		client: &http.Client{
			Transport: transport, Timeout: logoTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		cache: c, logger: logger,
	}
}

// storedLogo is a cached answer; no data is a failure not to repeat soon.
type storedLogo struct {
	Data []byte `json:"data,omitempty"`
}

func logoKey(address string) string { return "marketshare:logo:v1:" + address }

// kept is the logo when it has been read before. It never asks for one.
func (l *logos) kept(ctx context.Context, address string) []byte {
	var hit storedLogo
	if address != "" {
		l.cache.Get(ctx, logoKey(address), &hit)
	}
	return hit.Data
}

func (l *logos) get(ctx context.Context, address string) []byte {
	if address == "" {
		return nil
	}
	key := logoKey(address)
	var hit storedLogo
	if l.cache.Get(ctx, key, &hit) {
		return hit.Data
	}
	data, err := l.fetch(ctx, address)
	if err != nil {
		if ctx.Err() == nil {
			l.logger.Warn("company logo unavailable", "error", err)
			l.cache.Set(ctx, key, storedLogo{}, logoFailedTTL)
		}
		return nil
	}
	l.cache.Set(ctx, key, storedLogo{Data: data}, logoTTL)
	return data
}

func (l *logos) fetch(ctx context.Context, address string) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" || u.User != nil || !slices.Contains(logoHosts, u.Host) {
		return nil, errors.New("logo: not a known address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("logo: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, logoMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > logoMaxBytes {
		return nil, errors.New("logo: too large")
	}
	// The size is checked before anything is decoded.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if format != "png" && format != "jpeg" || cfg.Width > logoMaxPixels || cfg.Height > logoMaxPixels {
		return nil, fmt.Errorf("logo: %s of %dx%d", format, cfg.Width, cfg.Height)
	}
	return data, nil
}
