package service

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

const (
	maxDestinationLen = 80
	maxTextLen        = 500
)

func reporter(c auth.Claims) string {
	if c.Name != "" {
		return c.Name
	}
	return c.Email
}

// GetFleet returns the raw fleet of the caller's company. Derived data (operational status, counters)
// is computed by the client.
func (s *Service) GetFleet(ctx context.Context, c auth.Claims) (api.FleetSnapshot, error) {
	f, err := s.store.GetFleet(ctx, c.CompanyID)
	if err != nil {
		return api.FleetSnapshot{}, err
	}
	trips, err := s.store.ListTrips(ctx, c.CompanyID)
	if err != nil {
		return api.FleetSnapshot{}, err
	}
	tripStatusByDriver := make(map[string]api.TripStatus, len(trips))
	for _, trip := range trips {
		tripStatusByDriver[trip.Item.DriverID] = trip.Item.Status
	}
	out := api.FleetSnapshot{
		Tractors: []api.Vehicle{}, Trailers: []api.Vehicle{},
		Drivers: make([]api.Driver, 0, len(f.Drivers)), ServiceOrders: s.orderViews(ctx, f.Orders),
		MaintenanceContacts: []api.WhatsAppContact{},
	}
	for _, v := range f.Vehicles {
		if v.Kind == model.Tractor {
			out.Tractors = append(out.Tractors, api.Vehicle{Plate: v.Plate})
		} else {
			out.Trailers = append(out.Trailers, api.Vehicle{Plate: v.Plate})
		}
	}
	profileByID := make(map[string]model.UserProfile, len(f.Users))
	for _, u := range f.Users {
		profileByID[u.ID] = u
	}
	for _, d := range f.Drivers {
		if u, ok := profileByID[d.ID]; ok && u.Role == api.RoleDriver {
			d.Phone = u.Phone
		}
		var pos *model.Position
		if p, ok := f.Positions[d.ID]; ok {
			pos = &p
		}
		var tripStatus *api.TripStatus
		if status, ok := tripStatusByDriver[d.ID]; ok {
			tripStatus = &status
		}
		out.Drivers = append(out.Drivers, driverView(d, pos, tripStatus))
	}
	if c.Role == api.RoleAdmin {
		for _, u := range f.Users {
			if u.Role == api.RoleMaintenance {
				out.MaintenanceContacts = append(out.MaintenanceContacts, api.WhatsAppContact{
					Id: u.ID, Name: u.Name, Phone: u.Phone,
				})
			}
		}
	}
	return out, nil
}

// AssignDestination schedules or changes the destination of a driver. It never creates an order, and
// it is refused while the driver has an open one.
func (s *Service) AssignDestination(ctx context.Context, c auth.Claims, driverID, destination string) (api.Driver, error) {
	destination = strings.TrimSpace(destination)
	if destination == "" || utf8.RuneCountInString(destination) > maxDestinationLen {
		return api.Driver{}, fail(ErrInvalid, "destination must have 1 to %d characters", maxDestinationLen)
	}
	var out model.Driver
	err := s.retry(ctx, func() error {
		drv, err := s.store.GetDriver(ctx, c.CompanyID, driverID)
		if err != nil {
			return notFound(err, "driver")
		}
		orders, err := s.store.ListOrdersByDriver(ctx, c.CompanyID, driverID)
		if err != nil {
			return err
		}
		if hasActive(orders) {
			return fail(ErrBlocked, "the driver has an open service order")
		}
		d := drv.Item
		d.Destination = &destination
		w := store.Writes{Drivers: []store.Put[model.Driver]{{Item: d, Version: drv.Version}}}
		switch trip, err := s.store.GetTrip(ctx, c.CompanyID, driverID); {
		case err == nil:
			t := trip.Item
			if t.FleetUnitID != "" {
				return fail(ErrInvalid, "use a complete dispatch assignment to change this trip")
			}
			t.Destination.Name = destination
			t.Dispatch.Destination = destination
			w.Trips = []store.Put[model.Trip]{{Item: t, Version: trip.Version}}
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		if err := s.store.Commit(ctx, c.CompanyID, w); err != nil {
			return err
		}
		out = d
		return nil
	})
	if err != nil {
		return api.Driver{}, err
	}
	var pos *model.Position
	if p, err := s.store.GetPosition(ctx, c.CompanyID, driverID); err == nil {
		pos = &p
	}
	return driverView(out, pos, nil), nil
}

type newOrder struct {
	driverID    string
	reportedBy  string
	unit        api.ServiceUnit
	problem     api.ProblemType
	description *string
	photo       *string
	requireTrip bool
}

// openOrder creates a pending order, blocks the unit and stops a trip in progress, all in one commit.
func (s *Service) openOrder(ctx context.Context, companyID string, in newOrder) (api.ServiceOrder, error) {
	photo, err := s.photoRef(companyID, in.photo)
	if err != nil {
		return api.ServiceOrder{}, err
	}
	var created api.ServiceOrder
	err = s.retry(ctx, func() error {
		drv, err := s.store.GetDriver(ctx, companyID, in.driverID)
		if err != nil {
			return notFound(err, "driver")
		}
		seq, err := s.store.GetOrderSeq(ctx, companyID)
		if err != nil {
			return err
		}
		o := api.ServiceOrder{
			Id: store.OrderID(seq.Item + 1), DriverId: in.driverID, Unit: in.unit, Problem: in.problem,
			ReportedAt: s.now(), ReportedBy: in.reportedBy, Status: api.ServiceOrderStatusPending,
			Description: in.description, OpeningPhoto: photo,
		}
		w := store.Writes{
			Drivers:  []store.Put[model.Driver]{{Item: drv.Item, Version: drv.Version}},
			Orders:   []store.Put[api.ServiceOrder]{{Item: o}},
			OrderSeq: &store.Put[int]{Item: seq.Item + 1, Version: seq.Version},
		}
		switch trip, err := s.store.GetTrip(ctx, companyID, in.driverID); {
		case err == nil:
			t := trip.Item
			if t.Status == api.TripStatusOnRoute { // a blocked unit cannot keep moving
				t.Status, t.DepartedAt = api.TripStatusIdle, nil
			}
			w.Trips = []store.Put[model.Trip]{{Item: t, Version: trip.Version}}
		case errors.Is(err, store.ErrNotFound) && !in.requireTrip:
		case errors.Is(err, store.ErrNotFound):
			return fail(ErrNotFound, "trip")
		default:
			return err
		}
		if err := s.store.Commit(ctx, companyID, w); err != nil {
			return err
		}
		created = o
		return nil
	})
	if err != nil {
		return api.ServiceOrder{}, err
	}
	return s.orderView(ctx, created), nil
}

// CreateServiceOrder registers an incident for a driver (admin or maintenance).
func (s *Service) CreateServiceOrder(ctx context.Context, c auth.Claims, in api.NewServiceOrder) (api.ServiceOrder, error) {
	return s.openOrder(ctx, c.CompanyID, newOrder{
		driverID: in.DriverId, reportedBy: reporter(c), unit: in.Unit, problem: in.Problem, photo: in.OpeningPhoto,
	})
}

// ReleaseServiceOrder closes an open order and releases the unit.
func (s *Service) ReleaseServiceOrder(ctx context.Context, c auth.Claims, orderID string, in api.ReleaseInput) (api.ServiceOrder, error) {
	notes := strings.TrimSpace(in.Notes)
	if notes == "" || utf8.RuneCountInString(notes) > maxTextLen {
		return api.ServiceOrder{}, fail(ErrInvalid, "notes must have 1 to %d characters", maxTextLen)
	}
	photo, err := s.photoRef(c.CompanyID, in.Photo)
	if err != nil {
		return api.ServiceOrder{}, err
	}
	var released api.ServiceOrder
	err = s.retry(ctx, func() error {
		cur, err := s.store.GetOrder(ctx, c.CompanyID, orderID)
		if err != nil {
			return notFound(err, "service order")
		}
		if !isActive(cur.Item) {
			return fail(ErrInvalid, "the service order was already released")
		}
		o := cur.Item
		at := s.now()
		o.Status, o.ReleasedAt, o.ClosingNotes, o.ClosingPhoto = api.ServiceOrderStatusReleased, &at, &notes, photo
		w := store.Writes{Orders: []store.Put[api.ServiceOrder]{{Item: o, Version: cur.Version}}}
		// The driver is written too, so a release cannot slip between the checks of another operation.
		switch drv, err := s.store.GetDriver(ctx, c.CompanyID, o.DriverId); {
		case err == nil:
			w.Drivers = []store.Put[model.Driver]{{Item: drv.Item, Version: drv.Version}}
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		if err := s.store.Commit(ctx, c.CompanyID, w); err != nil {
			return err
		}
		released = o
		return nil
	})
	if err != nil {
		return api.ServiceOrder{}, err
	}
	// The release is done; telling people about it must not be able to undo it.
	if err := s.notifier.OrderReleased(ctx, c.CompanyID, released); err != nil {
		s.log.Error("notification failed", "order", released.Id, "err", err)
	}
	return s.orderView(ctx, released), nil
}

// CreateUpload hands out a signed URL to upload one photo.
func (s *Service) CreateUpload(ctx context.Context, c auth.Claims, in api.UploadRequest) (api.Upload, error) {
	if in.Purpose != nil && *in.Purpose == api.UploadRequestPurposeAvatar &&
		(in.SizeBytes > 5<<20 || (in.ContentType != api.UploadRequestContentTypeImagejpeg && in.ContentType != api.UploadRequestContentTypeImagepng)) {
		return api.Upload{}, fail(ErrInvalid, "avatar photos must be JPEG or PNG up to 5 MiB")
	}
	return s.photos.NewUpload(ctx, c.CompanyID, in.ContentType, in.SizeBytes, in.Purpose)
}
