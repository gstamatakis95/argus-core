// How domain errors become HTTP answers: an unknown id is 404 "not found: 'id'", a refused schema op 409, a request
// that cannot be done as asked 400, a forbidden one 403.

package rest

import (
	"errors"
	"net/http"
	"strings"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// notFoundErrs are the domains' not-found sentinels.
var notFoundErrs = []error{knowledge.ErrNotFound, review.ErrNotFound, ingest.ErrNotFound, extraction.ErrNotFound,
	alerts.ErrNotFound}

// invalidErrs are the domains' invalid-request sentinels.
var invalidErrs = []error{knowledge.ErrInvalid, review.ErrInvalid, ingest.ErrInvalid, alerts.ErrInvalid,
	search.ErrInvalid, extraction.ErrNoOntology, ingest.ErrTooLarge, store.ErrReadOnlyView}

// serverFault is all that a caller reads of an error nobody foresaw, which may quote the database. The log has the
// error, under the id of the request.
const serverFault = "something went wrong on the server"

// classify maps an error to its status and detail.
func classify(err error) (int, string) {
	var he *httpError
	var ke *registry.KeyError
	var oe *registry.OpError
	var ake *align.KeyError
	var ave *align.ValueError
	var ce *connect.Error
	switch {
	case errors.As(err, &he):
		return he.status, he.msg
	case errors.As(err, &ke):
		return http.StatusNotFound, "not found: " + ke.Error()
	case errors.As(err, &oe):
		return http.StatusConflict, oe.Error()
	case errors.As(err, &ake):
		return http.StatusNotFound, ake.Error()
	case errors.As(err, &ave):
		return http.StatusBadRequest, ave.Error()
	case errors.Is(err, review.ErrForbidden):
		return http.StatusForbidden, strings.TrimPrefix(err.Error(), "forbidden: ")
	case errors.As(err, &ce):
		return connectAnswer(ce)
	}
	return sentinel(err)
}

// sentinel maps the not-found and invalid sentinels, anything else is a server error.
func sentinel(err error) (int, string) {
	for _, s := range notFoundErrs {
		if errors.Is(err, s) {
			id := strings.TrimPrefix(err.Error(), "not found: ")
			if id == "not found" {
				return http.StatusNotFound, "not found"
			}
			return http.StatusNotFound, "not found: '" + id + "'"
		}
	}
	for _, s := range invalidErrs {
		if errors.Is(err, s) {
			return http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid: ")
		}
	}
	return http.StatusInternalServerError, serverFault
}

// connectAnswer maps an error of a domain that answers over Connect.
func connectAnswer(ce *connect.Error) (int, string) {
	code := connectStatus(ce.Code())
	if code == http.StatusInternalServerError {
		return code, serverFault
	}
	return code, ce.Message()
}

// connectStatus maps a Connect code to HTTP.
func connectStatus(c connect.Code) int {
	switch c {
	case connect.CodeNotFound:
		return http.StatusNotFound
	case connect.CodeInvalidArgument:
		return http.StatusBadRequest
	case connect.CodePermissionDenied:
		return http.StatusForbidden
	case connect.CodeFailedPrecondition, connect.CodeAlreadyExists:
		return http.StatusConflict
	case connect.CodeUnauthenticated:
		return http.StatusUnauthorized
	case connect.CodeResourceExhausted:
		return http.StatusRequestEntityTooLarge
	case connect.CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}
