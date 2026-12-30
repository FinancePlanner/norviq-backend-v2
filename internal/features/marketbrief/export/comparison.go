package export

import (
	"bytes"
	"image"
	"image/color"
	_ "image/jpeg" // company logos come as PNG or JPEG
	"math"
	"strings"
)

// ComparisonBody sets two or three companies side by side: a head per
// company, then groups of rows with one cell per company.
type ComparisonBody struct {
	Companies []ComparisonCompany
	Groups    []ComparisonGroup
}

// ComparisonCompany is one column's head.
type ComparisonCompany struct {
	Symbol, Name string
	// Value is the headline figure and ValueLabel what it is.
	Value, ValueLabel string
	// Logo is a PNG or JPEG. Without a readable one, Initial is drawn.
	Logo    []byte
	Initial string
}

// ComparisonGroup is a titled block of rows. Details has one text per
// company, or none.
type ComparisonGroup struct {
	Title   string
	Details []string
	Rows    []ComparisonRow
}

// ComparisonRow is one figure for every company.
type ComparisonRow struct {
	Label, Detail string
	Cells         []ComparisonCell
}

// ComparisonCell is one company's figure, ready to print.
type ComparisonCell struct {
	Text string
	Tone ComparisonTone
}

// ComparisonTone says how a figure stands in its row.
type ComparisonTone int

const (
	TonePlain ComparisonTone = iota
	ToneBest
	ToneWorst
)

// comparisonPlate is the side of the light square behind a logo: many logos
// are black and would vanish on the page.
const comparisonPlate = 88.0

// comparisonTick is the width of the best value's tick, comparisonTickGap the
// space between it and the figure, comparisonPad the space around both.
const (
	comparisonPad     = 8.0
	comparisonTick    = 18.0
	comparisonTickGap = 9.0
)

var (
	comparisonBestFill  = mix(Dark.Gain, Dark.Page, 0.24)
	comparisonBestInk   = mix(Dark.Gain, Dark.Text, 0.72)
	comparisonWorstFill = mix(Dark.Loss, Dark.Page, 0.24)
	comparisonWorstInk  = mix(Dark.Loss, Dark.Text, 0.72)
)

func drawComparison(s Surface, b *ComparisonBody, left, top, right, bottom float64) {
	const (
		gap        = 16.0 // between columns
		nameSize   = 30.0
		symbolSize = 24.0
		valueSize  = 54.0
		labelSize  = 21.0
		groupSize  = 24.0
		detailSize = 20.0
		rowSize    = 30.0
		cellSize   = 42.0
		groupH     = 62.0
		maxRowH    = 92.0
		cellGap    = 5.0 // above and below a cell's box
	)
	n := len(b.Companies)
	if n == 0 {
		return
	}
	width := right - left
	labelW := math.Round(width * 0.31)
	if n > 2 {
		labelW = math.Round(width * 0.25)
	}
	colW := (width - labelW - float64(float64(n)*gap)) / float64(n)
	xOf := func(i int) float64 { return left + labelW + gap + float64(float64(i)*(colW+gap)) }

	// The heads. Every column keeps the same sizes, so none looks favored.
	names, values := make([]string, n), make([]string, n)
	for i := range b.Companies {
		values[i] = b.Companies[i].Value
		names[i] = strings.TrimSpace(b.Companies[i].Name)
	}
	ns := fitSize(s, SansSemiBold, nameSize, 22, colW, names...)
	vs := fitSize(s, SansSemiBold, valueSize, 24, colW, values...)
	nameBase := top + comparisonPlate + 24 + float64(nameSize*capHeight)
	symbolBase := nameBase + 14 + float64(symbolSize*capHeight)
	valueBase := symbolBase + 26 + float64(valueSize*capHeight)
	labelBase := valueBase + 14 + float64(labelSize*capHeight)
	for i := range b.Companies {
		c := &b.Companies[i]
		x := xOf(i)
		cx := x + float64(colW/2)
		drawCompanyMark(s, c, cx-comparisonPlate/2, top, comparisonPlate)
		s.Text(cx, nameBase, SansSemiBold, ns, Dark.Text, strings.Join(Wrap(s, SansSemiBold, ns, colW, names[i], 1), ""), AlignCenter)
		s.Text(cx, symbolBase, SansMedium, symbolSize, Dark.Muted, fitLine(s, symbolSize, colW, c.Symbol), AlignCenter)
		s.Text(cx, valueBase, SansSemiBold, vs, Dark.Text, c.Value, AlignCenter)
		s.Text(cx, labelBase, SansMedium, labelSize, Dark.Muted, fitLine(s, labelSize, colW, c.ValueLabel), AlignCenter)
	}

	// The rows share what is left.
	rows := 0
	for i := range b.Groups {
		rows += len(b.Groups[i].Rows)
	}
	if rows == 0 {
		return
	}
	y := labelBase + 30
	rowH := min(maxRowH, (bottom-y-float64(float64(len(b.Groups))*groupH))/float64(rows))
	for gi := range b.Groups {
		g := &b.Groups[gi]
		base := y + groupH - 18
		s.Text(left, base, SansSemiBold, groupSize, Dark.Gold, fitLine(s, groupSize, labelW, g.Title), AlignLeft)
		for i, d := range g.Details[:min(len(g.Details), n)] {
			s.Text(xOf(i)+float64(colW/2), base, SansRegular, detailSize, Dark.Muted, fitLine(s, detailSize, colW, d), AlignCenter)
		}
		y += groupH
		s.Line(left, y, right, y, hairline, goldHair, 0)
		// One size for the whole group, with room for the tick.
		var figures []string
		for ri := range g.Rows {
			for _, c := range g.Rows[ri].Cells {
				figures = append(figures, c.Text)
			}
		}
		size := fitSize(s, SansSemiBold, cellSize, 18, colW-2*comparisonPad-comparisonTick-comparisonTickGap, figures...)
		for ri := range g.Rows {
			drawComparisonRow(s, &g.Rows[ri], comparisonColumns{
				left: left, labelW: labelW, colW: colW, xOf: xOf, gap: cellGap,
				rowSize: rowSize, detailSize: detailSize, cellSize: size,
			}, y, rowH)
			y += rowH
			if ri < len(g.Rows)-1 {
				s.Line(left, y, right, y, hairline, Dark.Rule, 0)
			}
		}
	}
}

type comparisonColumns struct {
	left, labelW, colW            float64
	xOf                           func(int) float64
	gap                           float64
	rowSize, detailSize, cellSize float64
}

func drawComparisonRow(s Surface, r *ComparisonRow, c comparisonColumns, y, h float64) {
	mid := y + float64(h/2)
	ls := fitSize(s, SansMedium, c.rowSize, 20, c.labelW, r.Label)
	base := mid + float64(ls*capHeight/2)
	if r.Detail != "" {
		block := float64(ls*capHeight) + 13 + float64(c.detailSize*capHeight)
		base = mid - float64(block/2) + float64(ls*capHeight)
		s.Text(c.left, base+13+float64(c.detailSize*capHeight), SansRegular, c.detailSize, Dark.Muted, fitLine(s, c.detailSize, c.labelW, r.Detail), AlignLeft)
	}
	s.Text(c.left, base, SansMedium, ls, Dark.Text, fitLine(s, ls, c.labelW, r.Label), AlignLeft)

	for i, cell := range r.Cells {
		x := c.xOf(i)
		ink := Dark.Text
		switch cell.Tone {
		case ToneBest:
			ink = comparisonBestInk
			s.FillRect(x, y+c.gap, c.colW, h-2*c.gap, comparisonBestFill)
		case ToneWorst:
			ink = comparisonWorstInk
			s.FillRect(x, y+c.gap, c.colW, h-2*c.gap, comparisonWorstFill)
		}
		cx := x + float64(c.colW/2)
		half := float64(s.Measure(SansSemiBold, c.cellSize, cell.Text) / 2)
		if cell.Tone == ToneBest {
			// A wide figure moves left as far as its tick needs.
			cx = min(cx, x+c.colW-comparisonPad-comparisonTick-comparisonTickGap-half)
		}
		s.Text(cx, mid+float64(c.cellSize*capHeight/2), SansSemiBold, c.cellSize, ink, cell.Text, AlignCenter)
		if cell.Tone == ToneBest {
			tx := cx + half + comparisonTickGap
			s.Polyline([][2]float64{{tx, mid + 1}, {tx + 7, mid + 8}, {tx + comparisonTick, mid - 8}}, 4, ink)
		}
	}
}

// drawCompanyMark draws the logo, whole and centered on its plate, or the
// company's initial.
func drawCompanyMark(s Surface, c *ComparisonCompany, x, y, plate float64) {
	scale := plate / comparisonPlate
	var img image.Image
	if len(c.Logo) > 0 {
		img, _, _ = image.Decode(bytes.NewReader(c.Logo))
	}
	if img == nil || img.Bounds().Empty() {
		s.FillRect(x, y, plate, plate, Dark.Elevated)
		size := float64(46 * scale)
		s.Text(x+float64(plate/2), y+float64(plate/2)+float64(size*capHeight/2), SansSemiBold, size, Dark.Text, c.Initial, AlignCenter)
		return
	}
	w, h := float64(img.Bounds().Dx()), float64(img.Bounds().Dy())
	// A logo that brings its own background fills the plate; one without needs
	// air around it.
	inset := 0.0
	if _, _, _, a := img.At(img.Bounds().Min.X, img.Bounds().Min.Y).RGBA(); a < 0xFFFF {
		inset = float64(10 * scale)
	}
	if inset > 0 || w != h {
		s.FillRect(x, y, plate, plate, color.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF})
	}
	k := (plate - float64(2*inset)) / max(w, h)
	w, h = float64(w*k), float64(h*k)
	s.Image(img, x+float64((plate-w)/2), y+float64((plate-h)/2), w, h)
}
