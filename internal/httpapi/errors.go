package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/routers"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/service"
)

var errForbidden = errors.New("forbidden")

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code api.ErrorBodyCode, msg string) {
	writeJSON(w, status, errBody(code, msg))
}

// domainMessage keeps the short, written-by-us part of a service error ("invalid: x" -> "x").
func domainMessage(err error) string {
	msg := err.Error()
	if _, rest, ok := strings.Cut(msg, ": "); ok {
		return rest
	}
	return msg
}

// writeServiceError answers an error returned by a handler. Domain errors become 404/409/422; anything
// else is a 500 whose cause goes to the log and never to the client.
func writeServiceError(log *slog.Logger, w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errUnauthenticated):
		writeError(w, http.StatusUnauthorized, api.ErrorBodyCodeUnauthorized, "")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, api.ErrorBodyCodeForbidden, "")
	case errors.Is(err, service.ErrNotFound):
		writeError(w, http.StatusNotFound, api.ErrorBodyCodeNotFound, domainMessage(err))
	case errors.Is(err, service.ErrBlocked):
		writeError(w, http.StatusConflict, api.ErrorBodyCodeBlocked, domainMessage(err))
	case errors.Is(err, service.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, api.ErrorBodyCodeInvalid, domainMessage(err))
	case errors.Is(err, service.ErrBusy), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		log.Warn("request could not be completed", "request_id", requestID(r.Context()), "err", err)
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, api.ErrorBodyCodeInternal, "")
	default:
		log.Error("request failed", "request_id", requestID(r.Context()), "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, api.ErrorBodyCodeInternal, "")
	}
}

// writeValidationError answers what the OpenAPI validator rejected: no token, a role that is not
// allowed, an unknown route or a request that does not match the schema.
func writeValidationError(log *slog.Logger, w http.ResponseWriter, r *http.Request, err error, suggested int) {
	switch {
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, api.ErrorBodyCodeForbidden, "")
	case errors.Is(err, errUnauthenticated):
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, api.ErrorBodyCodeUnauthorized, "")
	case errors.Is(err, routers.ErrMethodNotAllowed):
		writeError(w, http.StatusMethodNotAllowed, api.ErrorBodyCodeInvalid, "method not allowed")
	case suggested == http.StatusNotFound:
		writeError(w, http.StatusNotFound, api.ErrorBodyCodeNotFound, "")
	case suggested == http.StatusInternalServerError:
		log.Error("validation failed", "request_id", requestID(r.Context()), "err", err)
		writeError(w, http.StatusInternalServerError, api.ErrorBodyCodeInternal, "")
	default:
		// The detail is not sent back: it can quote what the client wrote (a password, for example).
		log.Debug("request rejected by the contract", "request_id", requestID(r.Context()), "err", err)
		status := http.StatusUnprocessableEntity
		if r.URL.Path == "/auth/login" {
			status = http.StatusBadRequest // the contract of the login says 400
		}
		writeError(w, status, api.ErrorBodyCodeInvalid, "the request does not match the contract")
	}
}
