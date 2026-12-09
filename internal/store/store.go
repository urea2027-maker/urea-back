// Package store defines what the service needs from a database. Today there are two adapters, an
// in-memory one (tests and local development) and DynamoDB (production). A PostgreSQL adapter can be
// added later without touching the service: it only has to pass the suite in storetest.
//
// Rules every adapter must follow:
//   - Every method is scoped to one company. A company never sees the data of another.
//   - Reads are strongly consistent.
//   - Writes go through Commit: all of them or none, each checked against the version that was read
//     (optimistic concurrency). A failed check returns ErrConflict and the caller retries.
package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/model"
)

var (
	// ErrNotFound: the item does not exist for this company.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict: an item changed since it was read (or already exists, for a create). Retry.
	ErrConflict = errors.New("store: version conflict")
	// ErrInvalid: the request itself is wrong (bad id, duplicated item, too many items).
	ErrInvalid = errors.New("store: invalid request")
)

// AnyVersion in Put.Version overwrites without checking (seeding and imports only).
const AnyVersion int64 = -1

// MaxWrites is the most items one Commit may carry (the DynamoDB transaction limit).
const MaxWrites = 100

// Versioned is an item with the version it had when it was read (1 for the first write).
type Versioned[T any] struct {
	Item    T
	Version int64
}

// Put is one write. Version is the version that was read: 0 creates (fails if it exists), N
// requires the stored version to be N, AnyVersion overwrites. The store bumps the version.
type Put[T any] struct {
	Item    T
	Version int64
}

type DeleteKind string

const (
	DeleteDriver DeleteKind = "driver"
	DeleteUser   DeleteKind = "user"
)

type Delete struct {
	Kind    DeleteKind
	ID      string
	Version int64
}

// FleetUnitMutation stores, updates or deletes a unit and its plate reservations atomically.
type FleetUnitMutation struct {
	Item     model.FleetUnit
	Version  int64
	Previous *model.FleetUnit
	Delete   bool
}

// Writes is what one Commit applies atomically.
type Writes struct {
	Vehicles   []Put[model.Vehicle]
	FleetUnits []FleetUnitMutation
	Drivers    []Put[model.Driver]
	Users      []Put[model.UserProfile]
	Trips      []Put[model.Trip]
	Orders     []Put[api.ServiceOrder]
	Deletes    []Delete
	// OrderSeq is the last order number handed out; it moves in the same Commit as the new order.
	OrderSeq *Put[int]
}

// Fleet is everything the fleet snapshot needs, in one consistent read.
type Fleet struct {
	Vehicles  []model.Vehicle
	Drivers   []model.Driver
	Users     []model.UserProfile
	Orders    []api.ServiceOrder
	Positions map[string]model.Position // by driver id
}

type TripRecord struct {
	Item    model.Trip
	Version int64
}

type Store interface {
	GetFleet(ctx context.Context, companyID string) (Fleet, error)
	ListFleetUnits(ctx context.Context, companyID string) ([]Versioned[model.FleetUnit], error)
	GetFleetUnit(ctx context.Context, companyID, unitID string) (Versioned[model.FleetUnit], error)
	ListTrips(ctx context.Context, companyID string) ([]TripRecord, error)
	ListUserProfiles(ctx context.Context, companyID string) ([]model.UserProfile, error)
	GetDriver(ctx context.Context, companyID, driverID string) (Versioned[model.Driver], error)
	GetUser(ctx context.Context, companyID, userID string) (Versioned[model.UserProfile], error)
	GetTrip(ctx context.Context, companyID, driverID string) (Versioned[model.Trip], error)
	GetOrder(ctx context.Context, companyID, orderID string) (Versioned[api.ServiceOrder], error)
	// ListOrdersByDriver returns every order of the driver, oldest first.
	ListOrdersByDriver(ctx context.Context, companyID, driverID string) ([]api.ServiceOrder, error)
	// GetPosition returns ErrNotFound when the driver never reported a position.
	GetPosition(ctx context.Context, companyID, driverID string) (model.Position, error)
	// GetOrderSeq returns the last order number; version 0 and item 0 when none was issued yet.
	GetOrderSeq(ctx context.Context, companyID string) (Versioned[int], error)

	Commit(ctx context.Context, companyID string, w Writes) error

	// SetPosition keeps the newest position only; an older sample is ignored without error.
	SetPosition(ctx context.Context, companyID, driverID string, p model.Position) error
	AppendViolation(ctx context.Context, companyID, driverID string, v api.SpeedViolation) error
	// AppendTelemetry stores the samples; they expire on their own (see the adapter).
	AppendTelemetry(ctx context.Context, companyID, driverID string, samples []api.TelemetrySample) error
	// ListViolations and ListTelemetry return the newest first, at most limit items.
	ListViolations(ctx context.Context, companyID, driverID string, limit int) ([]api.SpeedViolation, error)
	ListTelemetry(ctx context.Context, companyID, driverID string, limit int) ([]api.TelemetrySample, error)
}

var (
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	companyPattern = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	platePattern   = regexp.MustCompile(`^[A-Za-z0-9-]{1,16}$`)
)

// ValidID reports whether id is safe to use inside a key (no separators, bounded length).
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ValidCompany reports whether the company slug is safe to use inside a key.
func ValidCompany(id string) bool { return companyPattern.MatchString(id) }

// OrderID formats an order number: 12 -> "OS-12".
func OrderID(n int) string { return "OS-" + strconv.Itoa(n) }

// OrderNumber parses "OS-12". It rejects anything that is not exactly that form.
func OrderNumber(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, "OS-")
	if !ok || rest == "" || len(rest) > 9 {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n <= 0 || strconv.Itoa(n) != rest {
		return 0, false
	}
	return n, true
}

func validPhone(phone string) bool {
	if len(phone) < 8 || len(phone) > 15 {
		return false
	}
	for _, r := range phone {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Validate checks what every adapter must reject before touching the database: unsafe ids, the same
// item twice, an empty or oversized batch, and an order whose id is not OS-<n>.
func (w Writes) Validate() error {
	seen := map[string]bool{}
	fleetPlates := map[string]string{}
	add := func(kind, id string) error {
		k := kind + "/" + id
		if seen[k] {
			return fmt.Errorf("%w: %s written twice", ErrInvalid, k)
		}
		seen[k] = true
		return nil
	}
	count := 0
	for _, p := range w.Vehicles {
		if p.Item.Kind != model.Tractor && p.Item.Kind != model.Trailer || !platePattern.MatchString(p.Item.Plate) {
			return fmt.Errorf("%w: vehicle %q/%q", ErrInvalid, p.Item.Kind, p.Item.Plate)
		}
		if err := add("vehicle:"+string(p.Item.Kind), p.Item.Plate); err != nil {
			return err
		}
		count++
	}
	for _, m := range w.FleetUnits {
		if !ValidID(m.Item.ID) || !platePattern.MatchString(m.Item.TractorPlate) ||
			!platePattern.MatchString(m.Item.TrailerPlate) || m.Item.TractorPlate == m.Item.TrailerPlate ||
			strings.TrimSpace(m.Item.Model) == "" || len([]rune(m.Item.Model)) > 100 ||
			(m.Item.AssignedDriverID != "" && !ValidID(m.Item.AssignedDriverID)) {
			return fmt.Errorf("%w: fleet unit", ErrInvalid)
		}
		if err := add("fleet-unit", m.Item.ID); err != nil {
			return err
		}
		for _, plate := range []string{m.Item.TractorPlate, m.Item.TrailerPlate} {
			if owner, exists := fleetPlates[plate]; exists && owner != m.Item.ID {
				return fmt.Errorf("%w: duplicate fleet unit plate", ErrInvalid)
			}
			fleetPlates[plate] = m.Item.ID
		}
		if m.Delete {
			if m.Version < 1 || m.Previous != nil {
				return fmt.Errorf("%w: fleet unit delete", ErrInvalid)
			}
			if m.Item.AssignedDriverID != "" {
				return fmt.Errorf("%w: assigned fleet unit cannot be deleted", ErrInvalid)
			}
		} else if m.Version == 0 {
			if m.Previous != nil {
				return fmt.Errorf("%w: fleet unit create", ErrInvalid)
			}
		} else if m.Version < 1 || m.Previous == nil || m.Previous.ID != m.Item.ID {
			return fmt.Errorf("%w: fleet unit update", ErrInvalid)
		}
		if m.Previous != nil {
			previous := m.Previous
			if previous.AssignedDriverID != "" && (m.Delete || previous.TractorPlate != m.Item.TractorPlate ||
				previous.TrailerPlate != m.Item.TrailerPlate || previous.Model != m.Item.Model ||
				(m.Item.AssignedDriverID != "" && m.Item.AssignedDriverID != previous.AssignedDriverID)) {
				return fmt.Errorf("%w: assigned fleet unit cannot be edited or reassigned", ErrInvalid)
			}
		}
		unitWrites := 1 // the fleet unit record
		if m.Delete || m.Previous == nil {
			unitWrites += 2 // delete or create both plate reservations
		} else {
			previousPlates := map[string]bool{m.Previous.TractorPlate: true, m.Previous.TrailerPlate: true}
			nextPlates := map[string]bool{m.Item.TractorPlate: true, m.Item.TrailerPlate: true}
			for plate := range previousPlates {
				if !nextPlates[plate] {
					unitWrites++
				}
			}
			for plate := range nextPlates {
				if !previousPlates[plate] {
					unitWrites++
				}
			}
		}
		count += unitWrites
	}
	for _, p := range w.Drivers {
		if !ValidID(p.Item.ID) {
			return fmt.Errorf("%w: driver id", ErrInvalid)
		}
		if err := add("driver", p.Item.ID); err != nil {
			return err
		}
		count++
	}
	for _, p := range w.Users {
		if !ValidID(p.Item.ID) || !validPhone(p.Item.Phone) ||
			(p.Item.Role != api.RoleAdmin && p.Item.Role != api.RoleDriver && p.Item.Role != api.RoleMaintenance) {
			return fmt.Errorf("%w: user profile", ErrInvalid)
		}
		if err := add("user", p.Item.ID); err != nil {
			return err
		}
		count++
	}
	for _, p := range w.Trips {
		if !ValidID(p.Item.DriverID) {
			return fmt.Errorf("%w: trip driver id", ErrInvalid)
		}
		if err := add("trip", p.Item.DriverID); err != nil {
			return err
		}
		count++
	}
	for _, p := range w.Orders {
		if _, ok := OrderNumber(p.Item.Id); !ok || !ValidID(p.Item.DriverId) {
			return fmt.Errorf("%w: order %q", ErrInvalid, p.Item.Id)
		}
		if err := add("order", p.Item.Id); err != nil {
			return err
		}
		count++
	}
	for _, d := range w.Deletes {
		if !ValidID(d.ID) || d.Version < 1 || (d.Kind != DeleteDriver && d.Kind != DeleteUser) {
			return fmt.Errorf("%w: delete %q/%q", ErrInvalid, d.Kind, d.ID)
		}
		if err := add(string(d.Kind), d.ID); err != nil {
			return err
		}
		count++
	}
	if w.OrderSeq != nil {
		if w.OrderSeq.Item < 0 {
			return fmt.Errorf("%w: order sequence", ErrInvalid)
		}
		count++
	}
	if count == 0 || count > MaxWrites {
		return fmt.Errorf("%w: %d items in one commit", ErrInvalid, count)
	}
	return nil
}
