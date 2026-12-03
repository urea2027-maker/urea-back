package seeddata_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/seeddata"
	"github.com/urea2027-maker/urea-back/internal/store/memstore"
)

func TestDemoIsValidAndApplies(t *testing.T) {
	ctx := context.Background()
	s := memstore.New()
	f := seeddata.Demo()
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := seeddata.Apply(ctx, s, seeddata.DemoCompany, f); err != nil {
		t.Fatal(err)
	}
	if err := seeddata.Apply(ctx, s, seeddata.DemoCompany, f); err != nil { // running it again resets, it does not fail
		t.Fatal(err)
	}
	got, err := s.GetFleet(ctx, seeddata.DemoCompany)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Drivers) != 8 || len(got.Orders) != 3 || len(got.Vehicles) != 21 || len(got.Positions) != 8 {
		t.Fatalf("drivers=%d orders=%d vehicles=%d positions=%d", len(got.Drivers), len(got.Orders), len(got.Vehicles), len(got.Positions))
	}
	seq, _ := s.GetOrderSeq(ctx, seeddata.DemoCompany)
	if seq.Item != 4921 { // the next order is OS-4922, as in the front-end mock
		t.Fatalf("sequence %d", seq.Item)
	}
	if _, err := s.GetTrip(ctx, seeddata.DemoCompany, "driver-user"); err != nil {
		t.Fatal(err)
	}
}

func TestApplyNeverMovesTheSequenceDown(t *testing.T) {
	ctx := context.Background()
	s := memstore.New()
	f := seeddata.Demo()
	if err := seeddata.Apply(ctx, s, "co", f); err != nil {
		t.Fatal(err)
	}
	f.Orders = f.Orders[2:] // only OS-4880
	if err := seeddata.Apply(ctx, s, "co", f); err != nil {
		t.Fatal(err)
	}
	if seq, _ := s.GetOrderSeq(ctx, "co"); seq.Item != 4921 {
		t.Fatalf("sequence moved down to %d", seq.Item)
	}
}

func TestValidateCatchesBadReferences(t *testing.T) {
	cases := map[string]func(*seeddata.Fleet){
		"duplicate driver":   func(f *seeddata.Fleet) { f.Drivers = append(f.Drivers, f.Drivers[0]) },
		"unsafe driver id":   func(f *seeddata.Fleet) { f.Drivers[0].ID = "a#b" },
		"trip of nobody":     func(f *seeddata.Fleet) { f.Trips[0].DriverID = "ghost" },
		"two trips":          func(f *seeddata.Fleet) { f.Trips = append(f.Trips, f.Trips[0]) },
		"order of nobody":    func(f *seeddata.Fleet) { f.Orders[0].DriverId = "ghost" },
		"bad order id":       func(f *seeddata.Fleet) { f.Orders[0].Id = "OS-04921" },
		"duplicate order":    func(f *seeddata.Fleet) { f.Orders = append(f.Orders, f.Orders[0]) },
		"position of nobody": func(f *seeddata.Fleet) { f.Positions["ghost"] = api.GeoPoint{} },
	}
	for name, mutate := range cases {
		f := seeddata.Demo()
		mutate(&f)
		if err := f.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("ok.json", `{"drivers":[{"id":"u-1","name":"Ana","phone":"5511","tractorPlate":"T","trailerPlate":"R","destination":null,"preoperational":"pending","stoppedTemporarily":false}],
		"vehicles":[{"kind":"tractor","plate":"T"}],"trips":[],"orders":[],"positions":{"u-1":{"lat":-23,"lng":-46}}}`)
	f, err := seeddata.Load(good)
	if err != nil || len(f.Drivers) != 1 || f.Drivers[0].Preoperational != api.PreoperationalStatusPending {
		t.Fatalf("%v %+v", err, f)
	}
	if _, err := seeddata.Load(write("typo.json", `{"driverz":[]}`)); err == nil || !strings.Contains(err.Error(), "driverz") {
		t.Fatalf("an unknown field must be an error, got %v", err)
	}
	if _, err := seeddata.Load(write("bad.json", `{"drivers":[{"id":"x y"}]}`)); err == nil {
		t.Fatal("an unsafe id was accepted")
	}
	if _, err := seeddata.Load(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("a missing file was accepted")
	}
}
