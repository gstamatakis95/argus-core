// Tests of which spellings name one person.

package textutil

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestNameKey compares every two of a few names with strings.EqualFold.
func TestNameKey(t *testing.T) {
	names := []string{"Ilker", "İlker", "ılker", "ILKER", "ilker", "Kim", "\u212Aim", "Jonas", "Jona\u017F",
		"Σας", "σασ", "Straße", "STRASSE", ""}
	for _, a := range names {
		for _, b := range names {
			if got := SameName(" "+a+"\t", b); got != strings.EqualFold(a, b) {
				t.Errorf("%q and %q: %v", a, b, got)
			}
		}
	}
}

// Tests of the names that number or code a thing.

// TestParseRef reads names that hold a number or a code, and names that only look like it.
func TestParseRef(t *testing.T) {
	for _, c := range []struct {
		name, word string
		ref        bool
		random     bool
		capitals   bool
	}{
		{name: "#incident-123", word: "incident", ref: true},
		{name: "Incident #123", word: "incident", ref: true},
		{name: "INC0048213", word: "inc", ref: true, capitals: true},
		{name: "PAY-12", word: "pay", ref: true, capitals: true},
		{name: "#inc-2026-03-12-checkout-down", word: "inc", ref: true},
		{name: "Συμβάν 42", word: "συμβαν", ref: true},
		{name: "checkout-7f9c4-x2k", word: "checkout", ref: true, random: true},
		{name: "api-6d4cf56db6-kqzvb", word: "api", ref: true, random: true},
		{name: "550e8400-e29b-41d4-a716-446655440000", ref: true, random: true},
		{name: "9fceb02d0ae598e95dc970b74767f19372d61af8", ref: true, random: true},
		{name: "U024BE7LH", ref: true, random: true},
		{name: "Checkout"}, {name: "S3"}, {name: "log4j"}, {name: "k8s cluster"}, {name: "Ada Lovelace"}, {name: ""},
	} {
		r, ok := ParseRef(c.name)
		if ok != c.ref || r.Word != c.word || r.Random != c.random || r.Capitals != c.capitals {
			t.Errorf("%q read as %+v, %v", c.name, r, ok)
		}
	}
}

// TestSameCodes keeps numbered things apart and forgives how they are written.
func TestSameCodes(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"#incident-123", "Incident 123", true}, {"#incident-123", "#incidnet-123", true},
		{"#incident-123", "#incident-124", false}, {"checkout-7f9c4-x2k", "checkout-7f9c4-x2m", false},
		{"Northwind", "Nortwind", true}, {"Gate 7", "Gate", false},
	} {
		if SameCodes(c.a, c.b) != c.same {
			t.Errorf("%s and %s", c.a, c.b)
		}
	}
}

// Tests for text normalisation and seeded ids. The expected values come from the first version.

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

// Tests of when two spellings are one value.

// TestValueKey checks which spellings are one value, and which signs make two of them.
func TestValueKey(t *testing.T) {
	for _, p := range [][2]string{{"ISO 27001", "ISO-27001"}, {"SOC 2", "SOC-2"}, {"Q1 2025", "Q1, 2025"},
		{"10–20 seats", "10-20 seats"}, {"1,500,000", "1500000"}, {"5 %", "5%"}, {"$ 100", "$100"}, {"10 km", "10km"},
		{"A–", "A-"}} {
		if a, b := ValueKey(p[0]), ValueKey(p[1]); a != b {
			t.Errorf("%s and %s are %q and %q", p[0], p[1], a, b)
		}
	}
	for _, p := range [][2]string{{"10-20", "1020"}, {"10 20", "1020"}, {"-5", "5"}, {"2e-5 mol", "2e5 mol"},
		{"1.5%", "15%"}, {"A-", "A"}, {"1,5", "15"}, {"10-K", "10K"}} {
		if a, b := ValueKey(p[0]), ValueKey(p[1]); a == b {
			t.Errorf("%s and %s are both %q", p[0], p[1], a)
		}
	}
}

// Tests of the words of a text, of learning a form and of reading texts by it.

// TestTokens finds words of any script and tells what varies.
func TestTokens(t *testing.T) {
	var got []string
	for _, x := range FormTokens("User-7 read S3 at 12:30 in Αθήνα, 東京 7f9c4a2 v2", 100) {
		k := x.Key
		if x.Varies {
			k = "#"
		}
		got = append(got, k)
	}
	if want := "user # read s3 at # # in αθηνα 東 京 # v2"; strings.Join(got, " ") != want {
		t.Errorf("%q, want %q", strings.Join(got, " "), want)
	}
	if n := len(FormTokens("a b c d", 2)); n != 2 {
		t.Errorf("%d words, want 2", n)
	}
}

// TestDifferences finds the places where texts differ, with what stands there.
func TestDifferences(t *testing.T) {
	got := Differences([]string{"User alice signed in from Athens today", "User bob signed in from Athens today",
		"User bob signed in from New York today", "User carol signed in from Athens today"}, 5)
	if len(got) != 2 || got[0].Before != "User" || got[0].After != "signed in from" || got[0].Different != 3 ||
		got[0].Values[0] != (FormValue{"bob", 2}) || got[1].Values[1] != (FormValue{"New York", 1}) {
		t.Errorf("%+v", got)
	}
	if got := Differences([]string{"one"}, 5); got != nil {
		t.Errorf("one text differs from itself: %v", got)
	}
	if got := Differences([]string{"", "a b"}, 5); len(got) != 1 {
		t.Errorf("an empty text and another: %v", got)
	}
}

// notices are texts of one wording.
var notices = []string{
	"Login failed for user bob from 10.0.0.7 on host web-1 after 3 attempts at 2026-12-03T10:00:05Z, path /srv/a",
	"Login failed for user alice from 10.0.0.9 on host web-2 after 5 attempts at 2026-12-03T10:04:15Z, path /srv/b/c",
	"Login failed for user carol from 10.0.1.2 on host web-3 after 4 attempts at 2026-12-04T11:00:00Z, path /srv/a",
}

// TestForm learns a form and reads a text by it that it was not learned from.
func TestForm(t *testing.T) {
	f, ds := LearnForm(notices)
	if len(f.Gaps) != 6 || len(ds) != 6 || ds[2].Values[0].Text != "web-1" || ds[0].Before != "failed for user" {
		t.Fatalf("form %+v, differences %+v", f, ds)
	}
	for i, n := range strings.Fields("user ip host attempts time path") {
		f.Gaps[i].Name = n
	}
	text := "Έγινε:\nLogin failed for user Zoë Lee from 192.168.7.1 on host db.eu-9 after 12 attempts at 2027-01-01, " +
		"path /x/"
	got, ok := f.Read(text)
	if !ok || len(got) != 6 {
		t.Fatalf("%v %+v", ok, got)
	}
	said, runes := map[string]string{}, []rune(text)
	for _, v := range got {
		said[v.Name] = v.Text
		if string(runes[v.Start:v.End]) != v.Text || string(runes[v.QuoteStart:v.QuoteEnd]) != v.Quote ||
			!strings.HasPrefix(v.Quote, "Login") {
			t.Errorf("place of %+v", v)
		}
	}
	want := map[string]string{"user": "Zoë Lee", "ip": "192.168.7.1", "host": "db.eu-9", "attempts": "12",
		"time": "2027-01-01", "path": "/x/"}
	if !reflect.DeepEqual(said, want) {
		t.Errorf("%v, want %v", said, want)
	}
}

// TestOtherTexts reads texts that do not follow a form, and one with empty places.
func TestOtherTexts(t *testing.T) {
	f, _ := LearnForm(notices)
	for _, other := range []string{"", "The coffee machine on floor 3 is broken"} {
		if _, ok := f.Read(other); ok {
			t.Errorf("%q follows the form", other)
		}
	}
	if got, ok := f.Read("Login failed for user from 10.0.0.7 on host web-1 after attempts at 2, path /srv/a"); !ok ||
		len(got) != 4 {
		t.Errorf("empty gaps: %v %+v", ok, got)
	}
}

// TestLongLines quotes a part of a line that is long.
func TestLongLines(t *testing.T) {
	long := strings.Repeat("the same words again and ", 20)
	f, _ := LearnForm([]string{long + "a1 is here " + long, long + "b2 is here " + long})
	got, ok := f.Read(long + "c3 is here " + long)
	if !ok || len(got) != 1 || got[0].Text != "c3" || len(got[0].Quote) > quoteLong ||
		!strings.Contains(got[0].Quote, "c3") {
		t.Errorf("%v %+v", ok, got)
	}
}
