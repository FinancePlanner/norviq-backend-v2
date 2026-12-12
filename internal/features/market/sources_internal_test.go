package market

import "testing"

func TestRoute(t *testing.T) {
	for _, c := range []struct {
		source       HistorySource
		pinned       string
		largeCapOnly bool
		want         decision
	}{
		{SourceFMP, "", false, decision{primary: "fmp"}},
		{SourceFMP, "fmp", false, decision{primary: "fmp"}},
		{SourceFMP, "yahoo", false, decision{}},
		{SourceFMPThenYahoo, "", false, decision{primary: "fmp", fallback: "yahoo"}},
		{SourceFMPThenYahoo, "", true, decision{primary: "yahoo", rebuild: true}},
		{SourceFMPThenYahoo, "fmp", false, decision{primary: "fmp"}},
		{SourceFMPThenYahoo, "fmp", true, decision{primary: "fmp"}},
		{SourceFMPThenYahoo, "market", false, decision{primary: "fmp"}},
		{SourceFMPThenYahoo, "yahoo", false, decision{primary: "yahoo"}},
		{SourceYahoo, "", false, decision{primary: "yahoo", rebuild: true}},
		{SourceYahoo, "fmp", true, decision{primary: "yahoo", rebuild: true}},
		{SourceYahoo, "market", false, decision{primary: "yahoo", rebuild: true}},
		{SourceYahoo, "yahoo", true, decision{primary: "yahoo"}},
	} {
		if got := route(c.source, c.pinned, c.largeCapOnly); got != c.want {
			t.Errorf("route(%s, %q, %v) = %+v, want %+v", c.source, c.pinned, c.largeCapOnly, got, c.want)
		}
	}
}
