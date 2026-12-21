// Tests for text normalisation and seeded ids; the expected values come from the Python port.

package textutil

import "testing"

// TestSeededIDsMatchPython checks the generator against random.Random(seed).getrandbits(64).
func TestSeededIDsMatchPython(t *testing.T) {
	g := NewMT19937(7)
	if a, b := g.Bits64(), g.Bits64(); a != 0xf2a74de452e6b438 || b != 0x6513270e269e0d37 {
		t.Fatalf("seed 7 gave %016x %016x", a, b)
	}
	if v := NewMT19937(1<<40 + 5).Bits64(); v != 0x8454f73c811f1124 {
		t.Fatalf("a 41-bit seed gave %016x", v)
	}
	SeedIDs(7)
	defer SeedIDs(-1)
	if id := NewID("ent"); id != "ent_f2a74de452e6b438" {
		t.Fatalf("NewID = %s", id)
	}
}

// TestNormalisation checks labels, names, text and token F1.
func TestNormalisation(t *testing.T) {
	cases := map[string]string{"CustomerAccounts": "customer account", "support_tickets": "support ticket",
		"Companies": "company", "Boxes": "box", "Status": "status", "Bus": "bus"}
	for in, want := range cases {
		if got := NormLabel(in); got != want {
			t.Errorf("NormLabel(%q) = %q, want %q", in, got, want)
		}
	}
	if got := NormText("Héllo, World_x! 3"); got != "héllo world_x 3" {
		t.Errorf("NormText = %q", got)
	}
	if got := TokenF1("customer account", "account"); got < 0.66 || got > 0.67 {
		t.Errorf("TokenF1 = %v", got)
	}
}

// TestHashEmbedderMatchesPython checks one cosine against the Python embedder.
func TestHashEmbedderMatchesPython(t *testing.T) {
	e := NewHashEmbedder(1024)
	got := Cosine(e.Embed("customer account"), e.Embed("Accounts"))
	if d := got - 0.6602253317832947; d > 1e-6 || d < -1e-6 {
		t.Fatalf("cosine = %v", got)
	}
}
