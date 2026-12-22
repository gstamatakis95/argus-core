// Reading the text of PDF pages. github.com/ledongthuc/pdf (BSD) parses the file, its fonts and their encodings,
// the content streams are interpreted here, the way pypdf's text extraction reads them: a new line when the text
// moves down by more than most of a line, a space when it jumps right by more than a space, and every printed
// line with where it sits on the page and how large its type is. A second, layout rendering places each run of
// text in a fixed-width column by its x position, which is what finds the columns of tables.

package parse

import (
	"bytes"
	"math"
	"sort"
	"strings"

	"github.com/ledongthuc/pdf"
)

// pdfLine is one printed line: its text, its height on the page and the size of its type.
type pdfLine struct {
	text string
	y    float64
	size float64
}

// pdfRun is one shown string in device space, for the layout rendering.
type pdfRun struct {
	text     string
	x, y, w  float64
	fontSize float64
}

// mat is a PDF matrix [a b c d e f].
type mat [6]float64

var identity = mat{1, 0, 0, 1, 0, 0}

// mul is m × n.
func (m mat) mul(n mat) mat {
	return mat{m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3], m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5]}
}

// fontInfo is what the reader needs of a font: how to decode it and how wide its glyphs are.
type fontInfo struct {
	enc     pdf.TextEncoding
	cmap    *toUnicode
	twoByte bool
	width   func(code int) float64
	space   float64
	l       *limits
	byByte  bool
	known   map[string]string
}

// maxKnown is how many decoded codes a font remembers.
const maxKnown = 1 << 16

// char decodes one code by the encoding of the font and remembers it: an encoding may list every difference it has for
// every character.
func (f *fontInfo) char(code string) string {
	s, ok := f.known[code]
	if ok {
		return s
	}
	f.l.tick(64)
	if f.enc != nil {
		s = f.enc.Decode(code)
	}
	if f.known == nil || len(f.known) >= maxKnown {
		f.known = map[string]string{}
	}
	f.known[code] = s
	return s
}

// helvetica holds the widths of Helvetica for codes 32 to 126, for standard fonts that state none.
var helvetica = [95]float64{278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278, 556,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556, 1015, 667, 667, 722, 722, 667, 611,
	778, 722, 278, 500, 667, 556, 833, 722, 778, 667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278,
	278, 469, 556, 333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556, 556, 556, 333,
	500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584}

// standardWidth is the width of a glyph of a standard font that states no widths.
func standardWidth(base string, code int) float64 {
	switch {
	case strings.Contains(base, "Courier"):
		return 600
	case strings.Contains(base, "Helvetica") || strings.Contains(base, "Arial"):
		if code >= 32 && code <= 126 {
			return helvetica[code-32]
		}
		return 556
	}
	return 500
}

// loadFont reads a font dictionary.
func loadFont(l *limits, v pdf.Value) *fontInfo {
	l.tick(tickEvery / 8)
	tu := v.Key("ToUnicode")
	if tu.Kind() == pdf.Stream {
		guardStream(l, tu, maxCMap)
	}
	f := pdf.Font{V: v}
	fi := &fontInfo{enc: f.Encoder(), l: l, byByte: v.Key("Encoding").Kind() == pdf.Dict}
	if tu.Kind() == pdf.Stream {
		fi.cmap = readToUnicode(l, tu, v)
	}
	if v.Key("Subtype").Name() == "Type0" {
		fi.twoByte = true
		fi.width = cidWidths(v.Key("DescendantFonts").Index(0))
	} else {
		base, widths, first := f.BaseFont(), v.Key("Widths"), f.FirstChar()
		scale := 1.0
		if fm := v.Key("FontMatrix"); v.Key("Subtype").Name() == "Type3" && fm.Len() == 6 {
			scale = fm.Index(0).Float64() * 1000
		}
		fi.width = func(code int) float64 {
			if widths.Kind() == pdf.Array {
				if code >= first && code-first < widths.Len() {
					if w := widths.Index(code-first).Float64() * scale; w > 0 {
						return w
					}
				}
				return 500
			}
			return standardWidth(base, code)
		}
	}
	fi.space = fi.width(32)
	if c, ok := fi.cmap.codeOf(" "); ok {
		fi.space = fi.width(c)
	}
	if fi.space <= 0 {
		fi.space = 250
	}
	return fi
}

// maxWidths is how many widths of a CID font are read. A font has at most 65,536 glyphs.
const maxWidths = 1 << 16

// cidWidths reads the W array of a CID font: c [w1 w2 ...] and c1 c2 w entries, DW for the rest and for what comes
// after maxWidths of them.
func cidWidths(d pdf.Value) func(int) float64 {
	dw := 1000.0
	if x := d.Key("DW"); x.Kind() == pdf.Integer || x.Kind() == pdf.Real {
		dw = x.Float64()
	}
	ws := map[int]float64{}
	w, left := d.Key("W"), maxWidths
	for i := 0; i+1 < w.Len() && left > 0; {
		c := int(w.Index(i).Int64())
		if next := w.Index(i + 1); next.Kind() == pdf.Array {
			for k := 0; k < next.Len() && left > 0; k, left = k+1, left-1 {
				ws[c+k] = next.Index(k).Float64()
			}
			left--
			i += 2
			continue
		}
		if i+2 >= w.Len() {
			break
		}
		hi, v := int(w.Index(i+1).Int64()), w.Index(i+2).Float64()
		for k := c; k <= hi && left > 0; k, left = k+1, left-1 {
			ws[k] = v
		}
		left--
		i += 3
	}
	return func(code int) float64 {
		if v, ok := ws[code]; ok {
			return v
		}
		return dw
	}
}

const (
	// maxGap is the most blank lines one gap of the layout becomes, maxIndent the most columns one run is moved right.
	maxGap, maxIndent = 100, 2000
	// maxLayout is the largest layout of one page. A larger one is no page with tables on it.
	maxLayout = 2 << 20
)

// within is a distance as a whole number from 0 to most.
func within(f float64, most int) int {
	switch {
	case f >= float64(most):
		return most
	case f > 0:
		return int(f)
	}
	return 0
}

// layoutOf renders runs in fixed-width columns, top to bottom, with blank lines for large vertical gaps.
func layoutOf(runs []pdfRun) string {
	if len(runs) == 0 {
		return ""
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].y > runs[j].y })
	minX, totalW, totalN := math.Inf(1), 0.0, 0
	for _, r := range runs {
		minX = math.Min(minX, r.x)
		if r.w > 0 {
			totalW += r.w
			totalN += runeLen(r.text)
		}
	}
	cw := 5.0
	if totalN > 0 && totalW > 0 {
		cw = totalW / float64(totalN)
	}
	var rows [][]pdfRun
	for _, r := range runs {
		k := len(rows) - 1
		if k >= 0 && math.Abs(rows[k][0].y-r.y) <= 0.3*math.Min(rows[k][0].fontSize, r.fontSize) {
			rows[k] = append(rows[k], r)
			continue
		}
		rows = append(rows, []pdfRun{r})
	}
	var b bytes.Buffer
	for i, row := range rows {
		if i > 0 {
			fs := math.Max(row[0].fontSize, 1)
			for k := within((rows[i-1][0].y-row[0].y)/(1.2*fs), maxGap); k > 1; k-- {
				b.WriteString("\n")
			}
			b.WriteString("\n")
		}
		b.WriteString(layoutRow(row, minX, cw))
		if b.Len() > maxLayout {
			return ""
		}
	}
	return b.String()
}

// layoutRow renders one row: each run at the column its x position names, set apart from the run before it by
// at least two spaces when the gap between them is wide.
func layoutRow(row []pdfRun, minX, cw float64) string {
	sort.SliceStable(row, func(i, j int) bool { return row[i].x < row[j].x })
	var line []rune
	end := 0.0
	for _, r := range row {
		col := within(math.Round((r.x-minX)/cw), maxIndent)
		want := col
		if len(line) > 0 {
			gap := r.x - end
			switch {
			case gap <= 0.15*r.fontSize:
				want = 0
			case gap > 1.5*cw:
				want = max(col, len(line)+2)
			default:
				want = max(col, len(line)+1)
			}
		}
		for len(line) < want {
			line = append(line, ' ')
		}
		line = append(line, []rune(r.text)...)
		end = r.x + r.w
	}
	return strings.TrimRight(string(line), " ")
}
