// Package servicetest runs the business rules of the contract (spec 005, rules 1 to 10) against any
// store.Store. Run it from the adapter's tests: servicetest.Run(t, factory).
package servicetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/service"
	"github.com/urea2027-maker/urea-back/internal/store"
)

type Factory func(t *testing.T) store.Store

// FakePhotos is a Photos that never touches the network. A reference looks like fake://<company>/<id>.
type FakePhotos struct{}

func (FakePhotos) NewUpload(_ context.Context, company string, ct api.UploadRequestContentType, _ int, _ *api.UploadRequestPurpose) (api.Upload, error) {
	return api.Upload{UploadUrl: "https://upload.test/x", PhotoRef: "fake://" + company + "/p1", ExpiresAt: time.Now()}, nil
}

func (FakePhotos) Validate(company, ref string) error {
	if !strings.HasPrefix(ref, "fake://"+company+"/") {
		return errors.New("foreign reference")
	}
	return nil
}

func (FakePhotos) URL(_ context.Context, ref string) (string, error) {
	return "https://photos.test/" + strings.TrimPrefix(ref, "fake://"), nil
}

type recorder struct {
	mu   sync.Mutex
	got  []string
	fail error
}

func (r *recorder) OrderReleased(_ context.Context, company string, o api.ServiceOrder) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, company+"/"+o.Id+"/"+o.DriverId)
	return r.fail
}

var seq atomic.Int64

// env is one company with one driver (id "driver-user"), its trip and two other drivers.
type env struct {
	t        *testing.T
	svc      *service.Service
	st       store.Store
	company  string
	notifier *recorder
	now      time.Time
	admin    auth.Claims
	maint    auth.Claims
	driver   auth.Claims
}

type assignmentDirectory struct {
	service.UserDirectory
	companyID string
}

func (d assignmentDirectory) List(_ context.Context, companyID string) ([]auth.ManagedUser, error) {
	if companyID != d.companyID {
		return nil, nil
	}
	return []auth.ManagedUser{
		{ID: "driver-user", CompanyID: companyID, FirstName: "Driver", LastName: "Urea", Email: "driver@urea.com", Role: api.RoleDriver, Enabled: true},
		{ID: "drv-02", CompanyID: companyID, FirstName: "Thiago", LastName: "Silva", Email: "thiago@urea.com", Role: api.RoleDriver, Enabled: true},
	}, nil
}

func setup(t *testing.T, newStore Factory) *env {
	t.Helper()
	e := &env{t: t, st: newStore(t), notifier: &recorder{}, now: time.Now().UTC().Truncate(time.Millisecond)}
	e.company = fmt.Sprintf("svc-%d-%d", time.Now().UnixNano()%1_000_000, seq.Add(1))
	e.svc = service.New(service.Config{
		Store: e.st, Photos: FakePhotos{}, Notifier: e.notifier, UserDirectory: assignmentDirectory{companyID: e.company},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return e.now },
	})
	e.admin = auth.Claims{UserID: "demo-user", Name: "Demo Urea", Role: api.RoleAdmin, CompanyID: e.company}
	e.maint = auth.Claims{UserID: "maintenance-user", Name: "Maint", Role: api.RoleMaintenance, CompanyID: e.company}
	e.driver = auth.Claims{UserID: "driver-user", Name: "Driver Urea", Role: api.RoleDriver, CompanyID: e.company}

	w := store.Writes{}
	for _, id := range []string{"driver-user", "drv-02", "drv-03"} {
		w.Drivers = append(w.Drivers, store.Put[model.Driver]{Item: model.Driver{
			ID: id, Name: id, Phone: "5511900000001", TractorPlate: "T-" + id, TrailerPlate: "R-" + id,
			Preoperational: api.PreoperationalStatusPending,
		}})
		w.Trips = append(w.Trips, store.Put[model.Trip]{Item: model.Trip{
			DriverID: id,
			Vehicle:  api.TripVehicle{Model: "Volvo", TractorPlate: "T-" + id, TrailerPlate: "R-" + id},
			Destination: api.Destination{Name: "Hospital", Address: "Av 1",
				Point: api.GeoPoint{Lat: -23.55, Lng: -46.63}},
			Route:      []api.GeoPoint{{Lat: -22.91, Lng: -47.06}, {Lat: -23.55, Lng: -46.63}},
			Inspection: api.TripInspection{Status: api.TripInspectionStatusPending},
			Status:     api.TripStatusIdle,
		}})
	}
	w.Vehicles = []store.Put[model.Vehicle]{
		{Item: model.Vehicle{Kind: model.Tractor, Plate: "T-driver-user"}},
		{Item: model.Vehicle{Kind: model.Trailer, Plate: "R-driver-user"}},
	}
	if err := e.st.Commit(context.Background(), e.company, w); err != nil {
		t.Fatal(err)
	}
	return e
}

func allOK() api.InspectionSubmission {
	ok := api.InspectionResultConforming
	return api.InspectionSubmission{Notes: "", Answers: api.InspectionAnswers{
		Exterior: ok, Tires: ok, Fluids: ok, Lights: ok, Brakes: ok, TrailerCargo: ok, Documents: ok,
	}}
}

func is(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got error %v, want %v", err, target)
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func containsVehicle(vehicles []api.Vehicle, plate string) bool {
	for _, vehicle := range vehicles {
		if vehicle.Plate == plate {
			return true
		}
	}
	return false
}

// readyToGo completes the inspection and starts the trip of the driver.
func (e *env) readyToGo() {
	e.t.Helper()
	ctx := context.Background()
	_, err := e.svc.SubmitInspection(ctx, e.driver, allOK())
	ok(e.t, err)
	trip, err := e.svc.StartTrip(ctx, e.driver)
	ok(e.t, err)
	if trip.Status != api.TripStatusOnRoute {
		e.t.Fatalf("status %s", trip.Status)
	}
}

func Run(t *testing.T, newStore Factory) {
	ctx := context.Background()

	t.Run("admin fleet unit CRUD validates and reserves unique plates", func(t *testing.T) {
		e := setup(t, newStore)
		created, err := e.svc.CreateAdminFleetUnit(ctx, e.admin, api.SaveFleetUnit{
			TractorPlate: " t-100 ", TrailerPlate: " r-100 ", Model: " Volvo FH ",
		})

		t.Run("admin dispatch assigns driver, trip, map, fleet and releases after unload", func(t *testing.T) {
			e := setup(t, newStore)
			unit := model.FleetUnit{ID: "unit-dispatch-1", TractorPlate: "T-9001", TrailerPlate: "R-9001", Model: "Volvo FH"}
			ok(t, e.st.Commit(ctx, e.company, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}}))
			input := api.DispatchAssignmentInput{
				DriverId: "driver-user", FleetUnitId: unit.ID,
				Origin:      api.Destination{Name: "Base Campinas", Address: "Rua Central 10", Point: api.GeoPoint{Lat: -22.91, Lng: -47.06}},
				Destination: api.Destination{Name: "Hospital Central", Address: "Av. Norte 20", Point: api.GeoPoint{Lat: -23.55, Lng: -46.63}},
				Product:     "Oxígeno líquido",
			}
			created, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, input)
			ok(t, err)
			if created.DriverId != "driver-user" || created.FleetUnit.Id != unit.ID || created.Status != api.TripStatusIdle ||
				len(created.Route) != 2 || created.Route[0] != input.Origin.Point || created.Route[1] != input.Destination.Point {
				t.Fatalf("bad assignment response: %+v", created)
			}
			if !strings.HasPrefix(created.Dispatch.Number, "HD-") || created.Dispatch.Signature.SignedBy != e.admin.Name || created.Dispatch.Signature.Code == "" {
				t.Fatalf("dispatch metadata was not generated: %+v", created.Dispatch)
			}
			trip, err := e.st.GetTrip(ctx, e.company, "driver-user")
			ok(t, err)
			if trip.Item.FleetUnitID != unit.ID || trip.Item.Origin != input.Origin || trip.Item.Vehicle.Model != unit.Model ||
				trip.Item.Inspection.Status != api.TripInspectionStatusPending {
				t.Fatalf("trip was not initialized: %+v", trip.Item)
			}
			driver, err := e.st.GetDriver(ctx, e.company, "driver-user")
			ok(t, err)
			if driver.Item.TractorPlate != unit.TractorPlate || driver.Item.Destination == nil || *driver.Item.Destination != input.Destination.Name {
				t.Fatalf("driver was not linked to the assignment: %+v", driver.Item)
			}
			storedUnit, err := e.st.GetFleetUnit(ctx, e.company, unit.ID)
			ok(t, err)
			if storedUnit.Item.AssignedDriverID != "driver-user" {
				t.Fatalf("unit reservation missing: %+v", storedUnit.Item)
			}
			if _, err := e.svc.UpdateAdminFleetUnit(ctx, e.admin, unit.ID, api.SaveFleetUnit{
				TractorPlate: "T-9002", TrailerPlate: "R-9002", Model: "Scania",
			}); !errors.Is(err, service.ErrBlocked) {
				t.Fatalf("assigned unit was edited: %v", err)
			}
			if err := e.svc.DeleteAdminFleetUnit(ctx, e.admin, unit.ID); !errors.Is(err, service.ErrBlocked) {
				t.Fatalf("assigned unit was deleted: %v", err)
			}
			fleet, err := e.svc.GetFleet(ctx, e.admin)
			ok(t, err)
			if !containsVehicle(fleet.Tractors, unit.TractorPlate) || !containsVehicle(fleet.Trailers, unit.TrailerPlate) {
				t.Fatalf("registered unit not reflected in fleet: %+v / %+v", fleet.Tractors, fleet.Trailers)
			}
			var driverInFleet *api.Driver
			for i := range fleet.Drivers {
				if fleet.Drivers[i].Id == "driver-user" {
					driverInFleet = &fleet.Drivers[i]
					break
				}
			}
			if driverInFleet == nil || driverInFleet.TripStatus == nil || *driverInFleet.TripStatus != api.TripStatusIdle {
				t.Fatalf("fleet snapshot did not show the pending departure: %+v", driverInFleet)
			}
			overview, err := e.svc.ListAdminDispatchAssignments(ctx, e.admin)
			ok(t, err)
			if len(overview.Assignments) == 0 || overview.Drivers[0].Available {
				t.Fatalf("assignment not reflected in overview: %+v", overview)
			}
			if _, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, input); !errors.Is(err, service.ErrBlocked) {
				t.Fatalf("driver received a duplicate active assignment: %v", err)
			}
			_, err = e.svc.SubmitInspection(ctx, e.driver, allOK())
			ok(t, err)
			ok(t, func() error { _, err := e.svc.StartTrip(ctx, e.driver); return err }())
			ok(t, func() error { _, err := e.svc.ConfirmArrival(ctx, e.driver, api.ArrivalSourceDriver); return err }())
			ok(t, func() error { _, err := e.svc.ConfirmUnload(ctx, e.driver); return err }())
			storedUnit, err = e.st.GetFleetUnit(ctx, e.company, unit.ID)
			ok(t, err)
			if storedUnit.Item.AssignedDriverID != "" {
				t.Fatalf("unit was not released on unload: %+v", storedUnit.Item)
			}
			driver, err = e.st.GetDriver(ctx, e.company, "driver-user")
			ok(t, err)
			if driver.Item.Destination != nil {
				t.Fatalf("completed destination remains active: %+v", driver.Item)
			}
			ok(t, e.svc.DeleteAdminFleetUnit(ctx, e.admin, unit.ID))
			overview, err = e.svc.ListAdminDispatchAssignments(ctx, e.admin)
			ok(t, err)
			if len(overview.Assignments) != 1 || overview.Assignments[0].FleetUnit.TractorPlate != unit.TractorPlate {
				t.Fatalf("completed dispatch history was not preserved: %+v", overview.Assignments)
			}
		})

		t.Run("concurrent dispatches cannot reserve one unit for two drivers", func(t *testing.T) {
			e := setup(t, newStore)
			unit := model.FleetUnit{ID: "unit-race", TractorPlate: "T-9101", TrailerPlate: "R-9101", Model: "Scania"}
			ok(t, e.st.Commit(ctx, e.company, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}}))
			assignment := func(driverID string) api.DispatchAssignmentInput {
				return api.DispatchAssignmentInput{
					DriverId: driverID, FleetUnitId: unit.ID,
					Origin:      api.Destination{Name: "Base", Address: "Road 1", Point: api.GeoPoint{Lat: -22, Lng: -47}},
					Destination: api.Destination{Name: "Plant", Address: "Road 2", Point: api.GeoPoint{Lat: -23, Lng: -46}},
					Product:     "Oxygen",
				}
			}
			start := make(chan struct{})
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for _, driverID := range []string{"driver-user", "drv-02"} {
				wg.Add(1)
				go func(id string) {
					defer wg.Done()
					<-start
					_, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, assignment(id))
					results <- err
				}(driverID)
			}
			close(start)
			wg.Wait()
			close(results)
			successes, blocked := 0, 0
			for err := range results {
				switch {
				case err == nil:
					successes++
				case errors.Is(err, service.ErrBlocked):
					blocked++
				default:
					t.Fatalf("unexpected assignment error: %v", err)
				}
			}
			if successes != 1 || blocked != 1 {
				t.Fatalf("successes=%d blocked=%d", successes, blocked)
			}
			storedUnit, err := e.st.GetFleetUnit(ctx, e.company, unit.ID)
			ok(t, err)
			if storedUnit.Item.AssignedDriverID == "" {
				t.Fatal("concurrent assignment did not leave exactly one reservation")
			}
		})
		ok(t, err)
		if created.TractorPlate != "T-100" || created.TrailerPlate != "R-100" || created.Model != "Volvo FH" {
			t.Fatalf("not normalized: %+v", created)
		}
		if _, err := e.svc.CreateAdminFleetUnit(ctx, e.admin, api.SaveFleetUnit{
			TractorPlate: "R-100", TrailerPlate: "R-200", Model: "Scania",
		}); !errors.Is(err, service.ErrBlocked) {
			t.Fatalf("duplicate cross-type plate: %v", err)
		}
		if _, err := e.svc.CreateAdminFleetUnit(ctx, e.admin, api.SaveFleetUnit{
			TractorPlate: "T-200", TrailerPlate: "R-200", Model: " ",
		}); !errors.Is(err, service.ErrInvalid) {
			t.Fatalf("empty model: %v", err)
		}
		updated, err := e.svc.UpdateAdminFleetUnit(ctx, e.admin, created.Id, api.SaveFleetUnit{
			TractorPlate: "T-101", TrailerPlate: "R-101", Model: "Volvo FH 540",
		})
		ok(t, err)
		if updated.Model != "Volvo FH 540" {
			t.Fatalf("not updated: %+v", updated)
		}
		list, err := e.svc.ListAdminFleetUnits(ctx, e.admin)
		ok(t, err)
		if len(list.Units) != 1 || list.Units[0].Id != created.Id {
			t.Fatalf("unexpected list: %+v", list)
		}
		other := e.admin
		other.CompanyID += "-other"
		if err := e.svc.DeleteAdminFleetUnit(ctx, other, created.Id); !errors.Is(err, service.ErrNotFound) {
			t.Fatalf("cross-company delete: %v", err)
		}
		ok(t, e.svc.DeleteAdminFleetUnit(ctx, e.admin, created.Id))
		if _, err := e.st.GetFleetUnit(ctx, e.company, created.Id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unit remains after deletion: %v", err)
		}
		if _, err := e.svc.CreateAdminFleetUnit(ctx, e.admin, api.SaveFleetUnit{
			TractorPlate: "T-101", TrailerPlate: "R-101", Model: "Released plates",
		}); err != nil {
			t.Fatalf("deleted plates were not released: %v", err)
		}
	})

	t.Run("dispatch assignment rejects active trips and active orders", func(t *testing.T) {
		e := setup(t, newStore)
		unit := model.FleetUnit{ID: "unit-blocked", TractorPlate: "T-9201", TrailerPlate: "R-9201", Model: "Volvo FH"}
		ok(t, e.st.Commit(ctx, e.company, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}}))
		input := api.DispatchAssignmentInput{
			DriverId: "driver-user", FleetUnitId: unit.ID,
			Origin:      api.Destination{Name: "Base", Address: "Road 1", Point: api.GeoPoint{Lat: -22, Lng: -47}},
			Destination: api.Destination{Name: "Plant", Address: "Road 2", Point: api.GeoPoint{Lat: -23, Lng: -46}},
			Product:     "Oxygen",
		}
		trip, err := e.st.GetTrip(ctx, e.company, "driver-user")
		ok(t, err)
		active := trip.Item
		active.Status = api.TripStatusOnRoute
		ok(t, e.st.Commit(ctx, e.company, store.Writes{Trips: []store.Put[model.Trip]{{Item: active, Version: trip.Version}}}))
		if _, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, input); !errors.Is(err, service.ErrBlocked) {
			t.Fatalf("active trip was reassigned: %v", err)
		}
		trip, err = e.st.GetTrip(ctx, e.company, "driver-user")
		ok(t, err)
		idle := trip.Item
		idle.Status = api.TripStatusIdle
		ok(t, e.st.Commit(ctx, e.company, store.Writes{Trips: []store.Put[model.Trip]{{Item: idle, Version: trip.Version}}}))
		order := api.ServiceOrder{
			Id: "OS-9901", DriverId: "driver-user", Unit: api.ServiceUnitTractor,
			Problem: api.ProblemTypeMechanical, ReportedAt: e.now, ReportedBy: "Driver", Status: api.ServiceOrderStatusPending,
		}
		ok(t, e.st.Commit(ctx, e.company, store.Writes{Orders: []store.Put[api.ServiceOrder]{{Item: order}}}))
		if _, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, input); !errors.Is(err, service.ErrBlocked) {
			t.Fatalf("driver with active service order was assigned: %v", err)
		}
		if _, err := e.st.GetFleetUnit(ctx, e.company, unit.ID); err != nil {
			t.Fatalf("blocked assignment changed its unit: %v", err)
		}
	})

	t.Run("registered units already used by legacy dispatches cannot be double-assigned", func(t *testing.T) {
		e := setup(t, newStore)
		unit := model.FleetUnit{ID: "unit-legacy", TractorPlate: "T-driver-user", TrailerPlate: "R-driver-user", Model: "Volvo FH"}
		ok(t, e.st.Commit(ctx, e.company, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}}))
		input := api.DispatchAssignmentInput{
			DriverId: "drv-02", FleetUnitId: unit.ID,
			Origin:      api.Destination{Name: "Base", Address: "Road 1", Point: api.GeoPoint{Lat: -22, Lng: -47}},
			Destination: api.Destination{Name: "Plant", Address: "Road 2", Point: api.GeoPoint{Lat: -23, Lng: -46}},
			Product:     "Oxygen",
		}
		if _, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, input); !errors.Is(err, service.ErrBlocked) {
			t.Fatalf("legacy driver's unit was double-assigned: %v", err)
		}
		input.DriverId = "driver-user"
		if _, err := e.svc.CreateAdminDispatchAssignment(ctx, e.admin, input); err != nil {
			t.Fatalf("the current driver could not adopt the legacy unit: %v", err)
		}
		unitView, err := e.svc.ListAdminFleetUnits(ctx, e.admin)
		ok(t, err)
		if len(unitView.Units) != 1 || unitView.Units[0].AssignedDriverId == nil || *unitView.Units[0].AssignedDriverId != "driver-user" {
			t.Fatalf("legacy unit ownership was not returned: %+v", unitView.Units)
		}
	})

	t.Run("rule 2: departure needs the inspection and no open order", func(t *testing.T) {
		e := setup(t, newStore)
		_, err := e.svc.StartTrip(ctx, e.driver)
		is(t, err, service.ErrBlocked) // inspection pending

		_, err = e.svc.SubmitInspection(ctx, e.driver, allOK())
		ok(t, err)
		_, err = e.svc.OpenDriverServiceOrder(ctx, e.driver, api.NewDriverServiceOrder{
			Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical, Description: "noise"})
		ok(t, err)
		_, err = e.svc.StartTrip(ctx, e.driver)
		is(t, err, service.ErrBlocked) // open order

		_, err = e.svc.ReleaseServiceOrder(ctx, e.maint, "OS-1", api.ReleaseInput{Notes: "fixed"})
		ok(t, err)
		trip, err := e.svc.StartTrip(ctx, e.driver)
		ok(t, err)
		if trip.Status != api.TripStatusOnRoute || trip.DepartedAt == nil || !trip.DepartedAt.Equal(e.now) {
			t.Fatalf("%+v", trip)
		}
	})

	t.Run("rule 2: starting twice is harmless", func(t *testing.T) {
		e := setup(t, newStore)
		e.readyToGo()
		e.now = e.now.Add(time.Hour)
		trip, err := e.svc.StartTrip(ctx, e.driver)
		ok(t, err)
		if trip.DepartedAt.After(e.now.Add(-time.Hour)) {
			t.Fatalf("departure time was overwritten: %v", trip.DepartedAt)
		}
	})

	t.Run("rule 3: the inspection needs every item conforming", func(t *testing.T) {
		e := setup(t, newStore)
		bad := allOK()
		bad.Answers.Brakes = api.InspectionResultObservation
		_, err := e.svc.SubmitInspection(ctx, e.driver, bad)
		is(t, err, service.ErrInvalid)
		trip, _ := e.svc.GetTrip(ctx, e.driver)
		if trip.Inspection.Status != api.TripInspectionStatusPending {
			t.Fatal("the inspection was saved")
		}
		trip, err = e.svc.SubmitInspection(ctx, e.driver, allOK())
		ok(t, err)
		if trip.Inspection.Status != api.TripInspectionStatusCompleted || trip.Inspection.CompletedAt == nil {
			t.Fatalf("%+v", trip.Inspection)
		}
		fleet, _ := e.svc.GetFleet(ctx, e.admin)
		for _, d := range fleet.Drivers {
			if d.Id == "driver-user" && d.Preoperational != api.PreoperationalStatusCompleted {
				t.Fatalf("preoperational %s", d.Preoperational)
			}
		}
	})

	t.Run("rule 4: an order blocks the unit and stops the trip in progress", func(t *testing.T) {
		e := setup(t, newStore)
		e.readyToGo()
		res, err := e.svc.OpenDriverServiceOrder(ctx, e.driver, api.NewDriverServiceOrder{
			Unit: api.ServiceUnitBoth, Problem: api.ProblemTypeTrailer, Description: "  flat tire  "})
		ok(t, err)
		if res.Trip.Status != api.TripStatusIdle || res.Trip.DepartedAt != nil {
			t.Fatalf("the trip kept moving: %+v", res.Trip)
		}
		o := res.Order
		if o.Id != "OS-1" || o.Status != api.ServiceOrderStatusPending || *o.Description != "flat tire" ||
			o.ReportedBy != "Driver Urea" || o.DriverId != "driver-user" || !o.ReportedAt.Equal(e.now) {
			t.Fatalf("%+v", o)
		}
		if len(res.Trip.ServiceOrders) != 1 || res.Trip.ServiceOrders[0].Id != "OS-1" {
			t.Fatalf("the trip does not show the new order: %+v", res.Trip.ServiceOrders)
		}
	})

	t.Run("rule 4: an order from the admin stops the trip too", func(t *testing.T) {
		e := setup(t, newStore)
		e.readyToGo()
		o, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeDocumentation})
		ok(t, err)
		if o.ReportedBy != "Demo Urea" || o.Description != nil {
			t.Fatalf("%+v", o)
		}
		trip, _ := e.svc.GetTrip(ctx, e.driver)
		if trip.Status != api.TripStatusIdle {
			t.Fatalf("status %s", trip.Status)
		}
		_, err = e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "ghost", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther})
		is(t, err, service.ErrNotFound)
	})

	t.Run("the driver's description is required", func(t *testing.T) {
		e := setup(t, newStore)
		_, err := e.svc.OpenDriverServiceOrder(ctx, e.driver, api.NewDriverServiceOrder{
			Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther, Description: "   "})
		is(t, err, service.ErrInvalid)
		_, err = e.svc.OpenDriverServiceOrder(ctx, e.driver, api.NewDriverServiceOrder{
			Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther, Description: strings.Repeat("x", 501)})
		is(t, err, service.ErrInvalid)
	})

	t.Run("rule 5: the destination", func(t *testing.T) {
		e := setup(t, newStore)
		d, err := e.svc.AssignDestination(ctx, e.admin, "drv-02", "  Planta Campinas ")
		ok(t, err)
		if d.Destination == nil || *d.Destination != "Planta Campinas" {
			t.Fatalf("%+v", d)
		}
		fleet, _ := e.svc.GetFleet(ctx, e.admin)
		var seen bool
		for _, x := range fleet.Drivers {
			if x.Id == "drv-02" {
				seen = *x.Destination == "Planta Campinas"
			}
		}
		if !seen {
			t.Fatal("the fleet does not show it")
		}
		for _, bad := range []string{"", "   ", strings.Repeat("x", 81)} {
			_, err = e.svc.AssignDestination(ctx, e.admin, "drv-02", bad)
			is(t, err, service.ErrInvalid)
		}
		_, err = e.svc.AssignDestination(ctx, e.admin, "ghost", "X")
		is(t, err, service.ErrNotFound)

		_, err = e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "drv-02", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical})
		ok(t, err)
		_, err = e.svc.AssignDestination(ctx, e.admin, "drv-02", "Other")
		is(t, err, service.ErrBlocked)
		fleet, _ = e.svc.GetFleet(ctx, e.admin)
		if len(fleet.ServiceOrders) != 1 {
			t.Fatal("assigning a destination must not create orders")
		}
	})

	t.Run("rule 6: release", func(t *testing.T) {
		e := setup(t, newStore)
		_, err := e.svc.CreateServiceOrder(ctx, e.maint, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical})
		ok(t, err)

		for _, notes := range []string{"", "  ", strings.Repeat("n", 501)} {
			_, err = e.svc.ReleaseServiceOrder(ctx, e.maint, "OS-1", api.ReleaseInput{Notes: notes})
			is(t, err, service.ErrInvalid)
		}
		_, err = e.svc.ReleaseServiceOrder(ctx, e.maint, "OS-99", api.ReleaseInput{Notes: "x"})
		is(t, err, service.ErrNotFound)
		_, err = e.svc.ReleaseServiceOrder(ctx, e.maint, "garbage", api.ReleaseInput{Notes: "x"})
		is(t, err, service.ErrNotFound)

		e.now = e.now.Add(2 * time.Hour)
		photo := "fake://" + e.company + "/closing"
		o, err := e.svc.ReleaseServiceOrder(ctx, e.maint, "OS-1", api.ReleaseInput{Notes: " replaced the pump ", Photo: &photo})
		ok(t, err)
		if o.Status != api.ServiceOrderStatusReleased || *o.ClosingNotes != "replaced the pump" ||
			o.ReleasedAt == nil || !o.ReleasedAt.Equal(e.now) || *o.ClosingPhoto != "https://photos.test/"+e.company+"/closing" {
			t.Fatalf("%+v", o)
		}
		if len(e.notifier.got) != 1 || e.notifier.got[0] != e.company+"/OS-1/driver-user" {
			t.Fatalf("notifications: %v", e.notifier.got)
		}
		_, err = e.svc.ReleaseServiceOrder(ctx, e.maint, "OS-1", api.ReleaseInput{Notes: "again"})
		is(t, err, service.ErrInvalid)
		if len(e.notifier.got) != 1 {
			t.Fatal("notified twice")
		}
	})

	t.Run("rule 6: a failing notification never fails the release", func(t *testing.T) {
		e := setup(t, newStore)
		e.notifier.fail = errors.New("smtp down")
		_, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTrailer, Problem: api.ProblemTypeTrailer})
		ok(t, err)
		o, err := e.svc.ReleaseServiceOrder(ctx, e.maint, "OS-1", api.ReleaseInput{Notes: "done"})
		ok(t, err)
		if o.Status != api.ServiceOrderStatusReleased {
			t.Fatal("not released")
		}
		got, _ := e.st.GetOrder(ctx, e.company, "OS-1")
		if got.Item.Status != api.ServiceOrderStatusReleased {
			t.Fatal("not stored")
		}
	})

	t.Run("rule 7 and 8: arrival and unloading", func(t *testing.T) {
		e := setup(t, newStore)
		_, err := e.svc.ConfirmArrival(ctx, e.driver, api.ArrivalSourceDriver)
		is(t, err, service.ErrInvalid) // idle
		_, err = e.svc.ConfirmUnload(ctx, e.driver)
		is(t, err, service.ErrInvalid) // not arrived

		e.readyToGo()
		_, err = e.svc.ConfirmUnload(ctx, e.driver)
		is(t, err, service.ErrInvalid) // on route, not arrived

		trip, err := e.svc.ConfirmArrival(ctx, e.driver, api.ArrivalSourceGps)
		ok(t, err)
		if trip.Status != api.TripStatusArrived || trip.Arrival == nil || trip.Arrival.Source != api.ArrivalSourceGps {
			t.Fatalf("%+v", trip)
		}
		e.now = e.now.Add(time.Minute)
		again, err := e.svc.ConfirmArrival(ctx, e.driver, api.ArrivalSourceDriver)
		ok(t, err)
		if again.Arrival.Source != api.ArrivalSourceGps || !again.Arrival.At.Equal(trip.Arrival.At) {
			t.Fatal("a second arrival overwrote the first")
		}

		trip, err = e.svc.ConfirmUnload(ctx, e.driver)
		ok(t, err)
		if trip.Status != api.TripStatusCompleted || trip.UnloadedAt == nil {
			t.Fatalf("%+v", trip)
		}
		_, err = e.svc.ConfirmUnload(ctx, e.driver)
		ok(t, err) // harmless
		_, err = e.svc.StartTrip(ctx, e.driver)
		is(t, err, service.ErrInvalid) // waits for the next trip
	})

	t.Run("rule 9: order numbers are sequential per company", func(t *testing.T) {
		e := setup(t, newStore)
		var ids []string
		for range 3 {
			o, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
				DriverId: "drv-03", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther})
			ok(t, err)
			ids = append(ids, o.Id)
		}
		if fmt.Sprint(ids) != "[OS-1 OS-2 OS-3]" {
			t.Fatalf("%v", ids)
		}
	})

	t.Run("rule 9: concurrent orders never share a number", func(t *testing.T) {
		e := setup(t, newStore)
		const n = 6
		var wg sync.WaitGroup
		ids := make(chan string, n)
		errs := make(chan error, n)
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				driver := []string{"driver-user", "drv-02", "drv-03"}[i%3]
				o, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
					DriverId: driver, Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther})
				if err != nil {
					errs <- err
					return
				}
				ids <- o.Id
			}()
		}
		wg.Wait()
		close(ids)
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for id := range ids {
			if seen[id] {
				t.Fatalf("%s handed out twice", id)
			}
			seen[id] = true
		}
		if len(seen) != n {
			t.Fatalf("%d orders", len(seen))
		}
	})

	t.Run("rule 1 and 2: a trip can never be on route with an open order", func(t *testing.T) {
		for i := range 12 {
			t.Run(fmt.Sprint("round ", i), func(t *testing.T) {
				e := setup(t, newStore)
				_, err := e.svc.SubmitInspection(ctx, e.driver, allOK())
				ok(t, err)
				var wg sync.WaitGroup
				wg.Add(2)
				go func() { // the driver starts...
					defer wg.Done()
					if _, err := e.svc.StartTrip(ctx, e.driver); err != nil && !errors.Is(err, service.ErrBlocked) {
						t.Error(err)
					}
				}()
				go func() { // ...while the admin reports a failure
					defer wg.Done()
					if _, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
						DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical}); err != nil {
						t.Error(err)
					}
				}()
				wg.Wait()
				trip, err := e.svc.GetTrip(ctx, e.driver)
				ok(t, err)
				open := 0
				for _, o := range trip.ServiceOrders {
					if o.Status != api.ServiceOrderStatusReleased {
						open++
					}
				}
				if open != 1 || trip.Status == api.TripStatusOnRoute {
					t.Fatalf("broken invariant: status=%s open orders=%d", trip.Status, open)
				}
			})
		}
	})

	t.Run("speed violations", func(t *testing.T) {
		e := setup(t, newStore)
		v := api.SpeedViolation{At: e.now, SpeedKmh: 92, LimitKmh: 80, Position: api.GeoPoint{Lat: -23, Lng: -46}}
		ok(t, e.svc.RecordSpeedViolation(ctx, e.driver, v))
		got, err := e.st.ListViolations(ctx, e.company, "driver-user", 10)
		ok(t, err)
		if len(got) != 1 || got[0].SpeedKmh != 92 {
			t.Fatalf("%+v", got)
		}
		v.SpeedKmh = 80 // not above the limit
		is(t, e.svc.RecordSpeedViolation(ctx, e.driver, v), service.ErrInvalid)
		v.SpeedKmh, v.At = 95, e.now.Add(time.Hour)
		is(t, e.svc.RecordSpeedViolation(ctx, e.driver, v), service.ErrInvalid) // from the future
		ghost := e.driver
		ghost.UserID = "ghost"
		v.At = e.now
		is(t, e.svc.RecordSpeedViolation(ctx, ghost, v), service.ErrNotFound)
	})

	t.Run("telemetry moves the marker and rejects bad times", func(t *testing.T) {
		e := setup(t, newStore)
		sample := func(at time.Time, lat float64) api.TelemetrySample {
			return api.TelemetrySample{At: at, SpeedKmh: 70, Position: api.GeoPoint{Lat: lat, Lng: -46}}
		}
		before, _ := e.svc.GetTrip(ctx, e.driver)
		if before.Position.Lat != -22.91 { // the start of the route until there is a sample
			t.Fatalf("%+v", before.Position)
		}
		ok(t, e.svc.SendTelemetry(ctx, e.driver, []api.TelemetrySample{
			sample(e.now.Add(-time.Minute), -23.1), sample(e.now, -23.3), sample(e.now.Add(-2*time.Minute), -23.0),
		}))
		trip, _ := e.svc.GetTrip(ctx, e.driver)
		if trip.Position.Lat != -23.3 {
			t.Fatalf("the marker is not on the newest sample: %+v", trip.Position)
		}
		fleet, _ := e.svc.GetFleet(ctx, e.admin)
		for _, d := range fleet.Drivers {
			if d.Id == "driver-user" && d.Position.Lat != -23.3 {
				t.Fatalf("the admin map does not see it: %+v", d.Position)
			}
		}
		is(t, e.svc.SendTelemetry(ctx, e.driver, []api.TelemetrySample{sample(e.now.Add(-25*time.Hour), 1)}), service.ErrInvalid)
		is(t, e.svc.SendTelemetry(ctx, e.driver, []api.TelemetrySample{sample(e.now.Add(10*time.Minute), 1)}), service.ErrInvalid)
		is(t, e.svc.SendTelemetry(ctx, e.driver, nil), service.ErrInvalid)
		stored, _ := e.st.ListTelemetry(ctx, e.company, "driver-user", 10)
		if len(stored) != 3 {
			t.Fatalf("a rejected batch was partly stored: %d", len(stored))
		}
	})

	t.Run("photos: only references of the same company are accepted", func(t *testing.T) {
		e := setup(t, newStore)
		foreign := "fake://other-company/p1"
		_, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther, OpeningPhoto: &foreign})
		is(t, err, service.ErrInvalid)
		fleet, _ := e.svc.GetFleet(ctx, e.admin)
		if len(fleet.ServiceOrders) != 0 {
			t.Fatal("the order was created")
		}
		mine := "fake://" + e.company + "/p1"
		o, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther, OpeningPhoto: &mine})
		ok(t, err)
		if *o.OpeningPhoto != "https://photos.test/"+e.company+"/p1" {
			t.Fatalf("the response must carry a displayable URL, got %s", *o.OpeningPhoto)
		}
		got, _ := e.st.GetOrder(ctx, e.company, o.Id)
		if *got.Item.OpeningPhoto != mine {
			t.Fatalf("the reference must be stored, not the URL: %s", *got.Item.OpeningPhoto)
		}
		empty := ""
		o, err = e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther, OpeningPhoto: &empty})
		ok(t, err)
		if o.OpeningPhoto != nil {
			t.Fatal("an empty reference means no photo")
		}
	})

	t.Run("the fleet snapshot", func(t *testing.T) {
		e := setup(t, newStore)
		if err := e.st.Commit(ctx, e.company, store.Writes{Users: []store.Put[model.UserProfile]{
			{Item: model.UserProfile{ID: "driver-user", Name: "Driver Urea", Email: "driver@example.com", Role: api.RoleDriver, Phone: "5511999991001"}},
			{Item: model.UserProfile{ID: "maintenance-user", Name: "Maint", Email: "maint@example.com", Role: api.RoleMaintenance, Phone: "5567999999999"}},
		}}); err != nil {
			t.Fatal(err)
		}
		f, err := e.svc.GetFleet(ctx, e.admin)
		ok(t, err)
		var driverPhone string
		for _, d := range f.Drivers {
			if d.Id == "driver-user" {
				driverPhone = d.Phone
			}
		}
		if len(f.Tractors) != 1 || len(f.Trailers) != 1 || len(f.Drivers) != 3 || f.ServiceOrders == nil ||
			driverPhone != "5511999991001" || len(f.MaintenanceContacts) != 1 || f.MaintenanceContacts[0].Phone != "5567999999999" {
			t.Fatalf("%+v", f)
		}
		maintenance, err := e.svc.GetFleet(ctx, e.maint)
		ok(t, err)
		if len(maintenance.MaintenanceContacts) != 0 {
			t.Fatalf("maintenance contacts must not be exposed to non-admin roles: %+v", maintenance.MaintenanceContacts)
		}
		empty, err := e.svc.GetFleet(ctx, auth.Claims{UserID: "x", Role: api.RoleAdmin, CompanyID: e.company + "-empty"})
		ok(t, err)
		if empty.Tractors == nil || empty.Trailers == nil || empty.Drivers == nil || empty.ServiceOrders == nil || empty.MaintenanceContacts == nil {
			t.Fatal("empty lists must be [] and not null")
		}
	})

	t.Run("companies are isolated", func(t *testing.T) {
		e := setup(t, newStore)
		_, err := e.svc.CreateServiceOrder(ctx, e.admin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther})
		ok(t, err)

		other := auth.Claims{UserID: "driver-user", Name: "Other", Role: api.RoleDriver, CompanyID: e.company + "-b"}
		otherAdmin := auth.Claims{UserID: "adm", Name: "Other admin", Role: api.RoleAdmin, CompanyID: e.company + "-b"}
		otherMaint := auth.Claims{UserID: "m", Name: "Other maint", Role: api.RoleMaintenance, CompanyID: e.company + "-b"}

		_, err = e.svc.GetTrip(ctx, other)
		is(t, err, service.ErrNotFound)
		_, err = e.svc.StartTrip(ctx, other)
		is(t, err, service.ErrNotFound)
		_, err = e.svc.ReleaseServiceOrder(ctx, otherMaint, "OS-1", api.ReleaseInput{Notes: "x"})
		is(t, err, service.ErrNotFound)
		_, err = e.svc.AssignDestination(ctx, otherAdmin, "driver-user", "X")
		is(t, err, service.ErrNotFound)
		_, err = e.svc.CreateServiceOrder(ctx, otherAdmin, api.NewServiceOrder{
			DriverId: "driver-user", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeOther})
		is(t, err, service.ErrNotFound)
		f, err := e.svc.GetFleet(ctx, otherAdmin)
		ok(t, err)
		if len(f.Drivers)+len(f.ServiceOrders)+len(f.Tractors) != 0 {
			t.Fatalf("leak: %+v", f)
		}
		mine, _ := e.svc.GetFleet(ctx, e.admin)
		if len(mine.ServiceOrders) != 1 || mine.ServiceOrders[0].Status != api.ServiceOrderStatusPending {
			t.Fatal("the other company changed my data")
		}
	})
}
