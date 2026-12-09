package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

const maxAssignmentLocationLength = 120

func normalizeAssignmentLocation(in api.Destination, field string) (api.Destination, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Address = strings.TrimSpace(in.Address)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maxAssignmentLocationLength {
		return in, fail(ErrInvalid, "%s name must have 1 to %d characters", field, maxAssignmentLocationLength)
	}
	if in.Address == "" || utf8.RuneCountInString(in.Address) > maxAssignmentLocationLength {
		return in, fail(ErrInvalid, "%s address must have 1 to %d characters", field, maxAssignmentLocationLength)
	}
	if math.IsNaN(in.Point.Lat) || math.IsInf(in.Point.Lat, 0) || in.Point.Lat < -90 || in.Point.Lat > 90 ||
		math.IsNaN(in.Point.Lng) || math.IsInf(in.Point.Lng, 0) || in.Point.Lng < -180 || in.Point.Lng > 180 {
		return in, fail(ErrInvalid, "%s coordinates are outside WGS84 bounds", field)
	}
	return in, nil
}

func normalizeDispatchAssignment(in api.DispatchAssignmentInput) (api.DispatchAssignmentInput, error) {
	origin, err := normalizeAssignmentLocation(in.Origin, "origin")
	if err != nil {
		return in, err
	}
	destination, err := normalizeAssignmentLocation(in.Destination, "destination")
	if err != nil {
		return in, err
	}
	in.Origin, in.Destination = origin, destination
	in.Product = strings.TrimSpace(in.Product)
	if in.Product == "" || utf8.RuneCountInString(in.Product) > maxAssignmentLocationLength {
		return in, fail(ErrInvalid, "product must have 1 to %d characters", maxAssignmentLocationLength)
	}
	if !store.ValidID(in.DriverId) || !store.ValidID(in.FleetUnitId) {
		return in, fail(ErrInvalid, "driver and fleet unit are required")
	}
	return in, nil
}

func assignmentDriverName(user auth.ManagedUser) string {
	name := fullName(user.FirstName, user.LastName)
	if name == "" {
		return user.Email
	}
	return name
}

func dispatchAssignmentView(driver model.Driver, unit model.FleetUnit, trip model.Trip) api.DispatchAssignment {
	route := append([]api.GeoPoint(nil), trip.Route...)
	if route == nil {
		route = []api.GeoPoint{}
	}
	origin := trip.Origin
	if origin.Name == "" {
		origin = api.Destination{Name: trip.Dispatch.Origin, Address: trip.Dispatch.Origin}
		if len(route) > 0 {
			origin.Point = route[0]
		}
	}
	return api.DispatchAssignment{
		DriverId: driver.ID, DriverName: driver.Name, FleetUnit: fleetUnitView(unit), Dispatch: trip.Dispatch,
		Origin: origin, Destination: trip.Destination, Route: route, Status: trip.Status,
	}
}

func effectiveFleetUnitOwners(fleet store.Fleet, trips []store.TripRecord, units []store.Versioned[model.FleetUnit]) map[string]string {
	owners := make(map[string]string, len(units))
	unitByID := make(map[string]model.FleetUnit, len(units))
	for _, unit := range units {
		unitByID[unit.Item.ID] = unit.Item
		if unit.Item.AssignedDriverID != "" {
			owners[unit.Item.ID] = unit.Item.AssignedDriverID
		}
	}
	tripByDriver := make(map[string]model.Trip, len(trips))
	for _, record := range trips {
		trip := record.Item
		tripByDriver[trip.DriverID] = trip
		if trip.Status == api.TripStatusCompleted || trip.FleetUnitID == "" {
			continue
		}
		if _, exists := unitByID[trip.FleetUnitID]; exists && owners[trip.FleetUnitID] == "" {
			owners[trip.FleetUnitID] = trip.DriverID
		}
	}
	for _, driver := range fleet.Drivers {
		trip, hasTrip := tripByDriver[driver.ID]
		if hasTrip && (trip.Status == api.TripStatusCompleted || trip.FleetUnitID != "") {
			continue
		}
		if !hasTrip && driver.Destination == nil {
			continue
		}
		for _, unit := range units {
			if unit.Item.TractorPlate == driver.TractorPlate && unit.Item.TrailerPlate == driver.TrailerPlate && owners[unit.Item.ID] == "" {
				owners[unit.Item.ID] = driver.ID
			}
		}
	}
	for _, record := range trips {
		trip := record.Item
		if trip.Status == api.TripStatusCompleted || trip.FleetUnitID != "" {
			continue
		}
		for _, unit := range units {
			if unit.Item.TractorPlate == trip.Vehicle.TractorPlate && unit.Item.TrailerPlate == trip.Vehicle.TrailerPlate && owners[unit.Item.ID] == "" {
				owners[unit.Item.ID] = trip.DriverID
			}
		}
	}
	return owners
}

func (s *Service) fleetUnitOwners(ctx context.Context, companyID string, units []store.Versioned[model.FleetUnit]) (map[string]string, error) {
	fleet, err := s.store.GetFleet(ctx, companyID)
	if err != nil {
		return nil, err
	}
	trips, err := s.store.ListTrips(ctx, companyID)
	if err != nil {
		return nil, err
	}
	return effectiveFleetUnitOwners(fleet, trips, units), nil
}

func (s *Service) ListAdminDispatchAssignments(ctx context.Context, c auth.Claims) (api.DispatchAssignmentOverview, error) {
	if s.users == nil {
		return api.DispatchAssignmentOverview{}, errors.New("service: user directory is unavailable")
	}
	users, err := s.users.List(ctx, c.CompanyID)
	if err != nil {
		return api.DispatchAssignmentOverview{}, err
	}
	fleet, err := s.store.GetFleet(ctx, c.CompanyID)
	if err != nil {
		return api.DispatchAssignmentOverview{}, err
	}
	units, err := s.store.ListFleetUnits(ctx, c.CompanyID)
	if err != nil {
		return api.DispatchAssignmentOverview{}, err
	}
	trips, err := s.store.ListTrips(ctx, c.CompanyID)
	if err != nil {
		return api.DispatchAssignmentOverview{}, err
	}
	unitOwners := effectiveFleetUnitOwners(fleet, trips, units)
	unitByID := make(map[string]model.FleetUnit, len(units))
	unitViews := make([]api.FleetUnit, 0, len(units))
	for _, unit := range units {
		item := unit.Item
		if owner := unitOwners[item.ID]; item.AssignedDriverID == "" && owner != "" {
			item.AssignedDriverID = owner
		}
		unitByID[item.ID] = item
		unitViews = append(unitViews, fleetUnitView(item))
	}
	driverByID := make(map[string]model.Driver, len(fleet.Drivers))
	for _, driver := range fleet.Drivers {
		driverByID[driver.ID] = driver
	}
	tripByID := make(map[string]model.Trip, len(trips))
	for _, trip := range trips {
		tripByID[trip.Item.DriverID] = trip.Item
	}
	ordersByDriver := make(map[string][]api.ServiceOrder)
	for _, order := range fleet.Orders {
		ordersByDriver[order.DriverId] = append(ordersByDriver[order.DriverId], order)
	}

	driverViews := make([]api.AssignmentDriver, 0)
	for _, user := range users {
		if !user.Enabled || user.Role != api.RoleDriver {
			continue
		}
		view := api.AssignmentDriver{Id: user.ID, Name: assignmentDriverName(user), Email: openapi_types.Email(user.Email), Available: true}
		trip, hasTrip := tripByID[user.ID]
		switch {
		case hasActive(ordersByDriver[user.ID]):
			reason := api.AssignmentDriverUnavailableReasonServiceOrderActive
			view.Available, view.UnavailableReason = false, &reason
		case hasTrip && (trip.Status == api.TripStatusOnRoute || trip.Status == api.TripStatusArrived):
			reason := api.AssignmentDriverUnavailableReasonTripActive
			view.Available, view.UnavailableReason = false, &reason
		case hasTrip && trip.FleetUnitID != "" && trip.Status != api.TripStatusCompleted:
			reason := api.AssignmentDriverUnavailableReasonDispatchAssigned
			view.Available, view.UnavailableReason = false, &reason
		}
		driverViews = append(driverViews, view)
	}

	assignments := make([]api.DispatchAssignment, 0, len(trips))
	for _, record := range trips {
		trip := record.Item
		unitID := trip.FleetUnitID
		if unitID == "" {
			for _, unit := range units {
				if unit.Item.TractorPlate == trip.Vehicle.TractorPlate && unit.Item.TrailerPlate == trip.Vehicle.TrailerPlate {
					unitID = unit.Item.ID
					break
				}
			}
		}
		if unitID == "" {
			continue // legacy trips without a catalog unit cannot be managed from this module
		}
		registeredUnit, ok := unitByID[unitID]
		if !ok && trip.Status != api.TripStatusCompleted {
			return api.DispatchAssignmentOverview{}, fmt.Errorf("service: trip %q references missing fleet unit %q", trip.DriverID, unitID)
		}
		unit := model.FleetUnit{
			ID: unitID, TractorPlate: trip.Vehicle.TractorPlate,
			TrailerPlate: trip.Vehicle.TrailerPlate, Model: trip.Vehicle.Model,
		}
		if ok {
			unit.AssignedDriverID = registeredUnit.AssignedDriverID
		}
		if unit.Model == "" && ok {
			unit.Model = registeredUnit.Model
		}
		driver, ok := driverByID[trip.DriverID]
		if !ok {
			return api.DispatchAssignmentOverview{}, fmt.Errorf("service: trip %q has no driver record", trip.DriverID)
		}
		assignments = append(assignments, dispatchAssignmentView(driver, unit, trip))
	}
	return api.DispatchAssignmentOverview{
		Drivers: driverViews, FleetUnits: unitViews, Assignments: assignments,
	}, nil
}

func (s *Service) CreateAdminDispatchAssignment(ctx context.Context, c auth.Claims, raw api.DispatchAssignmentInput) (api.DispatchAssignment, error) {
	if s.users == nil {
		return api.DispatchAssignment{}, errors.New("service: user directory is unavailable")
	}
	in, err := normalizeDispatchAssignment(raw)
	if err != nil {
		return api.DispatchAssignment{}, err
	}
	users, err := s.users.List(ctx, c.CompanyID)
	if err != nil {
		return api.DispatchAssignment{}, err
	}
	var assignedUser auth.ManagedUser
	for _, user := range users {
		if user.ID == in.DriverId && user.CompanyID == c.CompanyID && user.Enabled && user.Role == api.RoleDriver {
			assignedUser = user
			break
		}
	}
	if assignedUser.ID == "" {
		return api.DispatchAssignment{}, fail(ErrNotFound, "enabled driver user")
	}

	var created api.DispatchAssignment
	err = s.retry(ctx, func() error {
		unitRecord, err := s.store.GetFleetUnit(ctx, c.CompanyID, in.FleetUnitId)
		if err != nil {
			return notFound(err, "fleet unit")
		}
		if unitRecord.Item.AssignedDriverID != "" && unitRecord.Item.AssignedDriverID != in.DriverId {
			return fail(ErrBlocked, "fleet unit is assigned to another driver")
		}
		units, err := s.store.ListFleetUnits(ctx, c.CompanyID)
		if err != nil {
			return err
		}
		owners, err := s.fleetUnitOwners(ctx, c.CompanyID, units)
		if err != nil {
			return err
		}
		if owner := owners[in.FleetUnitId]; owner != "" && owner != in.DriverId {
			return fail(ErrBlocked, "fleet unit is in use by another driver")
		}
		orders, err := s.store.ListOrdersByDriver(ctx, c.CompanyID, in.DriverId)
		if err != nil {
			return err
		}
		if hasActive(orders) {
			return fail(ErrBlocked, "driver has an active service order")
		}

		driverRecord, driverErr := s.store.GetDriver(ctx, c.CompanyID, in.DriverId)
		driverVersion := int64(0)
		driver := model.Driver{
			ID: in.DriverId, Name: assignmentDriverName(assignedUser),
			Preoperational: api.PreoperationalStatusPending,
		}
		if driverErr == nil {
			driver, driverVersion = driverRecord.Item, driverRecord.Version
		} else if !errors.Is(driverErr, store.ErrNotFound) {
			return driverErr
		}
		previousDriver := driver
		if profile, err := s.store.GetUser(ctx, c.CompanyID, in.DriverId); err == nil {
			if profile.Item.Role == api.RoleDriver && profile.Item.Phone != "" {
				driver.Phone = profile.Item.Phone
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		driver.Name = assignmentDriverName(assignedUser)
		driver.TractorPlate, driver.TrailerPlate = unitRecord.Item.TractorPlate, unitRecord.Item.TrailerPlate
		destinationName := in.Destination.Name
		driver.Destination = &destinationName
		driver.Preoperational, driver.StoppedTemporarily = api.PreoperationalStatusPending, false

		tripRecord, tripErr := s.store.GetTrip(ctx, c.CompanyID, in.DriverId)
		tripVersion := int64(0)
		oldTrip := model.Trip{}
		if tripErr == nil {
			oldTrip, tripVersion = tripRecord.Item, tripRecord.Version
			if oldTrip.Status == api.TripStatusOnRoute || oldTrip.Status == api.TripStatusArrived {
				return fail(ErrBlocked, "driver has an active trip")
			}
			if oldTrip.FleetUnitID != "" && oldTrip.Status != api.TripStatusCompleted {
				return fail(ErrBlocked, "driver already has an assigned dispatch")
			}
		} else if !errors.Is(tripErr, store.ErrNotFound) {
			return tripErr
		}

		at := s.now()
		numberToken, codeToken := uuid.NewString(), uuid.NewString()
		numberToken = strings.ToUpper(strings.ReplaceAll(numberToken, "-", ""))
		codeToken = strings.ToUpper(strings.ReplaceAll(codeToken, "-", ""))
		originText := in.Origin.Name + ", " + in.Origin.Address
		dispatch := api.DispatchSheet{
			Number: "HD-" + at.Format("20060102") + "-" + numberToken[:8], Origin: originText,
			Destination: in.Destination.Name + ", " + in.Destination.Address, Product: in.Product, IssuedAt: at,
			Signature: api.Signature{SignedBy: reporter(c), SignedAt: at, Code: "WM-" + codeToken[:8]},
		}
		trip := model.Trip{
			DriverID: in.DriverId, FleetUnitID: in.FleetUnitId,
			Vehicle: api.TripVehicle{
				Model: unitRecord.Item.Model, TractorPlate: unitRecord.Item.TractorPlate, TrailerPlate: unitRecord.Item.TrailerPlate,
			},
			Dispatch: dispatch, Origin: in.Origin, Destination: in.Destination,
			Route:      []api.GeoPoint{in.Origin.Point, in.Destination.Point},
			Inspection: api.TripInspection{Status: api.TripInspectionStatusPending}, Status: api.TripStatusIdle,
		}

		w := store.Writes{
			Drivers: []store.Put[model.Driver]{{Item: driver, Version: driverVersion}},
			Trips:   []store.Put[model.Trip]{{Item: trip, Version: tripVersion}},
		}
		oldUnitID := oldTrip.FleetUnitID
		if oldTrip.Status != api.TripStatusCompleted && oldUnitID == "" {
			for _, record := range units {
				matchesTrip := record.Item.TractorPlate == oldTrip.Vehicle.TractorPlate && record.Item.TrailerPlate == oldTrip.Vehicle.TrailerPlate
				matchesDriver := record.Item.TractorPlate == previousDriver.TractorPlate && record.Item.TrailerPlate == previousDriver.TrailerPlate
				if (matchesTrip || matchesDriver) && owners[record.Item.ID] == in.DriverId {
					oldUnitID = record.Item.ID
					break
				}
			}
		}
		if oldUnitID != "" && oldUnitID != in.FleetUnitId && oldTrip.Status != api.TripStatusCompleted {
			oldUnit, err := s.store.GetFleetUnit(ctx, c.CompanyID, oldUnitID)
			if err != nil {
				return notFound(err, "previous fleet unit")
			}
			if oldUnit.Item.AssignedDriverID != "" && oldUnit.Item.AssignedDriverID != in.DriverId {
				return fail(ErrBlocked, "previous fleet unit is reserved for another driver")
			}
			previous := oldUnit.Item
			released := previous
			released.AssignedDriverID = ""
			w.FleetUnits = append(w.FleetUnits, store.FleetUnitMutation{
				Item: released, Version: oldUnit.Version, Previous: &previous,
			})
		}
		previousUnit := unitRecord.Item
		reservedUnit := previousUnit
		reservedUnit.AssignedDriverID = in.DriverId
		w.FleetUnits = append(w.FleetUnits, store.FleetUnitMutation{
			Item: reservedUnit, Version: unitRecord.Version, Previous: &previousUnit,
		})
		if err := s.store.Commit(ctx, c.CompanyID, w); err != nil {
			return err
		}
		created = dispatchAssignmentView(driver, reservedUnit, trip)
		return nil
	})
	if err != nil {
		return api.DispatchAssignment{}, err
	}
	return created, nil
}
