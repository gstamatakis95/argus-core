// The records suite: does argus find the kinds of JSON records by their fields, and does it propose the right fields
// for the graph? The records are invented, seven kinds of different trades, with names in snake case, camel case and
// nested objects. Records of one kind differ in their fields: one that is optional is in about half of them, and some
// have a field that no other record has. The last kind has words for its things that argus does not know.
// No model is called.

package evals

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
)

const (
	recordsEach  = 40 // of each kind
	recordsSeeds = 5
)

// recordGates are what the kinds and the proposed rules must meet.
var recordGates = []kgate{
	{"Records are with those of their kind", "sorted", ">=", "0.95", true},
	{"Fields that name things are found", "things_recall", ">=", "0.80", true},
	{"Fields proposed as things name things", "things_precision", ">=", "0.80", false},
	{"Fields that are facts are found", "facts_recall", ">=", "0.80", true},
	{"Fields proposed as facts are worth it", "facts_precision", ">=", "0.80", false},
	{"Fields that hold the id of another record are found", "links_recall", ">=", "0.80", true},
	{"Fields proposed as links lead to the right kind", "links_precision", ">=", "0.95", true},
}

// recordKind is an invented kind: how a record of it is made, and the fields that a person would send to the graph.
type recordKind struct {
	make   func(r *rand.Rand, n int) map[string]any
	things string
	facts  string
}

// oneOf picks one of some words.
func oneOf(r *rand.Rand, words string) string {
	all := strings.Fields(words)
	return all[r.IntN(len(all))]
}

// some is an object that sometimes is there.
func some(r *rand.Rand, into map[string]any, key string, v any) {
	if r.IntN(2) == 0 {
		into[key] = v
	}
}

// recordKinds are the kinds of the suite.
var recordKinds = []recordKind{
	{things: "host.name user.name rule.name", facts: "severity status host.os",
		make: func(r *rand.Rand, n int) map[string]any {
			h := r.IntN(6)
			a := map[string]any{"id": fmt.Sprintf("AL-%d", n), "timestamp": "2026-12-01T10:00:00Z",
				"severity": oneOf(r, "low medium high critical"), "status": oneOf(r, "open closed triaged"),
				"host": map[string]any{"name": fmt.Sprintf("web-%d", h), "os": []string{"linux", "windows"}[h%2]},
				"user": map[string]any{"name": oneOf(r, "amara bruno chen dalia")},
				"rule": map[string]any{"name": oneOf(r, "port-scan brute-force beacon")}, "bytes": r.IntN(1e6)}
			some(r, a, "geo", map[string]any{"lat": r.Float64(), "lon": r.Float64()})
			some(r, a, "trace", fmt.Sprintf("%032x", r.Uint64()))
			return a
		}},
	{things: "customer_name", facts: "currency total_amount status",
		make: func(r *rand.Rand, n int) map[string]any {
			a := map[string]any{"invoice_no": fmt.Sprintf("INV-%d", n),
				"customer_name": oneOf(r, "Juniper Alder Globex Initech"),
				"currency":      oneOf(r, "EUR USD"), "total_amount": r.IntN(9000),
				"status":   oneOf(r, "paid open overdue"),
				"due_date": "2027-01-15", "iban": fmt.Sprintf("GR%020d", r.Uint64N(1e18))}
			some(r, a, "po_reference", fmt.Sprintf("PO%d", r.IntN(1e6)))
			some(r, a, "discount_note", fmt.Sprintf("agreed on call %d", r.IntN(1e6)))
			return a
		}},
	{things: "assignee reporter project.key", facts: "priority issueType resolution",
		make: func(r *rand.Rand, n int) map[string]any {
			a := map[string]any{"key": fmt.Sprintf("OPS-%d", n), "summary": fmt.Sprintf("Problem number %d", n),
				"assignee": oneOf(r, "ines jonas kavya"), "reporter": oneOf(r, "liam hugo greta"),
				"project": map[string]any{"key": oneOf(r, "OPS WEB PAY")}, "priority": oneOf(r, "P1 P2 P3"),
				"issueType": oneOf(r, "bug task story"), "resolution": oneOf(r, "fixed wontfix none"),
				"storyPoints": r.IntN(13), "createdAt": "2026-11-01"}
			some(r, a, "customfield_10021", fmt.Sprintf("%x", r.Uint64()))
			return a
		}},
	{things: "supplier.name", facts: "category supplier.country",
		make: func(r *rand.Rand, n int) map[string]any {
			s := r.IntN(4)
			a := map[string]any{"sku": fmt.Sprintf("SKU%05d", r.IntN(99999)), "name": fmt.Sprintf("Part %d", n),
				"category": oneOf(r, "tools paint wood"), "weightKg": r.Float64() * 20, "dimensions": map[string]any{
					"w": r.IntN(90), "h": r.IntN(90), "d": r.IntN(90)}, "supplier": map[string]any{
					"name":    []string{"Acme", "Umbra", "Vero", "Wolt"}[s],
					"country": []string{"GR", "DE", "GR", "FR"}[s]}}
			some(r, a, "ean", fmt.Sprintf("%013d", r.Uint64N(1e13)))
			return a
		}},
	{things: "device_id site", facts: "status firmware_version",
		make: func(r *rand.Rand, _ int) map[string]any {
			a := map[string]any{"device_id": fmt.Sprintf("dev-%d", r.IntN(9)), "site": oneOf(r, "athens berlin paris"),
				"status": oneOf(r, "ok degraded down"), "firmware_version": oneOf(r, "1.2 1.3"),
				"time":     "2026-12-01T00:00:00Z",
				"readings": []any{r.Float64(), r.Float64(), r.Float64()}, "battery_pct": r.IntN(100)}
			some(r, a, "calibration", map[string]any{"offset": r.Float64(), "gain": r.Float64()})
			return a
		}},
	{things: "employee.name employee.manager location", facts: "employee.department leave_type approval_status",
		make: func(r *rand.Rand, n int) map[string]any {
			e := r.IntN(8)
			a := map[string]any{"request": n, "employee": map[string]any{"name": fmt.Sprintf("person-%d", e),
				"department": []string{"sales", "legal"}[e%2], "manager": []string{"nina", "omar"}[r.IntN(2)]},
				"location": oneOf(r, "athens london"), "leave_type": oneOf(r, "sick holiday unpaid"),
				"approval_status": oneOf(r, "approved waiting refused"), "days": r.IntN(20)}
			some(r, a, "comment", fmt.Sprintf("see mail %d", r.IntN(1e6)))
			return a
		}},
	{things: "consignee vessel loading_port", facts: "incoterm hazardous",
		make: func(r *rand.Rand, n int) map[string]any {
			a := map[string]any{"bl": fmt.Sprintf("BL-%d", n), "consignee": oneOf(r, "Juniper Alder Globex"),
				"vessel": oneOf(r, "Aurora Meltemi Nordic"), "loading_port": oneOf(r, "Piraeus Hamburg Izmir"),
				"incoterm": oneOf(r, "FOB CIF EXW"), "hazardous": r.IntN(2) == 0,
				"gross_kg": r.IntN(30000), "teu": r.IntN(90)}
			some(r, a, "seal", fmt.Sprintf("%x", r.Uint32()))
			return a
		}},
}

// fieldsOf are the fields of a record as the service keeps them.
func fieldsOf(raw map[string]any) (map[string]any, error) {
	fs, err := record.FromMap(raw)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, f := range fs {
		texts, _ := out[record.Key(f.Path)].([]any)
		out[record.Key(f.Path)] = append(texts, f.Value)
	}
	return out, nil
}

// RunRecords sorts the records of all kinds together, from several seeds, and scores the mean.
func RunRecords() (M, error) {
	sorted := 0.0
	found := map[string]*rated{"things": {}, "facts": {}, "links": {}}
	for seed := range uint64(recordsSeeds) {
		r := rand.New(rand.NewPCG(seed, 11)) //nolint:gosec // it must repeat, not be secret
		all, of := make([]map[string]any, 0, recordsEach*len(recordKinds)), []int{}
		for n := range recordsEach * len(recordKinds) {
			k := n % len(recordKinds)
			raw := recordKinds[k].make(r, n)
			if r.IntN(10) == 0 {
				raw[fmt.Sprintf("extra_%d", n)] = r.IntN(100)
			}
			fields, err := fieldsOf(raw)
			if err != nil {
				return nil, err
			}
			all, of = append(all, fields), append(of, k)
		}
		groups := make([]int, len(all))
		for i := range groups {
			groups[i] = -1 - i
		}
		for g, l := range records.Learn(all, nil) {
			for _, i := range l.Records {
				groups[i] = g
			}
			found["things"].score(l.Rules, true, recordKinds[of[l.Records[0]]].things)
			found["facts"].score(l.Rules, false, recordKinds[of[l.Records[0]]].facts)
		}
		sorted += agreement(groups, of) / recordsSeeds
		if err := scoreLinks(seed, found["links"]); err != nil {
			return nil, err
		}
	}
	m := M{"sorted": sorted}
	for what, f := range found {
		m[what+"_precision"] = float64(f.right) / float64(max(1, f.proposed))
		m[what+"_recall"] = float64(f.right) / float64(max(1, f.wanted))
	}
	return gated(m, recordGates), nil
}

// rated counts proposed fields against the right ones.
type rated struct{ right, proposed, wanted int }

// score adds the rules of one kind.
func (f *rated) score(rules []records.Rule, things bool, want string) {
	right := map[string]bool{}
	for w := range strings.FieldsSeq(want) {
		right[w] = true
	}
	f.wanted += len(right)
	for _, r := range rules {
		if r.Thing() != things {
			continue
		}
		f.proposed++
		if right[r.Field] {
			f.right++
		}
	}
}
