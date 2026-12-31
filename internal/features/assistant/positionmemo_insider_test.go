package assistant

import (
	"context"
	"strings"
	"testing"

	"norviq-api/internal/platform/marketdata"
)

type insiderMarket struct {
	fakeMarket
	resp marketdata.InsiderActivityResponse
}

func (m *insiderMarket) InsiderActivity(context.Context, string, int) (marketdata.InsiderActivityResponse, error) {
	return m.resp, nil
}

func TestMemoInsiderUnknownIsNotZeroTrades(t *testing.T) {
	section := func(resp marketdata.InsiderActivityResponse) (*memoInsider, string) {
		var missing []string
		e := &memoEvidence{market: &insiderMarket{resp: resp}, logger: silent}
		in := e.insider(context.Background(), "GRAB", func(name string, _ error) { missing = append(missing, name) })
		return in, strings.Join(missing, ",")
	}

	if in, missing := section(marketdata.InsiderActivityResponse{Degraded: true}); in != nil || missing != "insider" {
		t.Errorf("provider gave nothing: insider %+v, missing %q; want no section and \"insider\" missing", in, missing)
	}
	// The provider answered and there were no trades: that is a finding.
	if in, missing := section(marketdata.InsiderActivityResponse{}); in == nil || in.Buys != 0 || missing != "" {
		t.Errorf("no trades: insider %+v, missing %q; want a section with zeros", in, missing)
	}
}
