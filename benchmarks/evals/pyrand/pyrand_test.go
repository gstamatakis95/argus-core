// The draws Python 3.13 makes for the same seeds (printed by the reference interpreter).

package pyrand

import (
	"fmt"
	"testing"
)

// TestDrawsMatchPython compares a mixed sequence of draws with Python's.
func TestDrawsMatchPython(t *testing.T) {
	r := NewString("saas_support-7")
	xs := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	Shuffle(r, xs)
	got := fmt.Sprintf("%v %d %d %v %v %d", r.Random(), r.RandInt(100, 9999), Choice(r, []int{5, 6, 7}), xs,
		Sample(r, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24,
			25, 26, 27, 28, 29}, 4), r.RandRange(0, 1000))
	n := New(13)
	got += fmt.Sprintf(" %v %d %v", n.Random(), n.RandRange(0, 37), Sample(n, []int{1, 2, 3, 4, 5, 6, 7}, 3))
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// want is what Python printed.
const want = "0.8334449827214513 6190 7 [0 1 5 3 6 9 8 4 7 2] [4 25 12 7] 361 0.2590084917154736 11 [6 2 7]"
