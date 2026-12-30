// CSV and TSV files. The character between the columns is found by looking at the first lines, because programs write
// commas, semicolons and tabs under the same extension.

package parse

import (
	"encoding/csv"
	"errors"
	"io"
	"regexp"
	"strings"
)

// sniffed is how many lines are looked at to find the character between the columns.
const sniffed = 30

// sepLine is the first line with which Excel names the character between the columns.
var sepLine = regexp.MustCompile(`^(?i)"?sep=(.)"?\r?\n`)

// readCSV reads a file of rows as one sheet.
func readCSV(l *limits, text, ref, title string) (RawDoc, error) {
	comma := rune(0)
	if m := sepLine.FindStringSubmatch(text); m != nil {
		comma, text = []rune(m[1])[0], text[len(m[0]):]
	}
	if comma == 0 || comma == '"' {
		comma = separator(text)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes = comma, -1, true
	var s sheet
	last, open := 0, false
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return RawDoc{}, unreadable("This file could not be read as rows and columns (" + err.Error() + ").")
		}
		line, _ := r.FieldPos(0)
		if line > last+1 {
			s.add(l, nil)
		}
		last, _ = r.FieldPos(len(row) - 1)
		breaks := strings.Count(row[len(row)-1], "\n")
		last, open = last+breaks, breaks > 0
		s.add(l, row)
	}
	if open && !strings.HasSuffix(strings.TrimSpace(text), `"`) && strings.Count(text, `"`)%2 == 1 {
		return RawDoc{}, unreadable("A cell of this file starts with a quote that is never closed, so the rows " +
			"behind it cannot be told apart. Close it and drop the file again.")
	}
	return sheetsDoc(l, []sheet{s}, ref, title, nil)
}

// separator finds the character between the columns: the one that cuts the most of the first lines into the same number
// of columns as the first line it is in, and of those the one that makes the most columns.
func separator(text string) rune {
	best, most := ',', 0
	for _, c := range ",;\t|" {
		counts := counted(text, c)
		same := 0
		for _, n := range counts {
			if n == counts[0] {
				same++
			}
		}
		if score := same * 1000; same > 0 && score+counts[0] > most {
			best, most = c, score+counts[0]
		}
	}
	return best
}

// counted is how often a character stands outside quotes in each of the first lines that have it.
func counted(text string, c rune) []int {
	var out []int
	n, lines, quoted := 0, 0, false
	for _, r := range text + "\n" {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == c:
			n++
		case r == '\n':
			if n > 0 {
				out = append(out, n)
			}
			n, lines = 0, lines+1
		}
		if lines == sniffed {
			break
		}
	}
	return out
}
