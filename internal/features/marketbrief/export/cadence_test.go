package export

import (
	"bytes"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

func sampleCadencePoints(n int) []CadencePoint {
	zones := []string{ZoneSteady, ZoneSteady, ZoneExtended, ZoneSteady, ZoneX2, ZoneX3}
	out := make([]CadencePoint, n)
	for i := range out {
		out[i] = CadencePoint{Day: 20000 + 30*i, Close: 60 + float64(i%17) + float64(i)/2, Zone: zones[(i/6)%len(zones)], Label: fmt.Sprint(2021 + i/12)}
	}
	return out
}

func sampleCadenceStock(shape CadenceShape, points int) CadenceImage {
	return CadenceImage{
		Shape: shape, Lang: "en", Edition: "Cadence", Note: "Cadence ranks price against the stock's own history. Not financial advice.", URL: "https://norviq.org",
		Stock: &CadenceStockBody{
			Symbol: "ACME", Name: "Acme Holdings, Inc.", Date: "Monthly · 29 Dec 2026",
			ZoneTitle: "Cadence zone", Zone: ZoneX3, PriceTitle: "Last close", Price: "$64.09",
			Why: "Low against its own price trend. Lower than 94% of the last 15 years.",
			Ladder: []CadenceStep{
				{ZoneX4, "4x"}, {ZoneX3, "3x"}, {ZoneX2, "2x"}, {ZoneSteady, "Steady"}, {ZoneExtended, "Extended"}, {ZoneVeryExtended, "Very extended"},
			},
			Starts: []CadenceStart{{ZoneX4, 58.1, "$58.10"}, {ZoneX3, 66.4, "$66.40"}, {ZoneX2, 78.9, "$78.90"}, {ZoneExtended, 121.3, "$121.30"}},
			Points: sampleCadencePoints(points), Empty: "Not enough price history to draw yet.",
		},
	}
}

func sampleCadenceOverview(shape CadenceShape, n int) CadenceImage {
	m := sampleCadenceStock(shape, 0)
	b := &CadenceOverviewBody{Title: "Where these stocks sit now", Date: "Monthly · 29 Dec 2026", Ladder: m.Stock.Ladder}
	for i := range n {
		st := b.Ladder[i%len(b.Ladder)]
		b.Rows = append(b.Rows, CadenceRow{Symbol: fmt.Sprintf("TICK%d", i), Name: "A Company With a Rather Long Registered Name plc", Zone: st.Zone, ZoneLabel: st.Label, Price: "$1,234.50"})
	}
	m.Stock, m.Overview = nil, b
	return m
}

func cadenceSamples() map[string]CadenceImage {
	out := map[string]CadenceImage{}
	for _, shape := range []CadenceShape{CadenceWide, CadencePortrait} {
		for _, n := range []int{0, 1, 2, 24, 60} {
			out[fmt.Sprintf("%s stock %d", shape, n)] = sampleCadenceStock(shape, n)
		}
		for _, n := range []int{1, 2, 10} {
			out[fmt.Sprintf("%s overview %d", shape, n)] = sampleCadenceOverview(shape, n)
		}
		long := sampleCadenceStock(shape, 60)
		long.Stock.Symbol, long.Stock.Name = "BRK.B-LONGEST", strings.Repeat("Longname ", 20)
		long.Stock.Zone, long.Stock.Price = ZoneVeryExtended, "HK$1,234,567.89"
		long.Stock.Ladder[5].Label = "Muito esticado"
		long.Stock.Why = strings.Repeat("Um pouco baixo face à sua própria avaliação passada. ", 4)
		out[string(shape)+" long"] = long
		dated := sampleCadenceOverview(shape, 10)
		dated.Overview.Date = "Monthly"
		for i := range dated.Overview.Rows {
			dated.Overview.Rows[i].Date = "28 Dec 2026"
		}
		out[string(shape)+" dated"] = dated
	}
	return out
}

func cadenceOps(m CadenceImage) (*RecordingSurface, string) {
	w, h := m.Shape.Size()
	r := &RecordingSurface{W: float64(w), H: float64(h)}
	DrawCadence(r, m)
	var b strings.Builder
	for _, op := range r.Ops {
		if op.Kind == "text" {
			b.WriteString(op.Text + "\n")
		}
	}
	return r, b.String()
}

// The zone inks are design/tokens.json, color.cadence.*, dark.
func TestCadenceInksAreTheTokens(t *testing.T) {
	for zone, want := range map[string]string{
		ZoneX4: "C4962B", ZoneX3: "966300", ZoneX2: "3475C4", ZoneSteady: "959DA8", ZoneExtended: "765BB6", ZoneVeryExtended: "B57FE2",
		"anything new": "959DA8",
	} {
		c := cadenceInk(zone)
		if got := fmt.Sprintf("%02X%02X%02X", c.R, c.G, c.B); got != want {
			t.Errorf("%s is %s, want %s", zone, got, want)
		}
	}
}

func TestCadenceFrame(t *testing.T) {
	for name, m := range cadenceSamples() {
		r, got := cadenceOps(m)
		for _, want := range []string{"Not financial advice", "norviq.org", "Monthly"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
		for _, op := range r.Ops {
			switch op.Kind {
			case "text":
				w, x := r.Measure(op.Font, op.Size, op.Text), op.X
				switch Align(op.W) {
				case AlignRight:
					x -= w
				case AlignCenter:
					x -= w / 2
				}
				if x < margin-1 || x+w > r.W-margin+1 || op.Y < 40 || op.Y > r.H-36 {
					t.Errorf("%s: %q leaves the margins (%.0f to %.0f, y %.0f)", name, op.Text, x, x+w, op.Y)
				}
			case "rect":
				if op.W < 0 || op.H < 0 || op.X < 0 || op.Y < 0 || op.X+op.W > r.W+1 || op.Y+op.H > r.H+1 {
					t.Errorf("%s: a rect leaves the canvas: %+v", name, op)
				}
			}
		}
	}
}

func TestCadenceStockSaysItsReading(t *testing.T) {
	for _, shape := range []CadenceShape{CadenceWide, CadencePortrait} {
		m := sampleCadenceStock(shape, 60)
		r, got := cadenceOps(m)
		for _, want := range []string{"ACME", "Acme Holdings", "29 Dec 2026", "$64.09", "3x", "Low against its own price trend", "$66.40", "$121.30"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s does not say %q", shape, want)
			}
		}
		// Zones are not a price direction.
		for _, op := range r.Ops {
			if op.Color == Dark.Gain || op.Color == Dark.Loss {
				t.Fatalf("%s: %s %q in a gain or loss color", shape, op.Kind, op.Text)
			}
		}
	}
	for _, n := range []int{0, 1} {
		if _, got := cadenceOps(sampleCadenceStock(CadenceWide, n)); !strings.Contains(got, "Not enough price history") {
			t.Errorf("%d points: no note in place of the chart", n)
		}
	}
}

// The longest explanations the cadence package writes (share_words.go) fit whole.
func TestCadenceExplanationIsNotCut(t *testing.T) {
	for _, why := range []string{
		"A little low against its own past valuation. Lower than 80% of its 12.5 years of history against its price trend.",
		"Muito esticado face à sua própria avaliação passada. Abaixo de 94% dos seus 12,5 anos de histórico face à tendência do preço.",
		"Um pouco baixo face à sua própria tendência do preço. Abaixo de 80% dos seus 12,5 anos de histórico face à tendência do preço.",
		"Mantido em Estável por uma verificação de segurança. Abaixo de 80% dos seus 12,5 anos de histórico face à tendência do preço.",
	} {
		for _, shape := range []CadenceShape{CadenceWide, CadencePortrait} {
			m := sampleCadenceStock(shape, 60)
			m.Stock.Why = why
			if _, got := cadenceOps(m); strings.Contains(got, "…") {
				t.Errorf("%s cuts %q:\n%s", shape, why, got)
			}
		}
	}
}

func TestCadenceOverviewListsEveryStock(t *testing.T) {
	for _, shape := range []CadenceShape{CadenceWide, CadencePortrait} {
		m := sampleCadenceOverview(shape, 10)
		_, got := cadenceOps(m)
		for _, row := range m.Overview.Rows {
			if !strings.Contains(got, row.Symbol+"\n") {
				t.Errorf("%s: %s is missing", shape, row.Symbol)
			}
		}
		if n := strings.Count(got, "$1,234.50"); n != 10 {
			t.Errorf("%s: %d prices, want 10", shape, n)
		}
		m.Overview.Rows[3].Date = "28 Dec 2026"
		if _, got := cadenceOps(m); !strings.Contains(got, "28 Dec 2026") {
			t.Errorf("%s: a row's own date is missing", shape)
		}
	}
}

func TestRenderCadence(t *testing.T) {
	// Drawing is slow under the race detector; the layouts are checked above.
	all := cadenceSamples()
	for _, name := range []string{"wide stock 60", "portrait overview 10"} {
		m, ok := all[name]
		if !ok {
			t.Fatalf("no sample %q", name)
		}
		a, err := RenderCadence(m)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := RenderCadence(m); !bytes.Equal(a, b) {
			t.Errorf("%s: the same image has different bytes", name)
		}
		img, err := png.Decode(bytes.NewReader(a))
		if err != nil {
			t.Fatal(err)
		}
		if w, h := m.Shape.Size(); img.Bounds().Dx() != w || img.Bounds().Dy() != h {
			t.Errorf("%s: %v, want %dx%d", name, img.Bounds(), w, h)
		}
	}
}
