// Package model holds the stored shape of the entities whose stored form differs from the API view.
// Everything else (orders, vehicles of a trip, violations...) is stored with its api type.
package model

import (
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
)

// Driver is the stored part of api.Driver. The position is not here: it changes every few seconds
// and lives apart (see Position) so that GPS samples never conflict with business operations.
type Driver struct {
	ID                 string                   `json:"id"`
	Name               string                   `json:"name"`
	Phone              string                   `json:"phone"`
	TractorPlate       string                   `json:"tractorPlate"`
	TrailerPlate       string                   `json:"trailerPlate"`
	Destination        *string                  `json:"destination"`
	Preoperational     api.PreoperationalStatus `json:"preoperational"`
	StoppedTemporarily bool                     `json:"stoppedTemporarily"`
}

// UserProfile is the company-directory record keyed by the Cognito subject. Its phone is the
// WhatsApp contact number and remains in DynamoDB, never in the public frontend bundle.
type UserProfile struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	FirstName   string    `json:"firstName,omitempty"`
	LastName    string    `json:"lastName,omitempty"`
	Email       string    `json:"email"`
	Role        api.Role  `json:"role"`
	Phone       string    `json:"phone"`
	CreatedAt   time.Time `json:"createdAt,omitempty"`
	AvatarPhoto string    `json:"avatarPhoto,omitempty"`
}

// Trip is the stored part of api.DriverTrip. The service orders and the position are added when the
// view is built, so they are never stored twice.
type Trip struct {
	DriverID    string             `json:"driverId"`
	FleetUnitID string             `json:"fleetUnitId,omitempty"`
	Vehicle     api.TripVehicle    `json:"vehicle"`
	Dispatch    api.DispatchSheet  `json:"dispatch"`
	Origin      api.Destination    `json:"origin,omitempty"`
	Destination api.Destination    `json:"destination"`
	Route       []api.GeoPoint     `json:"route"`
	Inspection  api.TripInspection `json:"inspection"`
	Status      api.TripStatus     `json:"status"`
	DepartedAt  *time.Time         `json:"departedAt"`
	Arrival     *api.Arrival       `json:"arrival"`
	UnloadedAt  *time.Time         `json:"unloadedAt"`
}

type VehicleKind string

const (
	Tractor VehicleKind = "tractor"
	Trailer VehicleKind = "trailer"
)

type Vehicle struct {
	Kind  VehicleKind `json:"kind"`
	Plate string      `json:"plate"`
}

// FleetUnit is the administrative registration of one tractor and its trailer.
type FleetUnit struct {
	ID               string `json:"id"`
	TractorPlate     string `json:"tractorPlate"`
	TrailerPlate     string `json:"trailerPlate"`
	Model            string `json:"model"`
	AssignedDriverID string `json:"assignedDriverId,omitempty"`
}

// Position is the last known position of a driver.
type Position struct {
	Point api.GeoPoint `json:"point"`
	At    time.Time    `json:"at"`
}
