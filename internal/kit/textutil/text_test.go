// Tests for text normalisation and seeded ids. The expected values come from the first version.

package textutil

import (
	"slices"
	"testing"
)

// TestSeededIDsMatchTheRecording checks the generator against random.Random(seed).getrandbits(64).
func TestSeededIDsMatchTheRecording(t *testing.T) {
	g := NewMT19937(7)
	if a, b := g.Bits64(), g.Bits64(); a != 0xf2a74de452e6b438 || b != 0x6513270e269e0d37 {
		t.Fatalf("seed 7 gave %016x %016x", a, b)
	}
	if v := NewMT19937(1<<40 + 5).Bits64(); v != 0x8454f73c811f1124 {
		t.Fatalf("a 41-bit seed gave %016x", v)
	}
	if id := NewIDIn(WithIDs(t.Context(), 7), "ent"); id != "ent_f2a74de452e6b438" {
		t.Fatalf("NewIDIn = %s", id)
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

// TestHashEmbedderMatchesTheRecording checks one cosine against the first version's embedder.
func TestHashEmbedderMatchesTheRecording(t *testing.T) {
	e := NewLabelEmbedder(1024)
	got := Cosine(e.Embed("customer account"), e.Embed("Accounts"))
	if d := got - 0.6602253317832947; d > 1e-6 || d < -1e-6 {
		t.Fatalf("cosine = %v", got)
	}
}

// TestWords checks how texts of several languages are split and folded.
func TestWords(t *testing.T) {
	cases := map[string][]string{
		"Don't split_me 3x":      {"don", "t", "split", "me", "3x"},
		"Ο Γιώργος, στην ΑΘΗΝΑ!": {"ο", "γιωργοσ", "στην", "αθηνα"},
		"προϋπολογισμός ΐ":       {"προυπολογισμοσ", "ι"},
		"Café Müller, Łódź":      {"cafe", "muller", "lodz"},
		"Cafe\u0301 Straße":      {"cafe", "strasse"},
		"Ёлка 2024":              {"елка", "2024"},
		"हिन्दी भाषा":            {"हिन्दी", "भाषा"},
		"東京のcafe":                {"東", "京", "の", "cafe"},
		"ガス":                     {"ガス"},
		"10 m² ½ — €":            {"10", "m"},
		"":                       nil,
	}
	for in, want := range cases {
		if got := Words(in); !slices.Equal(got, want) {
			t.Errorf("Words(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestNamesInOtherAlphabets checks that names stay apart when they differ and meet when only accents or case do.
func TestNamesInOtherAlphabets(t *testing.T) {
	for _, p := range [][2]string{{"Αθήνα", "ΑΘΗΝΑ"}, {"Παπαδόπουλος", "ΠΑΠΑΔΟΠΟΥΛΟΣ"}, {"Café", "CAFE"}} {
		if NormName(p[0]) != NormName(p[1]) || NormLabel(p[0]) != NormLabel(p[1]) {
			t.Errorf("%s and %s differ: %q %q", p[0], p[1], NormName(p[0]), NormName(p[1]))
		}
	}
	for _, p := range [][2]string{{"Αθήνα", "Πάτρα"}, {"★", "☆"}} {
		if NormName(p[0]) == NormName(p[1]) {
			t.Errorf("%s and %s are both %q", p[0], p[1], NormName(p[0]))
		}
	}
	e := NewLabelEmbedder(1024)
	if near, far := Cosine(e.Embed("Πελάτης"), e.Embed("πελάτες")), Cosine(e.Embed("Πελάτης"),
		e.Embed("Τιμολόγιο")); near < far+0.2 {
		t.Errorf("a close Greek label scores %v, another word %v", near, far)
	}
}

// TestEntityKey checks which spellings are one name, and that a sign or a point can make two of them.
func TestEntityKey(t *testing.T) {
	for _, p := range [][2]string{{"Data Dog", "DATADOG"}, {"Acme, Inc.", "acme inc"}, {"Ticket #4711", "ticket 4711"},
		{"Ticket#4711", "Ticket 4711"}, {"C ++", "c"}, {"Αθήνα", "ΑΘΗΝΑ"}, {"Release 1.5.", "release 1.5"},
		{"Ben+Jerry", "Ben & Jerry"}, {"Node.js", "NodeJS"}, {"★ ★", "★★"}} {
		if a, b := EntityKey(p[0]), EntityKey(p[1]); a != b {
			t.Errorf("%s and %s are %q and %q", p[0], p[1], a, b)
		}
	}
	for _, p := range [][2]string{{"C", "C++"}, {"C#", "C++"}, {"C", "C#"}, {"1.5", "15"}, {"C++17", "C17"},
		{"Galaxy S8", "Galaxy S8+"}, {"★", "☆"}} {
		if a, b := EntityKey(p[0]), EntityKey(p[1]); a == b {
			t.Errorf("%s and %s are both %q", p[0], p[1], a)
		}
	}
}

// TestSimilarity checks how alike spellings are, and which of several is the closest.
func TestSimilarity(t *testing.T) {
	if got := Similarity("abcd", "bcde"); got != 0.75 {
		t.Errorf("Similarity = %v", got)
	}
	if Similarity("", "") != 1 || Similarity("a", "") != 0 {
		t.Error("empty texts")
	}
	if got, ok := Closest("acmee", []string{"apex", "acme", "acne"}, 0.8); !ok || got != "acme" {
		t.Errorf("Closest = %q %v", got, ok)
	}
	if got, ok := Closest("ab", []string{"abc", "abd"}, 0.8); !ok || got != "abd" {
		t.Errorf("a tie gives %q %v", got, ok)
	}
	if _, ok := Closest("zebra", []string{"acme"}, 0.8); ok {
		t.Error("nothing is close to zebra")
	}
}
