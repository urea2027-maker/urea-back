package service

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

func normalizeFleetUnit(in api.SaveFleetUnit) (api.SaveFleetUnit, error) {
	in.TractorPlate = strings.ToUpper(strings.TrimSpace(in.TractorPlate))
	in.TrailerPlate = strings.ToUpper(strings.TrimSpace(in.TrailerPlate))
	in.Model = strings.TrimSpace(in.Model)
	if !storePlateValid(in.TractorPlate) || !storePlateValid(in.TrailerPlate) {
		return in, fail(ErrInvalid, "plates must contain 1 to 16 letters, digits or hyphens")
	}
	if in.TractorPlate == in.TrailerPlate {
		return in, fail(ErrInvalid, "tractor and trailer plates must differ")
	}
	if in.Model == "" || utf8.RuneCountInString(in.Model) > 100 {
		return in, fail(ErrInvalid, "model is required and must not exceed 100 characters")
	}
	return in, nil
}

func storePlateValid(plate string) bool {
	if len(plate) < 1 || len(plate) > 16 {
		return false
	}
	for _, r := range plate {
		if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-') {
			return false
		}
	}
	return true
}

func fleetUnitView(unit model.FleetUnit) api.FleetUnit {
	view := api.FleetUnit{Id: unit.ID, TractorPlate: unit.TractorPlate, TrailerPlate: unit.TrailerPlate, Model: unit.Model}
	if unit.AssignedDriverID != "" {
		view.AssignedDriverId = &unit.AssignedDriverID
	}
	return view
}

func (s *Service) ListAdminFleetUnits(ctx context.Context, c auth.Claims) (api.FleetUnitList, error) {
	units, err := s.store.ListFleetUnits(ctx, c.CompanyID)
	if err != nil {
		return api.FleetUnitList{}, err
	}
	owners, err := s.fleetUnitOwners(ctx, c.CompanyID, units)
	if err != nil {
		return api.FleetUnitList{}, err
	}
	out := api.FleetUnitList{Units: make([]api.FleetUnit, 0, len(units))}
	for _, unit := range units {
		item := unit.Item
		if item.AssignedDriverID == "" {
			item.AssignedDriverID = owners[item.ID]
		}
		out.Units = append(out.Units, fleetUnitView(item))
	}
	return out, nil
}

func (s *Service) checkFleetPlates(ctx context.Context, companyID, exceptID string, tractor, trailer string) error {
	units, err := s.store.ListFleetUnits(ctx, companyID)
	if err != nil {
		return err
	}
	for _, unit := range units {
		if unit.Item.ID == exceptID {
			continue
		}
		if unit.Item.TractorPlate == tractor || unit.Item.TrailerPlate == tractor ||
			unit.Item.TractorPlate == trailer || unit.Item.TrailerPlate == trailer {
			return fail(ErrBlocked, "a plate is already registered")
		}
	}
	return nil
}

func (s *Service) CreateAdminFleetUnit(ctx context.Context, c auth.Claims, raw api.SaveFleetUnit) (api.FleetUnit, error) {
	in, err := normalizeFleetUnit(raw)
	if err != nil {
		return api.FleetUnit{}, err
	}
	unit := model.FleetUnit{ID: uuid.NewString(), TractorPlate: in.TractorPlate, TrailerPlate: in.TrailerPlate, Model: in.Model}
	err = s.retry(ctx, func() error {
		if err := s.checkFleetPlates(ctx, c.CompanyID, unit.ID, unit.TractorPlate, unit.TrailerPlate); err != nil {
			return err
		}
		return s.store.Commit(ctx, c.CompanyID, store.Writes{FleetUnits: []store.FleetUnitMutation{{Item: unit}}})
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return api.FleetUnit{}, fail(ErrBlocked, "a plate is already registered")
		}
		return api.FleetUnit{}, err
	}
	return fleetUnitView(unit), nil
}

func (s *Service) UpdateAdminFleetUnit(ctx context.Context, c auth.Claims, id string, raw api.SaveFleetUnit) (api.FleetUnit, error) {
	if !store.ValidID(id) {
		return api.FleetUnit{}, fail(ErrNotFound, "fleet unit")
	}
	in, err := normalizeFleetUnit(raw)
	if err != nil {
		return api.FleetUnit{}, err
	}
	var updated model.FleetUnit
	err = s.retry(ctx, func() error {
		current, err := s.store.GetFleetUnit(ctx, c.CompanyID, id)
		if err != nil {
			return notFound(err, "fleet unit")
		}
		unitRecords, err := s.store.ListFleetUnits(ctx, c.CompanyID)
		if err != nil {
			return err
		}
		owners, err := s.fleetUnitOwners(ctx, c.CompanyID, unitRecords)
		if err != nil {
			return err
		}
		if current.Item.AssignedDriverID != "" || owners[id] != "" {
			return fail(ErrBlocked, "fleet unit is assigned to a driver")
		}
		if err := s.checkFleetPlates(ctx, c.CompanyID, id, in.TractorPlate, in.TrailerPlate); err != nil {
			return err
		}
		next := model.FleetUnit{ID: id, TractorPlate: in.TractorPlate, TrailerPlate: in.TrailerPlate, Model: in.Model}
		previous := current.Item
		if err := s.store.Commit(ctx, c.CompanyID, store.Writes{FleetUnits: []store.FleetUnitMutation{{
			Item: next, Version: current.Version, Previous: &previous,
		}}}); err != nil {
			return err
		}
		updated = next
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return api.FleetUnit{}, fail(ErrBlocked, "a plate is already registered")
		}
		return api.FleetUnit{}, err
	}
	return fleetUnitView(updated), nil
}

func (s *Service) DeleteAdminFleetUnit(ctx context.Context, c auth.Claims, id string) error {
	if !store.ValidID(id) {
		return fail(ErrNotFound, "fleet unit")
	}
	return s.retry(ctx, func() error {
		current, err := s.store.GetFleetUnit(ctx, c.CompanyID, id)
		if err != nil {
			return notFound(err, "fleet unit")
		}
		unitRecords, err := s.store.ListFleetUnits(ctx, c.CompanyID)
		if err != nil {
			return err
		}
		owners, err := s.fleetUnitOwners(ctx, c.CompanyID, unitRecords)
		if err != nil {
			return err
		}
		if current.Item.AssignedDriverID != "" || owners[id] != "" {
			return fail(ErrBlocked, "fleet unit is assigned to a driver")
		}
		return s.store.Commit(ctx, c.CompanyID, store.Writes{FleetUnits: []store.FleetUnitMutation{{
			Item: current.Item, Version: current.Version, Delete: true,
		}}})
	})
}
