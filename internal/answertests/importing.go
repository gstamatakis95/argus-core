// Reading questions from a file. A CSV file has a header row that names its columns: question (needed), answer,
// statements, facts, unknown, as_of, tags and about. Several statements, facts or tags in one cell are on lines of
// their own. A fact is written "subject | property | value". A JSON file is a list of questions in the shape of the
// contract, or an object whose field questions is that list.

package answertests

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// maxFile is the largest file Import reads.
const maxFile = 5 << 20

// columns are the columns of a CSV file and the other names they go by.
var columns = map[string]string{"question": "question", "query": "question", "text": "question", "answer": "answer",
	"expected": "answer", "expected answer": "answer", "expected_answer": "answer", "statements": "statements",
	"assertions": "statements", "facts": "facts", "unknown": "unknown", "as_of": "as_of", "as of": "as_of",
	"tags": "tags", "about": "about"}

// parse reads the questions of a file. Its name says which kind it is.
func parse(name string, data []byte) ([]*pb.Question, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	switch low := strings.ToLower(name); {
	case len(data) > maxFile:
		return nil, fault.Invalid("the file is over 5 MB")
	case strings.HasSuffix(low, ".csv"):
		return parseCSV(data)
	case strings.HasSuffix(low, ".json"):
		return parseJSON(data)
	}
	return nil, fault.Invalid("%s is neither a .csv nor a .json file", name)
}

// parseJSON reads a list of questions, bare or under "questions".
func parseJSON(data []byte) ([]*pb.Question, error) {
	var list []json.RawMessage
	if json.Unmarshal(data, &list) != nil {
		var held struct {
			Questions []json.RawMessage `json:"questions"`
		}
		if err := json.Unmarshal(data, &held); err != nil {
			return nil, fault.Invalid("the file is not a JSON list of questions: %s", err.Error())
		}
		list = held.Questions
	}
	out := make([]*pb.Question, len(list))
	for i, raw := range list {
		out[i] = &pb.Question{}
		if err := protojson.Unmarshal(raw, out[i]); err != nil {
			return nil, fault.Invalid("question %d: %s", i+1, err.Error())
		}
		out[i].Id = ""
	}
	return out, nil
}

// parseCSV reads the rows under a header.
func parseCSV(data []byte) ([]*pb.Question, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fault.Invalid("the file is not CSV: %s", err.Error())
	}
	if len(rows) == 0 {
		return nil, fault.Invalid("the file is empty")
	}
	at := map[string]int{}
	for i, h := range rows[0] {
		c, ok := columns[strings.ToLower(strings.TrimSpace(h))]
		if !ok {
			return nil, fault.Invalid("the column %q is not known. Known columns are question, answer, "+
				"statements, facts, unknown, as_of, tags and about", h)
		}
		at[c] = i
	}
	if _, ok := at["question"]; !ok {
		return nil, fault.Invalid("the first row must name the columns, and one must be question")
	}
	var out []*pb.Question
	for i, row := range rows[1:] {
		q, err := rowQuestion(at, row)
		if err != nil {
			return nil, fault.Invalid("row %d: %s", i+2, err.Error())
		}
		if q != nil {
			out = append(out, q)
		}
	}
	return out, nil
}

// rowQuestion reads one row, nil when it is blank.
func rowQuestion(at map[string]int, row []string) (*pb.Question, error) {
	if len(trimmed(row)) == 0 {
		return nil, nil
	}
	cell := func(c string) string {
		if i, ok := at[c]; ok && i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	q := &pb.Question{Text: cell("question"), AsOf: cell("as_of"), About: cell("about"),
		Tags: strings.Split(cell("tags"), "\n"), Checks: &pb.Checks{Answer: cell("answer"),
			Statements: strings.Split(cell("statements"), "\n")}}
	switch strings.ToLower(cell("unknown")) {
	case "", "no", "false", "0":
	case "yes", "true", "1", "x":
		q.Checks.Unknown = true
	default:
		return nil, fault.Invalid("unknown is yes or no, not %q", cell("unknown"))
	}
	for _, line := range trimmed(strings.Split(cell("facts"), "\n")) {
		p := strings.Split(line, "|")
		if len(p) != 3 {
			return nil, fault.Invalid("a fact is written subject | property | value, not %q", line)
		}
		q.Checks.Facts = append(q.Checks.Facts, &pb.Fact{Subject: p[0], Property: p[1], Value: p[2]})
	}
	return q, nil
}
