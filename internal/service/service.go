// Package service holds the business rules of urea-back. It talks to the outside world only through
// the store.Store, Photos and Notifier interfaces, so every rule is testable without AWS.
//
// Concurrency model: every operation that touches a driver, their trip or their orders also writes the
// driver item at the version it read ("the driver is the lock"). Two operations on the same driver
// cannot both commit, so a rule checked at read time still holds at write time. The loser gets
// store.ErrConflict, and retry runs the operation again with fresh data.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

var (
	ErrNotFound = errors.New("not found")
	ErrBlocked  = errors.New("blocked")
	ErrInvalid  = errors.New("invalid")
	// ErrBusy: the operation kept conflicting with others. The caller may try again.
	ErrBusy = errors.New("busy")
)

func fail(kind error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", kind, fmt.Sprintf(format, args...))
}

// Photos is where pictures live (S3 in production). Orders store an opaque reference; the displayable
// URL is created on every read, so a link in an old response expires.
type Photos interface {
	NewUpload(ctx context.Context, companyID string, contentType api.UploadRequestContentType, sizeBytes int, purpose *api.UploadRequestPurpose) (api.Upload, error)
	// Validate fails unless ref was created for this company.
	Validate(companyID, ref string) error
	// URL turns a reference into a short-lived URL the client can display.
	URL(ctx context.Context, ref string) (string, error)
}

// Notifier tells people about events. A failure is logged and never fails the operation.
type Notifier interface {
	OrderReleased(ctx context.Context, companyID string, order api.ServiceOrder) error
}

type UserDirectory interface {
	List(ctx context.Context, companyID string) ([]auth.ManagedUser, error)
	Create(ctx context.Context, companyID, firstName, lastName, email string, role api.Role) (auth.ManagedUser, error)
	Update(ctx context.Context, companyID, userID, firstName, lastName, email string, role api.Role) (auth.ManagedUser, error)
	Disable(ctx context.Context, companyID, userID string) error
	Enable(ctx context.Context, companyID, userID string) error
	Delete(ctx context.Context, companyID, userID string) error
}

type Config struct {
	Store         store.Store
	Photos        Photos
	Notifier      Notifier
	UserDirectory UserDirectory
	Log           *slog.Logger
	Now           func() time.Time // defaults to the UTC clock, in milliseconds
}

type Service struct {
	store    store.Store
	photos   Photos
	notifier Notifier
	users    UserDirectory
	log      *slog.Logger
	now      func() time.Time
}

func New(c Config) *Service {
	s := &Service{store: c.Store, photos: c.Photos, notifier: c.Notifier, users: c.UserDirectory, log: c.Log, now: c.Now}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = func() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
	}
	if s.notifier == nil {
		s.notifier = LogNotifier{Log: s.log}
	}
	return s
}

const maxAttempts = 10

// retry runs fn again while it loses a race with another writer.
func (s *Service) retry(ctx context.Context, fn func() error) error {
	var err error
	for attempt := range maxAttempts {
		if err = fn(); !errors.Is(err, store.ErrConflict) {
			return err
		}
		pause := time.Duration(attempt*15+rand.IntN(15)) * time.Millisecond
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
	return fmt.Errorf("%w: gave up after %d conflicts", ErrBusy, maxAttempts)
}

// notFound turns the store's not found into the service's; any other error passes through.
func notFound(err error, what string) error {
	if errors.Is(err, store.ErrNotFound) {
		return fail(ErrNotFound, "%s", what)
	}
	return err
}

func isActive(o api.ServiceOrder) bool { return o.Status != api.ServiceOrderStatusReleased }

func hasActive(orders []api.ServiceOrder) bool {
	for _, o := range orders {
		if isActive(o) {
			return true
		}
	}
	return false
}

// resolvePhoto returns the displayable URL of a stored reference. A photo that cannot be resolved is
// left out: a broken picture must not break the whole order.
func (s *Service) resolvePhoto(ctx context.Context, ref *string) *string {
	if ref == nil || *ref == "" {
		return nil
	}
	url, err := s.photos.URL(ctx, *ref)
	if err != nil {
		s.log.Warn("photo url failed", "err", err)
		return nil
	}
	return &url
}

func (s *Service) orderView(ctx context.Context, o api.ServiceOrder) api.ServiceOrder {
	o.OpeningPhoto = s.resolvePhoto(ctx, o.OpeningPhoto)
	o.ClosingPhoto = s.resolvePhoto(ctx, o.ClosingPhoto)
	return o
}

func (s *Service) orderViews(ctx context.Context, orders []api.ServiceOrder) []api.ServiceOrder {
	out := make([]api.ServiceOrder, len(orders))
	for i, o := range orders {
		out[i] = s.orderView(ctx, o)
	}
	return out
}

// photoRef normalizes an optional photo reference and checks that it belongs to the company.
func (s *Service) photoRef(companyID string, ref *string) (*string, error) {
	if ref == nil || *ref == "" {
		return nil, nil
	}
	if err := s.photos.Validate(companyID, *ref); err != nil {
		return nil, fail(ErrInvalid, "photo reference")
	}
	return ref, nil
}

func driverView(d model.Driver, pos *model.Position, tripStatus *api.TripStatus) api.Driver {
	v := api.Driver{
		Id: d.ID, Name: d.Name, Phone: d.Phone, TractorPlate: d.TractorPlate, TrailerPlate: d.TrailerPlate,
		Destination: d.Destination, Preoperational: d.Preoperational, StoppedTemporarily: d.StoppedTemporarily,
		TripStatus: tripStatus,
	}
	if pos != nil {
		v.Position = pos.Point
	}
	return v
}

// tripView assembles what the driver screen needs: the stored trip, the driver's orders and the
// last known position (the start of the route while there is none).
func (s *Service) tripView(ctx context.Context, companyID string, t model.Trip) (api.DriverTrip, error) {
	orders, err := s.store.ListOrdersByDriver(ctx, companyID, t.DriverID)
	if err != nil {
		return api.DriverTrip{}, err
	}
	var position api.GeoPoint
	if len(t.Route) > 0 {
		position = t.Route[0]
	}
	switch p, err := s.store.GetPosition(ctx, companyID, t.DriverID); {
	case err == nil:
		position = p.Point
	case !errors.Is(err, store.ErrNotFound):
		return api.DriverTrip{}, err
	}
	route := t.Route
	if route == nil {
		route = []api.GeoPoint{}
	}
	return api.DriverTrip{
		Vehicle: t.Vehicle, Dispatch: t.Dispatch, Destination: t.Destination, Route: route, Position: position,
		Inspection: t.Inspection, ServiceOrders: s.orderViews(ctx, orders), Status: t.Status,
		DepartedAt: t.DepartedAt, Arrival: t.Arrival, UnloadedAt: t.UnloadedAt,
	}, nil
}

// LogNotifier is the default Notifier: it only writes a log line. The real channel (push, email,
// WhatsApp) is an open decision; plug it in here without touching the rules.
type LogNotifier struct{ Log *slog.Logger }

func (n LogNotifier) OrderReleased(_ context.Context, companyID string, o api.ServiceOrder) error {
	n.Log.Info("notify: unit released", "company", companyID, "order", o.Id, "driver", o.DriverId)
	return nil
}
