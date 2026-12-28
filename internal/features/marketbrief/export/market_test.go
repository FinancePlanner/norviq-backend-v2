package export

import (
	"bytes"
	"image/png"
	"math"
	"strings"
	"testing"
)

func sampleMood(score int) MarketImage {
	return MarketImage{
		Edition: "US stocks", Date: "Close of 24 December 2026", Title: "Market mood", Note: "Not financial advice.", URL: "https://norviq.org",
		Mood: &MoodBody{Score: score, Band: "Extreme greed", Edges: []int{0, 25, 45, 55, 75, 100}, Past: []MoodPoint{
			{"Previous close", 54, "Neutral"}, {"1 week ago", 21, "Extreme fear"}, {"1 month ago", 7, "Extreme fear"},
		}},
	}
}

func sampleHeatmap(n int) MarketImage {
	b := &HeatmapBody{Low: "−3%", High: "+3%"}
	for i := range n {
		b.Tiles = append(b.Tiles, HeatTile{Symbol: "SYMBOL", Change: "+1.2%", Weight: 1000 / float64(i+1), Pct: float64(i%9) - 4})
	}
	return MarketImage{Edition: "US stocks", Date: "Close of 24 December 2026", Title: "Heat map", Note: "Not financial advice.", URL: "https://norviq.org", Heatmap: b}
}

func sampleMovers() MarketImage {
	long := strings.Repeat("International ", 9)
	rows := []MoverRow{{"AAAAA.B", long, "+112.34%"}, {"B", "Bee", "+1.00%"}, {"C", "Sea", "+0.90%"}, {"D", "Dee", "+0.80%"}, {"E", "Eee", "+0.70%"}, {"SIXTH", "Never drawn", "+0.60%"}}
	return MarketImage{
		Edition: "US stocks", Date: "Close of 24 December 2026", Title: "Top movers", Note: "Not financial advice.", URL: "https://norviq.org",
		Movers: &MoversBody{Up: MoverList{Title: "Gainers", Empty: "None rose", Rows: rows}, Down: MoverList{Title: "Losers", Empty: "None fell"}},
	}
}

func texts(m MarketImage) (*RecordingSurface, string) {
	r := &RecordingSurface{W: socialW, H: socialH}
	DrawMarket(r, m)
	var b strings.Builder
	for _, op := range r.Ops {
		if op.Kind == "text" {
			b.WriteString(op.Text + "\n")
		}
	}
	return r, b.String()
}

func TestTreemap(t *testing.T) {
	const x, y, w, h = 72.0, 300.0, 936.0, 700.0
	for _, weights := range [][]float64{{5}, {3, 3}, {60, 20, 10, 5, 3, 1, 1}, {9, 0, 4, math.NaN(), -2, 1}} {
		rs, total, area := treemap(weights, x, y, w, h), 0.0, 0.0
		for _, v := range weights {
			if v > 0 {
				total += v
			}
		}
		for i, r := range rs {
			want := 0.0
			if weights[i] > 0 {
				want = weights[i] / total * w * h
			}
			if got := r[2] * r[3]; math.Abs(got-want) > 0.01 {
				t.Errorf("%v: tile %d has area %v, want %v", weights, i, got, want)
			}
			area += r[2] * r[3]
			if want > 0 && (r[0] < x-1e-6 || r[1] < y-1e-6 || r[0]+r[2] > x+w+1e-6 || r[1]+r[3] > y+h+1e-6) {
				t.Errorf("%v: tile %d leaves the box: %v", weights, i, r)
			}
			for j, o := range rs[:i] {
				dx := min(r[0]+r[2], o[0]+o[2]) - max(r[0], o[0])
				dy := min(r[1]+r[3], o[1]+o[3]) - max(r[1], o[1])
				if dx > 1e-6 && dy > 1e-6 {
					t.Errorf("%v: tiles %d and %d overlap", weights, i, j)
				}
			}
		}
		if math.Abs(area-w*h) > 0.01 {
			t.Errorf("%v: tiles cover %v of %v", weights, area, w*h)
		}
	}
	for _, none := range [][]float64{nil, {0}, {-1, math.NaN()}} {
		for _, r := range treemap(none, x, y, w, h) {
			if r != [4]float64{} {
				t.Errorf("%v: %v", none, r)
			}
		}
	}
}

func TestMoodSegmentFollowsTheEngine(t *testing.T) {
	edges := []int{0, 25, 45, 55, 75, 100}
	for score, want := range map[int]int{0: 1, 24: 1, 25: 2, 44: 2, 45: 3, 55: 3, 56: 4, 75: 4, 76: 5, 100: 5} {
		if got := moodSegment(edges, score); got != want {
			t.Errorf("%d is in segment %d, want %d", score, got, want)
		}
	}
}

// Every image says what it is, when it is from, where it came from and that
// it is not advice, inside the margins.
func TestMarketImagesFrame(t *testing.T) {
	for name, m := range map[string]MarketImage{
		"mood": sampleMood(62), "mood 0": sampleMood(0), "mood 100": sampleMood(100),
		"one tile": sampleHeatmap(1), "heat map": sampleHeatmap(150), "movers": sampleMovers(),
	} {
		r, got := texts(m)
		for _, want := range []string{m.Title, m.Date, m.Note, "norviq.org"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
		for _, op := range r.Ops {
			if op.Kind != "text" {
				continue
			}
			w := r.Measure(op.Font, op.Size, op.Text)
			x := op.X
			switch Align(op.W) {
			case AlignRight:
				x -= w
			case AlignCenter:
				x -= w / 2
			}
			if x < margin-1 || x+w > socialW-margin+1 || op.Y > socialH-40 || op.Y < 40 {
				t.Errorf("%s: %q leaves the margins (%.0f to %.0f, y %.0f)", name, op.Text, x, x+w, op.Y)
			}
		}
	}
}

// Gain and loss colors mean direction, and the mood is not one.
func TestMoodUsesNoMoveColors(t *testing.T) {
	r, _ := texts(sampleMood(90))
	for _, op := range r.Ops {
		for _, c := range []any{Dark.Gain, Dark.Loss, Light.Gain, Light.Loss} {
			if op.Color == c {
				t.Fatalf("%s %q in a gain or loss color", op.Kind, op.Text)
			}
		}
	}
}

func TestMoversRowsAndEmptySide(t *testing.T) {
	_, got := texts(sampleMovers())
	if strings.Contains(got, "SIXTH") {
		t.Error("a sixth row is drawn")
	}
	if !strings.Contains(got, "None fell") || strings.Contains(got, "None rose") {
		t.Errorf("empty side: %s", got)
	}
	if !strings.Contains(got, ellipsis) {
		t.Error("the long name is not cut")
	}
}

func TestRenderMarket(t *testing.T) {
	for name, m := range map[string]MarketImage{"mood": sampleMood(62), "heat map": sampleHeatmap(150), "movers": sampleMovers(), "no tiles": sampleHeatmap(0)} {
		a, err := RenderMarket(m)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := RenderMarket(m); !bytes.Equal(a, b) {
			t.Errorf("%s: the same image has different bytes", name)
		}
		img, err := png.Decode(bytes.NewReader(a))
		if err != nil || img.Bounds().Dx() != 1080 || img.Bounds().Dy() != 1350 {
			t.Errorf("%s: %v %v", name, img.Bounds(), err)
		}
	}
}
