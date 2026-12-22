// The content-stream interpreter. Its plain text follows pypdf's extract_text step by step, because the Python
// reader was tuned on what pypdf returns: after every positioning operator and every shown string the text
// matrix is compared with where it was at the last check, a vertical move of more than 0.8 of the type size ends
// the line, a horizontal move past the shown text plus a space adds a space. pypdf does not advance the text
// matrix as glyphs are shown, and neither does this check. The layout runs follow the true text matrix.

package parse

import (
	"math"
	"strings"

	"github.com/ledongthuc/pdf"
)

// gstate is the graphics and text state the reader follows.
type gstate struct {
	ctm                mat
	font               *fontInfo
	fs, tc, tw, th, tl float64
	resources          pdf.Value
	fonts              map[string]*fontInfo
	formDepth          int
}

// pageReader reads the text of one page.
type pageReader struct {
	g       gstate
	tm, tlm mat
	ptm     mat
	stack   []gstate
	text    strings.Builder
	outLast byte
	tmPrev  mat
	cmPrev  mat
	strW    float64
	strH    float64
	memoTm  mat
	memoCm  mat
	out     strings.Builder
	sink    *lineSink
	runs    *[]pdfRun
	extra   mat
}

const (
	// maxForms is how many forms one page may draw. A form can draw itself, and more than once.
	maxForms = 10000
	// maxSaved is how many graphics states may be saved at once.
	maxSaved = 10000
)

// lineSink collects printed lines from the visitor, shared by a page and the forms it draws, with what the page may
// still cost.
type lineSink struct {
	l       *limits
	forms   int
	cur     strings.Builder
	posSet  bool
	curY    float64
	curSize float64
	lines   []pdfLine
}

// lastChar is the last character of everything output so far plus the pending text, 0 when there is none.
func (p *pageReader) lastChar() byte {
	if t := p.text.String(); t != "" {
		return t[len(t)-1]
	}
	return p.outLast
}

// visit receives flushed text, as pypdf's visitor_text does, and cuts it into printed lines.
func (p *pageReader) visit(text string) {
	k := p.sink
	for i, part := range strings.Split(text, "\n") {
		if i > 0 {
			k.flushLine()
		}
		if strip(part) != "" && !k.posSet {
			k.posSet = true
			k.curY = p.memoTm[5]*p.memoCm[3] + p.memoCm[5]
			scale := math.Abs(p.memoTm[3])
			if scale == 0 {
				scale = math.Abs(p.memoTm[0])
			}
			if scale == 0 {
				scale = 1
			}
			k.curSize = math.Round(p.g.fs*scale*10) / 10
		}
		k.cur.WriteString(part)
	}
}

// flushLine ends the current printed line.
func (k *lineSink) flushLine() {
	if t := squash(k.cur.String()); t != "" {
		k.l.made(nodePart)
		k.lines = append(k.lines, pdfLine{text: t, y: k.curY, size: k.curSize})
	}
	k.cur.Reset()
	k.posSet = false
}

// output moves text to the output and the visitor.
func (p *pageReader) output(text string) {
	if text != "" {
		p.outLast = text[len(text)-1]
	}
	p.sink.l.wrote(len(text))
	p.out.WriteString(text)
	p.visit(text)
}

// flushText outputs the pending text and remembers where the next text starts.
func (p *pageReader) flushText() {
	p.output(p.text.String())
	p.text.Reset()
	p.memoTm, p.memoCm = p.ptm, p.g.ctm
}

// scales returns the horizontal and vertical scale of a matrix.
func scales(m mat) (float64, float64) {
	return math.Hypot(m[0], m[1]), math.Hypot(m[2], m[3])
}

// check compares the text position with the last check: a new line, a space, or nothing.
func (p *pageReader) check(strW float64) {
	prev, m := p.tmPrev.mul(p.cmPrev), p.ptm.mul(p.g.ctm)
	dx, dy := m[4]-prev[4], m[5]-prev[5]
	spx, spy := scales(prev)
	_, sy := scales(m)
	last := p.lastChar()
	space := 250.0
	if p.g.font != nil {
		space = p.g.font.space
	}
	switch {
	case last == 0:
	case math.Abs(dy) > 0.8*math.Min(p.strH*spy, p.g.fs*sy):
		if last != '\n' {
			p.output(p.text.String() + "\n")
			p.text.Reset()
		}
	case dx >= (p.g.fs*space/1000+strW)*spx && last != ' ':
		p.text.WriteString(" ")
	}
	p.tmPrev, p.cmPrev = p.ptm, p.g.ctm
	if p.text.Len() == 0 {
		p.memoTm, p.memoCm = p.ptm, p.g.ctm
	}
}

// moved finishes a positioning operator: the shown widths are handed to the check and start again.
func (p *pageReader) moved() {
	w := p.strW
	p.strW = 0
	p.check(w)
}

// font returns the font of a resource name.
func (p *pageReader) font(name string) *fontInfo {
	if f, ok := p.g.fonts[name]; ok {
		return f
	}
	v := p.g.resources.Key("Font").Key(name)
	var f *fontInfo
	if v.Kind() == pdf.Dict {
		f = loadFont(p.sink.l, v)
	}
	p.g.fonts[name] = f
	return f
}

// decode splits a shown string into character codes and its text.
func (f *fontInfo) decode(raw string) (string, []int) {
	per := 1
	if f.twoByte {
		per = 2
	}
	if f.cmap != nil {
		return f.cmap.decode(raw, per, f.char)
	}
	var codes []int
	for i := 0; i+per <= len(raw); i += per {
		c := int(raw[i])
		if per == 2 {
			c = c<<8 | int(raw[i+1])
		}
		codes = append(codes, c)
	}
	if per == 2 && !f.byByte {
		return f.enc.Decode(raw), codes
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if d := f.char(raw[i : i+1]); d != "\ufffd" || per == 2 {
			b.WriteString(d)
		} else {
			b.WriteRune(rune(raw[i]))
		}
	}
	return b.String(), codes
}

// show handles one shown string.
func (p *pageReader) show(raw string) {
	f := p.g.font
	if f == nil {
		return
	}
	text, codes := f.decode(raw)
	glyphs, adv := 0.0, 0.0
	for _, c := range codes {
		w := f.width(c)
		glyphs += w / 1000 * p.g.fs
		a := w/1000*p.g.fs + p.g.tc
		if !f.twoByte && c == 32 {
			a += p.g.tw
		}
		adv += a * p.g.th
	}
	m := p.tm.mul(p.g.ctm).mul(p.extra)
	if strip(text) != "" {
		sx, sy := scales(m)
		p.sink.l.made(nodePart)
		*p.runs = append(*p.runs, pdfRun{text: text, x: m[4], y: m[5], w: adv * sx, fontSize: p.g.fs * sy})
	}
	p.tm = mat{1, 0, 0, 1, adv, 0}.mul(p.tm)
	p.text.WriteString(text)
	p.strW += glyphs
	p.strH = p.g.fs
	p.check(0)
}

// nums reads the operands of an operator as numbers.
func nums(args []pdf.Value) []float64 {
	out := make([]float64, len(args))
	for i, a := range args {
		out[i] = a.Float64()
	}
	return out
}

// translate moves both text matrices.
func (p *pageReader) translate(tx, ty float64) {
	p.tlm = mat{1, 0, 0, 1, tx, ty}.mul(p.tlm)
	p.tm = p.tlm
	p.ptm = mat{1, 0, 0, 1, tx, ty}.mul(p.ptm)
}

// textOp handles the text-showing and text-positioning operators, it reports whether it knew the operator.
func (p *pageReader) textOp(op string, args []pdf.Value) bool {
	return p.moveOp(op, nums(args)) || p.showOp(op, args)
}

// moveOp handles the text-object and text-positioning operators.
func (p *pageReader) moveOp(op string, n []float64) bool {
	switch {
	case op == "BT":
		p.tm, p.tlm, p.ptm = identity, identity, identity
		p.flushText()
	case op == "ET":
		p.flushText()
	case (op == "Td" || op == "TD") && len(n) == 2:
		if op == "TD" {
			p.g.tl = -n[1]
		}
		p.translate(n[0], n[1])
		p.moved()
	case op == "Tm" && len(n) == 6:
		p.tm, p.tlm, p.ptm = mat(n), mat(n), mat(n)
		p.moved()
	case op == "T*":
		p.nextLine()
	default:
		return false
	}
	return true
}

// showOp handles the text-showing operators.
func (p *pageReader) showOp(op string, args []pdf.Value) bool {
	switch {
	case op == "Tj" && len(args) == 1:
		p.show(args[0].RawString())
	case op == "'" && len(args) == 1:
		p.nextLine()
		p.show(args[0].RawString())
	case op == "\"" && len(args) == 3:
		p.g.tw, p.g.tc = args[0].Float64(), args[1].Float64()
		p.nextLine()
		p.show(args[2].RawString())
	case op == "TJ" && len(args) == 1:
		p.showArray(args[0])
	default:
		return false
	}
	return true
}

// nextLine moves to the start of the next line.
func (p *pageReader) nextLine() {
	p.translate(0, -p.g.tl)
	p.moved()
}

// showArray handles TJ: strings, and numbers that move the text back (or forward far enough to be a space).
func (p *pageReader) showArray(a pdf.Value) {
	space := 250.0
	if p.g.font != nil {
		space = p.g.font.space
	}
	for i := 0; i < a.Len(); i++ {
		p.sink.l.tick(1)
		x := a.Index(i)
		if x.Kind() == pdf.String {
			p.show(x.RawString())
			continue
		}
		v := x.Float64()
		p.tm = mat{1, 0, 0, 1, -v / 1000 * p.g.fs * p.g.th, 0}.mul(p.tm)
		if t := p.text.String(); math.Abs(v) >= 0.95*space && t != "" && !strings.HasSuffix(t, " ") {
			p.text.WriteString(" ")
			p.strW += space / 1000 * p.g.fs
			p.strH = p.g.fs
			p.check(0)
		}
	}
}

// stateOp handles the state operators, it reports whether it knew the operator.
func (p *pageReader) stateOp(op string, args []pdf.Value) bool {
	n := nums(args)
	return p.graphicsOp(op, n) || p.textStateOp(op, args, n)
}

// graphicsOp handles saving, restoring and transforming the graphics state.
func (p *pageReader) graphicsOp(op string, n []float64) bool {
	switch {
	case op == "q":
		if len(p.stack) >= maxSaved {
			refuse(tooOdd)
		}
		p.stack = append(p.stack, p.g)
	case op == "Q":
		if k := len(p.stack); k > 0 {
			p.g, p.stack = p.stack[k-1], p.stack[:k-1]
		}
	case op == "cm" && len(n) == 6:
		p.output(p.text.String())
		p.text.Reset()
		p.g.ctm = mat(n).mul(p.g.ctm)
		p.memoTm, p.memoCm = p.ptm, p.g.ctm
	default:
		return false
	}
	return true
}

// textStateOp handles the text state operators.
func (p *pageReader) textStateOp(op string, args []pdf.Value, n []float64) bool {
	switch {
	case op == "Tc" && len(n) == 1:
		p.g.tc = n[0]
	case op == "Tw" && len(n) == 1:
		p.g.tw = n[0]
	case op == "Tz" && len(n) == 1:
		p.g.th = n[0] / 100
	case op == "TL" && len(n) == 1:
		p.g.tl = n[0]
	case op == "Tf" && len(args) == 2:
		if p.text.Len() > 0 {
			p.output(p.text.String())
		}
		p.text.Reset()
		p.memoTm, p.memoCm = p.ptm, p.g.ctm
		p.g.font, p.g.fs = p.font(args[0].Name()), n[1]
	default:
		return false
	}
	return true
}

// run interprets a content stream.
func (p *pageReader) run(strm pdf.Value) {
	guardStream(p.sink.l, strm, maxStream)
	pdf.Interpret(strm, func(stk *pdf.Stack, op string) {
		p.sink.l.tick(1 + stk.Len())
		args := make([]pdf.Value, stk.Len())
		for i := len(args) - 1; i >= 0; i-- {
			args[i] = stk.Pop()
		}
		if p.stateOp(op, args) || p.textOp(op, args) {
			return
		}
		if op == "Do" && len(args) == 1 {
			p.form(args[0].Name())
		}
	})
}

// form reads the text of a form XObject the way pypdf does: on a line of its own, read by a fresh reader whose
// lines go to the same visitor, and then handed to the visitor once more as one piece of text.
func (p *pageReader) form(name string) {
	x := p.g.resources.Key("XObject").Key(name)
	if x.Key("Subtype").Name() != "Form" || p.g.formDepth >= 8 {
		return
	}
	if p.sink.forms++; p.sink.forms > maxForms {
		refuse(tooOdd)
	}
	p.output(p.text.String())
	if p.outLast != '\n' && p.outLast != 0 {
		p.output("\n")
	}
	extra := identity
	if m := x.Key("Matrix"); m.Len() == 6 {
		for i := range extra {
			extra[i] = m.Index(i).Float64()
		}
	}
	sub := newReader(p.g.resources, p.sink, p.runs, extra.mul(p.g.ctm).mul(p.extra))
	sub.g.formDepth = p.g.formDepth + 1
	if r := x.Key("Resources"); r.Kind() == pdf.Dict {
		sub.g.resources = r
	}
	attempt(func() { sub.run(x) })
	if sub.text.Len() > 0 {
		sub.output(sub.text.String())
	}
	p.output(sub.out.String())
	p.text.Reset()
	p.memoTm, p.memoCm = p.ptm, p.g.ctm
}

// attempt runs a reader and keeps what it read before a fault in the file. A budget that is spent ends it all.
func attempt(fn func()) {
	defer func() { passStop(recover()) }()
	fn()
}

// newReader starts a reader with fresh text state.
func newReader(res pdf.Value, sink *lineSink, runs *[]pdfRun, extra mat) *pageReader {
	return &pageReader{g: gstate{ctm: identity, th: 1, resources: res, fonts: map[string]*fontInfo{}},
		tm: identity, tlm: identity, ptm: identity, tmPrev: identity, cmPrev: identity, memoTm: identity,
		memoCm: identity, sink: sink, runs: runs, extra: extra}
}

// readPage returns the printed lines of a page and its layout rendering. A page whose content cannot be
// interpreted keeps what was read before the fault.
func readPage(l *limits, pg pdf.Page) (lines []pdfLine, layout string) {
	var runs []pdfRun
	p := newReader(pg.Resources(), &lineSink{l: l}, &runs, identity)
	attempt(func() {
		if c := pg.V.Key("Contents"); !c.IsNull() {
			p.run(c)
		}
	})
	if p.text.Len() > 0 {
		p.output(p.text.String())
	}
	p.sink.flushLine()
	return p.sink.lines, layoutOf(runs)
}
