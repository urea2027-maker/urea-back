// Package storetest is the contract every store.Store adapter must pass. Run it from the adapter's
// own tests: storetest.Run(t, factory). A future PostgreSQL adapter is correct when it passes this.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

// Factory returns an empty store. Each test asks for a fresh one, or for the same one with a
// different company id (tests never share a company id).
type Factory func(t *testing.T) store.Store

var counter int

// newCompany returns a company id nobody used before, so tests do not need an empty database.
func newCompany() string {
	counter++
	return fmt.Sprintf("test-%d-%d", time.Now().UnixNano()%1_000_000, counter)
}

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func driver(id string) model.Driver {
	return model.Driver{
		ID: id, Name: "Driver " + id, Phone: "5511999990000", TractorPlate: "T-" + id, TrailerPlate: "R-" + id,
		Preoperational: api.PreoperationalStatusPending,
	}
}

func trip(driverID string) model.Trip {
	return model.Trip{
		DriverID: driverID,
		Vehicle:  api.TripVehicle{Model: "Volvo FH", TractorPlate: "T-" + driverID, TrailerPlate: "R-" + driverID},
		Dispatch: api.DispatchSheet{Number: "D-1", Origin: "A", Destination: "B", Product: "O2", IssuedAt: t0,
			Signature: api.Signature{SignedBy: "Ana", SignedAt: t0, Code: "X1"}},
		Destination: api.Destination{Name: "B", Address: "Street 1", Point: api.GeoPoint{Lat: -23.5, Lng: -46.6}},
		Route:       []api.GeoPoint{{Lat: -23.1, Lng: -46.1}, {Lat: -23.5, Lng: -46.6}},
		Inspection:  api.TripInspection{Status: api.TripInspectionStatusPending},
		Status:      api.TripStatusIdle,
	}
}

func order(n int, driverID string) api.ServiceOrder {
	return api.ServiceOrder{
		Id: store.OrderID(n), DriverId: driverID, Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical,
		ReportedAt: t0, ReportedBy: "Ana", Status: api.ServiceOrderStatusPending,
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got error %v, want %v", err, target)
	}
}

func Run(t *testing.T, newStore Factory) {
	ctx := context.Background()

	t.Run("create, read back and version bumps", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		must(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1")}}}))
		got, err := s.GetDriver(ctx, co, "d1")
		must(t, err)
		if got.Version != 1 || got.Item.Name != "Driver d1" {
			t.Fatalf("got %+v", got)
		}
		d := got.Item
		d.StoppedTemporarily = true
		must(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: d, Version: 1}}}))
		got, _ = s.GetDriver(ctx, co, "d1")
		if got.Version != 2 || !got.Item.StoppedTemporarily {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("company user contacts are stored and versioned", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		profile := model.UserProfile{
			ID: "maintenance-1", Name: "Maintenance", Email: "maint@example.com",
			Role: api.RoleMaintenance, Phone: "5567999999999",
		}
		must(t, s.Commit(ctx, co, store.Writes{Users: []store.Put[model.UserProfile]{{Item: profile}}}))
		fleet, err := s.GetFleet(ctx, co)
		must(t, err)
		if len(fleet.Users) != 1 || fleet.Users[0] != profile {
			t.Fatalf("got profiles %+v", fleet.Users)
		}
		listed, err := s.ListUserProfiles(ctx, co)
		must(t, err)
		if len(listed) != 1 || listed[0] != profile {
			t.Fatalf("listed profiles %+v", listed)
		}
		profile.Phone = "5511999999999"
		must(t, s.Commit(ctx, co, store.Writes{Users: []store.Put[model.UserProfile]{{Item: profile, Version: 1}}}))
		fleet, err = s.GetFleet(ctx, co)
		must(t, err)
		if fleet.Users[0].Phone != "5511999999999" {
			t.Fatalf("phone not updated: %+v", fleet.Users[0])
		}
		gotUser, err := s.GetUser(ctx, co, profile.ID)
		must(t, err)
		if gotUser.Item != profile || gotUser.Version != 2 {
			t.Fatalf("GetUser got %+v", gotUser)
		}
	})

	t.Run("versioned user and driver deletes preserve other company data", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		profile := model.UserProfile{ID: "d1", Name: "Driver d1", Email: "d1@example.com", Role: api.RoleDriver, Phone: "5511999990000"}
		must(t, s.Commit(ctx, co, store.Writes{
			Drivers: []store.Put[model.Driver]{{Item: driver("d1")}},
			Users:   []store.Put[model.UserProfile]{{Item: profile}},
		}))
		if _, err := s.GetUser(ctx, co, "d1"); err != nil {
			t.Fatal(err)
		}
		must(t, s.Commit(ctx, co, store.Writes{Deletes: []store.Delete{
			{Kind: store.DeleteUser, ID: "d1", Version: 1},
			{Kind: store.DeleteDriver, ID: "d1", Version: 1},
		}}))
		wantErr(t, func() error { _, err := s.GetUser(ctx, co, "d1"); return err }(), store.ErrNotFound)
		wantErr(t, func() error { _, err := s.GetDriver(ctx, co, "d1"); return err }(), store.ErrNotFound)
		profiles, err := s.ListUserProfiles(ctx, co)
		must(t, err)
		if len(profiles) != 0 {
			t.Fatalf("deleted profile remains in user list: %+v", profiles)
		}
		wantErr(t, func() error {
			return s.Commit(ctx, co, store.Writes{Deletes: []store.Delete{{Kind: store.DeleteUser, ID: "d1", Version: 1}}})
		}(), store.ErrConflict)
		other, err := s.GetUser(ctx, co+"-other", "d1")
		if err != store.ErrNotFound || other.Version != 0 {
			t.Fatalf("other company got %+v, %v", other, err)
		}
	})

	t.Run("creating twice conflicts", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		w := store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1")}}}
		must(t, s.Commit(ctx, co, w))
		wantErr(t, s.Commit(ctx, co, w), store.ErrConflict)
	})

	t.Run("a stale version conflicts and changes nothing", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		must(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1")}}}))
		d := driver("d1")
		d.Name = "stale"
		wantErr(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: d, Version: 7}}}), store.ErrConflict)
		got, _ := s.GetDriver(ctx, co, "d1")
		if got.Item.Name == "stale" || got.Version != 1 {
			t.Fatalf("stale write was applied: %+v", got)
		}
	})

	t.Run("updating something that does not exist conflicts", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		wantErr(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("ghost"), Version: 1}}}), store.ErrConflict)
	})

	t.Run("a commit is all or nothing", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		must(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1")}}}))
		err := s.Commit(ctx, co, store.Writes{
			Orders:  []store.Put[api.ServiceOrder]{{Item: order(1, "d1")}},
			Drivers: []store.Put[model.Driver]{{Item: driver("d1"), Version: 99}}, // fails
		})
		wantErr(t, err, store.ErrConflict)
		_, err = s.GetOrder(ctx, co, "OS-1")
		wantErr(t, err, store.ErrNotFound)
	})

	t.Run("order, driver and sequence move together", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		must(t, s.Commit(ctx, co, store.Writes{
			Drivers: []store.Put[model.Driver]{{Item: driver("d1")}},
			Trips:   []store.Put[model.Trip]{{Item: trip("d1")}},
		}))
		seq, err := s.GetOrderSeq(ctx, co)
		must(t, err)
		if seq.Item != 0 || seq.Version != 0 {
			t.Fatalf("empty sequence: %+v", seq)
		}
		drv, _ := s.GetDriver(ctx, co, "d1")
		must(t, s.Commit(ctx, co, store.Writes{
			Drivers:  []store.Put[model.Driver]{{Item: drv.Item, Version: drv.Version}},
			Orders:   []store.Put[api.ServiceOrder]{{Item: order(1, "d1")}},
			OrderSeq: &store.Put[int]{Item: 1, Version: seq.Version},
		}))
		seq, _ = s.GetOrderSeq(ctx, co)
		if seq.Item != 1 || seq.Version != 1 {
			t.Fatalf("sequence: %+v", seq)
		}
		// Two writers took the same number: the second one must lose.
		err = s.Commit(ctx, co, store.Writes{
			Orders:   []store.Put[api.ServiceOrder]{{Item: order(1, "d1")}},
			OrderSeq: &store.Put[int]{Item: 1, Version: 0},
		})
		wantErr(t, err, store.ErrConflict)
	})

	t.Run("orders by driver are sorted by number, not by text", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		var w store.Writes
		for _, n := range []int{10, 2, 1, 11} {
			w.Orders = append(w.Orders, store.Put[api.ServiceOrder]{Item: order(n, "d1")})
		}
		w.Orders = append(w.Orders, store.Put[api.ServiceOrder]{Item: order(3, "d2")})
		must(t, s.Commit(ctx, co, w))
		got, err := s.ListOrdersByDriver(ctx, co, "d1")
		must(t, err)
		var ids []string
		for _, o := range got {
			ids = append(ids, o.Id)
		}
		if fmt.Sprint(ids) != "[OS-1 OS-2 OS-10 OS-11]" {
			t.Fatalf("got %v", ids)
		}
		got, _ = s.ListOrdersByDriver(ctx, co, "nobody")
		if len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("an order keeps every field", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		o := order(5, "d1")
		desc, photo, notes := "leaks oil", "s3://b/x.jpg", "fixed"
		rel := t0.Add(time.Hour)
		o.Description, o.OpeningPhoto, o.ClosingNotes, o.ClosingPhoto, o.ReleasedAt = &desc, &photo, &notes, &photo, &rel
		o.Status = api.ServiceOrderStatusReleased
		must(t, s.Commit(ctx, co, store.Writes{Orders: []store.Put[api.ServiceOrder]{{Item: o}}}))
		got, err := s.GetOrder(ctx, co, "OS-5")
		must(t, err)
		if *got.Item.Description != desc || *got.Item.ClosingNotes != notes || !got.Item.ReleasedAt.Equal(rel) ||
			got.Item.Status != api.ServiceOrderStatusReleased || !got.Item.ReportedAt.Equal(t0) {
			t.Fatalf("lost data: %+v", got.Item)
		}
	})

	t.Run("a trip keeps its nested data and nullable fields", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		tr := trip("d1")
		dep := t0.Add(time.Minute)
		tr.DepartedAt = &dep
		tr.Arrival = &api.Arrival{At: dep.Add(time.Hour), Source: api.ArrivalSourceGps}
		must(t, s.Commit(ctx, co, store.Writes{Trips: []store.Put[model.Trip]{{Item: tr}}}))
		got, err := s.GetTrip(ctx, co, "d1")
		must(t, err)
		if len(got.Item.Route) != 2 || got.Item.Destination.Point.Lat != -23.5 || got.Item.Arrival == nil ||
			got.Item.Arrival.Source != api.ArrivalSourceGps || got.Item.UnloadedAt != nil || got.Item.DepartedAt == nil {
			t.Fatalf("lost data: %+v", got.Item)
		}
	})

	t.Run("a company never sees another company", func(t *testing.T) {
		s, a, b := newStore(t), newCompany(), newCompany()
		must(t, s.Commit(ctx, a, store.Writes{
			Drivers: []store.Put[model.Driver]{{Item: driver("d1")}},
			Trips:   []store.Put[model.Trip]{{Item: trip("d1")}},
			Orders:  []store.Put[api.ServiceOrder]{{Item: order(1, "d1")}},
		}))
		must(t, s.SetPosition(ctx, a, "d1", model.Position{Point: api.GeoPoint{Lat: 1, Lng: 2}, At: t0}))
		_, err := s.GetDriver(ctx, b, "d1")
		wantErr(t, err, store.ErrNotFound)
		_, err = s.GetTrip(ctx, b, "d1")
		wantErr(t, err, store.ErrNotFound)
		_, err = s.GetOrder(ctx, b, "OS-1")
		wantErr(t, err, store.ErrNotFound)
		_, err = s.GetPosition(ctx, b, "d1")
		wantErr(t, err, store.ErrNotFound)
		f, err := s.GetFleet(ctx, b)
		must(t, err)
		if len(f.Drivers)+len(f.Orders)+len(f.Vehicles)+len(f.Positions) != 0 {
			t.Fatalf("leak: %+v", f)
		}
		orders, _ := s.ListOrdersByDriver(ctx, b, "d1")
		if len(orders) != 0 {
			t.Fatalf("leak: %v", orders)
		}
		// The same ids can exist in both companies without clashing.
		must(t, s.Commit(ctx, b, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1")}}}))
	})

	t.Run("fleet snapshot", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		must(t, s.Commit(ctx, co, store.Writes{
			Vehicles: []store.Put[model.Vehicle]{
				{Item: model.Vehicle{Kind: model.Trailer, Plate: "R-2"}},
				{Item: model.Vehicle{Kind: model.Tractor, Plate: "T-1"}},
			},
			Drivers: []store.Put[model.Driver]{{Item: driver("d2")}, {Item: driver("d1")}},
			Trips:   []store.Put[model.Trip]{{Item: trip("d1")}},
			Orders:  []store.Put[api.ServiceOrder]{{Item: order(2, "d1")}, {Item: order(1, "d2")}},
		}))
		must(t, s.SetPosition(ctx, co, "d1", model.Position{Point: api.GeoPoint{Lat: 1, Lng: 2}, At: t0}))
		f, err := s.GetFleet(ctx, co)
		must(t, err)
		if len(f.Vehicles) != 2 || f.Vehicles[0].Kind != model.Tractor || f.Drivers[0].ID != "d1" || f.Drivers[1].ID != "d2" ||
			len(f.Orders) != 2 || f.Orders[0].Id != "OS-1" || f.Positions["d1"].Point.Lng != 2 {
			t.Fatalf("got %+v", f)
		}
		trips, err := s.ListTrips(ctx, co)
		must(t, err)
		if len(trips) != 1 || trips[0].Item.DriverID != "d1" || trips[0].Version != 1 {
			t.Fatalf("listed trips %+v", trips)
		}
	})

	t.Run("fleet unit records reserve both plates and release them on delete", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		unit := model.FleetUnit{ID: "unit-1", TractorPlate: "T-100", TrailerPlate: "R-100", Model: "Volvo FH"}
		must(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}}))
		got, err := s.GetFleetUnit(ctx, co, unit.ID)
		must(t, err)
		if got.Item != unit || got.Version != 1 {
			t.Fatalf("got %+v", got)
		}
		fleet, err := s.GetFleet(ctx, co)
		must(t, err)
		if len(fleet.Vehicles) != 2 {
			t.Fatalf("registered unit was not reflected in the fleet snapshot: %+v", fleet.Vehicles)
		}
		other := model.FleetUnit{ID: "unit-2", TractorPlate: "T-200", TrailerPlate: "R-100", Model: "Scania"}
		wantErr(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: other}}}), store.ErrConflict)
		unit.Model = "Volvo FH 540"
		previous := got.Item
		must(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit, Version: got.Version, Previous: &previous}}}))
		listed, err := s.ListFleetUnits(ctx, co)
		must(t, err)
		if len(listed) != 1 || listed[0].Item.Model != unit.Model || listed[0].Version != 2 {
			t.Fatalf("got %+v", listed)
		}
		unit.AssignedDriverID = "driver-1"
		previous = listed[0].Item
		must(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit, Version: 2, Previous: &previous}}}))
		wantErr(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit, Version: 3, Delete: true}}}), store.ErrInvalid)
		unit.AssignedDriverID = ""
		previous = model.FleetUnit{ID: unit.ID, TractorPlate: unit.TractorPlate, TrailerPlate: unit.TrailerPlate, Model: unit.Model, AssignedDriverID: "driver-1"}
		must(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit, Version: 3, Previous: &previous}}}))
		must(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit, Version: 4, Delete: true}}}))
		must(t, s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: other}}}))
	})

	t.Run("concurrent fleet unit creates cannot reserve the same plate", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		items := []model.FleetUnit{
			{ID: "unit-a", TractorPlate: "T-301", TrailerPlate: "R-301", Model: "Model A"},
			{ID: "unit-b", TractorPlate: "T-302", TrailerPlate: "R-301", Model: "Model B"},
		}
		start := make(chan struct{})
		results := make(chan error, len(items))
		var wg sync.WaitGroup
		for _, item := range items {
			wg.Add(1)
			go func(unit model.FleetUnit) {
				defer wg.Done()
				<-start
				results <- s.Commit(ctx, co, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}})
			}(item)
		}
		close(start)
		wg.Wait()
		close(results)
		successes, conflicts := 0, 0
		for err := range results {
			switch {
			case err == nil:
				successes++
			case errors.Is(err, store.ErrConflict):
				conflicts++
			default:
				t.Fatalf("unexpected commit error: %v", err)
			}
		}
		if successes != 1 || conflicts != 1 {
			t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
		}
	})

	t.Run("AnyVersion overwrites and still bumps the version", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		put := func() {
			must(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1"), Version: store.AnyVersion}}}))
		}
		put()
		put()
		got, _ := s.GetDriver(ctx, co, "d1")
		if got.Version != 2 {
			t.Fatalf("version %d", got.Version)
		}
	})

	t.Run("unsafe ids and bad batches are rejected", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		for _, id := range []string{"", "a#b", "a/b", "../x", "a b"} {
			wantErr(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver(id)}}}), store.ErrInvalid)
			_, err := s.GetDriver(ctx, co, id)
			wantErr(t, err, store.ErrNotFound)
		}
		d := driver("d1")
		wantErr(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: d}, {Item: d}}}), store.ErrInvalid)
		wantErr(t, s.Commit(ctx, co, store.Writes{}), store.ErrInvalid)
		bad := order(1, "d1")
		bad.Id = "OS-01"
		wantErr(t, s.Commit(ctx, co, store.Writes{Orders: []store.Put[api.ServiceOrder]{{Item: bad}}}), store.ErrInvalid)
		_, err := s.GetOrder(ctx, co, "nope")
		wantErr(t, err, store.ErrNotFound)
		_, err = s.GetFleet(ctx, "Bad Company!")
		wantErr(t, err, store.ErrInvalid)
	})

	t.Run("position keeps the newest sample", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		set := func(lat float64, at time.Time) {
			must(t, s.SetPosition(ctx, co, "d1", model.Position{Point: api.GeoPoint{Lat: lat, Lng: 0}, At: at}))
		}
		set(1, t0)
		set(3, t0.Add(2*time.Minute))
		set(2, t0.Add(time.Minute)) // late arrival: ignored
		p, err := s.GetPosition(ctx, co, "d1")
		must(t, err)
		if p.Point.Lat != 3 || !p.At.Equal(t0.Add(2*time.Minute)) {
			t.Fatalf("got %+v", p)
		}
	})

	t.Run("violations and telemetry, newest first", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		for i := range 3 {
			must(t, s.AppendViolation(ctx, co, "d1", api.SpeedViolation{
				At: t0.Add(time.Duration(i) * time.Minute), SpeedKmh: 90 + float64(i), LimitKmh: 80,
				Position: api.GeoPoint{Lat: 1, Lng: 1},
			}))
		}
		v, err := s.ListViolations(ctx, co, "d1", 2)
		must(t, err)
		if len(v) != 2 || v[0].SpeedKmh != 92 || v[1].SpeedKmh != 91 {
			t.Fatalf("got %+v", v)
		}
		var samples []api.TelemetrySample
		for i := range 30 { // more than one DynamoDB batch (25)
			samples = append(samples, api.TelemetrySample{
				At: time.Now().UTC().Add(time.Duration(i-30) * time.Second), SpeedKmh: float64(i),
				Position: api.GeoPoint{Lat: 1, Lng: 1},
			})
		}
		must(t, s.AppendTelemetry(ctx, co, "d1", samples))
		got, err := s.ListTelemetry(ctx, co, "d1", 100)
		must(t, err)
		if len(got) != 30 || got[0].SpeedKmh != 29 {
			t.Fatalf("got %d samples, first %+v", len(got), got[0])
		}
		other, _ := s.ListTelemetry(ctx, co, "d2", 10)
		if len(other) != 0 {
			t.Fatal("telemetry of another driver")
		}
	})

	t.Run("concurrent writers: exactly one wins", func(t *testing.T) {
		s, co := newStore(t), newCompany()
		must(t, s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: driver("d1")}}}))
		const n = 8
		results := make(chan error, n)
		for range n {
			go func() {
				d := driver("d1")
				results <- s.Commit(ctx, co, store.Writes{Drivers: []store.Put[model.Driver]{{Item: d, Version: 1}}})
			}()
		}
		wins := 0
		for range n {
			switch err := <-results; {
			case err == nil:
				wins++
			case errors.Is(err, store.ErrConflict):
			default:
				t.Fatal(err)
			}
		}
		if wins != 1 {
			t.Fatalf("%d writers won", wins)
		}
	})
}
