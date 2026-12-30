package export

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func testLogo(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range w * h {
		img.Set(i%w, i/w, color.RGBA{A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// sampleComparison compares n companies; the last one has the worst of every row.
func sampleComparison(n int) MarketImage {
	names := []string{"NVIDIA Corporation", strings.Repeat("International ", 6) + "Holdings", "Rivian"}
	b := &ComparisonBody{}
	row := func(label, detail string, texts ...string) ComparisonRow {
		r := ComparisonRow{Label: label, Detail: detail}
		for i, s := range texts[:n] {
			c := ComparisonCell{Text: s}
			switch i {
			case 0:
				c.Tone = ToneBest
			case n - 1:
				c.Tone = ToneWorst
			}
			r.Cells = append(r.Cells, c)
		}
		return r
	}
	for i := range n {
		b.Companies = append(b.Companies, ComparisonCompany{
			Symbol: []string{"NVDA", "LONGER.B", "RIVN"}[i], Name: names[i], Initial: names[i][:1], Value: "$3.41T", ValueLabel: "Market value",
		})
	}
	b.Groups = []ComparisonGroup{
		{Title: "Last 12 months", Details: []string{"to 25 Oct 2026", "to 30 Sep 2026", "to 30 Sep 2026"}[:n], Rows: []ComparisonRow{
			row("Revenue", "", "$361.81B", "$1,234.56B", "$6.48B"),
			row("Net income", "Profit after all costs", "$226.26B", "−$1,120.90B", "−$2.97B"),
			row("Operating profit", "", "$239.09B", "–", "−$3.43B"),
		}},
		{Title: "Valuation", Rows: []ComparisonRow{
			row("Forward P/E", "Analyst estimates", "14.5×", "358.9×", "1,358.9×"),
			row("Price to sales", "", "9.4×", "59.8×", "2.9×"),
		}},
	}
	return MarketImage{Edition: "US stocks", Date: "Close of 29 December 2026", Title: "NVDA vs RIVN", Note: "Not financial advice.", URL: "https://norviq.org", Comparison: b}
}

func TestComparisonPrintsEveryFigureInsideTheCanvas(t *testing.T) {
	for _, n := range []int{2, 3} {
		r, all := texts(sampleComparison(n))
		for _, want := range []string{"NVDA", "NVIDIA", "$3.41T", "Market value", "Last 12 months", "to 25 Oct 2026", "Revenue", "$361.81B", "Forward P/E", "Analyst estimates", "14.5×", "Price to sales", "Not financial advice."} {
			if !strings.Contains(all, want) {
				t.Errorf("%d companies: %q is missing", n, want)
			}
		}
		for _, op := range r.Ops {
			if op.Kind != "text" {
				continue
			}
			w := r.Measure(op.Font, op.Size, op.Text)
			x := alignedX(op.X, w, Align(op.W))
			if x < margin-1 || x+w > socialW-margin+1 || op.Y < 0 || op.Y > socialH-60 {
				t.Errorf("%d companies: %q leaves the canvas: x %.0f to %.0f, y %.0f", n, op.Text, x, x+w, op.Y)
			}
		}
	}
}

// The columns' texts never run into each other, however long.
func TestComparisonColumnsStayApart(t *testing.T) {
	r, _ := texts(sampleComparison(3))
	type span struct {
		x0, x1 float64
		text   string
	}
	lines := map[float64][]span{}
	for _, op := range r.Ops {
		if op.Kind == "text" {
			w := r.Measure(op.Font, op.Size, op.Text)
			x := alignedX(op.X, w, Align(op.W))
			lines[op.Y] = append(lines[op.Y], span{x, x + w, op.Text})
		}
	}
	for y, spans := range lines {
		for i, a := range spans {
			for _, b := range spans[:i] {
				if min(a.x1, b.x1)-max(a.x0, b.x0) > 0.5 {
					t.Errorf("at %.0f %q overlaps %q", y, a.text, b.text)
				}
			}
		}
	}
}

// Color alone must not say which value is better: the best has a tick in its
// box, the worst a box, the rest neither.
func TestComparisonTonesDifferInShape(t *testing.T) {
	r, _ := texts(sampleComparison(3))
	ticks, best, worst := 0, 0, 0
	for _, op := range r.Ops {
		switch {
		case op.Kind == "polyline" && op.Color == comparisonBestInk:
			ticks++
		case op.Kind == "rect" && op.Color == comparisonBestFill:
			best++
		case op.Kind == "rect" && op.Color == comparisonWorstFill:
			worst++
		}
	}
	if ticks != 5 || best != 5 || worst != 5 {
		t.Errorf("%d ticks, %d best and %d worst boxes, want 5 of each", ticks, best, worst)
	}
}

func TestComparisonLogos(t *testing.T) {
	for name, c := range map[string]struct {
		logo   []byte
		images int
	}{
		"square":     {testLogo(t, 100, 100), 1},
		"wide":       {testLogo(t, 400, 20), 1},
		"none":       {nil, 0},
		"unreadable": {[]byte("not an image"), 0},
	} {
		m := sampleComparison(2)
		m.Comparison.Companies[0].Logo = c.logo
		m.Comparison.Companies[0].Initial = "#" // no other text has it
		r, all := texts(m)
		got := -1 // the brand's own logo
		for _, op := range r.Ops {
			if op.Kind != "image" {
				continue
			}
			got++
			if got > 0 && (op.W > comparisonPlate || op.H > comparisonPlate) {
				t.Errorf("%s: drawn %.0f×%.0f, larger than its plate", name, op.W, op.H)
			}
		}
		if got != c.images {
			t.Errorf("%s: %d logos, want %d", name, got, c.images)
		}
		if hasInitial := strings.Contains(all, "\n#\n"); hasInitial == (c.images == 1) {
			t.Errorf("%s: initial drawn is %v", name, hasInitial)
		}
	}
}

// The other images' ETags are hashes of this JSON.
func TestComparisonLeavesOtherImagesAlone(t *testing.T) {
	b, err := json.Marshal(sampleMood(50))
	if err != nil || strings.Contains(string(b), "Comparison") {
		t.Errorf("%s, %v", b, err)
	}
}

func TestRenderComparison(t *testing.T) {
	m := sampleComparison(3)
	m.Comparison.Companies[0].Logo = testLogo(t, 60, 40)
	b, err := RenderMarket(m)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width != socialW || cfg.Height != socialH {
		t.Errorf("%d×%d, %v", cfg.Width, cfg.Height, err)
	}
}

func TestComparisonWithoutNames(t *testing.T) {
	m := sampleComparison(2)
	m.Comparison.Companies[0].Name = " "
	if _, err := RenderMarket(m); err != nil {
		t.Error(err)
	}
}
