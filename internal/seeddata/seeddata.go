// Package seeddata loads a fleet into a store: the demo fleet (the same data as the front-end mocks)
// for local development, or legacy/initial data from a JSON file. Admin screens can create driver
// accounts, register fleet units and issue dispatch trips; seeding remains useful for initial state.
package seeddata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

// Fleet is the content of one company. Ids of drivers must be the ids of their users (for Cognito,
// the `sub` of the user), because the driver endpoints use the id of the token as the driver id.
type Fleet struct {
	Vehicles []model.Vehicle    `json:"vehicles"`
	Drivers  []model.Driver     `json:"drivers"`
	Trips    []model.Trip       `json:"trips"`
	Orders   []api.ServiceOrder `json:"orders"`
	// Positions is the starting position of each driver, by driver id.
	Positions map[string]api.GeoPoint `json:"positions"`
}

// Load reads a fleet from a JSON file and checks it.
func Load(path string) (Fleet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Fleet{}, err
	}
	var f Fleet
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a typo in a field name must not silently drop data
	if err := dec.Decode(&f); err != nil {
		return Fleet{}, fmt.Errorf("%s: %w", path, err)
	}
	return f, f.Validate()
}

// Validate checks the references between the parts, so a bad file fails before writing anything.
func (f Fleet) Validate() error {
	drivers := map[string]bool{}
	for _, d := range f.Drivers {
		if !store.ValidID(d.ID) {
			return fmt.Errorf("driver id %q is not valid", d.ID)
		}
		if drivers[d.ID] {
			return fmt.Errorf("driver %q appears twice", d.ID)
		}
		drivers[d.ID] = true
	}
	trips := map[string]bool{}
	for _, t := range f.Trips {
		if !drivers[t.DriverID] {
			return fmt.Errorf("a trip refers to the unknown driver %q", t.DriverID)
		}
		if trips[t.DriverID] {
			return fmt.Errorf("driver %q has two trips", t.DriverID)
		}
		trips[t.DriverID] = true
	}
	orders := map[string]bool{}
	for _, o := range f.Orders {
		if _, ok := store.OrderNumber(o.Id); !ok {
			return fmt.Errorf("order id %q is not OS-<n>", o.Id)
		}
		if !drivers[o.DriverId] {
			return fmt.Errorf("order %s refers to the unknown driver %q", o.Id, o.DriverId)
		}
		if orders[o.Id] {
			return fmt.Errorf("order %s appears twice", o.Id)
		}
		orders[o.Id] = true
	}
	for id := range f.Positions {
		if !drivers[id] {
			return fmt.Errorf("a position refers to the unknown driver %q", id)
		}
	}
	return nil
}

// Apply writes the fleet. It overwrites items with the same id (run it again to reset the demo) and
// moves the order sequence up to the highest order number, never down. Do not run it against a
// company that is being used: it would overwrite what people did.
func Apply(ctx context.Context, s store.Store, companyID string, f Fleet) error {
	if err := f.Validate(); err != nil {
		return err
	}
	var w store.Writes
	count := 0
	flush := func() error {
		if count == 0 {
			return nil
		}
		err := s.Commit(ctx, companyID, w)
		w, count = store.Writes{}, 0
		return err
	}
	add := func(put func()) error {
		put()
		if count++; count >= 90 {
			return flush()
		}
		return nil
	}
	for _, v := range f.Vehicles {
		if err := add(func() { w.Vehicles = append(w.Vehicles, store.Put[model.Vehicle]{Item: v, Version: store.AnyVersion}) }); err != nil {
			return err
		}
	}
	for _, d := range f.Drivers {
		if err := add(func() { w.Drivers = append(w.Drivers, store.Put[model.Driver]{Item: d, Version: store.AnyVersion}) }); err != nil {
			return err
		}
	}
	for _, t := range f.Trips {
		if err := add(func() { w.Trips = append(w.Trips, store.Put[model.Trip]{Item: t, Version: store.AnyVersion}) }); err != nil {
			return err
		}
	}
	for _, o := range f.Orders {
		if err := add(func() { w.Orders = append(w.Orders, store.Put[api.ServiceOrder]{Item: o, Version: store.AnyVersion}) }); err != nil {
			return err
		}
	}
	if err := flush(); err != nil {
		return err
	}

	highest := 0
	for _, o := range f.Orders {
		if n, _ := store.OrderNumber(o.Id); n > highest {
			highest = n
		}
	}
	if highest > 0 {
		seq, err := s.GetOrderSeq(ctx, companyID)
		if err != nil {
			return err
		}
		if highest > seq.Item {
			err = s.Commit(ctx, companyID, store.Writes{OrderSeq: &store.Put[int]{Item: highest, Version: seq.Version}})
			if err != nil {
				return err
			}
		}
	}
	now := time.Now().UTC()
	for id, p := range f.Positions {
		if err := s.SetPosition(ctx, companyID, id, model.Position{Point: p, At: now}); err != nil {
			return err
		}
	}
	return nil
}
