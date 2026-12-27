// IRIs: the one an ontology element has in every export, and resolving a reference against a base (RFC 3986, section
// 5), without the escaping net/url does.

package rdf

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// iriParts splits an IRI into scheme, authority, path, query and fragment (RFC 3986, appendix B).
var iriParts = regexp.MustCompile(`^(([A-Za-z][A-Za-z0-9+.-]*):)?(//([^/?#]*))?([^?#]*)(\?([^#]*))?(#(.*))?$`)

// resolveIRI resolves a reference against a base. An absolute reference is kept as it is written.
func resolveIRI(base, ref string) string {
	r := iriParts.FindStringSubmatch(ref)
	if r == nil || r[1] != "" || base == "" {
		return ref
	}
	b := iriParts.FindStringSubmatch(base)
	if b == nil {
		return ref
	}
	authority, path, query := b[3], b[5], b[6]
	switch {
	case r[3] != "":
		authority, path, query = r[3], dotless(r[5]), r[6]
	case r[5] == "" && r[6] != "":
		query = r[6]
	case strings.HasPrefix(r[5], "/"):
		path, query = dotless(r[5]), r[6]
	case r[5] != "":
		path, query = dotless(merged(authority, path, r[5])), r[6]
	}
	return b[1] + authority + path + query + r[8]
}

// merged puts a relative path in the folder of the base path.
func merged(authority, base, ref string) string {
	if authority != "" && base == "" {
		return "/" + ref
	}
	return base[:strings.LastIndexByte(base, '/')+1] + ref
}

// dotless removes the "." and ".." segments of a path.
func dotless(path string) string {
	var out []string
	segs := strings.Split(path, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		switch s {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 1 || len(out) == 1 && out[0] != "" {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return strings.Join(out, "/")
}

const (
	// maxName is the longest namespace or base, which is repeated in every name under it.
	maxName = 2000
	// maxNames is how much text the names of a document may take that are longer than what is written there.
	maxNames = 64 << 20
)

// errNames is the answer to a document with more.
var errNames = errors.New("the names of the document take more than " + strconv.Itoa(maxNames>>20) + " MB")

// names keeps each name that a reader puts together from a namespace or a base once, and counts them. A short document
// can name a long namespace any number of times.
type names struct {
	made map[string]string
	size int
}

// keep returns the one copy of a name.
func (n *names) keep(name string) (string, error) {
	if known, ok := n.made[name]; ok {
		return known, nil
	}
	if err := n.count(len(name)); err != nil {
		return "", err
	}
	if n.made == nil {
		n.made = map[string]string{}
	}
	n.made[name] = name
	return name, nil
}

// count adds text to the names.
func (n *names) count(letters int) error {
	if n.size += letters; n.size > maxNames {
		return errNames
	}
	return nil
}

// resolve is resolveIRI for the reference of a document. One that is absolute is in the document already.
func (n *names) resolve(base, ref string) (string, error) {
	iri := resolveIRI(base, ref)
	if iri == ref {
		return ref, nil
	}
	return n.keep(iri)
}

// NotInID tells whether a character may not stand in the id of a new element: those an IRI cannot have, and the
// percent sign, which encodes them there.
func NotInID(c rune) bool {
	return c == '%' || notInIRI(c)
}

// Element is the IRI of a class or property.
func Element(id string) Term {
	return I(ONT + ElementName(id))
}

// ElementName is what follows the namespace in the IRI of a class or property. No two ids share one: characters that
// an IRI cannot have are percent-encoded, and so is the percent sign. ElementID reads it back.
func ElementName(id string) string {
	return encode(id, NotInID)
}

// ElementID is the id of the class or property with a name made by ElementName. A percent sign that encodes nothing
// stays as it is.
func ElementID(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '%' && i+2 < len(name) && isHex(name[i+1]) && isHex(name[i+2]) {
			c, _ := strconv.ParseUint(name[i+1:i+3], 16, 8)
			b.WriteByte(byte(c))
			i += 2
			continue
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

// encode percent-encodes the characters that are to go. All of them are ASCII.
func encode(s string, goes func(rune) bool) string {
	if !strings.ContainsFunc(s, goes) {
		return s
	}
	var b strings.Builder
	for _, c := range s {
		if goes(c) {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}
