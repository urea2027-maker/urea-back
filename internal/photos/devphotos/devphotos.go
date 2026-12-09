// Package devphotos is a Photos for local development: files live in memory and are served by the
// local server itself. It is never linked into the Lambda binary.
package devphotos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/service"
)

const maxBytes = 10 << 20

// Prefix is where Handler must be mounted.
const Prefix = "/dev/photos/"

var pathPattern = regexp.MustCompile(`^[a-z0-9-]{1,40}/[0-9a-f-]{36}$`)

type file struct {
	contentType string
	data        []byte
}

type Photos struct {
	baseURL string
	mu      sync.Mutex
	files   map[string]file
}

var _ service.Photos = (*Photos)(nil)

// New creates the store; baseURL is how the browser reaches this server, e.g. http://localhost:8080.
func New(baseURL string) *Photos {
	return &Photos{baseURL: strings.TrimRight(baseURL, "/"), files: map[string]file{}}
}

func (p *Photos) NewUpload(_ context.Context, companyID string, _ api.UploadRequestContentType, _ int, _ *api.UploadRequestPurpose) (api.Upload, error) {
	path := companyID + "/" + uuid.NewString()
	return api.Upload{
		UploadUrl: p.baseURL + Prefix + path, PhotoRef: "dev://" + path, ExpiresAt: time.Now().Add(5 * time.Minute),
	}, nil
}

func (p *Photos) Validate(companyID, ref string) error {
	path, ok := strings.CutPrefix(ref, "dev://")
	if !ok || !pathPattern.MatchString(path) || !strings.HasPrefix(path, companyID+"/") {
		return errors.New("devphotos: not a reference of this company")
	}
	return nil
}

func (p *Photos) URL(_ context.Context, ref string) (string, error) {
	path, ok := strings.CutPrefix(ref, "dev://")
	if !ok || !pathPattern.MatchString(path) {
		return "", fmt.Errorf("devphotos: bad reference")
	}
	return p.baseURL + Prefix + path, nil
}

// Handler serves PUT (upload) and GET (view) of the files.
func (p *Photos) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, Prefix)
		if !pathPattern.MatchString(path) {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodPut:
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
			if err != nil {
				http.Error(w, "too large", http.StatusRequestEntityTooLarge)
				return
			}
			p.mu.Lock()
			p.files[path] = file{contentType: r.Header.Get("Content-Type"), data: data}
			p.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			p.mu.Lock()
			f, ok := p.files[path]
			p.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", f.contentType)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(f.data)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}
