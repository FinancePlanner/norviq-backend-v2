package insiders

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/edgar"
)

// archive answers like the SEC's archive: from testdata/archives, or with 403
// for a file that is not there. A page set for a path comes first.
type archive struct {
	pages map[string]string
	mu    sync.Mutex
	asked []string
}

func (a *archive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.asked = append(a.asked, r.URL.Path)
	a.mu.Unlock()
	if page, ok := a.pages[r.URL.Path]; ok {
		_, _ = w.Write([]byte(page))
		return
	}
	b, err := os.ReadFile("testdata/archives" + r.URL.Path)
	if err != nil {
		http.Error(w, "Access Denied", http.StatusForbidden)
		return
	}
	_, _ = w.Write(b)
}

func daily(t *testing.T, h http.Handler) *Daily {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewDaily(edgar.New(edgar.Settings{HTTP: srv.Client(), MinGap: time.Millisecond, RetryWait: time.Millisecond}), srv.URL)
}

const (
	folder2026 = "/edgar/daily-index/2026/QTR4/index.json"
	folder2027 = "/edgar/daily-index/2027/QTR1/index.json"
	day28      = "/edgar/daily-index/2026/QTR4/form.20261228.idx"
)

// TestDays reads the end of the SEC's list for the fourth quarter of 2026. The
// list of 2027 is made up.
func TestDays(t *testing.T) {
	for name, test := range map[string]struct {
		after, until time.Time
		want         []time.Time
		folders      []string
	}{
		// 24 and 25 December have no file.
		"one folder": {
			date(2026, 12, 23), date(2026, 12, 31),
			[]time.Time{date(2026, 12, 28), date(2026, 12, 29), date(2026, 12, 30)},
			[]string{folder2026},
		},
		"both ends": {date(2026, 12, 28), date(2026, 12, 29), []time.Time{date(2026, 12, 29)}, []string{folder2026}},
		"two folders": {
			date(2026, 12, 29), date(2027, 1, 5),
			[]time.Time{date(2026, 12, 30), date(2027, 1, 4), date(2027, 1, 5)},
			[]string{folder2026, folder2027},
		},
		"from new year":  {date(2026, 12, 31), date(2027, 1, 4), []time.Time{date(2027, 1, 4)}, []string{folder2027}},
		"no days":        {date(2026, 12, 30), date(2026, 12, 30), nil, nil},
		"only a holiday": {date(2026, 12, 23), date(2026, 12, 25), nil, []string{folder2026}},
		"time of day counts for nothing": {
			date(2026, 12, 28).Add(23 * time.Hour), date(2026, 12, 29).Add(time.Hour),
			[]time.Time{date(2026, 12, 29)},
			[]string{folder2026},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sec := &archive{}
			got, err := daily(t, sec).Days(t.Context(), test.after, test.until)
			if err != nil || !slices.Equal(got, test.want) {
				t.Errorf("days = %v, %v, want %v", got, err, test.want)
			}
			if !slices.Equal(sec.asked, test.folders) {
				t.Errorf("asked for %v, want %v", sec.asked, test.folders)
			}
		})
	}
}

func TestDaysNotReady(t *testing.T) {
	d := daily(t, &archive{})
	// The first quarter of 2027 answers, the second is not there yet.
	got, err := d.Days(t.Context(), date(2027, 1, 4), date(2027, 4, 1))
	if want := []time.Time{date(2027, 1, 5)}; err != nil || !slices.Equal(got, want) {
		t.Errorf("new quarter without a folder: days = %v, %v, want %v", got, err, want)
	}
	for name, r := range map[string][2]time.Time{
		"only folder": {date(2027, 3, 31), date(2027, 4, 1)},
		// Days of the third quarter would be passed over.
		"older folder":     {date(2026, 9, 29), date(2026, 12, 30)},
		"two last folders": {date(2027, 1, 4), date(2027, 7, 1)},
	} {
		if got, err := d.Days(t.Context(), r[0], r[1]); !errors.Is(err, ErrNotReady) || got != nil {
			t.Errorf("%s: days = %v, error %v", name, got, err)
		}
	}
}

// TestDaysOfAYoungQuarter: a quarter may be without days in its first 7 days
// only, or a block of its folder would look like a quarter without filings.
func TestDaysOfAYoungQuarter(t *testing.T) {
	const noDays = `{"directory":{"item":[{"name":"master.20270104.idx"}]}}`
	for name, pages := range map[string]map[string]string{
		"no folder": {},
		"no days":   {"/edgar/daily-index/2027/QTR2/index.json": noDays},
		"no files":  {"/edgar/daily-index/2027/QTR2/index.json": `{"directory":{"item":[]}}`},
	} {
		d := daily(t, &archive{pages: pages})
		got, err := d.Days(t.Context(), date(2027, 1, 4), date(2027, 4, 7))
		if want := []time.Time{date(2027, 1, 5)}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s on day 7: days = %v, %v, want %v", name, got, err, want)
		}
		got, err = d.Days(t.Context(), date(2027, 1, 4), date(2027, 4, 8))
		if err == nil || got != nil || errors.Is(err, ErrNotReady) != (name == "no folder") {
			t.Errorf("%s on day 8: days = %v, error %v", name, got, err)
		}
	}
	// An older quarter has days, whatever the new one has.
	d := daily(t, &archive{pages: map[string]string{folder2026: noDays}})
	if got, err := d.Days(t.Context(), date(2026, 12, 23), date(2027, 1, 5)); err == nil || got != nil {
		t.Errorf("older quarter without days: days = %v, error %v", got, err)
	}
}

func TestListsWhileTheSECFails(t *testing.T) {
	d := daily(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	days, daysErr := d.Days(t.Context(), date(2026, 12, 23), date(2026, 12, 31))
	refs, refsErr := d.Accessions(t.Context(), date(2026, 12, 28))
	if days != nil || refs != nil {
		t.Errorf("days = %v, filings = %v", days, refs)
	}
	for _, err := range []error{daysErr, refsErr} {
		var status *edgar.StatusError
		if !errors.As(err, &status) || status.Code != http.StatusBadGateway || errors.Is(err, ErrNotReady) {
			t.Errorf("error = %v, want status 502", err)
		}
	}
}

func TestDaysRefusesAnotherAnswer(t *testing.T) {
	for name, page := range map[string]string{
		"a page":    "<html>Maintenance</html>",
		"no list":   "{}",
		"too large": strings.Repeat(" ", maxIndex) + `{"directory":{"item":[]}}`,
	} {
		d := daily(t, &archive{pages: map[string]string{folder2026: page}})
		if got, err := d.Days(t.Context(), date(2026, 12, 23), date(2026, 12, 31)); err == nil || errors.Is(err, ErrNotReady) {
			t.Errorf("%s: days = %v, error %v", name, got, err)
		}
	}
	gone := daily(t, http.NotFoundHandler())
	if got, err := gone.Days(t.Context(), date(2026, 12, 23), date(2026, 12, 31)); err == nil || errors.Is(err, ErrNotReady) {
		t.Errorf("404: days = %v, error %v", got, err)
	}
}

// TestRefHidesItsPath: a path can hold the number of an owner.
func TestRefHidesItsPath(t *testing.T) {
	ref := Ref{"9000000001-26-000001", "edgar/data/9000000006/9000000001-26-000001.txt"}
	for _, format := range []string{"%v", "%+v", "%s"} {
		if got := fmt.Sprintf(format, ref); got != ref.Accession {
			t.Errorf("%s prints %q", format, got)
		}
	}
	for name, value := range map[string]any{
		"alone":      ref,
		"pointer":    &ref,
		"list":       []Ref{ref},
		"struct":     struct{ Ref Ref }{ref},
		"in a value": map[string][]Ref{"refs": {ref}},
		"key":        map[Ref]int{ref: 1},
	} {
		var asJSON, asText strings.Builder
		slog.New(slog.NewJSONHandler(&asJSON, nil)).Info("filing", "ref", value)
		slog.New(slog.NewTextHandler(&asText, nil)).Info("filing", "ref", value)
		for how, got := range map[string]string{
			"JSON log": asJSON.String(),
			"text log": asText.String(),
			"%#v":      fmt.Sprintf("%#v", value),
		} {
			if strings.Contains(got, "9000000006") || !strings.Contains(got, ref.Accession) {
				t.Errorf("%s, %s: %s", name, how, got)
			}
		}
	}
}

// TestAccessionsOnce reads lines like those of the SEC's index of 28 December
// 2026. The companies are real. The people, all accession numbers and which
// company filed a Form 5 are made up.
func TestAccessionsOnce(t *testing.T) {
	got, err := daily(t, &archive{}).Accessions(t.Context(), date(2026, 12, 28))
	if err != nil {
		t.Fatal(err)
	}
	want := []Ref{
		{"9000000001-26-000102", "edgar/data/1401040/9000000001-26-000102.txt"},
		{"9000000001-26-000103", "edgar/data/1227654/9000000001-26-000103.txt"},
		{"9000000001-26-000104", "edgar/data/1482541/9000000001-26-000104.txt"},
		{"9000000001-26-000105", "edgar/data/1849056/9000000001-26-000105.txt"},
		{"9000000001-26-000106", "edgar/data/9000000006/9000000001-26-000106.txt"},
	}
	if !slices.Equal(got, want) {
		// A Ref prints without its path.
		for _, ref := range got {
			t.Logf("%s at %s", ref, ref.Path)
		}
		t.Fatalf("filings = %v, want %v", got, want)
	}
}

func TestAccessionsNotReady(t *testing.T) {
	if got, err := daily(t, &archive{}).Accessions(t.Context(), date(2026, 12, 31)); !errors.Is(err, ErrNotReady) || got != nil {
		t.Fatalf("filings = %v, error %v", got, err)
	}
}

func TestAccessionsRefusesAnotherAnswer(t *testing.T) {
	const top = "Form Type   Company Name\n--------------------\n"
	for name, page := range map[string]string{
		"a page":    "<html>Maintenance</html>",
		"empty":     "",
		"bad path":  top + "4    Example Alice    9000000001  20261228    edgar/data/../9000000001-26-000001.txt\n",
		"cut line":  top + "4    Example Alice    90000\n",
		"too large": top + strings.Repeat("\n", maxIndex),
	} {
		got, err := daily(t, &archive{pages: map[string]string{day28: page}}).Accessions(t.Context(), date(2026, 12, 28))
		if err == nil || errors.Is(err, ErrNotReady) || strings.Contains(err.Error(), "Alice") {
			t.Errorf("%s: filings = %v, error %v", name, got, err)
		}
	}
	// A day without insider filings is no error.
	d := daily(t, &archive{pages: map[string]string{day28: top + "10-K    Example Co    1  20261228    edgar/data/1/9000000001-26-000001.txt\n"}})
	if got, err := d.Accessions(t.Context(), date(2026, 12, 28)); err != nil || len(got) != 0 {
		t.Errorf("filings = %v, error %v", got, err)
	}
}
