// Package memstore is the in-memory adapter of store.Store. It is used by the tests and by the local
// server; it is not linked into the Lambda binary.
package memstore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

type versioned struct {
	v    int64
	data []byte // JSON, so callers never share memory with the store
}

type company struct {
	vehicles   map[string]versioned // kind/plate
	fleetUnits map[string]versioned
	unitPlates map[string]string // normalized plate -> fleet unit id
	drivers    map[string]versioned
	users      map[string]versioned
	trips      map[string]versioned
	orders     map[string]versioned // order id
	seq        versioned
	positions  map[string]model.Position
	violations map[string][]api.SpeedViolation
	telemetry  map[string][]api.TelemetrySample
}

type Store struct {
	mu        sync.Mutex
	companies map[string]*company
}

var _ store.Store = (*Store)(nil)

func New() *Store { return &Store{companies: map[string]*company{}} }

func (s *Store) co(id string) (*company, error) {
	if !store.ValidCompany(id) {
		return nil, fmt.Errorf("%w: company id", store.ErrInvalid)
	}
	c := s.companies[id]
	if c == nil {
		c = &company{
			vehicles: map[string]versioned{}, fleetUnits: map[string]versioned{}, unitPlates: map[string]string{},
			drivers: map[string]versioned{}, users: map[string]versioned{}, trips: map[string]versioned{},
			orders: map[string]versioned{}, positions: map[string]model.Position{},
			violations: map[string][]api.SpeedViolation{}, telemetry: map[string][]api.TelemetrySample{},
		}
		s.companies[id] = c
	}
	return c, nil
}

func enc(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // the stored types are plain data; this cannot happen
	}
	return b
}

func dec[T any](b []byte) T {
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		panic(err)
	}
	return v
}

func get[T any](m map[string]versioned, key string) (store.Versioned[T], error) {
	e, ok := m[key]
	if !ok {
		return store.Versioned[T]{}, store.ErrNotFound
	}
	return store.Versioned[T]{Item: dec[T](e.data), Version: e.v}, nil
}

func (s *Store) GetFleet(_ context.Context, companyID string) (store.Fleet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return store.Fleet{}, err
	}

	f := store.Fleet{Positions: map[string]model.Position{}}
	seenVehicles := map[string]bool{}
	for _, e := range c.vehicles {
		v := dec[model.Vehicle](e.data)
		f.Vehicles = append(f.Vehicles, v)
		seenVehicles[string(v.Kind)+"/"+v.Plate] = true
	}
	for _, e := range c.fleetUnits {
		unit := dec[model.FleetUnit](e.data)
		for _, v := range []model.Vehicle{{Kind: model.Tractor, Plate: unit.TractorPlate}, {Kind: model.Trailer, Plate: unit.TrailerPlate}} {
			key := string(v.Kind) + "/" + v.Plate
			if !seenVehicles[key] {
				f.Vehicles = append(f.Vehicles, v)
				seenVehicles[key] = true
			}
		}
	}
	for _, e := range c.drivers {
		f.Drivers = append(f.Drivers, dec[model.Driver](e.data))
	}
	for _, e := range c.users {
		f.Users = append(f.Users, dec[model.UserProfile](e.data))
	}
	for _, e := range c.orders {
		f.Orders = append(f.Orders, dec[api.ServiceOrder](e.data))
	}
	for id, p := range c.positions {
		f.Positions[id] = p
	}
	sort.Slice(f.Vehicles, func(i, j int) bool {
		a, b := f.Vehicles[i], f.Vehicles[j]
		return a.Kind < b.Kind || a.Kind == b.Kind && a.Plate < b.Plate
	})
	sort.Slice(f.Drivers, func(i, j int) bool { return f.Drivers[i].ID < f.Drivers[j].ID })
	sort.Slice(f.Users, func(i, j int) bool { return f.Users[i].ID < f.Users[j].ID })
	sortOrders(f.Orders)
	return f, nil
}

func (s *Store) ListFleetUnits(_ context.Context, companyID string) ([]store.Versioned[model.FleetUnit], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return nil, err
	}
	units := make([]store.Versioned[model.FleetUnit], 0, len(c.fleetUnits))
	for _, entry := range c.fleetUnits {
		units = append(units, store.Versioned[model.FleetUnit]{Item: dec[model.FleetUnit](entry.data), Version: entry.v})
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Item.TractorPlate < units[j].Item.TractorPlate })
	return units, nil
}

func (s *Store) GetFleetUnit(_ context.Context, companyID, id string) (store.Versioned[model.FleetUnit], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil || !store.ValidID(id) {
		return store.Versioned[model.FleetUnit]{}, orNotFound(err)
	}
	return get[model.FleetUnit](c.fleetUnits, id)
}

func (s *Store) ListUserProfiles(_ context.Context, companyID string) ([]model.UserProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return nil, err
	}
	profiles := make([]model.UserProfile, 0, len(c.users))
	for _, entry := range c.users {
		profiles = append(profiles, dec[model.UserProfile](entry.data))
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].ID < profiles[j].ID })
	return profiles, nil
}

func sortOrders(o []api.ServiceOrder) {
	sort.Slice(o, func(i, j int) bool {
		a, _ := store.OrderNumber(o[i].Id)
		b, _ := store.OrderNumber(o[j].Id)
		return a < b
	})
}

func (s *Store) GetDriver(_ context.Context, companyID, id string) (store.Versioned[model.Driver], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil || !store.ValidID(id) {
		return store.Versioned[model.Driver]{}, orNotFound(err)
	}
	return get[model.Driver](c.drivers, id)
}

func (s *Store) GetUser(_ context.Context, companyID, id string) (store.Versioned[model.UserProfile], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil || !store.ValidID(id) {
		return store.Versioned[model.UserProfile]{}, orNotFound(err)
	}
	return get[model.UserProfile](c.users, id)
}

func (s *Store) GetTrip(_ context.Context, companyID, id string) (store.Versioned[model.Trip], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil || !store.ValidID(id) {
		return store.Versioned[model.Trip]{}, orNotFound(err)
	}
	return get[model.Trip](c.trips, id)
}

func (s *Store) ListTrips(_ context.Context, companyID string) ([]store.TripRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return nil, err
	}
	trips := make([]store.TripRecord, 0, len(c.trips))
	for _, entry := range c.trips {
		trips = append(trips, store.TripRecord{Item: dec[model.Trip](entry.data), Version: entry.v})
	}
	sort.Slice(trips, func(i, j int) bool { return trips[i].Item.DriverID < trips[j].Item.DriverID })
	return trips, nil
}

func (s *Store) GetOrder(_ context.Context, companyID, id string) (store.Versioned[api.ServiceOrder], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if _, ok := store.OrderNumber(id); err != nil || !ok {
		return store.Versioned[api.ServiceOrder]{}, orNotFound(err)
	}
	return get[api.ServiceOrder](c.orders, id)
}

// orNotFound turns "bad id" into not found, but still reports a bad company.
func orNotFound(err error) error {
	if err != nil {
		return err
	}
	return store.ErrNotFound
}

func (s *Store) ListOrdersByDriver(_ context.Context, companyID, id string) ([]api.ServiceOrder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return nil, err
	}
	out := []api.ServiceOrder{}
	if !store.ValidID(id) {
		return out, nil
	}
	for _, e := range c.orders {
		if o := dec[api.ServiceOrder](e.data); o.DriverId == id {
			out = append(out, o)
		}
	}
	sortOrders(out)
	return out, nil
}

func (s *Store) GetPosition(_ context.Context, companyID, id string) (model.Position, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return model.Position{}, err
	}
	p, ok := c.positions[id]
	if !ok {
		return model.Position{}, store.ErrNotFound
	}
	return p, nil
}

func (s *Store) GetOrderSeq(_ context.Context, companyID string) (store.Versioned[int], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return store.Versioned[int]{}, err
	}
	if c.seq.v == 0 {
		return store.Versioned[int]{}, nil
	}
	return store.Versioned[int]{Item: dec[int](c.seq.data), Version: c.seq.v}, nil
}

// check verifies the version rule of one write against what is stored.
func check(cur versioned, exists bool, want int64) error {
	switch {
	case want == store.AnyVersion:
		return nil
	case want == 0 && exists, want > 0 && (!exists || cur.v != want):
		return store.ErrConflict
	}
	return nil
}

func (s *Store) Commit(_ context.Context, companyID string, w store.Writes) error {
	if err := w.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return err
	}

	type apply func()
	var todo []apply
	stage := func(m map[string]versioned, key string, item any, want int64) error {
		cur, exists := m[key]
		if err := check(cur, exists, want); err != nil {
			return err
		}
		next := cur.v + 1
		data := enc(item)
		todo = append(todo, func() { m[key] = versioned{v: next, data: data} })
		return nil
	}
	stageDelete := func(m map[string]versioned, key string, want int64) error {
		cur, exists := m[key]
		if err := check(cur, exists, want); err != nil {
			return err
		}
		todo = append(todo, func() { delete(m, key) })
		return nil
	}
	for _, p := range w.Vehicles {
		if err := stage(c.vehicles, string(p.Item.Kind)+"/"+p.Item.Plate, p.Item, p.Version); err != nil {
			return err
		}
	}
	for _, p := range w.Drivers {
		if err := stage(c.drivers, p.Item.ID, p.Item, p.Version); err != nil {
			return err
		}
	}
	for _, p := range w.Users {
		if err := stage(c.users, p.Item.ID, p.Item, p.Version); err != nil {
			return err
		}
	}
	for _, p := range w.Trips {
		if err := stage(c.trips, p.Item.DriverID, p.Item, p.Version); err != nil {
			return err
		}
	}
	for _, p := range w.Orders {
		if err := stage(c.orders, p.Item.Id, p.Item, p.Version); err != nil {
			return err
		}
	}
	for _, d := range w.Deletes {
		var items map[string]versioned
		switch d.Kind {
		case store.DeleteUser:
			items = c.users
		case store.DeleteDriver:
			items = c.drivers
		}
		if err := stageDelete(items, d.ID, d.Version); err != nil {
			return err
		}
	}
	for _, m := range w.FleetUnits {
		cur, exists := c.fleetUnits[m.Item.ID]
		if err := check(cur, exists, m.Version); err != nil {
			return err
		}
		var previous model.FleetUnit
		if exists {
			previous = dec[model.FleetUnit](cur.data)
		}
		if m.Previous != nil && (!exists || previous != *m.Previous) {
			return store.ErrConflict
		}
		if m.Delete && (!exists || c.unitPlates[previous.TractorPlate] != m.Item.ID || c.unitPlates[previous.TrailerPlate] != m.Item.ID) {
			return store.ErrConflict
		}
		if !m.Delete {
			for _, plate := range []string{m.Item.TractorPlate, m.Item.TrailerPlate} {
				if owner, ok := c.unitPlates[plate]; ok && owner != m.Item.ID {
					return store.ErrConflict
				}
			}
		}
		next, data := cur.v+1, enc(m.Item)
		todo = append(todo, func() {
			if exists {
				delete(c.unitPlates, previous.TractorPlate)
				delete(c.unitPlates, previous.TrailerPlate)
			}
			if m.Delete {
				delete(c.fleetUnits, m.Item.ID)
				return
			}
			c.fleetUnits[m.Item.ID] = versioned{v: next, data: data}
			c.unitPlates[m.Item.TractorPlate] = m.Item.ID
			c.unitPlates[m.Item.TrailerPlate] = m.Item.ID
		})
	}
	if p := w.OrderSeq; p != nil {
		if err := check(c.seq, c.seq.v != 0, p.Version); err != nil {
			return err
		}
		next, data := c.seq.v+1, enc(p.Item)
		todo = append(todo, func() { c.seq = versioned{v: next, data: data} })
	}
	for _, f := range todo { // nothing above failed: apply everything
		f()
	}
	return nil
}

func (s *Store) SetPosition(_ context.Context, companyID, id string, p model.Position) error {
	if !store.ValidID(id) {
		return fmt.Errorf("%w: driver id", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return err
	}
	if cur, ok := c.positions[id]; ok && cur.At.After(p.At) {
		return nil
	}
	c.positions[id] = p
	return nil
}

func (s *Store) AppendViolation(_ context.Context, companyID, id string, v api.SpeedViolation) error {
	if !store.ValidID(id) {
		return fmt.Errorf("%w: driver id", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return err
	}
	c.violations[id] = append(c.violations[id], v)
	return nil
}

func (s *Store) AppendTelemetry(_ context.Context, companyID, id string, samples []api.TelemetrySample) error {
	if !store.ValidID(id) {
		return fmt.Errorf("%w: driver id", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return err
	}
	c.telemetry[id] = append(c.telemetry[id], samples...)
	return nil
}

func (s *Store) ListViolations(_ context.Context, companyID, id string, limit int) ([]api.SpeedViolation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return nil, err
	}
	all := append([]api.SpeedViolation(nil), c.violations[id]...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].At.After(all[j].At) })
	return truncate(all, limit), nil
}

func (s *Store) ListTelemetry(_ context.Context, companyID, id string, limit int) ([]api.TelemetrySample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.co(companyID)
	if err != nil {
		return nil, err
	}
	all := append([]api.TelemetrySample(nil), c.telemetry[id]...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].At.After(all[j].At) })
	return truncate(all, limit), nil
}

func truncate[T any](s []T, limit int) []T {
	if limit > 0 && len(s) > limit {
		return s[:limit]
	}
	return s
}
