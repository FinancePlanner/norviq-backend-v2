package cadence

import (
	"context"
	"testing"
	"time"

	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/testutil"
)

type timedInstruments struct{ at []time.Time }

func (s *timedInstruments) InstrumentType(context.Context, string) (string, error) {
	s.at = append(s.at, time.Now())
	return "EQUITY", nil
}

func TestCachedInstrumentsPacesBackToBackFetches(t *testing.T) {
	app := testutil.NewApp(t, nil)
	src := &timedInstruments{}
	SetInstrumentPause(t, 300*time.Millisecond)
	c := &cachedInstruments{q: cadencedb.New(app.Deps.DB), src: src, now: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)}
	for _, s := range []string{"AAA", "BBB"} {
		if _, err := c.InstrumentType(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	if gap := src.at[1].Sub(src.at[0]); gap < 300*time.Millisecond {
		t.Errorf("fetches %s apart, want the 300ms pause", gap)
	}
}

func TestCachedInstrumentsWaitStopsOnCancel(t *testing.T) {
	SetInstrumentPause(t, time.Hour)
	c := &cachedInstruments{last: time.Now()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.wait(ctx); err == nil {
		t.Error("wait ignored a canceled context")
	}
}
