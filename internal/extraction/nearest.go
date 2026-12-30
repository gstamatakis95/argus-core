// Which of many texts are closest to one: the solved examples and the properties that a prompt shows for a passage.
// With an embedding model they are compared by meaning, else by the words they share, rare words first.

package extraction

import (
	"context"
	"crypto/sha256"
	"math"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// stemRunes is how much of a word counts when texts are compared by words, so that "located" is "location".
const stemRunes = 5

// Nearest ranks a fixed list of texts by how close they are to another text.
type Nearest struct {
	emb  index.Embedder
	vecs [][]float32
	bags []map[string]float64
	idf  map[string]float64
	mu   sync.Mutex
	kept [2]map[[sha256.Size]byte][]int // the orders of the newest texts asked about, and of those before them
	// missed, when set, hears of each text that was compared by words because the embedding model did not answer.
	missed func()
}

// NewNearest prepares the texts. With no embedder, or one that fails, they are compared by words.
func NewNearest(ctx context.Context, emb index.Embedder, texts []string) *Nearest {
	n := &Nearest{idf: map[string]float64{}}
	bags := make([]map[string]float64, len(texts))
	for i, t := range texts {
		bags[i] = bagOf(t)
		for w := range bags[i] {
			n.idf[w]++
		}
	}
	for w, in := range n.idf {
		n.idf[w] = math.Log(1 + float64(len(texts))/in)
	}
	for _, b := range bags {
		n.bags = append(n.bags, n.weighed(b))
	}
	if emb != nil && len(texts) > 0 {
		if vs, err := emb.Embed(ctx, texts); err == nil && len(vs) == len(texts) {
			n.emb = emb
			for _, v := range vs {
				n.vecs = append(n.vecs, unit(v))
			}
		}
	}
	return n
}

// bagOf counts the words of a text by how they start.
func bagOf(text string) map[string]float64 {
	out := map[string]float64{}
	for _, w := range textutil.Words(text) {
		out[sl(w, 0, min(stemRunes, utf8.RuneCountInString(w)))]++
	}
	return out
}

// weighed gives each word its weight, over the length of the whole. Words that none of the texts has are left out.
func (n *Nearest) weighed(bag map[string]float64) map[string]float64 {
	out, sum := map[string]float64{}, 0.0
	for _, w := range basic.SortedKeys(bag) {
		if v := (1 + math.Log(bag[w])) * n.idf[w]; v > 0 {
			out[w] = v
			sum += v * v
		}
	}
	for w := range out {
		out[w] /= math.Sqrt(sum)
	}
	return out
}

// Order lists the places of the texts, the closest first. By words, those that share none are left out. The order for a
// text is kept for a while, so that asking again gives the same prompt whatever became of the embedding model.
func (n *Nearest) Order(ctx context.Context, text string) []int {
	key := sha256.Sum256([]byte(text))
	if got, ok := n.known(key); ok {
		return slices.Clone(got)
	}
	return slices.Clone(n.keep(key, n.rank(ctx, text)))
}

// known is the order that was given for a text.
func (n *Nearest) known(key [sha256.Size]byte) ([]int, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.kept {
		if got, ok := m[key]; ok {
			return got, true
		}
	}
	return nil, false
}

// mostOrders is how many orders are kept before the oldest go. A run asks for each text twice, soon after each other.
const mostOrders = 20000

// keep remembers the order for a text and returns it, or the one that somebody else kept in the meantime.
func (n *Nearest) keep(key [sha256.Size]byte, order []int) []int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if first, ok := n.kept[0][key]; ok {
		return first
	}
	if n.kept[0] == nil || len(n.kept[0]) >= mostOrders {
		n.kept[0], n.kept[1] = map[[sha256.Size]byte][]int{}, n.kept[0]
	}
	n.kept[0][key] = order
	return order
}

// mostKept is how many of the closest texts are remembered for a text.
const mostKept = 200

// rank scores every text once.
func (n *Nearest) rank(ctx context.Context, text string) []int {
	score, all := n.byMeaning(ctx, text)
	if score == nil {
		if n.missed != nil {
			n.missed()
		}
		score = n.byWords(text)
	}
	var out []int
	for i := range score {
		if all || score[i] > 0 {
			out = append(out, i)
		}
	}
	slices.SortStableFunc(out, func(a, b int) int {
		switch {
		case score[a] > score[b]:
			return -1
		case score[a] < score[b]:
			return 1
		}
		return 0
	})
	return slices.Clone(out[:min(mostKept, len(out))])
}

// byMeaning compares vectors, nil when there is no model for them or it does not answer.
func (n *Nearest) byMeaning(ctx context.Context, text string) ([]float64, bool) {
	if n.emb == nil {
		return nil, false
	}
	v, err := n.emb.Embed(ctx, []string{text})
	if err != nil || len(v) != 1 {
		return nil, false
	}
	q, out := unit(v[0]), make([]float64, len(n.vecs))
	for i, x := range n.vecs {
		if len(x) == len(q) {
			out[i] = textutil.Cosine(q, x)
		}
	}
	return out, true
}

// unit is a vector of length one in the same direction. Not every model gives such vectors.
func unit(v []float32) []float32 {
	sum := 0.0
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / math.Sqrt(sum))
	}
	return out
}

// byWords compares the words that the texts share.
func (n *Nearest) byWords(text string) []float64 {
	q := n.weighed(bagOf(text))
	words := basic.SortedKeys(q)
	out := make([]float64, len(n.bags))
	for i, b := range n.bags {
		for _, w := range words {
			out[i] += q[w] * b[w]
		}
	}
	return out
}
