// Projected documents (ports/search.Doc) and the way their values are written as text.

package search

import (
	"fmt"
	"strconv"

	port "github.com/gstamatakis95/argus-core/ports/search"
)

// Doc is one projected document (ports/search).
type Doc = port.Doc

// itoa formats an int.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// PyStr writes a value the way Python's str() does for the JSON values a row holds; nil is empty.
func PyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// pyStr is PyStr.
func pyStr(v any) string {
	return PyStr(v)
}
