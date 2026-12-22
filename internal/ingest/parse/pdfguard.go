// Looking at the streams of a PDF before the PDF library reads them. The library keeps every operand it meets until an
// operator takes them, and it reads whole object streams into memory, so a compressed stream of a few kilobytes that
// holds nothing but numbers can fill the memory of the process. These checks read a stream without keeping it.

package parse

import (
	"bytes"
	"compress/zlib"
	"io"
	"regexp"

	"github.com/ledongthuc/pdf"
)

const (
	// maxStream is the most one content stream may unpack to.
	maxStream = 64 << 20
	// maxCMap is the most a map from codes to text may unpack to. A full one of 65,536 codes takes about 1 MB.
	maxCMap = 4 << 20
	// maxOperands is how many operands may stand in a row without an operator that uses them.
	maxOperands = 1 << 20
	// maxToken is the longest single string, name or number.
	maxToken = 256 << 20
	// maxNested is how many compressions may lie inside each other.
	maxNested = 4
)

// The places operandScan can be in.
const (
	inWords = iota
	inString
	inHex
	inName
	inComment
)

// operandScan counts the operands of a stream that no operator has used yet.
type operandScan struct {
	place int
	depth int
	skip  bool
	count int
	token int
	word  []byte
	names bool
}

// held are the words that leave something on the stack of operands instead of using what is there.
var held = map[string]bool{"null": true, "true": true, "false": true, "dict": true, "currentdict": true,
	"begin": true, "end": true, "def": true, "pop": true}

// next looks at one byte.
func (o *operandScan) next(c byte) {
	if o.token++; o.token > maxToken {
		refuse(tooMuch)
	}
	switch o.place {
	case inString:
		o.inString(c)
	case inHex:
		if c == '>' || c == '<' && o.token == 1 {
			o.enter(inWords)
		}
	case inComment:
		if c == '\n' || c == '\r' {
			o.enter(inWords)
		}
	case inName:
		if endsWord(c) {
			o.enter(inWords)
			o.inWords(c)
		}
	default:
		o.inWords(c)
	}
}

// enter goes to another place, where a new token starts.
func (o *operandScan) enter(place int) {
	o.place, o.token = place, 0
}

// inString looks at a byte of a string in brackets.
func (o *operandScan) inString(c byte) {
	switch {
	case o.skip:
		o.skip = false
	case c == '\\':
		o.skip = true
	case c == '(':
		o.depth++
	case c == ')':
		if o.depth--; o.depth == 0 {
			o.enter(inWords)
		}
	}
}

// inWords looks at a byte outside strings, names and comments.
func (o *operandScan) inWords(c byte) {
	if !endsWord(c) {
		if len(o.word) < 16 {
			o.word = append(o.word, c)
		}
		return
	}
	o.endWord()
	switch c {
	case '(':
		o.depth = 1
		o.enter(inString)
	case '<':
		o.enter(inHex)
	case '/':
		o.enter(inName)
	case '%':
		o.enter(inComment)
		return
	case '[':
	default:
		return
	}
	o.add()
}

// endWord ends a number or a keyword. An operator uses every operand before it, unless the stream gives names a meaning
// of their own, because then any word may stand for an operand.
func (o *operandScan) endWord() {
	o.token = 0
	if len(o.word) == 0 {
		return
	}
	w := string(o.word)
	o.word = o.word[:0]
	o.names = o.names || w == "def"
	if o.names || held[w] || bytes.IndexByte([]byte("+-.0123456789"), w[0]) >= 0 {
		o.add()
		return
	}
	o.count = 0
}

// add counts one operand.
func (o *operandScan) add() {
	if o.count++; o.count > maxOperands {
		refuse(tooMuch)
	}
}

// endsWord tells whether a byte is white space or a delimiter of PDF.
func endsWord(c byte) bool {
	return bytes.IndexByte([]byte("\x00\t\n\f\r ()<>[]{}/%"), c) >= 0
}

// scanStream reads a stream to its end and refuses the file when it is larger than most, or holds more operands in a
// row than any page needs. A stream that breaks off is left for the library to judge.
func scanStream(l *limits, r io.Reader, most int64) {
	var o operandScan
	buf := make([]byte, 32<<10)
	for size := int64(0); ; {
		n, err := r.Read(buf)
		for _, c := range buf[:n] {
			o.next(c)
		}
		if size += int64(n); size > most {
			refuse(tooMuch)
		}
		l.tick(1 + n/64)
		if err != nil {
			return
		}
	}
}

// guardStream checks a stream, or each of an array of streams, before it is interpreted.
func guardStream(l *limits, v pdf.Value, most int64) {
	if v.Kind() != pdf.Array {
		scanStream(l, v.Reader(), most)
		return
	}
	for i := 0; i < v.Len(); i++ {
		scanStream(l, v.Index(i).Reader(), most)
	}
}

// guardObjects checks the compressed streams of a file that begin like a list of objects, which the library reads
// before anyone can ask it not to. Pictures are passed over, and fonts begin otherwise.
func guardObjects(l *limits, data []byte) {
	key := []byte("stream")
	for at := 0; ; {
		i := bytes.Index(data[at:], key)
		if i < 0 {
			return
		}
		before := data[max(0, at+i-maxHeader) : at+i]
		at += i + len(key)
		body := data[at:]
		if len(body) > 0 && body[0] == '\r' {
			body = body[1:]
		}
		if len(body) > 0 && body[0] == '\n' {
			body = body[1:]
		}
		l.tick(8)
		if packed(body) && !picture(before) {
			l.tick(tickEvery / 8)
			guardPacked(l, bytes.NewReader(body), 1)
		}
	}
}

// maxHeader is how far before a stream the start of its object is looked for.
const maxHeader = 16 << 10

// objStart is the start of an object on a line of its own, up to where its dictionary opens.
var objStart = regexp.MustCompile(`[\r\n][ \t]*\d+\s+\d+\s+$`)

// picture tells whether a stream is a picture, from what stands before it in the file. The library never reads one as a
// list of objects, whatever its bytes are. The claim is believed only when the dictionary can be read in one way: one
// dictionary that begins on a line after its object's number and ends right before the stream. Anything else might be
// the inside of a string or a comment of another dictionary, made to hide a list of objects.
func picture(before []byte) bool {
	i := bytes.LastIndex(before, []byte("obj"))
	if i < 0 || !objStart.Match(before[max(0, i-64):i]) {
		return false
	}
	names, ok := namesOf(bytes.TrimSpace(before[i+len("obj"):]))
	return ok && bytes.Contains(names, []byte("/Subtype/Image/")) && !bytes.Contains(names, []byte("/ObjStm/"))
}

// namesOf lists the names in one dictionary, each after a slash and with one more slash at the end. It gives up on a
// dictionary with a comment, an escape outside a string, or brackets that do not match.
func namesOf(dict []byte) ([]byte, bool) {
	if !bytes.HasPrefix(dict, []byte("<<")) {
		return nil, false
	}
	var names []byte
	depth := 0
	for i := 0; i < len(dict); i++ {
		switch c := dict[i]; c {
		case '(':
			n := stringEnd(dict[i:])
			if n < 0 {
				return nil, false
			}
			i += n
		case ')', '%', '#', '\\':
			return nil, false
		case '<', '>':
			if i+1 < len(dict) && dict[i+1] == c {
				depth += map[byte]int{'<': 1, '>': -1}[c]
				i++
			}
			if depth == 0 {
				return append(names, '/'), i == len(dict)-1
			}
		case '/':
			n := bytes.IndexFunc(dict[i+1:], func(r rune) bool { return r < 0x80 && endsWord(byte(r)) })
			if n < 0 || bytes.IndexByte(dict[i:i+1+n], '#') >= 0 {
				return nil, false
			}
			names = append(names, dict[i:i+1+n]...)
			i += n
		}
	}
	return nil, false
}

// stringEnd is where the string that begins a text ends, -1 when it does not.
func stringEnd(b []byte) int {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// guardPacked unpacks one compressed stream as far as it takes to see what it is, and checks it when it is objects.
func guardPacked(l *limits, r io.Reader, depth int) {
	z, err := zlib.NewReader(r)
	if err != nil {
		return
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(z, head)
	head = head[:n]
	rest := io.MultiReader(bytes.NewReader(head), z)
	first := bytes.TrimLeft(head, "\x00\t\n\f\r ")
	switch {
	case packed(head) && depth >= maxNested:
		refuse(tooOdd)
	case packed(head):
		guardPacked(l, rest, depth+1)
	case n > 0 && (len(first) == 0 || bytes.IndexByte([]byte("+-.%0123456789"), first[0]) >= 0):
		scanStream(l, rest, 1<<40)
	}
}

// packed tells whether bytes begin like a zlib stream.
func packed(b []byte) bool {
	return len(b) > 1 && b[0]&0x0f == 8 && b[0]>>4 <= 7 && (int(b[0])<<8|int(b[1]))%31 == 0
}
