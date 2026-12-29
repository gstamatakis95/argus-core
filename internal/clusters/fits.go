// The centres of topics are kept from one look to the next, so that a topic stays the same topic while documents come
// and go. They move a little with the documents. A new search runs only when there are twice as many points as at the
// last one, or half as many, or when the centres do not fit any more.

package clusters

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
)

const (
	// worn is the part of its first fit that is left of centres which are looked for again.
	worn = 0.9
	// better is how much better new centres must fit than the known ones to take their place.
	better = 1.02
)

// fit is the centres of topics, and how they were when they were found.
type fit struct {
	centres [][]float32
	points  int
	good    float64
	step    int64 // of the corpus they were moved for
}

// fitOf is the centres for a number of topics, 0 for the suggested one.
func (x *sight) fitOf(ctx context.Context, g *grouped, topics int) (*fit, error) {
	c := x.c
	key := fmt.Sprintf("%s %d %s", foundBy(g.from), topics, c.chosen)
	if g.inside.on {
		key += fmt.Sprintf(" in %d %s %s", g.inside.by, g.inside.of, g.inside.label)
	}
	if g.from == pb.By_BY_MEANING {
		key += " " + c.model
	}
	f, err := x.known(ctx, key, g.points.Dims)
	if err != nil {
		return nil, err
	}
	if f != nil && f.step == c.step {
		return f, nil
	}
	n := len(g.points.Vectors)
	if f != nil {
		good := 0.0
		f.centres, good = c.topicer.Move(g.points, f.centres)
		f.step = c.step
		if n < 2*f.points && 2*n > f.points && good >= worn*f.good {
			return f, nil
		}
		f.good = good
	}
	fresh := &fit{points: n, step: c.step}
	if topics == 0 {
		topics = grouping.Suggest(g.points, c.topicer)
	}
	fresh.centres, fresh.good = c.topicer.Move(g.points, c.topicer.Centres(g.points, topics))
	if f != nil && len(f.centres) == len(fresh.centres) && fresh.good < better*f.good {
		fresh.centres, fresh.good = f.centres, f.good
	}
	c.fits[key] = fresh
	return fresh, x.keepFit(ctx, key, fresh)
}

// known is a fit from memory or from the store, nil when there is none.
func (x *sight) known(ctx context.Context, key string, dims int) (*fit, error) {
	if f := x.c.fits[key]; f != nil {
		return f, nil
	}
	r, err := x.st.Get(ctx, fits, key)
	if err != nil || r == nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(store.Str(r, "centres"))
	if err != nil || dims == 0 || len(raw) == 0 || len(raw)%(4*dims) != 0 {
		return nil, nil
	}
	f := &fit{points: int(store.Int(r, "points")), good: store.Float(r, "fit"), step: -1}
	for at := 0; at < len(raw); at += 4 * dims {
		v := make([]float32, dims)
		for i := range v {
			v[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[at+4*i:]))
		}
		f.centres = append(f.centres, v)
	}
	x.c.fits[key] = f
	return f, nil
}

// keepFit writes new centres to the store. Two people may look at once, and then the last one counts.
func (x *sight) keepFit(ctx context.Context, key string, f *fit) error {
	var raw []byte
	for _, c := range f.centres {
		for _, v := range c {
			raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(v))
		}
	}
	row := store.Row{"id": key, "centres": base64.StdEncoding.EncodeToString(raw), "points": f.points, "fit": f.good}
	return x.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := x.st.Delete(ctx, fits, expr.Eq("id", key)); err != nil {
			return err
		}
		return x.st.InsertMany(ctx, fits, []store.Row{row})
	})
}

// pack writes a vector as text, a byte for each value.
func pack(v []float32) string {
	small := grouping.Shrink(v).Small
	b := make([]byte, len(small))
	for i, x := range small {
		b[i] = byte(x)
	}
	return packed + base64.StdEncoding.EncodeToString(b)
}

// packed marks vectors with a byte for each value. Those without it have four.
const packed = "b:"

// unpack reads it back.
func unpack(s string) (grouping.Vector, error) {
	small := len(s) > len(packed) && s[:len(packed)] == packed
	if small {
		s = s[len(packed):]
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || !small && len(b)%4 != 0 {
		return grouping.Vector{}, errors.Join(errors.New("a vector of a document is not readable"), err)
	}
	if small {
		out := make([]float32, len(b))
		for i, x := range b {
			out[i] = float32(int8(x)) //nolint:gosec // it was one before
		}
		return grouping.Shrink(out), nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return grouping.Shrink(out), nil
}
