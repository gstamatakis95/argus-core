// How good the suggested mappings are: the labelled set of the two demo domains and the metrics over it (the port
// of evals/alignment.py). For every learned class and property and each shipped vocabulary (a slot) the set names
// the terms a careful reviewer would accept (ok), defensible ones left out of every score (maybe), or nothing.
// The labels were written by the author of the matcher, and the confidence curve was fitted on the SaaS domain.
// the insurance domain is the held-out one.

package align

import (
	"math"
	"sort"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/registry"
)

// goldKey is a learned element by kind and label.
type goldKey struct {
	Kind  string
	Label string
}

// goldSlot is the ok and maybe terms of one vocabulary.
type goldSlot [2][]string

// Gold is the labelled set: per domain, per element, per vocabulary. A vocabulary not named has no term.
var Gold = map[string]map[goldKey]map[string]goldSlot{
	"saas_support": {
		{"class", "account"}: {
			"schema": {{"schema:Organization"}, {"schema:Corporation"}},
			"fibo": {
				{"cmns-org:Organization", "fibo-fnd-pas-pas:Customer", "fibo-fnd-pas-pas:Client"},
				{"cmns-org:FormalOrganization"},
			},
		},
		{"class", "bug"}: {},
		{"class", "competitor"}: {
			"schema": {{"schema:Organization", "schema:Corporation"}, {}},
			"fibo":   {{"cmns-org:Organization"}, {"cmns-org:FormalOrganization"}},
		},
		{"class", "contact"}: {
			"schema": {{"schema:Person"}, {}},
			"fibo":   {{"fibo-fnd-aap-ppl:Person", "fibo-fnd-aap-ppl:Contact"}, {}},
		},
		{"class", "feature"}: {
			"fibo": {{}, {"cmns-org:Capability"}},
		},
		{"class", "feature request"}: {
			"fibo": {{}, {"fibo-fnd-arr-rep:Request"}},
		},
		{"class", "integration"}: {
			"schema": {{}, {"schema:SoftwareApplication"}},
			"fibo":   {{}, {"cmns-org:Capability"}},
		},
		{"class", "issue"}:  {},
		{"class", "outage"}: {},
		{"class", "person"}: {
			"schema": {{"schema:Person"}, {}},
			"fibo":   {{"fibo-fnd-aap-ppl:Person"}, {}},
		},
		{"class", "plan"}: {
			"schema": {{}, {"schema:Offer", "schema:Product", "schema:Service"}},
			"fibo":   {{}, {"fibo-fnd-pas-pas:Product"}},
		},
		{"class", "region"}: {
			"schema": {{"schema:DefinedRegion", "schema:Place", "schema:AdministrativeArea"}, {}},
			"fibo":   {{"cmns-loc:GeographicRegion", "cmns-loc:Region"}, {"cmns-loc:Territory"}},
		},
		{"class", "support agent"}: {
			"schema": {{"schema:Person"}, {}},
			"fibo":   {{"fibo-fnd-aap-ppl:Person"}, {"fibo-fnd-org-fm:Employee"}},
		},
		{"class", "team"}: {
			"schema": {{}, {"schema:Organization"}},
			"fibo":   {{"cmns-org:OrganizationalSubUnit"}, {"cmns-org:Organization"}},
		},
		{"class", "ticket"}: {},
		{"property", "account"}: {
			"schema": {{}, {"schema:customer"}},
		},
		{"property", "annual contract value"}: {},
		{"property", "breaks"}: {
			"fibo": {{}, {"cmns-pts:directlyAffects"}},
		},
		{"property", "comparing us with"}: {},
		{"property", "email"}: {
			"schema": {{"schema:email"}, {}},
			"fibo":   {{"fibo-fnd-plc-vrt:hasElectronicMailAddress"}, {}},
		},
		{"property", "filed on"}: {
			"schema": {{}, {"schema:dateCreated", "schema:dateIssued"}},
		},
		{"property", "from"}: {
			"schema": {{"schema:worksFor"}, {}},
			"fibo":   {{"fibo-fnd-org-fm:isEmployedBy"}, {}},
		},
		{"property", "job title"}: {
			"schema": {{"schema:jobTitle"}, {}},
		},
		{"property", "monthly price"}: {
			"schema": {{"schema:price"}, {}},
			"fibo":   {{"fibo-fnd-acc-cur:hasPrice"}, {"fibo-loan-ln-ln:hasCost"}},
		},
		{"property", "operates out of"}: {
			"schema": {{"schema:location", "schema:areaServed"}, {}},
			"fibo":   {{}, {"cmns-loc:hasCoverageArea", "cmns-org:isDomiciledIn"}},
		},
		{"property", "owner"}:    {},
		{"property", "priority"}: {},
		{"property", "relies on"}: {
			"fibo": {{}, {"cmns-cxtdsg:uses"}},
		},
		{"property", "renewal date"}: {
			"fibo": {{}, {"fibo-fbc-fct-breg:hasRenewalDate"}},
		},
		{"property", "seat count"}: {},
		{"property", "severity"}:   {},
		{"property", "status"}: {
			"schema": {{}, {"schema:status"}},
		},
		{"property", "subscribes to"}: {},
		{"property", "team"}: {
			"schema": {{"schema:memberOf"}, {}},
			"fibo":   {{"cmns-col:isMemberOf"}, {}},
		},
	},
	"insurance_claims": {
		{"class", "adjuster"}: {
			"schema": {{}, {"schema:Person"}},
			"fibo":   {{}, {"cmns-pts:Party", "fibo-fnd-org-fm:Employee"}},
		},
		{"class", "auto policy"}: {
			"fibo": {{"fibo-fbc-dae-gty:InsurancePolicy"}, {}},
		},
		{"class", "claim"}: {
			"fibo": {{"fibo-fnd-law-lcap:Claim"}, {}},
		},
		{"class", "contractor"}: {
			"schema": {
				{"schema:GeneralContractor", "schema:HomeAndConstructionBusiness", "schema:LocalBusiness",
					"schema:Organization"},
				{"schema:AutoRepair", "schema:RoofingContractor"},
			},
			"fibo": {{"fibo-fnd-pas-pas:Supplier"}, {"cmns-org:Organization"}},
		},
		{"class", "coverage"}: {},
		{"class", "home policy"}: {
			"fibo": {{"fibo-fbc-dae-gty:InsurancePolicy"}, {}},
		},
		{"class", "office"}: {
			"schema": {{}, {"schema:Place", "schema:LocalBusiness"}},
			"fibo":   {{}, {"fibo-be-le-fbo:Branch", "cmns-loc:Location", "cmns-loc:PhysicalLocation"}},
		},
		{"class", "party"}: {
			"fibo":   {{"cmns-pts:Party"}, {}},
			"schema": {{}, {"schema:Person", "schema:Organization"}},
		},
		{"class", "policy"}: {
			"fibo": {{"fibo-fbc-dae-gty:InsurancePolicy"}, {}},
		},
		{"class", "policyholder"}: {
			"fibo":   {{"fibo-fbc-dae-gty:Policyholder"}, {}},
			"schema": {{}, {"schema:Person"}},
		},
		{"property", "adjuster"}: {},
		{"property", "annual premium"}: {
			"fibo": {{}, {"fibo-ind-mkt-bas:hasPremium", "fibo-loan-ln-ln:hasCost"}},
		},
		{"property", "carries"}: {},
		{"property", "claim amount"}: {
			"schema": {{}, {"schema:amount"}},
			"fibo":   {{}, {"fibo-fnd-acc-cur:hasAmount", "fibo-fnd-acc-cur:hasMonetaryAmount"}},
		},
		{"property", "deductible"}: {},
		{"property", "email"}: {
			"schema": {{"schema:email"}, {}},
			"fibo":   {{"fibo-fnd-plc-vrt:hasElectronicMailAddress"}, {}},
		},
		{"property", "excludes"}: {},
		{"property", "expiry date"}: {
			"schema": {{}, {"schema:expires", "schema:validThrough"}},
			"fibo":   {{"fibo-fnd-arr-doc:hasExpirationDate", "fibo-fbc-fct-breg:hasExpiryDate"}, {}},
		},
		{"property", "invokes"}:      {},
		{"property", "made against"}: {},
		{"property", "made under"}:   {},
		{"property", "office"}: {
			"schema": {{"schema:workLocation"}, {}},
		},
		{"property", "policyholder"}: {
			"fibo": {{}, {"fibo-fnd-rel-rel:isHeldBy"}},
		},
		{"property", "rating"}: {
			"schema": {{}, {"schema:ratingValue", "schema:aggregateRating"}},
			"fibo":   {{}, {"fibo-fnd-arr-rt:hasRating", "fibo-fnd-arr-rt:hasRatingScore"}},
		},
		{"property", "status"}: {
			"schema": {{}, {"schema:status"}},
		},
	},
}

// CheckGold lists every term of the labelled set that the vocabularies lack, sorted.
func CheckGold(reg *Registry) []string {
	var out []string
	for dom, g := range Gold {
		for k, by := range g {
			for _, s := range by {
				for _, t := range append(append([]string{}, s[0]...), s[1]...) {
					if reg.Find(t) == nil {
						out = append(out, dom+": "+k.Kind+" "+k.Label+": "+t)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// EvalRow is one slot: the top candidate and what the labels say about it.
type EvalRow struct {
	Domain    string
	Kind      string
	Label     string
	Vocab     string
	OK        []string
	Maybe     []string
	Top       string
	Conf      float64
	Raw       float64
	Inherited bool
	Rank      int
	Verdict   string
}

// EvalSlots ranks the candidates of every labelled element of a domain's ontology.
func EvalSlots(o *registry.Ontology, domain string, ix *Index) []EvalRow {
	gold, res := Gold[domain], NewMatcher(o, ix, nil, 10).Run()
	var out []EvalRow
	for _, el := range elements(o) {
		kind, lab, id := elementInfo(el)
		by, ok := gold[goldKey{kind, lab}]
		if !ok {
			continue
		}
		for _, vid := range []string{"schema", "fibo"} {
			s := by[vid]
			r := EvalRow{Domain: domain, Kind: kind, Label: lab, Vocab: vid, OK: s[0], Maybe: s[1]}
			cands := res[id].Get(vid)
			for i, c := range cands {
				if r.Rank == 0 && contains(s[0], c.Term.ID) {
					r.Rank = i + 1
				}
			}
			if len(cands) > 0 {
				top := cands[0]
				r.Top, r.Conf, r.Raw = top.Term.ID, top.Confidence, top.Raw
				r.Inherited = top.Signals.Get("inherited") != 0
				r.Verdict = map[bool]string{true: "true", false: "false"}[contains(s[0], top.Term.ID)]
				if contains(s[1], top.Term.ID) {
					r.Verdict = "maybe"
				}
			}
			out = append(out, r)
		}
	}
	return out
}

// Metrics are the scores over a set of slots. A ratio with nothing to divide by is nil.
type Metrics struct {
	Slots            int      `json:"slots"`
	WithAcceptedTerm int      `json:"with_accepted_term"`
	WithNoTerm       int      `json:"with_no_term"`
	Hit1             *float64 `json:"hit@1"`
	Hit3             *float64 `json:"hit@3"`
	MRR              *float64 `json:"mrr"`
	Suggested        int      `json:"suggested"`
	Precision        *float64 `json:"suggestion_precision"`
	Recall           *float64 `json:"suggestion_recall"`
	Restraint        *float64 `json:"restraint"`
	ECE              *float64 `json:"ece"`
	Judged           int      `json:"judged"`
}

// ratio is round(a / b, 3), nil when b is zero.
func ratio(a float64, b int) *float64 {
	if b == 0 {
		return nil
	}
	v := pyRound(a/float64(b), 3)
	return &v
}

// count counts the rows that pass a test.
func count(rows []EvalRow, f func(EvalRow) bool) int {
	n := 0
	for _, r := range rows {
		if f(r) {
			n++
		}
	}
	return n
}

// ece is the expected calibration error of the top candidates over five equal-width bins.
func ece(judged []EvalRow) float64 {
	var bins [5][]EvalRow
	for _, r := range judged {
		b := min(4, int(r.Conf*5))
		bins[b] = append(bins[b], r)
	}
	out := 0.0
	for _, b := range bins {
		if len(b) == 0 {
			continue
		}
		conf, right := 0.0, 0.0
		for _, x := range b {
			conf += x.Conf
			if x.Verdict == "true" {
				right++
			}
		}
		n := float64(len(b))
		out += n * math.Abs(conf/n-right/n)
	}
	return out
}

// EvalMetrics scores a set of slots.
func EvalMetrics(rows []EvalRow) Metrics {
	var pos, neg, put, judged []EvalRow
	for _, r := range rows {
		switch {
		case len(r.OK) > 0:
			pos = append(pos, r)
		case len(r.Maybe) == 0:
			neg = append(neg, r)
		}
		if r.Top != "" && r.Verdict != "maybe" {
			judged = append(judged, r)
			if r.Conf >= SuggestAt {
				put = append(put, r)
			}
		}
	}
	mrr := 0.0
	for _, r := range pos {
		if r.Rank > 0 {
			mrr += 1 / float64(r.Rank)
		}
	}
	return Metrics{Slots: len(rows), WithAcceptedTerm: len(pos), WithNoTerm: len(neg),
		Hit1:      ratio(float64(count(pos, func(r EvalRow) bool { return r.Rank == 1 })), len(pos)),
		Hit3:      ratio(float64(count(pos, func(r EvalRow) bool { return r.Rank > 0 && r.Rank <= 3 })), len(pos)),
		MRR:       ratio(mrr, len(pos)),
		Suggested: len(put), Precision: ratio(float64(count(put, func(r EvalRow) bool { return r.Verdict == "true" })),
			len(put)),
		Recall: ratio(float64(count(pos, func(r EvalRow) bool { return r.Rank == 1 && r.Conf >= SuggestAt })),
			len(pos)),
		Restraint: ratio(float64(count(neg, func(r EvalRow) bool { return r.Top == "" || r.Conf < SuggestAt })),
			len(neg)),
		ECE: ratio(ece(judged), len(judged)), Judged: len(judged)}
}

// Gate is one threshold of the offline gate.
type Gate struct {
	Metric    string   `json:"metric"`
	Op        string   `json:"op"`
	Threshold float64  `json:"threshold"`
	Value     *float64 `json:"value"`
	Pass      bool     `json:"pass"`
}

// Gates checks the metrics against the thresholds the alignment benchmark enforces.
func Gates(m Metrics) []Gate {
	var out []Gate
	for _, g := range []struct {
		k  string
		v  *float64
		op string
		th float64
	}{{"hit@1", m.Hit1, ">=", 0.70}, {"hit@3", m.Hit3, ">=", 0.80}, {"suggestion_precision", m.Precision, ">=", 0.80},
		{"suggestion_recall", m.Recall, ">=", 0.60}, {"restraint", m.Restraint, ">=", 0.85},
		{"ece", m.ECE, "<=", 0.15}} {
		pass := g.v != nil && ((g.op == ">=" && *g.v >= g.th) || (g.op == "<=" && *g.v <= g.th))
		out = append(out, Gate{Metric: g.k, Op: g.op, Threshold: g.th, Value: g.v, Pass: pass})
	}
	return out
}

// pyRound rounds the way Python's round(x, n) does: correctly, half to even on the exact value.
func pyRound(x float64, n int) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', n, 64), 64)
	return f
}
