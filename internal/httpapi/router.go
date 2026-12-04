package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/service"
)

type Deps struct {
	Svc  *service.Service
	Auth auth.Authenticator
	Log  *slog.Logger
	// CORSOrigins enables CORS for these origins. Local server only; in AWS the HTTP API does it.
	CORSOrigins []string
	// Extra routes outside the contract, by pattern ("/dev/photos/"). Health is always there.
	Extra map[string]http.Handler
}

// rolesOf reads `x-roles` of an operation. Missing or malformed means nobody: fail closed.
func rolesOf(op *openapi3.Operation) []api.Role {
	raw, ok := op.Extensions["x-roles"].([]any)
	if !ok {
		return nil
	}
	roles := make([]api.Role, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			roles = append(roles, api.Role(s))
		}
	}
	return roles
}

// authorize is the AuthenticationFunc of the validator: it runs only for operations that declare a
// security requirement, which in this contract is every operation except login.
func authorize(_ context.Context, in *openapi3filter.AuthenticationInput) error {
	c, ok := auth.FromContext(in.RequestValidationInput.Request.Context())
	if !ok {
		return errUnauthenticated
	}
	op := in.RequestValidationInput.Route.Operation
	if !slices.Contains(rolesOf(op), c.Role) {
		return errForbidden
	}
	return nil
}

// New builds the whole HTTP handler.
func New(d Deps) (http.Handler, error) {
	if d.Svc == nil || d.Auth == nil {
		return nil, errors.New("httpapi: service and authenticator are required")
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	spec, err := api.GetSwagger()
	if err != nil {
		return nil, fmt.Errorf("httpapi: loading the contract: %w", err)
	}
	spec.Servers = nil // the validator would otherwise check the Host header against them
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if public := op.Security != nil && len(*op.Security) == 0; !public && len(rolesOf(op)) == 0 {
				return nil, fmt.Errorf("httpapi: %s %s has no x-roles; declare who may call it", method, path)
			}
		}
	}

	validator := nethttpmiddleware.OapiRequestValidatorWithOptions(spec, &nethttpmiddleware.Options{
		DoNotValidateServers: true,
		Options:              openapi3filter.Options{AuthenticationFunc: authorize},
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, r *http.Request, o nethttpmiddleware.ErrorHandlerOpts) {
			writeValidationError(d.Log, w, r, err, o.StatusCode)
		},
	})

	apiMux := http.NewServeMux()
	strict := api.NewStrictHandlerWithOptions(&server{svc: d.Svc, auth: d.Auth}, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeError(w, http.StatusBadRequest, api.ErrorBodyCodeInvalid, "the request could not be read")
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			writeServiceError(d.Log, w, r, err)
		},
	})
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseRouter:  apiMux,
		Middlewares: []api.MiddlewareFunc{validator},
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeError(w, http.StatusBadRequest, api.ErrorBodyCodeInvalid, "the request could not be read")
		},
	})
	apiMux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, api.ErrorBodyCodeNotFound, "")
	})

	top := http.NewServeMux()
	top.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// API Gateway's $default route forwards preflights to Lambda instead of answering them itself.
	top.HandleFunc("OPTIONS /", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	for pattern, h := range d.Extra {
		top.Handle(pattern, h)
	}
	top.Handle("/", apiMux)

	var h http.Handler = top
	h = authenticate(d.Log, d.Auth, h)
	h = limits(h)
	h = securityHeaders(h)
	h = cors(d.CORSOrigins, h)
	h = accessLog(d.Log, h)
	h = recoverPanics(d.Log, h)
	h = withRequestID(h)
	return h, nil
}
