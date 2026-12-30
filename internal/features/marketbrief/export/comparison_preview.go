package export

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// The wide comparison, 1200×630: what a link to one unfurls as. It has the
// figures people know best; the full image is a click away.
const (
	previewTop       = 44.0
	previewBottom    = ogH - 40.0
	previewPlate     = 64.0
	previewNameSize  = 32.0
	previewValueSize = 40.0
	previewLabelSize = 27.0
	previewFootSize  = 21.0
	previewRows      = 4
)

// RenderComparisonPreview draws m's comparison as a link preview.
func RenderComparisonPreview(m MarketImage) ([]byte, error) {
	s := NewPNGSurface(ogW, ogH)
	drawComparisonPreview(s, m)
	b, err := s.Encode()
	if err != nil {
		return nil, fmt.Errorf("render comparison preview: %w", err)
	}
	return b, nil
}

func drawComparisonPreview(s Surface, m MarketImage) {
	s.FillRect(0, 0, ogW, ogH, Dark.Page)
	left, right := margin, ogW-margin
	y := drawHeader(s, right, previewTop, ogLogoH, ogBrandSize, m.Edition, ogLabelSize)

	// The site, and in what it leaves the prices' date and the note's last
	// sentence, which is the disclaimer.
	footBase := previewBottom - previewFootSize*descent
	url := displayURL(m.URL)
	s.Text(right, footBase, SansMedium, previewFootSize, Dark.Gold, url, AlignRight)
	dateW := right - left - s.Measure(SansMedium, previewFootSize, url) - 32
	disclaimer := ""
	if note := strings.TrimSuffix(m.Note, "."); note != "" {
		disclaimer = "  ·  " + strings.TrimSpace(note[strings.LastIndex(note, ". ")+1:])
	}
	// Smaller when it is long; the date gives way before the disclaimer does.
	size := fitSize(s, SansMedium, previewFootSize, 16, dateW, m.Date+disclaimer)
	date := fitLine(s, size, dateW-s.Measure(SansMedium, size, disclaimer), m.Date)
	s.Text(left, footBase, SansMedium, size, Dark.Muted, date+disclaimer, AlignLeft)

	b := m.Comparison
	if b == nil || len(b.Companies) == 0 {
		return
	}
	const gap = 16.0
	n := len(b.Companies)
	width := right - left
	labelW := math.Round(width * 0.24)
	colW := (width - labelW - float64(float64(n)*gap)) / float64(n)
	xOf := func(i int) float64 { return left + labelW + gap + float64(float64(i)*(colW+gap)) }

	// The heads: logo, then name, in one line and in one size.
	y += 30
	nameW := colW - previewPlate - 16
	names := make([]string, n)
	for i := range b.Companies {
		names[i] = strings.TrimSpace(b.Companies[i].Name)
	}
	const leastNameSize = 22.0
	// Symbols in place of names when one of those would be cut.
	if slices.ContainsFunc(names, func(name string) bool {
		return name == "" || s.Measure(SansSemiBold, leastNameSize, name) > nameW
	}) {
		for i := range b.Companies {
			names[i] = b.Companies[i].Symbol
		}
	}
	nameSize := fitSize(s, SansSemiBold, previewNameSize, leastNameSize, nameW, names...)
	for i := range b.Companies {
		c := &b.Companies[i]
		name := strings.Join(Wrap(s, SansSemiBold, nameSize, nameW, names[i], 1), "")
		x := xOf(i) + float64((colW-previewPlate-16-s.Measure(SansSemiBold, nameSize, name))/2)
		drawCompanyMark(s, c, x, y, previewPlate)
		s.Text(x+previewPlate+16, y+previewPlate/2+float64(nameSize*capHeight/2), SansSemiBold, nameSize, Dark.Text, name, AlignLeft)
	}
	y += previewPlate + 18

	rows := []ComparisonRow{{Label: b.Companies[0].ValueLabel}}
	for i := range b.Companies {
		rows[0].Cells = append(rows[0].Cells, ComparisonCell{Text: b.Companies[i].Value})
	}
	for i := range b.Groups {
		for _, r := range b.Groups[i].Rows[:min(2, len(b.Groups[i].Rows))] {
			// Which months the first figures cover matters more than what they are.
			if i == 0 {
				r.Detail = b.Groups[i].Title
			}
			rows = append(rows, r)
		}
	}
	rows = rows[:min(len(rows), previewRows)]
	var figures []string
	for i := range rows {
		for _, c := range rows[i].Cells {
			figures = append(figures, c.Text)
		}
	}
	value := fitSize(s, SansSemiBold, previewValueSize, 18, colW-2*comparisonPad-comparisonTick-comparisonTickGap, figures...)
	bottom := footBase - previewFootSize*capHeight - 26
	rowH := (bottom - y) / float64(len(rows))
	s.Line(left, y, right, y, hairline, goldHair, 0)
	for i := range rows {
		drawComparisonRow(s, &rows[i], comparisonColumns{
			left: left, labelW: labelW, colW: colW, xOf: xOf, gap: 5, rowSize: previewLabelSize, detailSize: 18, cellSize: value,
		}, y, rowH)
		y += rowH
		s.Line(left, y, right, y, hairline, Dark.Rule, 0)
	}
}
