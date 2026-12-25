// When type words that name mostly the same things stay two classes.

package extraction

import "testing"

// TestKeepsApart lets an unsure answer not split one group of people into two classes.
func TestKeepsApart(t *testing.T) {
	for _, c := range []struct {
		verdict string
		sure    float64
		want    bool
	}{{"broader", 0.45, false}, {"broader", 0.6, true}, {"narrower", 0.9, true}, {"different", 0.45, false},
		{"different", 0.9, true}, {"same", 0.9, false}} {
		if got := keepsApart(c.verdict, c.sure); got != c.want {
			t.Errorf("%s %.2f: %v", c.verdict, c.sure, got)
		}
	}
}
