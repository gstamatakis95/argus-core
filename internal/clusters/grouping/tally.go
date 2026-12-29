// What a piece is worth when two wordings are compared: the fewer texts have it, the more it says. The counts are kept
// in a table of fixed size, so that a million different texts need no more room for them than a hundred. Two pieces
// may share a place in it, which makes one of them count for a little less than it should.

package grouping

import "math"

const (
	tallyBits = 22
	tallySize = 1 << tallyBits
)

// tally counts in how many texts each piece is.
type tally struct {
	n     []int32
	texts int
}

// newTally starts with no texts.
func newTally() *tally { return &tally{n: make([]int32, tallySize)} }

// places are the two places of a piece. The lower count of both is the better one.
func places(p uint64) (uint64, uint64) { return p % tallySize, p >> (64 - tallyBits) }

// add counts the pieces of some texts with the same wording, or takes them out when texts is below 0.
func (t *tally) add(pieces []uint64, texts int) {
	t.texts += texts
	for _, p := range pieces {
		i, j := places(p)
		t.n[i] += int32(texts) //nolint:gosec // at most the number of documents
		if i != j {
			t.n[j] += int32(texts) //nolint:gosec // at most the number of documents
		}
	}
}

// piece is a run of words and what it counts.
type piece struct {
	hash  uint64
	worth float64
}

// weighted says what each piece counts.
func (t *tally) weighted(pieces []uint64) []piece {
	out := make([]piece, len(pieces))
	for k, p := range pieces {
		i, j := places(p)
		out[k] = piece{p, math.Log(1 + float64(t.texts)/float64(max(1, min(t.n[i], t.n[j]))))}
	}
	return out
}

// apart is the distance of two wordings by their sorted pieces: 0 for the same, 1 for nothing in common.
func (t *tally) apart(a, b []piece) float32 {
	both, all := 0.0, 0.0
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j == len(b) || i < len(a) && a[i].hash < b[j].hash:
			all += a[i].worth
			i++
		case i == len(a) || b[j].hash < a[i].hash:
			all += b[j].worth
			j++
		default:
			both += a[i].worth
			all += a[i].worth
			i++
			j++
		}
	}
	if all == 0 {
		return 0
	}
	return float32(1 - both/all)
}
