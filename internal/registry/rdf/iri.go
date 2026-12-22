// Relative IRIs: resolving a reference against a base (RFC 3986, section 5), without the escaping net/url does.

package rdf

import (
	"regexp"
	"strings"
)

// iriParts splits an IRI into scheme, authority, path, query and fragment (RFC 3986, appendix B).
var iriParts = regexp.MustCompile(`^(([A-Za-z][A-Za-z0-9+.-]*):)?(//([^/?#]*))?([^?#]*)(\?([^#]*))?(#(.*))?$`)

// ResolveIRI resolves a reference against a base. An absolute reference is kept as it is written.
func ResolveIRI(base, ref string) string {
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
