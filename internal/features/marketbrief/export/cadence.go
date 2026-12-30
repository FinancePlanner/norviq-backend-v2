package export

import (
	"cmp"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"
)

// CadenceRendererVersion is part of every Cadence image's cache key: bump it
// whenever a layout change alters the bytes for the same CadenceImage.
const CadenceRendererVersion = 1

// CadenceShape is the canvas: wide is shown uncropped in a feed that crops
// tall images, portrait is the brief's social format.
type CadenceShape string

const (
	CadenceWide     CadenceShape = "wide"
	CadencePortrait CadenceShape = "portrait"

	wideW = 1600
	wideH = 900
)

// Size is the canvas in pixels.
func (c CadenceShape) Size() (w, h int) {
	if c == CadencePortrait {
		return socialW, socialH
	}
	return wideW, wideH
}

func (c CadenceShape) layout() portraitLayout {
	if c == CadencePortrait {
		return socialLayout
	}
	return portraitLayout{
		top: 52, bottom: wideH - 44,
		logoH: 52, brandSize: 20, editionSize: 22,
		footGap: 22, provSize: 22, provLead: 28, urlSize: 24,
	}
}

// The zones as the Cadence API names them.
const (
	ZoneX4           = "x4"
	ZoneX3           = "x3"
	ZoneX2           = "x2"
	ZoneSteady       = "steady"
	ZoneExtended     = "extended"
	ZoneVeryExtended = "very_extended"
)

// CadenceImage is a shareable image of Cadence readings: one stock, or a list
// of them. Every string is ready to print, in the reader's language.
type CadenceImage struct {
	Shape   CadenceShape
	Lang    string // for the chart's price scale
	Edition string // the tag top right
	Note    string // what a zone is, and that it is not advice
	URL     string
	// Exactly one of these is set.
	Stock    *CadenceStockBody
	Overview *CadenceOverviewBody
}

// CadenceStep is one zone of the scale, lowest price first.
type CadenceStep struct{ Zone, Label string }

// CadenceStart is the price where a zone starts: the lower zones below it,
// the extended ones above it.
type CadenceStart struct {
	Zone  string
	Value float64
	Price string
}

// CadencePoint is one month-end close. Day counts days from any fixed date;
// Label names the point's tick, drawn where it changes.
type CadencePoint struct {
	Day   int
	Close float64
	Zone  string
	Label string
}

// CadenceStockBody is one stock's reading.
type CadenceStockBody struct {
	Symbol, Name string
	Date         string // the timeframe and the day of the reading
	ZoneTitle    string
	Zone         string // the zone after the guards
	PriceTitle   string
	Price        string
	Why          string
	Ladder       []CadenceStep
	Starts       []CadenceStart
	Points       []CadencePoint
	Empty        string // printed when there are too few points to draw
}

// CadenceOverviewBody lists several stocks.
type CadenceOverviewBody struct {
	Title  string
	Date   string // the timeframe, and the day when every row shares it
	Ladder []CadenceStep
	Rows   []CadenceRow
}

// CadenceRow is one stock of the overview. Date is set only when the rows'
// days differ.
type CadenceRow struct{ Symbol, Name, Zone, ZoneLabel, Price, Date string }

// cadenceInk is a zone's color: design/tokens.json, color.cadence.*, dark.
func cadenceInk(zone string) color.RGBA {
	switch zone {
	case ZoneX4:
		return rgb(0xC4, 0x96, 0x2B)
	case ZoneX3:
		return rgb(0x96, 0x63, 0x00)
	case ZoneX2:
		return rgb(0x34, 0x75, 0xC4)
	case ZoneExtended:
		return rgb(0x76, 0x5B, 0xB6)
	case ZoneVeryExtended:
		return rgb(0xB5, 0x7F, 0xE2)
	default:
		return rgb(0x95, 0x9D, 0xA8)
	}
}

const (
	// cadenceTint is how strong a period's zone shows behind the price line.
	cadenceTint = 0.34
	// cadenceIdle is how strong the scale shows the zones a stock is not in.
	cadenceIdle = 0.38
	// cadenceReach leaves out a zone price further than this from the prices
	// drawn, so the line is not squashed flat.
	cadenceReach = 0.3
	cadenceTicks = 5
)

// RenderCadence draws m as a PNG.
func RenderCadence(m CadenceImage) ([]byte, error) {
	s := NewPNGSurface(m.Shape.Size())
	DrawCadence(s, m)
	b, err := s.Encode()
	if err != nil {
		return nil, fmt.Errorf("render cadence image: %w", err)
	}
	return b, nil
}

// DrawCadence draws m in the social snapshot's frame. Products that are added
// to are wrapped in float64, as in DrawMarket.
func DrawCadence(s Surface, m CadenceImage) {
	l := m.Shape.layout()
	w, h := s.Size()
	s.FillRect(0, 0, w, h, Dark.Page)
	left, right := margin, w-margin
	top := drawHeader(s, right, l.top, l.logoH, l.brandSize, m.Edition, l.editionSize)
	bottom := drawFooter(s, Doc{Provenance: m.Note, URL: m.URL}, left, right, l)
	wide := m.Shape != CadencePortrait
	switch {
	case m.Stock != nil:
		drawCadenceStock(s, m.Stock, m.Lang, left, top, right, bottom, wide)
	case m.Overview != nil:
		drawCadenceOverview(s, m.Overview, left, top, right, bottom, wide)
	}
}

func drawCadenceStock(s Surface, b *CadenceStockBody, lang string, left, top, right, bottom float64, wide bool) {
	const symbolSize, captionSize, dotR = 88.0, 26.0, 13.0
	width := right - left

	// Who it is, and the two facts: side by side when there is room.
	base := top + 58
	if !wide {
		base = top + 84
	}
	s.Text(left, base, SansMedium, captionSize, Dark.Muted, fitLine(s, captionSize, float64(width*0.5), b.Date), AlignLeft)
	nameW, factBase, factSize := width, base, 68.0
	symbolBase := base + 26 + float64(symbolSize*xAscent)
	zoneX := left
	if wide {
		nameW = float64(width * 0.48)
		zoneX = left + float64(width*0.53)
	} else {
		factBase = symbolBase + 78
	}
	size := fitSize(s, SerifSemiBold, symbolSize, 40, float64(nameW*0.8), b.Symbol)
	s.Text(left, symbolBase, SerifSemiBold, size, Dark.Text, b.Symbol, AlignLeft)
	if nx := left + s.Measure(SerifSemiBold, size, b.Symbol) + 24; left+nameW-nx > 90 {
		s.Text(nx, symbolBase, SansMedium, 32, Dark.Muted, fitLine(s, 32, left+nameW-nx, b.Name), AlignLeft)
	}
	valueBase := factBase + 28 + float64(factSize*capHeight)
	if wide {
		valueBase = symbolBase
	}
	priceW := float64((right - zoneX) * 0.44)
	zoneW := right - zoneX - priceW - 24
	s.Text(zoneX, factBase, SansMedium, captionSize, Dark.Muted, b.ZoneTitle, AlignLeft)
	s.Text(right, factBase, SansMedium, captionSize, Dark.Muted, b.PriceTitle, AlignRight)
	label := cadenceLabel(b.Ladder, b.Zone)
	zs := fitSize(s, SansSemiBold, factSize, 24, zoneW-3*dotR, label)
	dot(s, zoneX+dotR, valueBase-float64(zs*capHeight/2), dotR, cadenceInk(b.Zone))
	s.Text(zoneX+3*dotR, valueBase, SansSemiBold, zs, Dark.Text, label, AlignLeft)
	s.Text(right, valueBase, SansSemiBold, fitSize(s, SansSemiBold, factSize, 24, priceW, b.Price), Dark.Text, b.Price, AlignRight)

	// What the zone means.
	whySize, whyLead, lines := 30.0, 40.0, 2
	if wide {
		lines = 1
	}
	y := valueBase + 58
	for i, line := range Wrap(s, SansRegular, whySize, width, b.Why, lines) {
		if i > 0 {
			y += whyLead
		}
		s.Text(left, y, SansRegular, whySize, Dark.Text, line, AlignLeft)
	}

	scaleTop := drawCadenceScale(s, b, left, right, bottom, wide)
	drawCadenceChart(s, b, lang, left, y+34, right, scaleTop-34)
}

func cadenceLabel(ladder []CadenceStep, zone string) string {
	for _, st := range ladder {
		if st.Zone == zone {
			return st.Label
		}
	}
	return ""
}

// drawCadenceScale draws the zones from the lowest price to the highest, the
// stock's own one in full color, with the prices where they start. It stands
// on bottom and returns its top edge.
func drawCadenceScale(s Surface, b *CadenceStockBody, left, right, bottom float64, wide bool) float64 {
	if len(b.Ladder) == 0 {
		return bottom
	}
	const barH, gap = 16.0, 6.0
	maxLabel, maxPrice, under := 26.0, 24.0, 40.0
	if wide {
		under = 28
	}
	step := (right - left) / float64(len(b.Ladder))
	labels := make([]string, len(b.Ladder))
	for i, st := range b.Ladder {
		labels[i] = st.Label
	}
	prices := make([]string, len(b.Starts))
	for i, st := range b.Starts {
		prices[i] = st.Price
	}
	ls := fitSize(s, SansSemiBold, maxLabel, 14, step-12, labels...)
	ps := fitSize(s, SansMedium, maxPrice, 14, step-12, prices...)
	priceBase := bottom - under
	barY := priceBase - float64(ps*capHeight) - 14 - barH
	labelBase := barY - 16
	at := map[string]float64{}
	for i, st := range b.Ladder {
		x := left + float64(step*float64(i))
		ink, font, text := mix(cadenceInk(st.Zone), Dark.Page, cadenceIdle), SansMedium, Dark.Muted
		if st.Zone == b.Zone {
			ink, font, text = cadenceInk(st.Zone), SansSemiBold, Dark.Text
		}
		w := step
		if i < len(b.Ladder)-1 {
			w -= gap
		}
		s.FillRect(x, barY, w, barH, ink)
		s.Text(x+float64(w/2), labelBase, font, ls, text, st.Label, AlignCenter)
		// A lower zone starts at its upper edge, an extended one at its lower.
		at[st.Zone] = x + step - gap/2
		if st.Zone == ZoneExtended || st.Zone == ZoneVeryExtended {
			at[st.Zone] = x - gap/2
		}
	}
	for _, st := range b.Starts {
		if x, ok := at[st.Zone]; ok {
			s.Text(x, priceBase, SansMedium, ps, Dark.Muted, st.Price, AlignCenter)
		}
	}
	return labelBase - float64(ls*capHeight)
}

// drawCadenceChart draws the month-end closes, each period on a wash of the
// zone it closed in, with dashed lines where the zones start.
func drawCadenceChart(s Surface, b *CadenceStockBody, lang string, left, top, right, bottom float64) {
	const (
		tickSize = 22.0
		xTickH   = 40.0
		lineW    = 4.0
	)
	if len(b.Points) < 2 {
		s.Text(left, float64((top+bottom)/2), SansRegular, 28, Dark.Muted, fitLine(s, 28, right-left, b.Empty), AlignLeft)
		return
	}
	bottom -= xTickH
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, p := range b.Points {
		lo, hi = min(lo, p.Close), max(hi, p.Close)
	}
	var starts []CadenceStart
	low, high := lo, hi
	for _, st := range b.Starts {
		if st.Value >= float64(lo*(1-cadenceReach)) && st.Value <= float64(hi*(1+cadenceReach)) {
			starts = append(starts, st)
			low, high = min(low, st.Value), max(high, st.Value)
		}
	}
	pad := max(float64((high-low)*0.09), float64(high*0.01))
	low, high = max(0, low-pad), high+pad
	span := high - low
	if !(span > 0) {
		span = 1
	}
	yOf := func(v float64) float64 { return bottom - float64((v-low)/span*(bottom-top)) }

	// The price scale, right of the plot.
	step := niceStep(span, 4)
	var ticks []float64
	gutter := 0.0
	for k := math.Ceil(low / step); float64(k*step) <= high && len(ticks) < 8; k++ {
		v := float64(k * step)
		ticks = append(ticks, v)
		gutter = max(gutter, s.Measure(SansRegular, tickSize, cadenceNumber(v, step, lang)))
	}
	plotR := right - gutter - 18
	first := b.Points[0].Day
	days := float64(max(b.Points[len(b.Points)-1].Day-first, 1))
	xOf := func(day int) float64 { return left + float64(float64(day-first)/days*(plotR-left)) }

	for i := 1; i < len(b.Points); {
		// One rect per run of the same zone, on whole pixels, so there is no seam.
		zone, j := b.Points[i].Zone, i
		for j+1 < len(b.Points) && b.Points[j+1].Zone == zone {
			j++
		}
		if slices.Contains([]string{ZoneX4, ZoneX3, ZoneX2, ZoneExtended, ZoneVeryExtended}, zone) {
			x0, x1 := math.Round(xOf(b.Points[i-1].Day)), math.Round(xOf(b.Points[j].Day))
			s.FillRect(x0, top, max(x1-x0, 1), bottom-top, mix(cadenceInk(zone), Dark.Page, cadenceTint))
		}
		i = j + 1
	}
	for _, v := range ticks {
		y := yOf(v)
		s.Line(left, y, plotR, y, hairline, Dark.Rule, 0)
		s.Text(right, y+float64(tickSize*capHeight/2), SansRegular, tickSize, Dark.Muted, cadenceNumber(v, step, lang), AlignRight)
	}
	for _, st := range starts {
		y := yOf(st.Value)
		s.Line(left, y, plotR, y, 3, cadenceInk(st.Zone), 14)
	}
	line := make([][2]float64, len(b.Points))
	for i, p := range b.Points {
		line[i] = [2]float64{xOf(p.Day), yOf(p.Close)}
	}
	s.Polyline(line, lineW, Dark.Text)
	last := line[len(line)-1]
	dot(s, last[0], last[1], 12, Dark.Page)
	dot(s, last[0], last[1], 9, Dark.Text)

	// Zone names over the lines, nearest the price first, where they fit.
	var used []float64
	away := func(st CadenceStart) float64 { return math.Abs(st.Value - b.Points[len(b.Points)-1].Close) }
	slices.SortStableFunc(starts, func(p, q CadenceStart) int { return cmp.Compare(away(p), away(q)) })
	for _, st := range starts {
		y := yOf(st.Value)
		if slices.ContainsFunc(used, func(o float64) bool { return math.Abs(o-y) < 34 }) || y-top < 17 || bottom-y < 17 {
			continue
		}
		used = append(used, y)
		label := cadenceLabel(b.Ladder, st.Zone)
		s.FillRect(left+10, y-16, s.Measure(SansMedium, tickSize, label)+20, 32, Dark.Page)
		s.Text(left+20, y+float64(tickSize*capHeight/2), SansMedium, tickSize, Dark.Text, label, AlignLeft)
	}

	// Ticks sit where the label changes; counted from the newest, so the
	// latest one always stays.
	type tick struct {
		x     float64
		label string
	}
	var xs []tick
	for i := 1; i < len(b.Points); i++ {
		if p := b.Points[i]; p.Label != b.Points[i-1].Label {
			if x := xOf(p.Day); x-left >= s.Measure(SansRegular, tickSize, p.Label) {
				xs = append(xs, tick{x, p.Label})
			}
		}
	}
	stride := max(1, (len(xs)+cadenceTicks-1)/cadenceTicks)
	for i, t := range xs {
		if (len(xs)-1-i)%stride == 0 {
			s.Text(t.x, bottom+xTickH-6, SansRegular, tickSize, Dark.Muted, t.label, AlignRight)
		}
	}
}

// cadenceNumber is a price on the scale, with as many decimals as the step
// needs. It has no currency: the reading above it does.
func cadenceNumber(v, step float64, lang string) string {
	dec := 0
	for p := step; math.Abs(p-math.Round(p)) > 1e-9 && dec < 4; p *= 10 {
		dec++
	}
	num := strconv.FormatFloat(v, 'f', dec, 64)
	if lang == "pt-PT" {
		num = strings.Replace(num, ".", ",", 1)
	}
	return num
}

func drawCadenceOverview(s Surface, b *CadenceOverviewBody, left, top, right, bottom float64, wide bool) {
	width := right - left
	dateGap, titleMax, maxRow := 58.0, 72.0, 120.0
	if !wide {
		dateGap, titleMax, maxRow = 84, 80, 170
	}
	base := top + dateGap
	s.Text(left, base, SansMedium, 26, Dark.Muted, fitLine(s, 26, width, b.Date), AlignLeft)
	size := fitSize(s, SerifSemiBold, titleMax, 40, width, b.Title)
	base += 24 + float64(size*xAscent)
	s.Text(left, base, SerifSemiBold, size, Dark.Text, b.Title, AlignLeft)
	if len(b.Rows) == 0 {
		return
	}
	y := base + float64(size*descent) + 20
	rowH := min(maxRow, (bottom-y)/float64(len(b.Rows)))

	// Columns, as shares of the width: name, scale, zone, price.
	scaleX, scaleW, zoneX, zoneW, priceW := 0.44, 0.22, 0.70, 0.15, 0.13
	if !wide {
		scaleX, scaleW, zoneX, zoneW, priceW = 0.36, 0.22, 0.61, 0.20, 0.17
	}
	text := max(20, min(36, float64(rowH*0.42)))
	labels, prices := make([]string, len(b.Rows)), make([]string, len(b.Rows))
	for i := range b.Rows {
		labels[i], prices[i] = b.Rows[i].ZoneLabel, b.Rows[i].Price
	}
	zs := fitSize(s, SansSemiBold, text, 13, float64(width*zoneW), labels...)
	ps := fitSize(s, SansSemiBold, text, 13, float64(width*priceW), prices...)
	for i := range b.Rows {
		r := &b.Rows[i]
		ry := y + float64(float64(i)*rowH)
		s.Line(left, ry, right, ry, hairline, goldHair, 0)
		mid := ry + float64(rowH/2)
		drawCadenceName(s, r, left, mid, float64(width*(scaleX-0.03)), text, !wide && rowH >= 70)
		sx, seg := left+float64(width*scaleX), float64(width*scaleW)/float64(max(len(b.Ladder), 1))
		barH := math.Round(max(10, min(18, float64(rowH*0.2))))
		for j, st := range b.Ladder {
			ink := mix(cadenceInk(st.Zone), Dark.Page, cadenceIdle*0.7)
			if st.Zone == r.Zone {
				ink = cadenceInk(st.Zone)
			}
			s.FillRect(sx+float64(seg*float64(j)), math.Round(mid-float64(barH/2)), seg-4, barH, ink)
		}
		s.Text(left+float64(width*zoneX), mid+float64(zs*capHeight/2), SansSemiBold, zs, Dark.Text, r.ZoneLabel, AlignLeft)
		s.Text(right, mid+float64(ps*capHeight/2), SansSemiBold, ps, Dark.Text, r.Price, AlignRight)
	}
}

// drawCadenceName sets a row's ticker with the company beside it, or under it
// when stacked. A row's own date is never cut; the name gives way.
func drawCadenceName(s Surface, r *CadenceRow, x, mid, width, size float64, stacked bool) {
	small := math.Round(max(18, float64(size*0.66)))
	date := r.Date
	if date != "" && r.Name != "" {
		date = " · " + date
	}
	dateW := s.Measure(SansMedium, small, date)
	base := mid + float64(size*capHeight/2)
	nx, nb := x, base
	if stacked {
		base = mid - 6
		nb = mid + 10 + float64(small*capHeight)
	}
	size = fitSize(s, SansSemiBold, size, 14, width, r.Symbol)
	s.Text(x, base, SansSemiBold, size, Dark.Text, r.Symbol, AlignLeft)
	if !stacked {
		nx += s.Measure(SansSemiBold, size, r.Symbol) + 16
	}
	room := x + width - nx - dateW
	if room > 60 {
		name := fitLine(s, small, room, r.Name)
		s.Text(nx, nb, SansMedium, small, Dark.Muted, name, AlignLeft)
		nx += s.Measure(SansMedium, small, name)
	}
	if date != "" {
		s.Text(nx, nb, SansMedium, small, Dark.Muted, date, AlignLeft)
	}
}
