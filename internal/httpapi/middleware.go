package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
)

const (
	maxBodyBytes   = 1 << 20 // the biggest body of the contract (a telemetry batch) is a few tens of KB
	maxTokenBytes  = 8 << 10
	requestTimeout = 25 * time.Second // API Gateway gives up at 30 s
)

type ctxKey int

const (
	requestIDKey ctxKey = 1
	callerKey    ctxKey = 2
)

// caller is filled in by authenticate and read by accessLog, which sits outside of it.
type caller struct{ company, user, role string }

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b [8]byte
		_, _ = rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

// recoverPanics turns a panic into a 500 so one bad request never takes the process down.
func recoverPanics(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				stack := string(debug.Stack())
				if len(stack) > 4096 {
					stack = stack[:4096]
				}
				log.Error("panic", "request_id", requestID(r.Context()), "panic", p, "stack", stack)
				writeError(w, http.StatusInternalServerError, api.ErrorBodyCodeInternal, "")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// accessLog writes one line per request. It never logs headers, the query string or the body, so
// tokens, passwords and personal data stay out of the logs.
func accessLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		who := &caller{}
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), callerKey, who)))
		attrs := []any{
			"request_id", requestID(r.Context()), "method", r.Method, "path", r.URL.Path,
			"status", sw.status, "ms", time.Since(start).Milliseconds(), "bytes", sw.bytes,
		}
		if who.user != "" {
			attrs = append(attrs, "company", who.company, "user", who.user, "role", who.role)
		}
		log.Info("request", attrs...)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store") // the answers are personal and change all the time
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

func limits(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		r = r.WithContext(ctx)
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || len(h) > maxTokenBytes || !strings.EqualFold(h[:7], "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

// authenticate verifies the bearer token and puts the claims in the context. It never rejects by
// itself: the OpenAPI validator decides which routes need a user. A token that does not verify simply
// leaves the request anonymous.
func authenticate(log *slog.Logger, a auth.Authenticator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := bearerToken(r); token != "" {
			switch c, err := a.Verify(r.Context(), token); {
			case err == nil:
				if who, ok := r.Context().Value(callerKey).(*caller); ok {
					*who = caller{company: c.CompanyID, user: c.UserID, role: string(c.Role)}
				}
				r = r.WithContext(auth.WithClaims(r.Context(), c))
			case !errors.Is(err, auth.ErrInvalidToken):
				// The identity provider could not be reached, for example: not the client's fault.
				log.Error("token verification failed", "request_id", requestID(r.Context()), "err", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// cors is only used by the local server; in AWS the HTTP API answers CORS itself.
func cors(origins []string, next http.Handler) http.Handler {
	if len(origins) == 0 {
		return next
	}
	allowed := map[string]bool{}
	for _, o := range origins {
		allowed[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && allowed[origin] {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Max-Age", "600")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
