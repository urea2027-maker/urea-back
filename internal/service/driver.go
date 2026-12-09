package service

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

const (
	maxSampleAge    = 24 * time.Hour
	maxSampleFuture = 5 * time.Minute
)

func allConforming(a api.InspectionAnswers) bool {
	for _, r := range []api.InspectionResult{a.Exterior, a.Tires, a.Fluids, a.Lights, a.Brakes, a.TrailerCargo, a.Documents} {
		if r != api.InspectionResultConforming {
			return false
		}
	}
	return true
}

// driverState is what every trip operation reads: the driver (the lock), the trip and the driver's
// orders, with the versions needed to write them back.
type driverState struct {
	driver store.Versioned[model.Driver]
	trip   store.Versioned[model.Trip]
	orders []api.ServiceOrder
}

func (s *Service) load(ctx context.Context, c auth.Claims) (driverState, error) {
	var st driverState
	var err error
	if st.driver, err = s.store.GetDriver(ctx, c.CompanyID, c.UserID); err != nil {
		return st, notFound(err, "driver")
	}
	if st.trip, err = s.store.GetTrip(ctx, c.CompanyID, c.UserID); err != nil {
		return st, notFound(err, "trip")
	}
	if st.orders, err = s.store.ListOrdersByDriver(ctx, c.CompanyID, c.UserID); err != nil {
		return st, err
	}
	return st, nil
}

// write saves the (possibly changed) driver and trip together.
func (s *Service) write(ctx context.Context, c auth.Claims, st driverState, d model.Driver, t model.Trip) error {
	return s.store.Commit(ctx, c.CompanyID, store.Writes{
		Drivers: []store.Put[model.Driver]{{Item: d, Version: st.driver.Version}},
		Trips:   []store.Put[model.Trip]{{Item: t, Version: st.trip.Version}},
	})
}

// GetTrip returns the trip of the signed-in driver.
func (s *Service) GetTrip(ctx context.Context, c auth.Claims) (api.DriverTrip, error) {
	trip, err := s.store.GetTrip(ctx, c.CompanyID, c.UserID)
	if err != nil {
		return api.DriverTrip{}, notFound(err, "trip")
	}
	return s.tripView(ctx, c.CompanyID, trip.Item)
}

// SubmitInspection completes the check-in. It is refused unless every item is conforming; an item
// with an observation is handled by opening a service order instead.
func (s *Service) SubmitInspection(ctx context.Context, c auth.Claims, in api.InspectionSubmission) (api.DriverTrip, error) {
	if !allConforming(in.Answers) {
		return api.DriverTrip{}, fail(ErrInvalid, "every inspection item must be conforming")
	}
	var out model.Trip
	err := s.retry(ctx, func() error {
		st, err := s.load(ctx, c)
		if err != nil {
			return err
		}
		d, t := st.driver.Item, st.trip.Item
		if t.Inspection.Status != api.TripInspectionStatusCompleted { // asking again changes nothing
			at := s.now()
			t.Inspection = api.TripInspection{Status: api.TripInspectionStatusCompleted, CompletedAt: &at}
		}
		d.Preoperational = api.PreoperationalStatusCompleted
		if err := s.write(ctx, c, st, d, t); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err != nil {
		return api.DriverTrip{}, err
	}
	return s.tripView(ctx, c.CompanyID, out)
}

// OpenDriverServiceOrder reports a problem: the order starts pending, the unit is blocked and a trip
// in progress stops.
func (s *Service) OpenDriverServiceOrder(ctx context.Context, c auth.Claims, in api.NewDriverServiceOrder) (api.OpenedServiceOrder, error) {
	desc := strings.TrimSpace(in.Description)
	if desc == "" || utf8.RuneCountInString(desc) > maxTextLen {
		return api.OpenedServiceOrder{}, fail(ErrInvalid, "description must have 1 to %d characters", maxTextLen)
	}
	order, err := s.openOrder(ctx, c.CompanyID, newOrder{
		driverID: c.UserID, reportedBy: reporter(c), unit: in.Unit, problem: in.Problem,
		description: &desc, photo: in.OpeningPhoto, requireTrip: true,
	})
	if err != nil {
		return api.OpenedServiceOrder{}, err
	}
	trip, err := s.GetTrip(ctx, c)
	if err != nil {
		return api.OpenedServiceOrder{}, err
	}
	return api.OpenedServiceOrder{Trip: trip, Order: order}, nil
}

// StartTrip records the departure. It needs a completed inspection and no open order.
func (s *Service) StartTrip(ctx context.Context, c auth.Claims) (api.DriverTrip, error) {
	var out model.Trip
	err := s.retry(ctx, func() error {
		st, err := s.load(ctx, c)
		if err != nil {
			return err
		}
		t := st.trip.Item
		switch {
		case t.Status == api.TripStatusOnRoute: // already started: nothing to do
			out = t
			return nil
		case t.Status != api.TripStatusIdle:
			return fail(ErrInvalid, "the trip is %s, not idle", t.Status)
		case t.Inspection.Status != api.TripInspectionStatusCompleted:
			return fail(ErrBlocked, "the inspection is pending")
		case hasActive(st.orders):
			return fail(ErrBlocked, "there is an open service order")
		}
		at := s.now()
		t.Status, t.DepartedAt = api.TripStatusOnRoute, &at
		if err := s.write(ctx, c, st, st.driver.Item, t); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err != nil {
		return api.DriverTrip{}, err
	}
	return s.tripView(ctx, c.CompanyID, out)
}

// ConfirmArrival registers the arrival at the destination.
func (s *Service) ConfirmArrival(ctx context.Context, c auth.Claims, source api.ArrivalSource) (api.DriverTrip, error) {
	var out model.Trip
	err := s.retry(ctx, func() error {
		st, err := s.load(ctx, c)
		if err != nil {
			return err
		}
		t := st.trip.Item
		switch t.Status {
		case api.TripStatusArrived: // already registered: nothing to do
			out = t
			return nil
		case api.TripStatusOnRoute:
		default:
			return fail(ErrInvalid, "the trip is %s, not on route", t.Status)
		}
		t.Status, t.Arrival = api.TripStatusArrived, &api.Arrival{At: s.now(), Source: source}
		if err := s.write(ctx, c, st, st.driver.Item, t); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err != nil {
		return api.DriverTrip{}, err
	}
	return s.tripView(ctx, c.CompanyID, out)
}

// ConfirmUnload registers the unloading and leaves the driver waiting for the next trip.
func (s *Service) ConfirmUnload(ctx context.Context, c auth.Claims) (api.DriverTrip, error) {
	var out model.Trip
	err := s.retry(ctx, func() error {
		st, err := s.load(ctx, c)
		if err != nil {
			return err
		}
		t := st.trip.Item
		switch t.Status {
		case api.TripStatusCompleted: // already registered: nothing to do
			out = t
			return nil
		case api.TripStatusArrived:
		default:
			return fail(ErrInvalid, "the trip is %s, not arrived", t.Status)
		}
		at := s.now()
		t.Status, t.UnloadedAt = api.TripStatusCompleted, &at
		d := st.driver.Item
		d.Destination = nil
		w := store.Writes{
			Drivers: []store.Put[model.Driver]{{Item: d, Version: st.driver.Version}},
			Trips:   []store.Put[model.Trip]{{Item: t, Version: st.trip.Version}},
		}
		if t.FleetUnitID != "" {
			unit, err := s.store.GetFleetUnit(ctx, c.CompanyID, t.FleetUnitID)
			if err != nil {
				return notFound(err, "assigned fleet unit")
			}
			if unit.Item.AssignedDriverID != "" && unit.Item.AssignedDriverID != c.UserID {
				return fail(ErrBlocked, "fleet unit is reserved for another driver")
			}
			if unit.Item.AssignedDriverID == c.UserID {
				previous := unit.Item
				released := previous
				released.AssignedDriverID = ""
				w.FleetUnits = append(w.FleetUnits, store.FleetUnitMutation{
					Item: released, Version: unit.Version, Previous: &previous,
				})
			}
		}
		if err := s.store.Commit(ctx, c.CompanyID, w); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err != nil {
		return api.DriverTrip{}, err
	}
	return s.tripView(ctx, c.CompanyID, out)
}

// RecordSpeedViolation stores one excess of the speed limit.
func (s *Service) RecordSpeedViolation(ctx context.Context, c auth.Claims, v api.SpeedViolation) error {
	if v.SpeedKmh <= v.LimitKmh {
		return fail(ErrInvalid, "the speed is not above the limit")
	}
	if err := s.checkSampleTime(v.At); err != nil {
		return err
	}
	if _, err := s.store.GetTrip(ctx, c.CompanyID, c.UserID); err != nil {
		return notFound(err, "trip")
	}
	return s.store.AppendViolation(ctx, c.CompanyID, c.UserID, v)
}

// SendTelemetry stores GPS samples and moves the driver's marker to the newest one.
func (s *Service) SendTelemetry(ctx context.Context, c auth.Claims, samples []api.TelemetrySample) error {
	if len(samples) == 0 {
		return fail(ErrInvalid, "no samples")
	}
	newest := samples[0]
	for _, sm := range samples {
		if err := s.checkSampleTime(sm.At); err != nil {
			return err
		}
		if sm.At.After(newest.At) {
			newest = sm
		}
	}
	if _, err := s.store.GetTrip(ctx, c.CompanyID, c.UserID); err != nil {
		return notFound(err, "trip")
	}
	if err := s.store.AppendTelemetry(ctx, c.CompanyID, c.UserID, samples); err != nil {
		return err
	}
	return s.store.SetPosition(ctx, c.CompanyID, c.UserID, model.Position{Point: newest.Position, At: newest.At})
}

func (s *Service) checkSampleTime(at time.Time) error {
	now := s.now()
	if at.Before(now.Add(-maxSampleAge)) || at.After(now.Add(maxSampleFuture)) {
		return fail(ErrInvalid, "the time of the sample is out of range")
	}
	return nil
}
