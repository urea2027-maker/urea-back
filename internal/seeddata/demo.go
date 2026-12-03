package seeddata

import (
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/model"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func ptr[T any](v T) *T { return &v }

// DemoCompany is the company of the demo fleet and of the demo users.
const DemoCompany = "white-martins"

// Demo is the fictitious fleet of the front-end mocks (around Sao Paulo; plates and phones are made
// up). The driver "driver-user" is the one that signs in as driver@urea.com.
func Demo() Fleet {
	type d struct {
		id, name, phone, tractor, trailer string
		destination                       *string
		pre                               api.PreoperationalStatus
		stopped                           bool
		lat, lng                          float64
	}
	rows := []d{
		{"driver-user", "Driver Urea", "5511900000001", "WMA-8422", "CQA-1021", ptr("Hospital Central, São Paulo"), api.PreoperationalStatusPending, false, -22.91, -47.06},
		{"drv-02", "Thiago Silva", "5511900000002", "WMA-9104", "CQA-0881", ptr("Planta Campinas"), api.PreoperationalStatusCompleted, false, -23.38, -46.78},
		{"drv-03", "Lucas Alencar", "5511900000003", "WMA-7310", "CQA-0447", ptr("Santos"), api.PreoperationalStatusPending, false, -23.72, -46.52},
		{"drv-04", "Roberto Costa", "5511900000004", "WMA-5120", "CQA-0527", ptr("Paulínia"), api.PreoperationalStatusCompleted, false, -23.3, -46.5},
		{"drv-05", "Fernando Melo", "5511900000005", "WMA-3304", "CQA-1186", ptr("Base Guarulhos"), api.PreoperationalStatusCompleted, false, -23.47, -46.42},
		{"drv-06", "Diego Prado", "5511900000006", "WMA-1988", "CQA-3057", ptr("Cubatão"), api.PreoperationalStatusCompleted, true, -23.88, -46.4},
		{"drv-07", "André Guimarães", "5511900000007", "WMA-4415", "CQA-0842", ptr("Sorocaba"), api.PreoperationalStatusPending, false, -23.6, -46.95},
		{"drv-08", "Juliana Valente", "5511900000008", "WMA-8820", "CQA-2210", nil, api.PreoperationalStatusNotDone, false, -23.5, -46.7},
	}

	f := Fleet{Positions: map[string]api.GeoPoint{}}
	for _, r := range rows {
		f.Drivers = append(f.Drivers, model.Driver{
			ID: r.id, Name: r.name, Phone: r.phone, TractorPlate: r.tractor, TrailerPlate: r.trailer,
			Destination: r.destination, Preoperational: r.pre, StoppedTemporarily: r.stopped,
		})
		f.Vehicles = append(f.Vehicles,
			model.Vehicle{Kind: model.Tractor, Plate: r.tractor}, model.Vehicle{Kind: model.Trailer, Plate: r.trailer})
		f.Positions[r.id] = api.GeoPoint{Lat: r.lat, Lng: r.lng}
	}
	f.Vehicles = append(f.Vehicles,
		model.Vehicle{Kind: model.Tractor, Plate: "WMA-6001"}, model.Vehicle{Kind: model.Tractor, Plate: "WMA-6002"},
		model.Vehicle{Kind: model.Trailer, Plate: "CQA-4001"}, model.Vehicle{Kind: model.Trailer, Plate: "CQA-4002"},
		model.Vehicle{Kind: model.Trailer, Plate: "CQA-4003"})

	f.Trips = []model.Trip{{
		DriverID: "driver-user",
		Vehicle:  api.TripVehicle{Model: "Volvo FH-540", TractorPlate: "WMA-8422", TrailerPlate: "CQA-1021"},
		Dispatch: api.DispatchSheet{
			Number: "HD-2026-04921", Origin: "Planta White Martins, Campinas",
			Destination: "Complejo Hospitalario Metropolitano, São Paulo",
			Product:     "Oxígeno líquido (LOX), UN 1073, Clase 2.2", IssuedAt: at("2026-11-30T06:30:00-03:00"),
			Signature: api.Signature{SignedBy: "Patricia Almeida", SignedAt: at("2026-11-30T06:31:00-03:00"), Code: "WM-7F3A21"},
		},
		Destination: api.Destination{
			Name: "Complejo Hospitalario Metropolitano", Address: "Av. das Nações 4500, São Paulo",
			Point: api.GeoPoint{Lat: -23.55, Lng: -46.63},
		},
		Route: []api.GeoPoint{
			{Lat: -22.91, Lng: -47.06}, {Lat: -23.05, Lng: -46.98}, {Lat: -23.17, Lng: -46.9}, {Lat: -23.3, Lng: -46.78},
			{Lat: -23.4, Lng: -46.7}, {Lat: -23.48, Lng: -46.66}, {Lat: -23.55, Lng: -46.63},
		},
		Inspection: api.TripInspection{Status: api.TripInspectionStatusPending},
		Status:     api.TripStatusIdle,
	}}

	f.Orders = []api.ServiceOrder{
		{
			Id: "OS-4921", DriverId: "drv-03", Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical,
			ReportedAt: at("2026-11-30T08:42:00-03:00"), ReportedBy: "Lucas Alencar", Status: api.ServiceOrderStatusPending,
		},
		{
			Id: "OS-4917", DriverId: "drv-07", Unit: api.ServiceUnitTrailer, Problem: api.ProblemTypeDocumentation,
			ReportedAt: at("2026-11-30T07:15:00-03:00"), ReportedBy: "André Guimarães", Status: api.ServiceOrderStatusInProgress,
			Description: ptr("El certificado de la carreta figura vencido en el control de la ruta."),
		},
		{
			Id: "OS-4880", DriverId: "drv-04", Unit: api.ServiceUnitTrailer, Problem: api.ProblemTypeTrailer,
			ReportedAt: at("2026-11-27T16:05:00-03:00"), ReportedBy: "Roberto Costa", Status: api.ServiceOrderStatusReleased,
			Description:  ptr("Pérdida de presión en el sistema de frenos de la carreta."),
			ClosingNotes: ptr("Se reemplazó la válvula de freno y se probó la presión."),
			ReleasedAt:   ptr(at("2026-11-28T10:30:00-03:00")),
		},
	}
	return f
}
