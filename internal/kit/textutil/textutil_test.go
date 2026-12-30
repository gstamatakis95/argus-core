// Tests of what is offered to somebody who names what is not there.

package textutil_test

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// TestOffer names things almost right, wrong, and among too many to list.
func TestOffer(t *testing.T) {
	some := []textutil.Option{{Name: "Customer", ID: "cls_customer", Aliases: []string{"Client"}},
		{Name: "Product", ID: "cls_product"}}
	many := textutil.Names([]string{"a1", "b2", "c3", "d4", "e5", "f6", "g7", "h8", "i9", "j1", "k2", "l3", "m4"})
	for _, c := range []struct {
		word    string
		options []textutil.Option
		want    string
	}{
		{"Client", some, "Did you mean Customer (cls_customer)?"},
		{"custommer", some, "Did you mean Customer (cls_customer)?"},
		{"cls_prodcut", some, "Did you mean Product (cls_product)?"},
		{"Weather", some, "There is Customer (cls_customer), Product (cls_product)."},
		{"cls_zzz", some, "There is Customer (cls_customer), Product (cls_product)."},
		{"Weather", many, ""},
		{"Weather", nil, ""},
	} {
		if got := textutil.Offer(c.word, c.options); got != c.want {
			t.Errorf("%s: %q, want %q", c.word, got, c.want)
		}
	}
	if got := textutil.Meant("Weather", some); got != "" {
		t.Errorf("nothing is like Weather, and yet %q", got)
	}
}
