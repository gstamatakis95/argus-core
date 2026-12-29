// Links between the kinds of the records suite: does argus find the fields that hold the id of a record of another
// kind? The records are a small company's exports. The names of some fields say where they lead, others do not, an
// export may lack a part of the records, and there are traps: numbers that are ids by chance, a field that every kind
// has, a code that is in two lists. No model is called.

package evals

import (
	"fmt"
	"math/rand/v2"

	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
)

// companyLinks are the links that a person would make, as kind.field and where it leads.
var companyLinks = map[string]string{
	"ticket.customer_id": "customer.id", "ticket.assignee": "employee.login", "ticket.parent": "ticket.ticket_no",
	"employee.manager_id": "employee.id", "employee.office": "site.code",
	"order.account": "customer.id", "order.lines[].sku": "product.sku", "order.soldBy.id": "employee.id",
	"product.supplier": "vendor.vendor_no", "shipment.order_no": "order.order_no", "shipment.from": "site.code",
}

// company makes the records of the exports with the kind of each. A share of the customers is missing.
func company(r *rand.Rand) (all []map[string]any, of []string) {
	add := func(kind string, n int, one func(i int) map[string]any) {
		for i := range n {
			all, of = append(all, one(i)), append(of, kind)
		}
	}
	customer := func() string { return fmt.Sprintf("C-%d", 100+r.IntN(40)) }
	site := func() string { return []string{"ATH-1", "BER-2", "PAR-1", "LIS-3"}[r.IntN(4)] }
	add("customer", 30, func(i int) map[string]any {
		return map[string]any{"id": fmt.Sprintf("C-%d", 100+i), "name": fmt.Sprintf("Company %d", i),
			"segment": oneOf(r, "retail bank public"), "vat_rate": r.IntN(25), "rank": i + 1}
	})
	add("employee", 25, func(i int) map[string]any {
		e := map[string]any{"id": i + 1, "login": fmt.Sprintf("person.%d", i), "office": site(), "grade": 1 + r.IntN(9),
			"hired": "2024-02-01"}
		if i > 0 {
			e["manager_id"] = 1 + r.IntN(i)
		}
		return e
	})
	add("site", 4, func(i int) map[string]any {
		return map[string]any{"code": []string{"ATH-1", "BER-2", "PAR-1", "LIS-3"}[i], "floors": i + 1,
			"address": fmt.Sprintf("Road %d", i), "opened_year": 2001 + i}
	})
	add("vendor", 8, func(i int) map[string]any {
		return map[string]any{"vendor_no": fmt.Sprintf("V%03d", i), "legal_name": fmt.Sprintf("Maker %d", i),
			"payment_days": 30, "iban": fmt.Sprintf("GR%020d", r.Uint64N(1e18))}
	})
	add("product", 40, func(i int) map[string]any {
		return map[string]any{"sku": fmt.Sprintf("SKU-%04d", i*7), "title": fmt.Sprintf("Part %d", i),
			"supplier": fmt.Sprintf("V%03d", r.IntN(8)), "stock": r.IntN(25), "weight_kg": r.IntN(40)}
	})
	add("order", 60, func(i int) map[string]any {
		lines := make([]any, 1+r.IntN(3))
		for j := range lines {
			lines[j] = map[string]any{"sku": fmt.Sprintf("SKU-%04d", r.IntN(40)*7), "quantity": 1 + r.IntN(20)}
		}
		return map[string]any{"order_no": 5000 + i, "account": fmt.Sprintf("C-%d", 100+r.IntN(30)), "lines": lines,
			"soldBy": map[string]any{"id": 1 + r.IntN(25), "channel": oneOf(r, "phone web")}, "priority": 1 + r.IntN(3)}
	})
	add("shipment", 50, func(i int) map[string]any {
		return map[string]any{"tracking": fmt.Sprintf("%012x", r.Uint64()>>16), "order_no": 5000 + r.IntN(60),
			"from": site(), "parcels": 1 + r.IntN(4), "zone": 1 + r.IntN(9)}
	})
	add("ticket", 60, func(i int) map[string]any {
		t := map[string]any{"ticket_no": fmt.Sprintf("T-%d", i), "summary": fmt.Sprintf("Problem number %d", i),
			"customer_id": customer(), "assignee": fmt.Sprintf("person.%d", r.IntN(25)),
			"status": oneOf(r, "open closed"), "reopened": r.IntN(4)}
		if i > 0 && r.IntN(3) == 0 {
			t["parent"] = fmt.Sprintf("T-%d", r.IntN(i))
		}
		return t
	})
	return all, of
}

// scoreLinks counts the proposed links of the exports against the right ones.
func scoreLinks(seed uint64, f *rated) error {
	raw, of := company(rand.New(rand.NewPCG(seed, 17))) //nolint:gosec // it must repeat, not be secret
	all, from := make([]map[string]any, len(raw)), make([]string, len(raw))
	for i, o := range raw {
		fields, err := fieldsOf(o)
		if err != nil {
			return err
		}
		all[i], from[i] = fields, fmt.Sprintf("upload:%ss.jsonl#%d", of[i], i)
	}
	learned := records.Learn(all, from)
	f.wanted += len(companyLinks)
	for _, l := range learned {
		for _, r := range l.Rules {
			if r.Of == "" {
				continue
			}
			f.proposed++
			var to int
			if _, err := fmt.Sscan(r.Of, &to); err != nil {
				return err
			}
			if companyLinks[of[l.Records[0]]+"."+r.Field] == of[learned[to].Records[0]]+"."+r.By {
				f.right++
			}
		}
	}
	return nil
}
