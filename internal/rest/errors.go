// How errors become HTTP answers: the kind of a refusal decides the status, and its message is the detail.

package rest

import (
	"errors"
	"net/http"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// serverFault is all that a caller reads of an error nobody foresaw, which may quote the database. The log has the
// error, under the id of the request.
const serverFault = "something went wrong on the server"

// statuses are the statuses of the kinds of refusals.
var statuses = map[error]int{fault.ErrNotFound: http.StatusNotFound, fault.ErrInvalid: http.StatusBadRequest,
	fault.ErrForbidden: http.StatusForbidden, fault.ErrConflict: http.StatusConflict,
	fault.ErrTooLarge: http.StatusRequestEntityTooLarge, fault.ErrUnavailable: http.StatusServiceUnavailable}

// classify maps an error to its status and detail.
func classify(err error) (int, string) {
	if he, ok := errors.AsType[*httpError](err); ok {
		return he.status, he.msg
	}
	if ce, ok := errors.AsType[*connect.Error](err); ok {
		return connectAnswer(ce)
	}
	if code, ok := statuses[fault.KindOf(err)]; ok {
		return code, err.Error()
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
