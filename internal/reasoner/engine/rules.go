// The rules in plain words, for people who read a proof.

package engine

var reasons = map[string]string{
	"stated":              "it is stated",
	"all":                 "each part holds",
	"nominal":             "it is itself",
	"el-cr1":              "a kind of a kind is a kind",
	"el-cr2":              "it is in every one of the classes that together give this",
	"el-cr3":              "what holds for a class holds for its kinds",
	"el-cr4":              "whatever is linked that way is in the class",
	"el-cr5":              "it would need something that cannot exist",
	"el-cr10":             "the one relation is a kind of the other",
	"el-cr11":             "following the relations one after the other gives this one",
	"cax-sco":             "what is in a class is in the classes above it",
	"cls-int1":            "it is in every one of the classes that together give this",
	"cls-hv1":             "everything in the class has this value",
	"cls-avf":             "everything in the class leads only to such things",
	"cls-svf1":            "whatever is linked that way is in the class",
	"cls-maxc2":           "only one is allowed, so the two are one",
	"prp-dom":             "the relation starts only from such things",
	"prp-rng":             "the relation leads only to such things",
	"prp-spo1":            "the one relation is a kind of the other",
	"prp-spo2":            "following the relations one after the other gives this one",
	"prp-trp":             "the relation can be followed step by step",
	"prp-symp":            "the relation goes both ways",
	"prp-inv1":            "the one relation is the opposite of the other",
	"prp-inv2":            "the one relation is the opposite of the other",
	"prp-fp":              "the relation leads to one thing at most, so the two are one",
	"prp-ifp":             "the relation starts from one thing at most, so the two are one",
	"prp-key":             "nothing else shares these values, so the two are one",
	"eq-rep":              "the two names stand for the same thing",
	"eq-trans":            "the same as the same is the same",
	"unsatisfiable_type":  "nothing can be in classes that have nothing in common",
	"nothing":             "something always exists",
	"irreflexive":         "the relation never links a thing to itself",
	"asymmetric":          "the relation never goes both ways",
	"disjoint_properties": "the two relations never link the same pair",
	"negative_assertion":  "it is stated not to hold",
	"different_same":      "they are stated to be different",
	"literal_individual":  "a value is not a thing with a name",
	"different_literals":  "two different values cannot be one",
}

// Reason says a rule in plain words.
func Reason(rule string) string {
	return reasons[rule]
}
