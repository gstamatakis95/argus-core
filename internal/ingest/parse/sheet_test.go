// Tests of spreadsheets: where the tables of a sheet are, what their columns are called, which column names a row, how
// wide tables and long cells are laid out, and what the numbers of an Excel file stand for.

package parse_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse/parsetest"
)

// TestSheets reads CSV files and compares the page they become, without the lines that rule off a header.
func TestSheets(t *testing.T) {
	long := strings.Repeat("Acme relies on Smart Routing. ", 25)
	cases := map[string]struct{ in, want string }{
		"semicolons and a comma in a cell": {"Name;Paid\nAcme;1,5\n\"Bolt; Co\";2,5\n",
			"| Name | Paid |\n| Acme | 1,5 |\n| Bolt; Co | 2,5 |\n"},
		"a separator that Excel names": {"sep=|\nName|Plan\nAcme|Apex\n", "| Name | Plan |\n| Acme | Apex |\n"},
		"a title, an empty row and a note": {"Accounts of 2026,\n,\nName,Seats\nAcme,5\n,\nAll prices in EUR,\n",
			"Accounts of 2026\n| Name | Seats |\n| Acme | 5 |\nAll prices in EUR\n"},
		"an empty row inside a table": {"Name,Seats\nAcme,5\n,\nBolt,7\n",
			"| Name | Seats |\n| Acme | 5 |\n| Bolt | 7 |\n"},
		"two tables": {"Name,Seats\nAcme,5\n\nPartners,\nPartner,Region\nBlue Harbor,EMEA\n",
			"| Name | Seats |\n| Acme | 5 |\nPartners\n| Partner | Region |\n| Blue Harbor | EMEA |\n"},
		"a wider table without a title": {"Name,Seats\nAcme,5\n\nPartner,Region,City\nBlue Harbor,EMEA,Oslo\n",
			"| Name | Seats |\n| Acme | 5 |\nThe next table of this sheet.\n| Partner | Region | City |\n" +
				"| Blue Harbor | EMEA | Oslo |\n"},
		"groups under one header": {"Name,Seats\n\nEMEA,\nAcme,5\nBolt,6\n\nAPAC,\nCore,7\nDune,8\n",
			"| Name | Seats |\nEMEA\n| Name | Seats |\n| Acme | 5 |\n| Bolt | 6 |\nAPAC\n| Name | Seats |\n" +
				"| Core | 7 |\n| Dune | 8 |\n"},
		"no header": {"Acme,5\nBolt,7\n", "| Column 1 | Column 2 |\n| Acme | 5 |\n| Bolt | 7 |\n"},
		"years are a header": {"Region,2025,2026\nEMEA,5,6\n",
			"| Region | 2025 | 2026 |\n| EMEA | 5 | 6 |\n"},
		"a counter": {"#,Name,Seats\n1,Acme,5\n2,Bolt,7\n", "| Name | Seats |\n| Acme | 5 |\n| Bolt | 7 |\n"},
		"a code before the name": {"Id,Name,Plan\nC-1,Acme,Apex\nC-2,Bolt,Apex\n",
			"| Name | Id | Plan |\n| Acme | C-1 | Apex |\n| Bolt | C-2 | Apex |\n"},
		"codes that name the rows": {"Ticket,Customer\nT-1,Acme\nT-2,Acme\n",
			"| Ticket | Customer |\n| T-1 | Acme |\n| T-2 | Acme |\n"},
		"a date before the name": {"Day,Customer,Paid\n2026-01-02,Acme,5\n2026-01-03,Acme,7\n",
			"| Customer | Day | Paid |\n| Acme | 2026-01-02 | 5 |\n| Acme | 2026-01-03 | 7 |\n"},
		"people by company": {"Company,Contact,Role\nAcme,Ana Ruiz,CTO\nAcme,Ben Lind,Buyer\nBolt,Eva Kim,Buyer\n",
			"| Contact | Company | Role |\n| Ana Ruiz | Acme | CTO |\n| Ben Lind | Acme | Buyer |\n" +
				"| Eva Kim | Bolt | Buyer |\n"},
		"cells that say nothing": {"Name,Plan,Note\nAcme,N/A,a|b\nBolt,Apex,-\n",
			"| Name | Plan | Note |\n| Acme |  | a/b |\n| Bolt | Apex |  |\n"},
		"an unnamed column": {"Name,,Seats\nAcme,Apex,5\n",
			"| Name | Column 2 | Seats |\n| Acme | Apex | 5 |\n"},
		"the header again": {"Name,Plan\nAcme,Apex\nName,Plan\nBolt,Apex\n",
			"| Name | Plan |\n| Acme | Apex |\n| Bolt | Apex |\n"},
		"one column of texts": {"Comment\nIt is slow.\n# We like it\n", "Comment\nIt is slow.\nWe like it\n"},
		"a long cell": {"Name,Plan,Notes\nAcme,Apex,\"" + long + "\n# more\"\nBolt,Apex,short\n",
			"| Name | Plan | Notes |\n| Acme | Apex |  |\n| Bolt | Apex | short |\n### Acme: Notes\n" +
				strings.TrimSpace(long) + "\nmore\n"},
	}
	for what, c := range cases {
		t.Run(what, func(t *testing.T) {
			d := read(t, "a_file.csv", []byte(c.in))
			if got := unruled(d.Body); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
			if d.SourceType != "page" || d.Title != "a file" || d.Meta["format"] != "csv" {
				t.Errorf("%s %q %v", d.SourceType, d.Title, d.Meta)
			}
		})
	}
}

// unruled leaves out the lines that rule off a header.
func unruled(body string) string {
	var out []string
	for _, ln := range strings.Split(body, "\n") {
		if !strings.HasPrefix(ln, "|-") {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// TestAWideSheetIsCutByColumns checks that no row is longer than a passage, that every part repeats the column that
// names the rows, and that no cell is lost.
func TestAWideSheetIsCutByColumns(t *testing.T) {
	head, one := []string{"Site"}, []string{"Oslo Yard"}
	for i := range 400 {
		head, one = append(head, fmt.Sprintf("Field number %d", i)), append(one, fmt.Sprintf("value of %d", i))
	}
	d := read(t, "wide.csv", []byte(strings.Join(head, ",")+"\n"+strings.Join(one, ",")+"\n"))
	rows := 0
	for _, ln := range strings.Split(d.Body, "\n") {
		if len(ln) > 4100 {
			t.Errorf("a line of %d characters", len(ln))
		}
		if strings.HasPrefix(ln, "| Oslo Yard | ") {
			rows++
		}
	}
	tables := 0
	for _, s := range d.Segments {
		if s.Kind == "table" {
			tables++
		}
	}
	if rows < 2 || tables != rows {
		t.Errorf("%d rows in %d tables", rows, tables)
	}
	for i := range 400 {
		if !strings.Contains(d.Body, fmt.Sprintf("| value of %d |", i)) {
			t.Fatalf("value %d is lost", i)
		}
	}
}

// TestExcelNumbers reads what the numbers, texts and other values of cells stand for.
func TestExcelNumbers(t *testing.T) {
	styles := []string{"dd/mm/yyyy", "0.0%", `"$"#,##0.00`, `[$€-407] #,##0`, "[h]:mm", "hh:mm", `0 "days"`,
		"yyyy-mm-dd hh:mm", `[$-409]#,##0`, "[Red]General"}
	cells := []struct{ cell, want string }{
		{`<c s="1"><v>46387</v></c>`, "2026-12-31"}, {`<c s="1"><v>1</v></c>`, "1900-01-01"},
		{`<c s="2"><v>0.075</v></c>`, "7.5%"}, {`<c s="3"><v>-48000.5</v></c>`, "-$48000.5"},
		{`<c s="4"><v>1200</v></c>`, "€1200"}, {`<c s="5"><v>1.5</v></c>`, "36:00"},
		{`<c s="6"><v>0.75</v></c>`, "18:00"}, {`<c s="7"><v>30</v></c>`, "30"},
		{`<c s="8"><v>46387.5</v></c>`, "2026-12-31 12:00"}, {`<c s="9"><v>7</v></c>`, "7"},
		{`<c s="10"><v>7</v></c>`, "7"}, {`<c><v>0.30000000000000004</v></c>`, "0.3"},
		{`<c><v>1.2E5</v></c>`, "120000"}, {`<c t="b"><v>1</v></c>`, "TRUE"}, {`<c t="e"><v>#REF!</v></c>`, ""},
		{`<c t="str"><f>A1</f><v>made</v></c>`, "made"}, {`<c t="d"><v>2026-12-31T00:00:00</v></c>`, "2026-12-31"},
		{`<c t="s"><v>0</v></c>`, "two runs"}, {`<c t="inlineStr"><is><t>in place</t></is></c>`, "in place"},
	}
	rows := `<row r="1"><c r="A1" t="inlineStr"><is><t>Name</t></is></c>` +
		`<c t="inlineStr"><is><t>Value</t></is></c></row>`
	for i, c := range cells {
		rows += fmt.Sprintf(`<row r="%d"><c r="A%d" t="inlineStr"><is><t>thing %c</t></is></c>%s</row>`, i+2, i+2,
			'a'+i, c.cell)
	}
	shared := `<si><r><t xml:space="preserve">two </t></r><r><t>runs</t></r><rPh><t>aside</t></rPh></si>`
	d := read(t, "a.xlsx", parsetest.XLSX(shared, styles, parsetest.Tab{Name: "Sheet1", Rows: rows}))
	for i, c := range cells {
		if want := fmt.Sprintf("| thing %c | %s |\n", 'a'+i, c.want); !strings.Contains(d.Body, want) {
			t.Errorf("%s is not %q in\n%s", c.cell, want, d.Body)
		}
	}
}

// TestAnExcelFileAsAProgramWritesIt reads the sample file, with merged cells, two header rows, formats and two sheets.
func TestAnExcelFileAsAProgramWritesIt(t *testing.T) {
	data, err := os.ReadFile("../../../data/samples/drop/customer-accounts.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	d := read(t, "customer-accounts.xlsx", data)
	want := `## Customers
Customer accounts at the end of November
| Customer name | Customer ID | Plan | Region | Seats | Discount | Renewal date |
| Northwind Robotics | C-2041 | Summit | EMEA | 320 | 15% | 2027-01-31 |
| Halcyon Freight | C-2042 | Launch | APAC | 85 |  | 2026-12-15 |
| Copperfield Health | C-2057 | Apex | AMER | 1200 | 20% | 2027-03-01 |
| Blue Harbor Logistics | C-2063 | Launch | EMEA | 40 | 5% | 2027-06-30 |
## Contacts
| Contact Person | Customer | Contact Role |
| Priya Nakamura | Northwind Robotics | CTO |
| Ana Ruiz | Northwind Robotics | Buyer |
| Sam Rivera | Halcyon Freight | Operations Lead |
`
	if got := unruled(d.Body); got != want {
		t.Errorf("got\n%s", got)
	}
	if d.Meta["date"] != "2026-11-30" || d.Meta["sheets"] != 2 || d.Title != "customer accounts" {
		t.Errorf("%q %v", d.Title, d.Meta)
	}
}

// TestHiddenSheetsAreLeftOut keeps what somebody hid out of the document and says that it did.
func TestHiddenSheetsAreLeftOut(t *testing.T) {
	row := func(s string) string { return `<row><c t="inlineStr"><is><t>` + s + `</t></is></c></row>` }
	d := read(t, "a.xlsx", parsetest.XLSX("", nil, parsetest.Tab{Name: "Open", Rows: row("shown")},
		parsetest.Tab{Name: "Notes", State: "hidden", Rows: row("secret")}))
	if d.Body != "## Open\nshown\n" && d.Body != "shown\n" || d.Meta["hidden_sheets"] != 1 {
		t.Errorf("%q %v", d.Body, d.Meta)
	}
}
