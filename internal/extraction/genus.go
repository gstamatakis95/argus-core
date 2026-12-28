// The genus of a definition: "a vendor that repairs vehicles" says itself that the class is a kind of vendor.

package extraction

import (
	"regexp"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// genusRe takes the first noun phrase of a definition, up to the word that starts what sets the class apart.
var genusRe = regexp.MustCompile(`(?i)^\s*(?:an?|any|the|one)\s+(?:(?:type|kind|sort|form)s?\s+of\s+(?:an?\s+)?)?` +
	`([\pL\pN' -]+?)\s+(?:that|who|which|whose|where|used|made|offered|provided|` +
	`sold|hired|for|with|by|from|to|in|on)\b`)

// genusSure is how sure a parent is that the definition names.
const genusSure = 0.9

// genus is the index of the candidate that a definition names as what its class is, the one with the longest name when
// several fit, -1 for none. Only the end of the phrase counts: "a home policy that" names policy, and "a policy
// document that" does not.
func genus(definition string, cands []ConceptCard) int {
	m := genusRe.FindStringSubmatch(definition)
	if m == nil {
		return -1
	}
	phrase, best, longest := strings.Fields(textutil.NormLabel(m[1])), -1, 0
	for i, c := range cands {
		name := strings.Fields(textutil.NormLabel(c.Label))
		if n := len(name); n > longest && n <= len(phrase) && slices.Equal(phrase[len(phrase)-n:], name) {
			best, longest = i, n
		}
	}
	return best
}
