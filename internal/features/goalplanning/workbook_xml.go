package goalplanning

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A spreadsheet file with one sheet, written by hand. Every formula is stored
// with its result as a number, because a mail preview shows what is stored and
// calculates nothing. A text is an inline string, which no spreadsheet reads as
// a formula.

const (
	linesNone   = ""
	linesBottom = "bottom"
	linesAll    = "all"
)

const (
	colorInk   = "FF111827"
	colorNavy  = "FF0F1B2D"
	colorGold  = "FF81602A"
	colorMuted = "FF5B6475"
	colorLine  = "FFD9D5CB"
	colorCream = "FFFBF3DF" // what the user fills in
	colorTile  = "FFF6F4EE"
	colorLate  = "FFA8321F"
	colorGood  = "FF1F6B45"
)

// cellStyle is how a cell looks. The zero value of a field is the default.
type cellStyle struct {
	size   int // 0: 10 points
	bold   bool
	color  string
	fill   string
	lines  string
	format string // number format
	align  string // horizontal
	wrap   bool
	top    bool // at the top of its row, else in the middle
}

// sheetCell is a cell with a text, a number or nothing in it. With a formula,
// value is its result.
type sheetCell struct {
	value   any // nil, string or float64
	formula string
	style   cellStyle
}

// sheetBuilder collects the cells of a sheet, in columns A to Z.
type sheetBuilder struct {
	rows    map[int]map[byte]sheetCell
	heights map[int]float64
	merges  []string
	styles  []cellStyle
}

func newSheetBuilder() *sheetBuilder {
	return &sheetBuilder{rows: map[int]map[byte]sheetCell{}, heights: map[int]float64{}, styles: []cellStyle{{}}}
}

func (b *sheetBuilder) set(column byte, row int, c sheetCell) {
	if b.rows[row] == nil {
		b.rows[row] = map[byte]sheetCell{}
	}
	b.rows[row][column] = c
}

// span sets a cell that runs on to the column last.
func (b *sheetBuilder) span(first, last byte, row int, c sheetCell) {
	b.set(first, row, c)
	for column := first + 1; column <= last; column++ {
		b.set(column, row, sheetCell{style: c.style})
	}
	b.merges = append(b.merges, cellName(first, row)+":"+cellName(last, row))
}

func cellName(column byte, row int) string { return string(rune(column)) + strconv.Itoa(row) }

func (b *sheetBuilder) styleIndex(s cellStyle) int {
	if i := slices.Index(b.styles, s); i >= 0 {
		return i
	}
	b.styles = append(b.styles, s)
	return len(b.styles) - 1
}

const defaultRowHeight = 18

// sheetData is the <sheetData> element. It numbers the styles on the way, so
// stylesXML comes after it.
func (b *sheetBuilder) sheetData() string {
	var out strings.Builder
	out.WriteString("<sheetData>")
	for _, row := range sortedKeys(b.rows) {
		height, ok := b.heights[row]
		if !ok {
			height = defaultRowHeight
		}
		fmt.Fprintf(&out, `<row r="%d" ht="%g" customHeight="1">`, row, height)
		for _, column := range sortedKeys(b.rows[row]) {
			c := b.rows[row][column]
			writeCell(&out, cellName(column, row), b.styleIndex(c.style), c)
		}
		out.WriteString("</row>")
	}
	out.WriteString("</sheetData>")
	return out.String()
}

func sortedKeys[K int | byte, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func writeCell(out *strings.Builder, name string, style int, c sheetCell) {
	formula := ""
	if c.formula != "" {
		formula = "<f>" + escapeXML(c.formula) + "</f>"
	}
	switch value := c.value.(type) {
	case string:
		if c.formula != "" {
			fmt.Fprintf(out, `<c r="%s" s="%d" t="str">%s<v>%s</v></c>`, name, style, formula, cellText(value))
			return
		}
		fmt.Fprintf(out, `<c r="%s" s="%d" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, name, style, cellText(value))
	case float64:
		fmt.Fprintf(out, `<c r="%s" s="%d">%s<v>%s</v></c>`, name, style, formula, strconv.FormatFloat(value, 'g', -1, 64))
	default:
		fmt.Fprintf(out, `<c r="%s" s="%d"/>`, name, style)
	}
}

// spreadsheetEscape is how a spreadsheet writes a character by its number.
var spreadsheetEscape = regexp.MustCompile(`_(x[0-9A-Fa-f]{4}_)`)

// mostCharacters in a text. A cell holds 32,767.
const mostCharacters = 1000

func shortened(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return string(r[:most-1]) + "…"
	}
	return s
}

// cellText is s as typed, but for its length.
func cellText(s string) string {
	return escapeXML(spreadsheetEscape.ReplaceAllString(shortened(s, mostCharacters), "_x005F_$1"))
}

// escapeXML also replaces the characters XML cannot hold.
func escapeXML(s string) string {
	var out strings.Builder
	_ = xml.EscapeText(&out, []byte(s)) // a strings.Builder takes everything
	return out.String()
}

// indexOf is where item is in list, added at the end when it is not there yet.
func indexOf(list *[]string, item string) int {
	if i := slices.Index(*list, item); i >= 0 {
		return i
	}
	*list = append(*list, item)
	return len(*list) - 1
}

// firstNumberFormat is the first id that is not one of Excel's own formats.
const firstNumberFormat = 164

// stylesXML is the workbook's styles. The two differential styles are for late
// and for good.
func (b *sheetBuilder) stylesXML() string {
	line := func(side string) string {
		return `<` + side + ` style="thin"><color rgb="` + colorLine + `"/></` + side + `>`
	}
	borders := []string{
		`<border><left/><right/><top/><bottom/><diagonal/></border>`,
		`<border><left/><right/><top/>` + line("bottom") + `<diagonal/></border>`,
		`<border>` + line("left") + line("right") + line("top") + line("bottom") + `<diagonal/></border>`,
	}
	borderOf := map[string]int{linesNone: 0, linesBottom: 1, linesAll: 2}
	// The first two fills have a fixed meaning.
	fills := []string{`<fill><patternFill patternType="none"/></fill>`, `<fill><patternFill patternType="gray125"/></fill>`}
	var fonts, formats, cells []string
	for _, s := range b.styles {
		size, color, bold := s.size, s.color, ""
		if size == 0 {
			size = 10
		}
		if color == "" {
			color = colorInk
		}
		if s.bold {
			bold = "<b/>"
		}
		font := indexOf(&fonts, `<font>`+bold+`<sz val="`+strconv.Itoa(size)+`"/><color rgb="`+color+`"/><name val="Calibri"/></font>`)
		fill, format := 0, 0
		if s.fill != "" {
			fill = indexOf(&fills, `<fill><patternFill patternType="solid"><fgColor rgb="`+s.fill+`"/></patternFill></fill>`)
		}
		if s.format != "" {
			format = firstNumberFormat + indexOf(&formats, s.format)
		}
		align := `<alignment vertical="center"`
		if s.top {
			align = `<alignment vertical="top"`
		}
		if s.align != "" {
			align += ` horizontal="` + s.align + `"`
		}
		if s.wrap {
			align += ` wrapText="1"`
		}
		cells = append(cells, fmt.Sprintf(`<xf numFmtId="%d" fontId="%d" fillId="%d" borderId="%d" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1">%s/></xf>`,
			format, font, fill, borderOf[s.lines], align))
	}
	for i, format := range formats {
		formats[i] = `<numFmt numFmtId="` + strconv.Itoa(firstNumberFormat+i) + `" formatCode="` + escapeXML(format) + `"/>`
	}
	list := func(name string, items []string) string {
		if len(items) == 0 {
			return ""
		}
		return fmt.Sprintf(`<%s count="%d">%s</%s>`, name, len(items), strings.Join(items, ""), name)
	}
	return xml.Header + `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		list("numFmts", formats) + list("fonts", fonts) + list("fills", fills) + list("borders", borders) +
		`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		list("cellXfs", cells) +
		`<dxfs count="2"><dxf><font><color rgb="` + colorLate + `"/></font></dxf><dxf><font><color rgb="` + colorGood + `"/></font></dxf></dxfs></styleSheet>`
}

// The differential styles of stylesXML.
const (
	dxfLate = 0
	dxfGood = 1
)

// sheetColumn is a run of columns with one width.
type sheetColumn struct {
	first, last byte
	width       float64
	hidden      bool
}

// colorRule colors the cells of area that compare with value. Not a formula: Numbers shows a
// warning in place of the color.
type colorRule struct {
	area, operator, value string
	dxf                   int
}

// inputRule limits what can be typed into the cells of area. It is a list when
// list has something in it, else a whole number from low to high, else, without
// high, a number from low up, or above low.
type inputRule struct {
	area, list, message string
	low, high           int
	above               bool
}

// workbookFile is the sheet with all that belongs around it.
type workbookFile struct {
	name      string // of the sheet: letters only
	cells     *sheetBuilder
	columns   []sheetColumn
	colors    []colorRule
	inputs    []inputRule
	printArea string // like $A$1:$J$40
	onePage   bool   // fits on one page, else only as wide as one
}

func (f *workbookFile) sheetXML() string {
	var out strings.Builder
	out.WriteString(xml.Header + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<sheetPr><pageSetUpPr fitToPage="1"/></sheetPr><sheetViews><sheetView showGridLines="0" workbookViewId="0"/></sheetViews><cols>`)
	for _, c := range f.columns {
		hidden := ""
		if c.hidden {
			hidden = ` hidden="1"`
		}
		fmt.Fprintf(&out, `<col min="%d" max="%d" width="%g"%s customWidth="1"/>`, c.first-'A'+1, c.last-'A'+1, c.width, hidden)
	}
	out.WriteString("</cols>" + f.cells.sheetData())
	fmt.Fprintf(&out, `<mergeCells count="%d">`, len(f.cells.merges))
	for _, m := range f.cells.merges {
		out.WriteString(`<mergeCell ref="` + m + `"/>`)
	}
	out.WriteString("</mergeCells>")
	for i, c := range f.colors {
		fmt.Fprintf(&out, `<conditionalFormatting sqref="%s"><cfRule type="cellIs" operator="%s" dxfId="%d" priority="%d"><formula>%s</formula></cfRule></conditionalFormatting>`,
			c.area, c.operator, c.dxf, i+1, escapeXML(c.value))
	}
	fmt.Fprintf(&out, `<dataValidations count="%d">`, len(f.inputs))
	for _, r := range f.inputs {
		kind, rule := `type="decimal" operator="greaterThanOrEqual"`, fmt.Sprintf("<formula1>%d</formula1>", r.low)
		switch {
		case r.list != "":
			kind, rule = `type="list"`, `<formula1>"`+r.list+`"</formula1>`
		case r.high != 0:
			kind = `type="whole"`
			rule = fmt.Sprintf("<formula1>%d</formula1><formula2>%d</formula2>", r.low, r.high)
		case r.above:
			kind = `type="decimal" operator="greaterThan"`
		}
		fmt.Fprintf(&out, `<dataValidation %s allowBlank="1" showErrorMessage="1" error="%s" sqref="%s">%s</dataValidation>`,
			kind, escapeXML(r.message), r.area, rule)
	}
	height := 0
	if f.onePage {
		height = 1
	}
	fmt.Fprintf(&out, `</dataValidations><printOptions horizontalCentered="1"/><pageMargins left="0.4" right="0.4" top="0.5" bottom="0.5" header="0.2" footer="0.2"/>`+
		`<pageSetup paperSize="9" orientation="portrait" fitToWidth="1" fitToHeight="%d"/></worksheet>`, height)
	return out.String()
}

// bytes is the file. It is stored without compression and with a fixed date, so
// the same sheet is always the same file, whatever made it.
func (f *workbookFile) bytes() ([]byte, error) {
	sheet := f.sheetXML() // numbers the styles
	const (
		types = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
		parts = "application/vnd.openxmlformats-officedocument.spreadsheetml."
		rels  = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`
	)
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, part := range []struct{ name, content string }{
		{"[Content_Types].xml", xml.Header + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/xl/workbook.xml" ContentType="` + parts + `sheet.main+xml"/>` +
			`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="` + parts + `worksheet+xml"/>` +
			`<Override PartName="/xl/styles.xml" ContentType="` + parts + `styles+xml"/></Types>`},
		{"_rels/.rels", xml.Header + rels + `<Relationship Id="rId1" Type="` + types + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"xl/workbook.xml", xml.Header + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="` + types + `">` +
			`<sheets><sheet name="` + f.name + `" sheetId="1" r:id="rId1"/></sheets>` +
			`<definedNames><definedName name="_xlnm.Print_Area" localSheetId="0">` + f.name + `!` + f.printArea + `</definedName></definedNames>` +
			`<calcPr calcId="191029" fullCalcOnLoad="1"/></workbook>`},
		{"xl/_rels/workbook.xml.rels", xml.Header + rels + `<Relationship Id="rId1" Type="` + types + `/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="` + types + `/styles" Target="styles.xml"/></Relationships>`},
		{"xl/styles.xml", f.cells.stylesXML()},
		{"xl/worksheets/sheet1.xml", sheet},
	} {
		// CreateRaw puts the sizes before the content. CreateHeader puts them
		// after it, which readers of a stream refuse without compression.
		content := []byte(part.content)
		size := uint64(len(content))
		w, err := z.CreateRaw(&zip.FileHeader{
			Name: part.name, Method: zip.Store, CRC32: crc32.ChecksumIEEE(content), CompressedSize64: size, UncompressedSize64: size,
			CreatorVersion: 20, ReaderVersion: 20, ModifiedDate: 0x21, // the first day there is
		})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(content); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
