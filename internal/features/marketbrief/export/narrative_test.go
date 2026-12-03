package export

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// legacyRenderHashes are the sha256 of the PDFs of the pre-narrative fixtures,
// captured before the narrative layout was written. PDF bytes are
// deterministic (TestReportPDFBytes renders twice and compares), so a brief
// without a narrative must still render to exactly these bytes.
var legacyRenderHashes = map[string]string{
	"en":             "5de526a9425ccf86d9c9ffd1bc6a9ea56d3b06985aafd9b0af5b73765d74eb41",
	"pt-PT":          "155c856782518df5f6ac88cef9693095beb7c9abc4af306d2c407be31c61b775",
	"legacy":         "e92376265e8c144591dc063c984fc38fe59df1e8c201ae98686cefb10548cdfe",
	"open-en":        "980053418c5bd97ce717ee44f4866c740d72147da73188cc1ec835422c1d50c6",
	"many":           "1f32562c94259d820c641318952bec88a5b66792042037bf8a50fc2e6c776e84",
	"rich-en":        "079a9ec98de9372b4bfce6961f382ae858a329979cf4c004a9f1a7fd94ffbce4",
	"rich-pt-PT":     "6ec2e0909022e0fa489ac3df01b465764e2986bc902f04643f12c59fc4708b03",
	"worst":          "1a6d9fb55d965b327a1570286f131653e9c2e60f586c07b113984b7d7af47120",
	"full":           "d02716c2615fb3b8c536879b96f1655995054b0221992ecee70992e0c41d1abd",
	"snapshot-en":    "e76d454b38559a617b1d8a81ee95b5381c17b7bccccb96aed89e77fcd2248a9d",
	"snapshot-pt-PT": "9bdddfa432901a74f125e551ece1f2bec7c265f3f5266845c87432ff4befdb23",
}

func TestReportLegacyRenderUnchanged(t *testing.T) {
	docs := map[string]Doc{
		"en": fixtureDoc("en"), "pt-PT": fixtureDoc("pt-PT"), "legacy": legacyDoc(),
		"open-en": openDoc(), "many": manyStoriesDoc(), "rich-en": richReportDoc("en"), "rich-pt-PT": richReportDoc("pt-PT"),
		"worst": worstCaseDoc(), "full": fullCoverDoc(), "snapshot-en": snapshotDoc("en"), "snapshot-pt-PT": snapshotDoc("pt-PT"),
	}
	if len(docs) != len(legacyRenderHashes) {
		t.Fatalf("%d docs, %d hashes", len(docs), len(legacyRenderHashes))
	}
	for name, d := range docs {
		t.Run(name, func(t *testing.T) {
			b, _, err := Render(FormatPDF, d)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != legacyRenderHashes[name] {
				t.Errorf("PDF of %s changed: sha256 %s, want %s", name, got, legacyRenderHashes[name])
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
				{Category: "Ações", Headline: "A Nvidia cai 13,65%", Summary: "A maior queda diária em dois anos.", Why: "pesa nos índices", Kind: "story", Tickers: []string{"NVDA"}},
				{Headline: "Sem categoria", Summary: "Texto.", Kind: "story"},
			},
		}
		d.Catalysts = []DocCatalyst{
			{Time: "14:15 CET", Title: "Decisão de taxas do BCE"},
			{Title: "Resultados de WMT", Note: "Antes da abertura"},
		}
		return d
	}
	d.Narrative = &DocNarrative{
		Regime: "Risk-off, with technology leading the losses.",
		Read:   "The tech selloff dragged the indices, and higher yields weighed on valuations.",
		Watch:  []string{"If the 10-year yield holds above 5%, the pressure on technology persists."},
		Items: []DocNarrativeItem{
			{Category: "Equities", Headline: "Nvidia falls 13.65%", Summary: "Its steepest one-day drop in two years.", Why: "it weighs on the indices", Kind: "story", Tickers: []string{"NVDA"}},
			{Headline: "No category", Summary: "Text.", Kind: "story"},
		},
	}
	d.Catalysts = []DocCatalyst{
		{Time: "14:15 CET", Title: "ECB rate decision"},
		{Title: "WMT earnings", Note: "Before the open"},
		{Title: "Bank of Japan rate decision", Note: "Time not fixed"},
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
			[]string{"Why it matters: it weighs on the indices", "ECB rate decision", "14:15 CET", "Before the open", "Time not fixed", "Nvidia falls 13.65%"},
			[]string{"Analysis · AI-generated", "Norviq read", "What to watch", "Catalysts", "Equities"},
		},
		"pt-PT": {
			[]string{"Porque importa: pesa nos índices", "Decisão de taxas do BCE", "14:15 CET", "Antes da abertura", "A Nvidia cai 13,65%"},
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
