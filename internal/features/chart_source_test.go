package features

import (
	"context"
	"errors"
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
