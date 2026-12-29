package thirteenf

import (
	"slices"
	"testing"
	"time"
)

func TestLinks(t *testing.T) {
	const (
		newDir = "/files/datastandardsinnovation/data/form-13f-data-sets/"
		oldDir = "/files/structureddata/data/form-13f-data-sets/"
	)
	page := []byte(`<a href="` + oldDir + `01mar2026-31may2026_form13f.zip">spring</a>
		<a href='https://www.sec.gov` + newDir + `01sep2026-30nov2026_form13f.zip'>autumn</a>
		<a href="https://evil.example` + newDir + `01dec2026-28feb2027_form13f.zip">other host</a>
		<a href="//evil.example` + newDir + `01dec2026-28feb2027_form13f.zip">other host</a>
		<a href="/files/readme_form13f.zip">no window</a>
		<a href="` + oldDir + `01mar2026-31may2026_form13f.zip">again</a>`)

	got, err := Links(page)
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{
		{Name: "01sep2026-30nov2026_form13f.zip", URL: "https://www.sec.gov" + newDir + "01sep2026-30nov2026_form13f.zip"},
		{Name: "01mar2026-31may2026_form13f.zip", URL: "https://www.sec.gov" + oldDir + "01mar2026-31may2026_form13f.zip"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("links = %+v, want %+v", got, want)
	}
}

func TestLinksListsAFileOnce(t *testing.T) {
	const name = "01sep2026-30nov2026_form13f.zip"
	first := "/files/structureddata/data/form-13f-data-sets/" + name
	page := []byte(`<a href="` + first + `">one</a>
		<a href="/files/datastandardsinnovation/data/form-13f-data-sets/` + name + `">two</a>`)

	got, err := Links(page)
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{{Name: name, URL: "https://www.sec.gov" + first}}
	if !slices.Equal(got, want) {
		t.Fatalf("links = %+v, want %+v", got, want)
	}
}

func TestLinksWithoutAnyIsAnError(t *testing.T) {
	if got, err := Links([]byte(`<a href="/about">About</a>`)); err == nil {
		t.Fatalf("links = %v, want an error", got)
	}
}

func TestPeriod(t *testing.T) {
	for name, want := range map[string]time.Time{
		"01dec2025-28feb2026_form13f.zip": date(2025, 12, 31),
		"01mar2026-31may2026_form13f.zip": date(2026, 3, 31),
		"01jun2026-31aug2026_form13f.zip": date(2026, 6, 30),
		"01sep2026-30nov2026_form13f.zip": date(2026, 9, 30),
		"notes.zip":                       {},
	} {
		if got := Period(Link{Name: name}); !got.Equal(want) {
			t.Errorf("Period(%s) = %v, want %v", name, got, want)
		}
	}
}
