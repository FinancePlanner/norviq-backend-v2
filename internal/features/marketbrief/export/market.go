package export

import (
	"fmt"
	"image/color"
	"math"
	"strings"
)

// MarketRendererVersion is part of every market image's cache key: bump it
// whenever a layout change alters the bytes for the same MarketImage.
const MarketRendererVersion = 1

// MarketImage is a shareable image of one Markets card or of a company
// comparison, 1080×1350. Every
// string is ready to print, in the reader's language.
type MarketImage struct {
	Edition string // the tag top right
	Date    string // the session the data belongs to, never when it was drawn
	Title   string
	Note    string // what the data is, and that it is not advice
	URL     string
	// Exactly one of these is set.
	Mood    *MoodBody
	Heatmap *HeatmapBody
	Movers  *MoversBody
	// Omitted when nil: the other images' ETags are hashes of their JSON.
	Comparison *ComparisonBody `json:",omitempty"`
}

// MoodBody is the market mood: a score on a straight scale. It is drawn in
// one ink, because gain and loss colors mean direction and this is neither.
type MoodBody struct {
	Score int
	Band  string
	// Edges are the bands' bounds, 0 and 100 included.
	Edges []int
	Past  []MoodPoint
}

// MoodPoint is an earlier score.
type MoodPoint struct {
	Label string
	Score int
	Band  string
}

// HeatmapBody is the treemap: Weight sizes a tile, Pct colors it.
type HeatmapBody struct {
	Tiles []HeatTile
	// Low and High label the ends of the color key.
	Low, High string
}

// HeatTile is one company.
type HeatTile struct {
	Symbol, Change string
	Weight, Pct    float64
}

// MoversBody is the biggest rises and falls, side by side.
type MoversBody struct{ Up, Down MoverList }

// MoverList is one side; Empty is printed when it has no rows.
type MoverList struct {
	Title, Empty string
	Rows         []MoverRow
}

// MoverRow is one company.
type MoverRow struct{ Symbol, Name, Change string }

// heatSaturation is the % change at which a tile's color stops deepening.
const heatSaturation = 3.0

// tileGap is the space between tiles, taken from each one's right and bottom.
const tileGap = 3.0

const (
	marketTitleSize = 84.0
	marketDateSize  = 30.0
)

// RenderMarket draws m as a PNG.
func RenderMarket(m MarketImage) ([]byte, error) {
	s := NewPNGSurface(socialW, socialH)
	DrawMarket(s, m)
	b, err := s.Encode()
	if err != nil {
		return nil, fmt.Errorf("render market image: %w", err)
	}
	return b, nil
}

// DrawMarket draws m in the social snapshot's frame. Products that are added
// to are wrapped in float64, here and below, so arm64 and amd64 draw the same
// image (CI rejects a fused multiply-add in this package).
func DrawMarket(s Surface, m MarketImage) {
	l := socialLayout
	w, h := s.Size()
	s.FillRect(0, 0, w, h, Dark.Page)
	left, right := margin, w-margin
	width := right - left
	headerBottom := drawHeader(s, left, right, l.top, l.logoH, l.brandSize, m.Edition, l.editionSize)
	bottom := drawFooter(s, Doc{Provenance: m.Note, URL: m.URL}, left, right, l) - l.blockGap

	dateBase := headerBottom + l.dateGap
	size := fitSize(s, SansMedium, marketDateSize, 20, width, m.Date)
	s.Text(left, dateBase, SansMedium, size, Dark.Muted, m.Date, AlignLeft)
	titleSize := fitSize(s, SerifSemiBold, marketTitleSize, 56, width, m.Title)
	titleBase := dateBase + l.headGap + float64(titleSize*xAscent)
	s.Text(left, titleBase, SerifSemiBold, titleSize, Dark.Text, m.Title, AlignLeft)
	top := titleBase + float64(titleSize*descent) + float64(l.blockGap*0.6)

	switch {
	case m.Mood != nil:
		drawMood(s, m.Mood, left, top, right, bottom)
	case m.Heatmap != nil:
		drawHeatmap(s, m.Heatmap, left, top, right, bottom)
	case m.Movers != nil:
		drawMovers(s, m.Movers, left, top, right, bottom)
	case m.Comparison != nil:
		drawComparison(s, m.Comparison, left, top, right, bottom)
	}
}

func drawMood(s Surface, b *MoodBody, left, top, right, bottom float64) {
	const (
		topGap    = 34.0
		scoreSize = 240.0
		bandGap   = 36.0
		scaleGap  = 76.0
		scaleH    = 14.0
		segGap    = 6.0
		dotR      = 23.0
		edgeSize  = 28.0
		pastLabel = 27.0
		pastSize  = 54.0
		pastBand  = 36.0
	)
	width := right - left
	score := fmt.Sprint(b.Score)
	base := top + topGap + float64(scoreSize*capHeight)
	s.Text(left, base, SansSemiBold, scoreSize, Dark.Text, score, AlignLeft)
	bx := left + s.Measure(SansSemiBold, scoreSize, score) + bandGap
	bandSize := fitSize(s, SansSemiBold, 92, 40, right-bx, b.Band)
	s.Text(bx, base, SansSemiBold, bandSize, Dark.Text, b.Band, AlignLeft)

	// The scale: one bar per band, the current one brighter, and a dot.
	y := base + scaleGap
	xOf := func(v int) float64 { return left + float64(width*float64(v)/100) }
	current := moodSegment(b.Edges, b.Score)
	for i := 1; i < len(b.Edges); i++ {
		x0, x1 := xOf(b.Edges[i-1]), xOf(b.Edges[i])
		if i > 1 {
			x0 += segGap / 2
		}
		if i < len(b.Edges)-1 {
			x1 -= segGap / 2
		}
		c := Dark.Rule
		if i == current {
			c = Dark.Muted
		}
		s.FillRect(x0, y, x1-x0, scaleH, c)
	}
	dotX := max(left+dotR, min(right-dotR, xOf(b.Score)))
	dot(s, dotX, y+scaleH/2, dotR+7, Dark.Page)
	dot(s, dotX, y+scaleH/2, dotR, Dark.Text)
	edgeBase := y + scaleH + 26 + float64(edgeSize*capHeight)
	for _, e := range b.Edges {
		a := AlignCenter
		switch e {
		case 0:
			a = AlignLeft
		case 100:
			a = AlignRight
		}
		s.Text(xOf(e), edgeBase, SansRegular, edgeSize, Dark.Muted, fmt.Sprint(e), a)
	}
	if len(b.Past) == 0 {
		return
	}

	// Earlier scores, two to a row, spread over what is left.
	gridTop := edgeBase + 58
	rows := (len(b.Past) + 1) / 2
	rowH := (bottom - gridTop) / float64(rows)
	colW := float64(width / 2)
	for i, p := range b.Past {
		x, ry := left+float64(float64(i%2)*colW), gridTop+float64(float64(i/2)*rowH)
		if i%2 == 0 {
			s.Line(left, ry, right, ry, hairline, goldHair, 0)
		}
		lb := ry + 34 + float64(pastLabel*capHeight)
		s.Text(x, lb, SansMedium, pastLabel, Dark.Muted, fitLine(s, pastLabel, colW-cardInset, p.Label), AlignLeft)
		vb := lb + 22 + float64(pastSize*capHeight)
		v := fmt.Sprint(p.Score)
		s.Text(x, vb, SansSemiBold, pastSize, Dark.Text, v, AlignLeft)
		px := x + s.Measure(SansSemiBold, pastSize, v) + 16
		bs := fitSize(s, SansMedium, pastBand, 22, x+colW-cardInset-px, p.Band)
		s.Text(px, vb, SansMedium, bs, Dark.Text, p.Band, AlignLeft)
	}
}

// moodSegment is the index of the upper edge of the band score falls in, by
// the engine's bounds: a lower-half band ends before its edge (25 is Fear, 45
// is Neutral), an upper-half one on it (55 is Neutral, 75 is Greed).
func moodSegment(edges []int, score int) int {
	for i := 1; i < len(edges); i++ {
		if e := edges[i]; score < e || (score == e && e > 50) {
			return i
		}
	}
	return len(edges) - 1
}

// dot is a filled circle: a ring at half the radius, as wide as the radius.
func dot(s Surface, x, y, r float64, c color.RGBA) {
	const n = 72
	pts := make([][2]float64, n+2) // one past closed, so the seam is joined too
	for i := range pts {
		a := 2 * math.Pi * float64(i) / n
		pts[i] = [2]float64{x + float64(r/2*math.Cos(a)), y + float64(r/2*math.Sin(a))}
	}
	s.Polyline(pts, r, c)
}

func drawHeatmap(s Surface, b *HeatmapBody, left, top, right, bottom float64) {
	const (
		keySize = 24.0
		keyH    = 14.0
		keyGap  = 26.0
		steps   = 13
	)
	keyBase := bottom
	mapBottom := keyBase - keySize - keyGap
	weights := make([]float64, len(b.Tiles))
	for i := range b.Tiles {
		weights[i] = b.Tiles[i].Weight
	}
	for i, r := range treemap(weights, left, top, right-left+tileGap, mapBottom-top) {
		if r[2] > 0 && r[3] > 0 {
			drawTile(s, &b.Tiles[i], r[0], r[1], r[2], r[3])
		}
	}

	// The color key, centered under the map.
	low, high := s.Measure(SansMedium, keySize, b.Low), s.Measure(SansMedium, keySize, b.High)
	barW := 300.0
	x := float64((left+right)/2) - float64(barW/2)
	barY := keyBase - float64(keySize*capHeight/2) - keyH/2
	for i := range steps {
		pct := heatSaturation * (2*float64(i)/float64(steps-1) - 1)
		s.FillRect(math.Round(x+float64(barW*float64(i)/steps)), barY, math.Ceil(barW/steps), keyH, heatColor(pct))
	}
	s.Text(x-16-low, keyBase, SansMedium, keySize, Dark.Muted, b.Low, AlignLeft)
	s.Text(x+barW+16+high, keyBase, SansMedium, keySize, Dark.Muted, b.High, AlignRight)
}

func drawTile(s Surface, t *HeatTile, x, y, w, h float64) {
	const (
		gap     = tileGap
		inset   = 6.0
		maxSize = 72.0
		minSize = 13.0
		second  = 0.52 // the change, as a share of the symbol's size
	)
	s.FillRect(x, y, max(w-gap, 1), max(h-gap, 1), heatColor(t.Pct))
	w, h = w-gap, h-gap
	size := math.Floor(min(maxSize, h*0.42))
	for size >= minSize && s.Measure(SansSemiBold, size, t.Symbol) > w-2*inset {
		size--
	}
	if size < minSize {
		return
	}
	cx := x + float64(w/2)
	cs := math.Round(size * second)
	block := float64(size*capHeight) + float64(size*0.3) + float64(cs*capHeight)
	if cs < minSize || block > h-2*inset || s.Measure(SansMedium, cs, t.Change) > w-2*inset {
		if float64(size*capHeight) > h-2*inset {
			return
		}
		s.Text(cx, y+float64(h/2)+float64(size*capHeight/2), SansSemiBold, size, Dark.Text, t.Symbol, AlignCenter)
		return
	}
	base := y + float64((h-block)/2) + float64(size*capHeight)
	s.Text(cx, base, SansSemiBold, size, Dark.Text, t.Symbol, AlignCenter)
	s.Text(cx, base+float64(size*0.3)+float64(cs*capHeight), SansMedium, cs, Dark.Text, t.Change, AlignCenter)
}

// heatColor runs from the neutral tile to the light palette's gain and loss,
// which are dark enough to carry white text.
func heatColor(pct float64) color.RGBA {
	t := max(-1, min(1, pct/heatSaturation))
	if t < 0 {
		return mix(Light.Loss, Dark.Elevated, -t)
	}
	return mix(Light.Gain, Dark.Elevated, t)
}

// treemap places one rectangle {x, y, w, h} per weight inside the box, with
// areas in proportion and shapes as square as it can make them (Bruls,
// Huizing and van Wijk). Weights come largest first; one that is not positive
// gets an empty rectangle.
func treemap(weights []float64, x, y, w, h float64) [][4]float64 {
	out := make([][4]float64, len(weights))
	total := 0.0
	for _, v := range weights {
		if v > 0 {
			total += v
		}
	}
	if total <= 0 || w <= 0 || h <= 0 {
		return out
	}
	scale := w * h / total
	var row []int
	sum := 0.0 // the row's area
	// worst is the least square shape of a row of areas along side.
	worst := func(lo, hi, sum, side float64) float64 {
		return max(side*side*hi/(sum*sum), sum*sum/(side*side*lo))
	}
	place := func() {
		side := min(w, h)
		thick := sum / side
		at := 0.0
		for _, i := range row {
			long := weights[i] * scale / thick
			if w >= h {
				out[i] = [4]float64{x, y + at, thick, long}
			} else {
				out[i] = [4]float64{x + at, y, long, thick}
			}
			at += long
		}
		if w >= h {
			x, w = x+thick, w-thick
		} else {
			y, h = y+thick, h-thick
		}
		row, sum = row[:0], 0
	}
	lo, hi := math.Inf(1), 0.0
	for i, v := range weights {
		if !(v > 0) {
			continue
		}
		a := float64(v * scale)
		side := min(w, h)
		if len(row) > 0 && worst(min(lo, a), max(hi, a), sum+a, side) > worst(lo, hi, sum, side) {
			place()
			lo, hi = math.Inf(1), 0.0
		}
		row, sum = append(row, i), sum+a
		lo, hi = min(lo, a), max(hi, a)
	}
	if len(row) > 0 {
		place()
	}
	return out
}

func drawMovers(s Surface, b *MoversBody, left, top, right, bottom float64) {
	const (
		gutter    = 56.0
		headSize  = 30.0
		symSize   = 46.0
		nameSize  = 25.0
		maxRowH   = 132.0
		moverRows = 5
	)
	colW := float64((right - left - gutter) / 2)
	headBase := top + float64(headSize*capHeight)
	first := headBase + 26
	rowH := min(maxRowH, (bottom-first)/moverRows)
	for i, side := range []*MoverList{&b.Up, &b.Down} {
		x := left + float64(float64(i)*(colW+gutter))
		c := Dark.Gain
		if i == 1 {
			c = Dark.Loss
		}
		s.Text(x, headBase, SansSemiBold, headSize, Dark.Text, fitLine(s, headSize, colW, side.Title), AlignLeft)
		s.Line(x, first, x+colW, first, hairline*2, goldHair, 0)
		if len(side.Rows) == 0 {
			s.Text(x, first+float64(rowH/2), SansRegular, nameSize, Dark.Muted, fitLine(s, nameSize, colW, side.Empty), AlignLeft)
			continue
		}
		for j, r := range side.Rows[:min(len(side.Rows), moverRows)] {
			ry := first + float64(float64(j)*rowH)
			if j > 0 {
				s.Line(x, ry, x+colW, ry, hairline, Dark.Rule, 0)
			}
			block := float64(symSize*capHeight) + 20 + float64(nameSize*capHeight)
			base := ry + float64((rowH-block)/2) + float64(symSize*capHeight)
			cw := s.Measure(SansSemiBold, symSize-6, r.Change)
			s.Text(x+colW, base, SansSemiBold, symSize-6, c, r.Change, AlignRight)
			sz := fitSize(s, SansSemiBold, symSize, 24, colW-cw-20, r.Symbol)
			s.Text(x, base, SansSemiBold, sz, Dark.Text, r.Symbol, AlignLeft)
			s.Text(x, base+20+float64(nameSize*capHeight), SansRegular, nameSize, Dark.Muted, fitLine(s, nameSize, colW, strings.TrimSpace(r.Name)), AlignLeft)
		}
	}
}
