package features

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/entitlements"

	"github.com/google/uuid"
)

type stubChartGate struct {
	err     error
	feature string
	user    uuid.UUID
}

func (g *stubChartGate) RequirePremium(_ context.Context, feature string, userID uuid.UUID) error {
	g.feature, g.user = feature, userID
	return g.err
}

func TestChartDataSourceDeniedGateNeverBuilds(t *testing.T) {
	gate := &stubChartGate{err: entitlements.UpgradeRequired(entitlements.FeatureMarketFundamentals, "free")}
	built := 0
	src := newChartDataSource(gate, func(context.Context, market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		built++
		return market.ChartBuilderResponse{}, nil, nil
	})
	user := uuid.New()
	_, _, err := src(context.Background(), user, market.ChartQuery{Symbols: []string{"AAPL"}})
	var up *entitlements.UpgradeRequiredError
	if !errors.As(err, &up) {
		t.Fatalf("want the upgrade error, got %v", err)
	}
	if built != 0 {
		t.Fatalf("builder called %d times after a denial", built)
	}
	if gate.feature != market.PremiumMarketFundamentals || gate.user != user {
		t.Fatalf("gate asked for %q / %s", gate.feature, gate.user)
	}
}

func TestChartDataSourceAllowedGateBuilds(t *testing.T) {
	gate := &stubChartGate{}
	q := market.ChartQuery{Symbols: []string{"AAPL", "BAD"}, MetricKeys: []string{"revenue"}, Period: "annual", Years: 5}
	var got market.ChartQuery
	want := []market.MissingSymbol{{Symbol: "BAD", Reason: "unavailable"}}
	src := newChartDataSource(gate, func(_ context.Context, in market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		got = in
		return market.ChartBuilderResponse{Period: "annual"}, want, errors.New("no requested symbol has data available")
	})
	resp, missing, err := src(context.Background(), uuid.New(), q)
	if err == nil || resp.Period != "annual" || len(missing) != 1 || missing[0] != want[0] {
		t.Fatalf("result not passed through: %+v %v %v", resp, missing, err)
	}
	if len(got.Symbols) != 2 || got.MetricKeys[0] != "revenue" {
		t.Fatalf("builder got %+v", got)
	}
}

func TestChartFailureWorthLogging(t *testing.T) {
	live := context.Background()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	missing := []market.MissingSymbol{{Symbol: "BAD", Reason: "unavailable"}}
	cases := []struct {
		name    string
		ctx     context.Context
		err     error
		missing []market.MissingSymbol
		want    bool
	}{
		{"success", live, nil, nil, false},
		{"provider error", live, errors.New("fmp: 503"), nil, true},
		{"gate lookup error", live, errors.New("entitlements: db down"), nil, true},
		{"validation", live, fmt.Errorf("%w: years must be between 1 and 10", market.ErrChartQueryInvalid), nil, false},
		{"missing symbols", live, errors.New("no requested symbol has data available"), missing, false},
		{"upgrade", live, fmt.Errorf("gate: %w", entitlements.UpgradeRequired(entitlements.FeatureMarketFundamentals, "free")), nil, false},
		{"canceled", canceled, context.Canceled, nil, false},
	}
	for _, c := range cases {
		if got := chartFailureWorthLogging(c.ctx, c.err, c.missing); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Defense in depth: even an error that still carries a URL with a key is
// logged without the key.
func TestChartFailureLogNeverWritesAPIKey(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	leaky := fmt.Errorf("fmp ratios: %w", &url.Error{
		Op: "Get", URL: "https://financialmodelingprep.com/stable/ratios?symbol=AAPL&apikey=SECRET&limit=5", Err: context.DeadlineExceeded,
	})
	src := withChartFailureLog(log, func(context.Context, uuid.UUID, market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		return market.ChartBuilderResponse{}, nil, leaky
	})
	_, _, err := src(context.Background(), uuid.New(), market.ChartQuery{})
	if !errors.Is(err, leaky) {
		t.Fatalf("error not passed through: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "assistant_chart_build_failed") {
		t.Fatalf("not logged: %q", out)
	}
	if strings.Contains(out, "SECRET") {
		t.Fatalf("key logged: %q", out)
	}
	if !strings.Contains(out, "deadline exceeded") || !strings.Contains(out, "limit=5") {
		t.Fatalf("log lost the useful parts: %q", out)
	}
}

func TestChartFailureLogSkipsExpectedFailures(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	src := withChartFailureLog(log, func(context.Context, uuid.UUID, market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		return market.ChartBuilderResponse{}, nil, entitlements.UpgradeRequired(entitlements.FeatureMarketFundamentals, "free")
	})
	if _, _, err := src(context.Background(), uuid.New(), market.ChartQuery{}); err == nil {
		t.Fatal("error swallowed")
	}
	if buf.Len() != 0 {
		t.Fatalf("logged an upgrade denial: %q", buf.String())
	}
}
