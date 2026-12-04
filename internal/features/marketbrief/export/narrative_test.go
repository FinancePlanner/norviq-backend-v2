package export

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// legacyRenderHashes are the sha256 of the PDFs of the pre-narrative fixtures,
// captured before the narrative layout was written. PDF bytes are
// deterministic (TestReportPDFBytes renders twice and compares), so a brief
// without a narrative must still render to exactly these bytes.
//
// Three fixtures (many, rich-en, rich-pt-PT) render architecture-dependent
// bytes (float rounding at a 2-decimal coordinate boundary), so they are
// pinned per runtime.GOARCH in legacyArchRenderHashes. Both sets were
// reproduced from the pre-narrative renderer (commit 23f2c37) on each
// architecture. Production builds linux/amd64. An architecture with no pin
// fails the test; it never accepts another architecture's hash.
var legacyRenderHashes = map[string]string{
	"en":             "5de526a9425ccf86d9c9ffd1bc6a9ea56d3b06985aafd9b0af5b73765d74eb41",
	"pt-PT":          "155c856782518df5f6ac88cef9693095beb7c9abc4af306d2c407be31c61b775",
	"legacy":         "e92376265e8c144591dc063c984fc38fe59df1e8c201ae98686cefb10548cdfe",
	"open-en":        "980053418c5bd97ce717ee44f4866c740d72147da73188cc1ec835422c1d50c6",
	"worst":          "1a6d9fb55d965b327a1570286f131653e9c2e60f586c07b113984b7d7af47120",
	"full":           "d02716c2615fb3b8c536879b96f1655995054b0221992ecee70992e0c41d1abd",
	"snapshot-en":    "e76d454b38559a617b1d8a81ee95b5381c17b7bccccb96aed89e77fcd2248a9d",
	"snapshot-pt-PT": "9bdddfa432901a74f125e551ece1f2bec7c265f3f5266845c87432ff4befdb23",
}

var legacyArchRenderHashes = map[string]map[string]string{
	"arm64": {
		"many":       "1f32562c94259d820c641318952bec88a5b66792042037bf8a50fc2e6c776e84",
		"rich-en":    "079a9ec98de9372b4bfce6961f382ae858a329979cf4c004a9f1a7fd94ffbce4",
		"rich-pt-PT": "6ec2e0909022e0fa489ac3df01b465764e2986bc902f04643f12c59fc4708b03",
	},
	"amd64": {
		"many":       "efef9cad42a9f264828c87774628c63cc700592c88535920cb8fc5273bd69c7e",
		"rich-en":    "b3aca72779d443b465e5fd5582d223d3306d4f07fbb8ba88ce2be15127c7f585",
		"rich-pt-PT": "12d460a98ac66ae871a37718620295ff88feb299fd9002bbdfbeeaaa6dd4f93d",
	},
}

// legacyPin returns the pinned hash of a fixture for the running architecture.
func legacyPin(name string) (string, bool) {
	if h, ok := legacyRenderHashes[name]; ok {
		return h, true
	}
	h, ok := legacyArchRenderHashes[runtime.GOARCH][name]
	return h, ok
}

func TestReportLegacyRenderUnchanged(t *testing.T) {
	docs := map[string]Doc{
		"en": fixtureDoc("en"), "pt-PT": fixtureDoc("pt-PT"), "legacy": legacyDoc(),
		"open-en": openDoc(), "many": manyStoriesDoc(), "rich-en": richReportDoc("en"), "rich-pt-PT": richReportDoc("pt-PT"),
		"worst": worstCaseDoc(), "full": fullCoverDoc(), "snapshot-en": snapshotDoc("en"), "snapshot-pt-PT": snapshotDoc("pt-PT"),
	}
	if want := len(legacyRenderHashes) + len(legacyArchRenderHashes[runtime.GOARCH]); len(docs) != want {
		t.Fatalf("%d docs, %d hashes for GOARCH=%s", len(docs), want, runtime.GOARCH)
	}
	for name, d := range docs {
		t.Run(name, func(t *testing.T) {
			want, ok := legacyPin(name)
			if !ok {
				t.Fatalf("no legacy render pin for fixture %q on GOARCH=%s", name, runtime.GOARCH)
			}
			b, _, err := Render(FormatPDF, d)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != want {
				t.Errorf("PDF of %s changed: sha256 %s, want %s", name, got, want)
			}
		})
	}
}

// narrativeDoc is the 20 November close with a structured narrative, a watch
// list and two catalysts.
func narrativeDoc(lang string) Doc {
	d := fixtureDoc(lang)
	d.Lead, d.Stories = nil, nil
	if lang == "pt-PT" {
		d.Narrative = &DocNarrative{
			Regime: "Aversão ao risco, com a tecnologia a liderar as perdas.",
			Read:   "A queda da tecnologia arrastou os índices, e os juros mais altos pesaram nas avaliações.",
			Watch:  []string{"Se o rendimento a 10 anos ficar acima de 5%, a pressão sobre a tecnologia mantém-se."},
			Items: []DocNarrativeItem{
				{Category: "Ações", Headline: "A Nvidia cai 13,65%", Summary: "A maior queda diária em dois anos.", Why: "pesa nos índices", Kind: "story", Tickers: []string{"NVDA"}, SourceHost: "reuters.com"},
				{Headline: "Sem categoria", Summary: "Texto.", Kind: "story"},
			},
		}
		d.Catalysts = []DocCatalyst{
			{Time: "09:30 Pequim", Title: "IPC da China", Date: "seg., 23 nov."},
			{Time: "14:15 CET", Title: "Decisão de taxas do BCE", Date: "seg., 23 nov."},
			{Title: "Resultados de WMT", Note: "Antes da abertura", Date: "seg., 23 nov."},
		}
		return d
	}
	d.Narrative = &DocNarrative{
		Regime: "Risk-off, with technology leading the losses.",
		Read:   "The tech selloff dragged the indices, and higher yields weighed on valuations.",
		Watch:  []string{"If the 10-year yield holds above 5%, the pressure on technology persists."},
		Items: []DocNarrativeItem{
			{Category: "Equities", Headline: "Nvidia falls 13.65%", Summary: "Its steepest one-day drop in two years.", Why: "it weighs on the indices", Kind: "story", Tickers: []string{"NVDA"}, SourceHost: "reuters.com"},
			{Headline: "No category", Summary: "Text.", Kind: "story"},
		},
	}
	d.Catalysts = []DocCatalyst{
		{Time: "09:30 Beijing", Title: "China CPI", Date: "Mon 23 Nov"},
		{Time: "14:15 CET", Title: "ECB rate decision", Date: "Mon 23 Nov"},
		{Title: "WMT earnings", Note: "Before the open", Date: "Mon 23 Nov"},
		{Title: "Bank of Japan rate decision", Note: "Time not fixed", Date: "Mon 23 Nov"},
	}
	return d
}

func TestReportNarrativeLabels(t *testing.T) {
	out := os.Getenv("MARKET_BRIEF_EXPORT_OUT")
	type want struct{ plain, tracked []string }
	// Tracked labels are drawn uppercase, a glyph at a time and without
	// spaces.
	for lang, want := range map[string]want{
		"en": {
			[]string{
				"Why it matters: it weighs on the indices", "ECB rate decision", "14:15 CET", "Before the open", "Time not fixed", "Nvidia falls 13.65%",
				"Source: reuters.com", "Mon 23 Nov", "09:30 Beijing",
			},
			[]string{"Analysis · AI-generated", "Norviq read", "What to watch", "Catalysts", "Equities"},
		},
		"pt-PT": {
			[]string{
				"Porque importa: pesa nos índices", "Decisão de taxas do BCE", "14:15 CET", "Antes da abertura", "A Nvidia cai 13,65%",
				"Fonte: reuters.com", "seg., 23 nov.", "09:30 Pequim",
			},
			[]string{"Análise · gerada por IA", "Leitura Norviq", "A acompanhar", "Agenda", "Ações"},
		},
	} {
		t.Run(lang, func(t *testing.T) {
			d := narrativeDoc(lang)
			rec, _ := recordReport(d)
			shown := textStrings(textOps(rec))
			for _, w := range want.plain {
				if !shownContains(shown, w) {
					t.Errorf("report does not show %q", w)
				}
			}
			glyphs := strings.Join(shown, "")
			for _, w := range want.tracked {
				if sq := strings.ToUpper(strings.ReplaceAll(w, " ", "")); !strings.Contains(glyphs, sq) {
					t.Errorf("report does not show the label %q", w)
				}
			}
			for _, gone := range []string{"Lead story", "Destaque"} {
				if shownContains(shown, gone) {
					t.Errorf("narrative report still shows %q", gone)
				}
			}
			b, _, err := Render(FormatPDF, d)
			if err != nil {
				t.Fatal(err)
			}
			if got := ReportPages(d); got != len(pdfPage.FindAll(b, -1)) {
				t.Errorf("ReportPages = %d, PDF has %d", got, len(pdfPage.FindAll(b, -1)))
			}
			if out != "" {
				if err := os.WriteFile(filepath.Join(out, "report-narrative-"+lang+".pdf"), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// A long read, a watch list and ten items flow over pages with no item split
// and no line below the footer or on top of another.
func TestReportNarrativeLongRead(t *testing.T) {
	d := narrativeDoc("en")
	d.Narrative.Read = strings.TrimSpace(strings.Repeat("rd ", 233)) // 700 characters
	d.Narrative.Watch = []string{"w01 " + strings.Repeat("watch ", 20), "w02 " + strings.Repeat("watch ", 20), "w03 " + strings.Repeat("watch ", 20)}
	d.Narrative.Items = nil
	for k := 1; k <= 10; k++ {
		tag := fmt.Sprintf("n%02d", k)
		d.Narrative.Items = append(d.Narrative.Items, DocNarrativeItem{
			Category: "Equities", Headline: tag + " headline", Kind: "story", Tickers: []string{strings.ToUpper(tag)},
			Summary: strings.TrimSpace(strings.Repeat(tag+" summary ", 24)),
			Why:     tag + " " + strings.Repeat("because ", 12),
		})
	}
	rec := pdfMetricsSurface{&RecordingSurface{W: testA4W, H: testA4H}, NewPDFSurface()}
	n := DrawReport(rec, d)
	if want := ReportPages(d); n != want {
		t.Errorf("drew %d pages, ReportPages says %d", n, want)
	}
	tag := regexp.MustCompile(`\b[nNwW]\d\d\b`)
	pages := map[string]map[int]bool{}
	baselines := map[int][]float64{}
	for _, op := range textOps(rec.RecordingSurface) {
		if op.Y+op.Size/4 > testA4H-reportFootH && op.Y != testA4H-footBaseUp {
			t.Errorf("%q at y %.1f is below the footer's top", op.Text, op.Y)
		}
		m := tag.FindString(op.Text)
		if m == "" {
			continue
		}
		m = strings.ToLower(m)
		if pages[m] == nil {
			pages[m] = map[int]bool{}
		}
		pages[m][op.Page] = true
		baselines[op.Page] = append(baselines[op.Page], op.Y)
	}
	if len(pages) != 13 {
		t.Fatalf("found %d tagged blocks, want 10 items and 3 watch lines", len(pages))
	}
	for k, ps := range pages {
		if k[0] == 'n' && len(ps) != 1 {
			t.Errorf("item %s is split across pages %v", k, ps)
		}
	}
	for p, ys := range baselines {
		for i := range ys {
			for j := i + 1; j < len(ys); j++ {
				if dy := ys[i] - ys[j]; dy != 0 && dy > -4 && dy < 4 {
					t.Errorf("page %d: baselines %.1f and %.1f overlap", p+1, ys[i], ys[j])
				}
			}
		}
	}
	if n < 3 {
		t.Errorf("premise: the long narrative fits %d pages", n)
	}
	if !shownContains(textStrings(textOps(rec.RecordingSurface)), "rd rd") {
		t.Error("the read was not drawn")
	}
}

// The catalysts' date heads the table when every row shares it; rows of
// different dates each carry their own instead.
func TestReportCatalystsDate(t *testing.T) {
	d := narrativeDoc("en")
	rec, _ := recordReport(d)
	shown := textStrings(textOps(rec))
	n := 0
	for _, s := range shown {
		n += strings.Count(s, "Mon 23 Nov")
	}
	if n != 1 {
		t.Errorf("the shared date is drawn %d times, want once in the heading", n)
	}
	d.Catalysts[1].Date = "Tue 24 Nov"
	rec, _ = recordReport(d)
	shown = textStrings(textOps(rec))
	for _, w := range []string{"Mon 23 Nov · China CPI", "Tue 24 Nov · ECB rate decision", "Mon 23 Nov · WMT earnings"} {
		if !shownContains(shown, w) {
			t.Errorf("mixed dates: report does not show %q", w)
		}
	}
}

// "Why it matters" is analysis: the developments heading carries the
// analysis label even when there is no regime, read or watch to carry it.
func TestReportNarrativeWhyCarriesAnalysisLabel(t *testing.T) {
	for lang, label := range map[string]string{"en": "Analysis · AI-generated", "pt-PT": "Análise · gerada por IA"} {
		t.Run(lang, func(t *testing.T) {
			d := narrativeDoc(lang)
			d.Narrative.Regime, d.Narrative.Read, d.Narrative.Watch = "", "", nil
			rec, _ := recordReport(d)
			if !shownContains(textStrings(textOps(rec)), label) {
				t.Errorf("no %q on a narrative whose only analysis is a why", label)
			}
			d.Narrative.Items[0].Why = ""
			rec, _ = recordReport(d)
			if shownContains(textStrings(textOps(rec)), label) {
				t.Errorf("%q without any analysis", label)
			}
		})
	}
}

// A pt-PT regime at its 200-character limit fits without an ellipsis.
func TestReportRegimeFitsPtLimit(t *testing.T) {
	d := narrativeDoc("pt-PT")
	d.Narrative.Regime = "Aversão ao risco generalizada, com a tecnologia a liderar as perdas, os juros a subir em toda a curva, o dólar mais forte e o petróleo a recuar perante receios de procura mais fraca."
	for len([]rune(d.Narrative.Regime)) < 200 {
		d.Narrative.Regime = strings.TrimSuffix(d.Narrative.Regime, ".") + " já."
	}
	d.Narrative.Regime = string([]rune(d.Narrative.Regime)[:199]) + "."
	if n := len([]rune(d.Narrative.Regime)); n != 200 {
		t.Fatalf("premise: regime is %d characters", n)
	}
	rec := pdfMetricsSurface{&RecordingSurface{W: testA4W, H: testA4H}, NewPDFSurface()}
	DrawReport(rec, d)
	var regime []string
	for _, op := range textOps(rec.RecordingSurface) {
		if op.Size == regimeSize && op.Font == SerifSemiBold {
			regime = append(regime, op.Text)
		}
	}
	got := strings.Join(regime, " ")
	if strings.Contains(got, "…") || got != d.Narrative.Regime {
		t.Fatalf("regime drawn as %q (%d lines)", got, len(regime))
	}
}

func moversFixture() *DocMovers {
	return &DocMovers{
		Gainers: []DocMover{
			{Symbol: "NVDA", Name: "NVIDIA", Price: "182.40", Change: "+4.12%", Catalyst: "Nvidia jumps on demand", SourceNo: 1},
			{Symbol: "AMD", Name: "AMD", Price: "99.00", Change: "+3.00%", Catalyst: "Chip rally"},
		},
		Losers: []DocMover{{Symbol: "INTC", Name: "Intel", Price: "20.50", Change: "−6.20%"}},
	}
}

func TestReportMoversSection(t *testing.T) {
	// Headings are tracked: uppercase, a glyph at a time, without spaces.
	type want struct{ plain, tracked []string }
	for lang, want := range map[string]want{
		"en":    {[]string{"catalyst unconfirmed", "NVDA", "182.40", "+4.12%", "Nvidia jumps on demand [1]"}, []string{"Large-cap movers", "Gainers", "Losers"}},
		"pt-PT": {[]string{"catalisador por confirmar", "Nvidia jumps on demand [1]"}, []string{"Maiores variações (grandes empresas)", "Em alta", "Em queda"}},
	} {
		d := narrativeDoc(lang)
		d.Movers = moversFixture()
		rec := pdfMetricsSurface{&RecordingSurface{W: testA4W, H: testA4H}, NewPDFSurface()}
		n := DrawReport(rec, d)
		if want := ReportPages(d); n != want {
			t.Errorf("%s: drew %d pages, ReportPages says %d", lang, n, want)
		}
		shown := textStrings(textOps(rec.RecordingSurface))
		for _, w := range want.plain {
			if !shownContains(shown, w) {
				t.Errorf("%s: PDF lacks %q", lang, w)
			}
		}
		glyphs := strings.Join(shown, "")
		for _, w := range want.tracked {
			if !strings.Contains(glyphs, strings.ReplaceAll(strings.ToUpper(w), " ", "")) {
				t.Errorf("%s: PDF lacks heading %q", lang, w)
			}
		}
	}
	// Absent movers draw nothing.
	d := narrativeDoc("en")
	rec := pdfMetricsSurface{&RecordingSurface{W: testA4W, H: testA4H}, NewPDFSurface()}
	DrawReport(rec, d)
	if strings.Contains(strings.Join(textStrings(textOps(rec.RecordingSurface)), ""), "LARGE-CAPMOVERS") {
		t.Error("movers heading drawn without movers")
	}
}

// A long headline is cut before its source marker, never through it.
func TestReportMoverKeepsSourceMarker(t *testing.T) {
	d := narrativeDoc("en")
	d.Movers = moversFixture()
	d.Movers.Gainers[0].Catalyst = strings.Repeat("A very long catalyst headline ", 6)
	rec, _ := recordReport(d)
	found := false
	for _, op := range textOps(rec) {
		if strings.HasPrefix(op.Text, "A very long") {
			found = true
			if !strings.HasSuffix(op.Text, "\u2026 [1]") {
				t.Errorf("drawn %q does not end in an ellipsis and [1]", op.Text)
			}
		}
	}
	if !found {
		t.Fatal("catalyst not drawn")
	}
}

// The Losers label sits clear of the last gainer row.
func TestReportMoversSideSpacing(t *testing.T) {
	d := narrativeDoc("en")
	d.Narrative.Items, d.Narrative.Watch, d.Catalysts = nil, nil, nil
	d.Movers = moversFixture()
	rec, _ := recordReport(d)
	var lastRow, losers *Op
	ops := textOps(rec)
	for i := range ops {
		if ops[i].Text == "AMD" && ops[i].Font == SansSemiBold {
			lastRow = &ops[i]
		}
	}
	if lastRow == nil {
		t.Fatal("last gainer row not drawn")
	}
	for i := range ops {
		op := &ops[i]
		if op.Text == "L" && op.Font == SansSemiBold && op.Size == labelSize && op.Page == lastRow.Page && op.Y > lastRow.Y {
			losers = op
			break
		}
	}
	if losers == nil {
		t.Fatal("Losers label not found below the last gainer row on its page")
	}
	// With no gap the baselines are 12 apart (half a row); the Gainers label
	// sits afterRule (14) below its heading's rule, so Losers needs 12+14.
	if gap := losers.Y - lastRow.Y; gap < 12+afterRule {
		t.Errorf("Losers label baseline only %.1f below the last gainer row", gap)
	}
}

// The movers heading is a contents entry of the cover, drawn plain (the
// section heading itself is tracked uppercase); no movers, no entry.
func TestReportContentsListsMovers(t *testing.T) {
	for lang, name := range map[string]string{"en": "Large-cap movers", "pt-PT": "Maiores varia"} {
		// pt-PT is cut to its column on the cover, so it is matched by prefix.
		d := narrativeDoc(lang)
		rec := pdfMetricsSurface{&RecordingSurface{W: testA4W, H: testA4H}, NewPDFSurface()}
		DrawReport(rec, d)
		if shownContains(textStrings(textOps(rec.RecordingSurface)), name) {
			t.Errorf("%s: contents list movers without movers", lang)
		}
		d.Movers = moversFixture()
		rec = pdfMetricsSurface{&RecordingSurface{W: testA4W, H: testA4H}, NewPDFSurface()}
		DrawReport(rec, d)
		if !shownContains(textStrings(textOps(rec.RecordingSurface)), name) {
			t.Errorf("%s: contents lack %q", lang, name)
		}
	}
}

// moversRenderHashes are the sha256 of the Close PDF with movers (the
// narrative fixture plus moversFixture), the golden the legacy hashes cannot
// be: those predate movers and must never move.
var moversRenderHashes = map[string]string{
	"movers-en":    "012d9424ab9453c3348c0520a523d13fb0eaef3a69c04a4faa4858b47f442ed2",
	"movers-pt-PT": "49e892532a583073ee2ff8d392cbad67961f508e88c6cf45e27e0bafe46c9cfc",
}

func TestReportMoversRenderPinned(t *testing.T) {
	for name, lang := range map[string]string{"movers-en": "en", "movers-pt-PT": "pt-PT"} {
		t.Run(name, func(t *testing.T) {
			d := narrativeDoc(lang)
			d.Movers = moversFixture()
			b, _, err := Render(FormatPDF, d)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != moversRenderHashes[name] {
				t.Errorf("PDF of %s changed: sha256 %s, want %s", name, got, moversRenderHashes[name])
			}
		})
	}
}
