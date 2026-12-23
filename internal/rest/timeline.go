// An entity along valid time, as believed at the request's transaction time (temporal_views.timeline): one lane
// per property, one bar per fact version.

package rest

import (
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// timelineRoute answers GET /temporal/timeline/{id}.
func (g *API) timelineRoute(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	id := c.path("id")
	txAt := ""
	if p := store.ViewOf(c.ctx); p != nil {
		txAt = p.TxAt
	}
	live := store.WithView(c.ctx, bitemporal.Point{})
	e, bands, err := w.k.Timeline(live, id)
	if err != nil {
		return nil, err
	}
	lanes, marks := w.lanes(bands, id, txAt)
	versions, err := w.k.Store().VersionsOf(live, knowledge.Entities.Name, store.Str(e, "id"))
	if err != nil {
		return nil, err
	}
	sl := []map[string]any{}
	for _, v := range versions {
		if !holdsAt(v, txAt) {
			continue
		}
		d := store.Map(v, "data")
		sl = append(sl, map[string]any{"valid_from": v["valid_from"], "valid_to": v["valid_to"], "name": d["name"],
			"class_id": d["class_id"], "status": d["status"], "tx_from": v["tx_from"]})
	}
	slices.SortStableFunc(sl, loose.By("valid_from"))
	return map[string]any{"entity": map[string]any{"id": id, "name": w.label(id), "slices": sl},
		"tx_at": loose.OrNil(txAt), "lanes": lanes, "tx_marks": marks}, nil
}

// holdsAt says whether a version was believed at txAt (the current belief when txAt is empty).
func holdsAt(v store.Row, txAt string) bool {
	to := store.Str(v, "tx_to")
	if txAt == "" {
		return to == ""
	}
	return store.Str(v, "tx_from") <= txAt && (to == "" || txAt < to)
}

// lanes groups the fact versions believed at txAt by property and direction.
func (w *wb) lanes(bands []knowledge.Band, id, txAt string) ([]map[string]any, []string) {
	lanes := map[string]map[string]any{}
	var order []string
	marks := map[string]bool{}
	for _, b := range bands {
		for _, v := range b.Versions {
			marks[store.Str(v, "tx_from")] = true
			if t := store.Str(v, "tx_to"); t != "" {
				marks[t] = true
			}
			d := store.Map(v, "data")
			if !holdsAt(v, txAt) || d["status"] == "merged" {
				continue
			}
			inverse := d["object_id"] == id && d["subject_id"] != id
			key := loose.String(d["property_id"])
			if inverse {
				key += "~"
			}
			if lanes[key] == nil {
				lanes[key] = w.lane(loose.String(d["property_id"]), inverse)
				order = append(order, key)
			}
			lanes[key]["bars"] = append(lanes[key]["bars"].([]map[string]any), w.bar(v, d, inverse))
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, k := range order {
		bars := lanes[k]["bars"].([]map[string]any)
		sort.SliceStable(bars, func(i, j int) bool {
			a, b := loose.String(bars[i]["valid_from"]), loose.String(bars[j]["valid_from"])
			return a < b || (a == b && loose.String(bars[i]["tx_from"]) < loose.String(bars[j]["tx_from"]))
		})
		out = append(out, lanes[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i]["inverse"] != out[j]["inverse"] {
			return out[j]["inverse"] == true
		}
		return loose.String(out[i]["property"]) < loose.String(out[j]["property"])
	})
	ms := make([]string, 0, len(marks))
	for m := range marks {
		ms = append(ms, m)
	}
	sort.Strings(ms)
	return out, ms
}

// lane starts the lane of a property.
func (w *wb) lane(pid string, inverse bool) map[string]any {
	var card any
	if p, ok := w.o.Properties[w.o.Resolve(pid)]; ok {
		card = p.Cardinality
	}
	return map[string]any{"property_id": pid, "property": w.label(pid), "inverse": inverse, "cardinality": card,
		"bars": []map[string]any{}}
}

// bar is one fact version on a lane.
func (w *wb) bar(v store.Row, d map[string]any, inverse bool) map[string]any {
	value := firstOr(loose.OrNil(loose.String(d["value_norm"])), d["value"])
	if o := loose.String(d["object_id"]); o != "" {
		value = w.label(o)
	}
	if inverse {
		value = w.label(d["subject_id"])
	}
	f, _ := d["features"].(map[string]any)
	return map[string]any{"id": v["id"], "vid": v["vid"], "valid_from": v["valid_from"], "valid_to": v["valid_to"],
		"tx_from": v["tx_from"], "value": value, "state": d["status"], "assertion_status": d["assertion_status"],
		"origin": d["origin"], "locked": loose.Present(d["locked"]), "confidence": d["confidence"],
		"author_kind": v["author_kind"], "temporal": f["temporal"]}
}
