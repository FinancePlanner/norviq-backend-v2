package macro

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

const ecbDepositPath = "/FM/B.U2.EUR.4F.KR.DFR.LEV"

// euroAreaService refreshes the euro area from a stub provider and the ECB
// stub ecb, with FRED configured as the hub source and pointed at fred.
func euroAreaService(t *testing.T, ecb, fred http.HandlerFunc) *Service {
	t.Helper()
	ecbSrv, fredSrv := httptest.NewServer(ecb), httptest.NewServer(fred)
	t.Cleanup(ecbSrv.Close)
	t.Cleanup(fredSrv.Close)
	rates := NewECB(ecbSrv.Client(), discard)
	rates.BaseURL = ecbSrv.URL
	providers := CountryProviders{Primary: stubProvider{name: "eurostat"}, Enrichments: []Enrichment{rates}}
	svc := &Service{
		Registry: NewRegistry(map[Country]CountryProviders{
			EA: providers, PT: providers,
			BR: {Primary: stubProvider{name: "ibge"}},
		}, discard),
		FREDHub: &FRED{APIKey: "test-key", BaseURL: fredSrv.URL, Client: fredSrv.Client(), Logger: discard},
	}
	newApp(t, svc)
	return svc
}

func ecbDeposit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != ecbDepositPath {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = w.Write([]byte(sdmxFixture))
}

func TestEuroAreaRefreshMakesNoFREDCall(t *testing.T) {
	svc := euroAreaService(t, ecbDeposit, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected FRED request %s", r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := svc.Refresh(context.Background(), EA); err != nil {
		t.Fatal(err)
	}
	if pts, err := svc.FREDHub.FetchHubSeriesPoints(context.Background(), EA); err != nil || len(pts) != 0 {
		t.Fatalf("%v %v", err, pts)
	}
}

func TestBrazilRefreshStillUsesFRED(t *testing.T) {
	var ids []string // requests are sequential
	svc := euroAreaService(t, ecbDeposit, func(w http.ResponseWriter, r *http.Request) {
		ids = append(ids, r.URL.Query().Get("series_id"))
		_, _ = w.Write([]byte(`{"observations":[{"date":"2026-06-01","value":"7.5"}]}`))
	})
	ctx := context.Background()
	if _, err := svc.Refresh(ctx, BR); err != nil {
		t.Fatal(err)
	}
	if want := []string{"LRHUTTTTBRM156S", "NAEXKP01BRQ657S", "INTDSRBRM193N"}; !slices.Equal(ids, want) {
		t.Fatalf("got %v, want %v", ids, want)
	}
	if p, err := svc.Repo.LatestPoint(ctx, "BR", KeyUnemployment); err != nil || p == nil || p.Source != "fred" || p.Value != 7.5 {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestEuroAreaPolicyRateIsDepositRate(t *testing.T) {
	svc := euroAreaService(t, ecbDeposit, http.NotFound)
	ctx := context.Background()
	// What earlier versions stored: the refinancing rate, for the same day.
	if _, err := svc.Repo.InsertPointsIfChanged(ctx, []Point{
		{"PT", KeyPolicyRate, "2024-06-12", 4.25, "percent", "ecb", time.Now().Add(-time.Hour)},
		{"PT", KeyPolicyRate, "2026-03-11", 2.4, "percent", "ecb", time.Now().Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Country{EA, PT} {
		if _, err := svc.Refresh(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, err := svc.latestIndicator(ctx, c, KeyPolicyRate, "Policy rate")
		if err != nil || got == nil {
			t.Fatalf("%s: %v %v", c, err, got)
		}
		if got.Value != 3.15 || got.AsOf != "2026-03-11" || got.Source != "ecb" {
			t.Errorf("%s: %+v", c, got)
		}
		// The change is against the previous decision, not the day before.
		if got.PreviousValue == nil || *got.PreviousValue != 4.5 {
			t.Errorf("%s: previous %v, want 4.5", c, got.PreviousValue)
		}
	}
}

func TestECBFailureKeepsStoredRate(t *testing.T) {
	svc := euroAreaService(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"observations":[{"date":"2026-12-28","value":"9.9"}]}`))
	})
	ctx := context.Background()
	if _, err := svc.Repo.InsertPointsIfChanged(ctx, []Point{{"EA", KeyPolicyRate, "2026-12-23", 2.75, "percent", "ecb", time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(ctx, EA); err != nil {
		t.Fatal(err)
	}
	if p, err := svc.Repo.LatestPoint(ctx, "EA", KeyPolicyRate); err != nil || p == nil || p.Value != 2.75 || p.Source != "ecb" {
		t.Fatalf("%v %+v", err, p)
	}
}
