package insiders

import (
	"os"
	"slices"
	"testing"
)

func TestLinksFindsBothFolders(t *testing.T) {
	// Part of the SEC's download page.
	page, err := os.ReadFile("testdata/page.html")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Links(page)
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{
		{URL: "https://www.sec.gov/files/structureddata/data/insider-transactions-data-sets/2026q1_form345.zip", Year: 2026, Quarter: 1},
		{URL: "https://www.sec.gov/files/datastandardsinnovation/data/insider-transactions-data-sets/2026q2_form345.zip", Year: 2026, Quarter: 2},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("links = %+v, want %+v", got, want)
	}
}

func TestLinksListsAQuarterOnceOnTheSECsHost(t *testing.T) {
	const dir = "/files/structureddata/data/insider-transactions-data-sets/"
	page := []byte(`<a href="` + dir + `2026q1_form345.zip">one</a>
		<a href='https://www.sec.gov/files/datastandardsinnovation/2026q1_form345.zip'>again</a>
		<a href="https://evil.example` + dir + `2026q2_form345.zip">other host</a>
		<a href="//evil.example` + dir + `2026q3_form345.zip">other host</a>
		<a href="` + dir + `2025q4_form345.zip">older</a>
		<a href="/files/2026q5_form345.zip">no such quarter</a>
		<a href="/files/readme_form345.zip">no quarter</a>`)

	got, err := Links(page)
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{
		{URL: "https://www.sec.gov" + dir + "2025q4_form345.zip", Year: 2025, Quarter: 4},
		{URL: "https://www.sec.gov" + dir + "2026q1_form345.zip", Year: 2026, Quarter: 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("links = %+v, want %+v", got, want)
	}
}

func TestLinksWithoutAnyIsAnError(t *testing.T) {
	if got, err := Links([]byte(`<a href="/about">About</a>`)); err == nil {
		t.Fatalf("links = %v, want an error", got)
	}
}
