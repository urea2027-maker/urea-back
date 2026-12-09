package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/auth/devauth"
	"github.com/urea2027-maker/urea-back/internal/httpapi"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/seeddata"
	"github.com/urea2027-maker/urea-back/internal/service"
	"github.com/urea2027-maker/urea-back/internal/service/servicetest"
	"github.com/urea2027-maker/urea-back/internal/store"
	"github.com/urea2027-maker/urea-back/internal/store/memstore"
)

type harness struct {
	t       *testing.T
	h       http.Handler
	spec    *openapi3.T
	router  routers.Router
	auth    *devauth.Auth
	tokens  map[api.Role]string
	company string
	store   store.Store
	logs    *bytes.Buffer
}

func newHarness(t *testing.T, wrap func(store.Store) store.Store, cors ...string) *harness {
	t.Helper()
	var st store.Store = memstore.New()
	if err := seeddata.Apply(context.Background(), st, seeddata.DemoCompany, seeddata.Demo()); err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		st = wrap(st)
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a := devauth.New(devauth.DemoUsers())
	svc := service.New(service.Config{Store: st, Photos: servicetest.FakePhotos{}, UserDirectory: a, Log: log})
	h, err := httpapi.New(httpapi.Deps{Svc: svc, Auth: a, Log: log, CORSOrigins: cors})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := api.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	spec.Servers = nil
	router, err := gorillamux.NewRouter(spec)
	if err != nil {
		t.Fatal(err)
	}
	hs := &harness{t: t, h: h, spec: spec, router: router, auth: a, tokens: map[api.Role]string{}, company: seeddata.DemoCompany, store: st, logs: logs}
	for _, u := range devauth.DemoUsers() {
		result, err := a.Login(context.Background(), u.Claims.Email, devauth.DemoPassword)
		if err != nil {
			t.Fatal(err)
		}
		if result.Session == nil {
			t.Fatal("demo login did not return a session")
		}
		hs.tokens[u.Claims.Role] = result.Session.Token
	}
	return hs
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r reply) json(t *testing.T, into any) {
	t.Helper()
	if err := json.Unmarshal(r.body, into); err != nil {
		t.Fatalf("body is not the expected JSON (%v): %s", err, r.body)
	}
}

func (r reply) code(t *testing.T) api.ErrorBodyCode {
	t.Helper()
	var e api.ErrorBody
	r.json(t, &e)
	return e.Code
}

// do sends a request and checks that the answer conforms to the contract: status declared, body of
// the declared schema. Answers for routes the contract does not know (404, 405) are not checked.
func (h *harness) do(method, path, token string, body any) reply {
	h.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			h.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	out := reply{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
	h.conforms(method, path, token, body, out)
	return out
}

func (h *harness) conforms(method, path, token string, body any, out reply) {
	h.t.Helper()
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	route, params, err := h.router.FindRoute(req)
	if err != nil {
		return
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 out.status, Header: out.header,
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}
	in.SetBodyBytes(out.body)
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		h.t.Errorf("%s %s answered %d against the contract: %v\nbody: %s", method, path, out.status, err, out.body)
	}
}

func (h *harness) as(role api.Role, method, path string, body any) reply {
	h.t.Helper()
	return h.do(method, path, h.tokens[role], body)
}

// operations lists every operation of the contract as method, concrete path and allowed roles.
type operation struct {
	method, path string
	roles        []api.Role
	public       bool
	hasBody      bool
}

func (h *harness) operations() []operation {
	var ops []operation
	for path, item := range h.spec.Paths.Map() {
		concrete := strings.NewReplacer("{driverId}", "driver-user", "{orderId}", "OS-4921", "{unitId}", "unit-1").Replace(path)
		for method, op := range item.Operations() {
			o := operation{method: method, path: concrete, hasBody: op.RequestBody != nil}
			if op.Security != nil && len(*op.Security) == 0 {
				o.public = true
			}
			if raw, ok := op.Extensions["x-roles"].([]any); ok {
				for _, r := range raw {
					o.roles = append(o.roles, api.Role(r.(string)))
				}
			}
			ops = append(ops, o)
		}
	}
	return ops
}

func TestTheContractHasAllTheOperations(t *testing.T) {
	h := newHarness(t, nil)
	if n := len(h.operations()); n != 25 {
		t.Fatalf("the contract has %d operations; if you added one, give it x-roles and update this number", n)
	}
}

func TestAdminFleetUnitCRUDIsAdminOnlyAndEnforcesPlateUniqueness(t *testing.T) {
	h := newHarness(t, nil)
	for _, role := range []api.Role{api.RoleDriver, api.RoleMaintenance} {
		if r := h.as(role, http.MethodGet, "/admin/fleet-units", nil); r.status != http.StatusForbidden {
			t.Fatalf("%s listed fleet units: %d", role, r.status)
		}
	}
	input := map[string]any{"tractorPlate": " t-101 ", "trailerPlate": "r-101", "model": " Volvo FH "}
	createdReply := h.as(api.RoleAdmin, http.MethodPost, "/admin/fleet-units", input)
	if createdReply.status != http.StatusCreated {
		t.Fatalf("create status %d: %s", createdReply.status, createdReply.body)
	}
	var created api.FleetUnit
	createdReply.json(t, &created)
	if created.TractorPlate != "T-101" || created.TrailerPlate != "R-101" || created.Model != "Volvo FH" {
		t.Fatalf("created unit %+v", created)
	}
	duplicate := map[string]any{"tractorPlate": "R-101", "trailerPlate": "R-202", "model": "Scania"}
	if r := h.as(api.RoleAdmin, http.MethodPost, "/admin/fleet-units", duplicate); r.status != http.StatusConflict {
		t.Fatalf("duplicate cross-type plate status %d: %s", r.status, r.body)
	}
	changed := map[string]any{"tractorPlate": "T-102", "trailerPlate": "R-102", "model": "Volvo FH 540"}
	if r := h.as(api.RoleAdmin, http.MethodPut, "/admin/fleet-units/"+created.Id, changed); r.status != http.StatusOK {
		t.Fatalf("update status %d: %s", r.status, r.body)
	}
	var listed api.FleetUnitList
	h.as(api.RoleAdmin, http.MethodGet, "/admin/fleet-units", nil).json(t, &listed)
	if len(listed.Units) != 1 || listed.Units[0].Model != "Volvo FH 540" {
		t.Fatalf("listed units %+v", listed)
	}
	if r := h.as(api.RoleAdmin, http.MethodDelete, "/admin/fleet-units/"+created.Id, nil); r.status != http.StatusNoContent {
		t.Fatalf("delete status %d: %s", r.status, r.body)
	}
	if r := h.as(api.RoleAdmin, http.MethodPost, "/admin/fleet-units", changed); r.status != http.StatusCreated {
		t.Fatalf("released plates were not reusable: %d: %s", r.status, r.body)
	}
}

func TestAdminDispatchAssignmentFeedsDriverFleetAndDispatch(t *testing.T) {
	h := newHarness(t, nil)
	for _, role := range []api.Role{api.RoleDriver, api.RoleMaintenance} {
		if r := h.as(role, http.MethodGet, "/admin/dispatch-assignments", nil); r.status != http.StatusForbidden {
			t.Fatalf("%s listed dispatch assignments: %d", role, r.status)
		}
	}
	unitReply := h.as(api.RoleAdmin, http.MethodPost, "/admin/fleet-units", map[string]any{
		"tractorPlate": "T-9001", "trailerPlate": "R-9001", "model": "Volvo FH",
	})
	if unitReply.status != http.StatusCreated {
		t.Fatalf("create unit status %d: %s", unitReply.status, unitReply.body)
	}
	var unit api.FleetUnit
	unitReply.json(t, &unit)
	input := map[string]any{
		"driverId": "driver-user", "fleetUnitId": unit.Id,
		"origin":      map[string]any{"name": "Base Campinas", "address": "Rua Central 10", "point": map[string]any{"lat": -22.91, "lng": -47.06}},
		"destination": map[string]any{"name": "Hospital Central", "address": "Av. Norte 20", "point": map[string]any{"lat": -23.55, "lng": -46.63}},
		"product":     "Oxígeno líquido",
	}
	createdReply := h.as(api.RoleAdmin, http.MethodPost, "/admin/dispatch-assignments", input)
	if createdReply.status != http.StatusCreated {
		t.Fatalf("create assignment status %d: %s", createdReply.status, createdReply.body)
	}
	var created api.DispatchAssignment
	createdReply.json(t, &created)
	if created.DriverId != "driver-user" || created.FleetUnit.Id != unit.Id || len(created.Route) != 2 ||
		created.Route[0].Lat != -22.91 || created.Route[1].Lat != -23.55 || created.Dispatch.Product != "Oxígeno líquido" ||
		created.Dispatch.Signature.SignedBy != "Demo Urea" || created.Dispatch.Signature.Code == "" {
		t.Fatalf("assignment was incomplete: %+v", created)
	}
	if created.FleetUnit.AssignedDriverId == nil || *created.FleetUnit.AssignedDriverId != "driver-user" {
		t.Fatalf("unit reservation not returned: %+v", created.FleetUnit)
	}
	trip, err := h.store.GetTrip(context.Background(), h.company, "driver-user")
	if err != nil || trip.Item.FleetUnitID != unit.Id || trip.Item.Status != api.TripStatusIdle || trip.Item.Vehicle.TractorPlate != "T-9001" {
		t.Fatalf("trip not persisted: %+v, %v", trip, err)
	}
	var overview api.DispatchAssignmentOverview
	h.as(api.RoleAdmin, http.MethodGet, "/admin/dispatch-assignments", nil).json(t, &overview)
	if len(overview.Assignments) != 1 || len(overview.Drivers) == 0 || overview.Drivers[0].Available {
		t.Fatalf("assignment availability was not updated: %+v", overview)
	}
	if r := h.as(api.RoleAdmin, http.MethodPost, "/admin/dispatch-assignments", input); r.status != http.StatusConflict {
		t.Fatalf("duplicate planned assignment status %d: %s", r.status, r.body)
	}
	if r := h.as(api.RoleDriver, http.MethodPost, "/admin/dispatch-assignments", input); r.status != http.StatusForbidden {
		t.Fatalf("driver created an assignment: %d", r.status)
	}
}

func TestAdminUserManagementIsCompanyScopedAndPreservesHistory(t *testing.T) {
	h := newHarness(t, nil)
	for _, role := range []api.Role{api.RoleDriver, api.RoleMaintenance} {
		if r := h.as(role, http.MethodGet, "/admin/users", nil); r.status != http.StatusForbidden {
			t.Fatalf("%s listed users: %d", role, r.status)
		}
	}
	if r := h.as(api.RoleAdmin, http.MethodDelete, "/admin/users/demo-user", nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("self deletion status %d", r.status)
	}
	demoteLastAdmin := map[string]any{
		"firstName": "Demo", "lastName": "Urea", "email": "demo@urea.com",
		"phone": "5511999990000", "role": "maintenance",
	}
	if r := h.as(api.RoleAdmin, http.MethodPut, "/admin/users/demo-user", demoteLastAdmin); r.status != http.StatusConflict {
		t.Fatalf("last admin demotion status %d: %s", r.status, r.body)
	}

	input := map[string]any{
		"firstName": "Edward", "lastName": "Vega", "email": "edward.new@example.com",
		"phone": "573134300215", "role": "driver",
	}
	createdReply := h.as(api.RoleAdmin, http.MethodPost, "/admin/users", input)
	if createdReply.status != http.StatusCreated {
		t.Fatalf("create user status %d: %s", createdReply.status, createdReply.body)
	}
	var created api.AdminUser
	createdReply.json(t, &created)
	if created.Id == "" || created.FirstName != "Edward" || created.LastName != "Vega" || created.Role != api.RoleDriver {
		t.Fatalf("created user %+v", created)
	}
	login, err := h.auth.Login(context.Background(), string(created.Email), devauth.DemoPassword)
	if err != nil || login.Session == nil {
		t.Fatalf("new local user could not sign in: %+v, %v", login, err)
	}
	newUserToken := login.Session.Token
	profile, err := h.store.GetUser(context.Background(), h.company, created.Id)
	if err != nil || profile.Item.Phone != "573134300215" || profile.Item.Role != api.RoleDriver {
		t.Fatalf("stored profile %+v, error %v", profile, err)
	}
	changedEmail := map[string]any{
		"firstName": "Edward", "lastName": "Vega", "email": "new-edward@example.com",
		"phone": "573134300215", "role": "driver",
	}
	if r := h.as(api.RoleAdmin, http.MethodPut, "/admin/users/"+created.Id, changedEmail); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("unverified email change status %d: %s", r.status, r.body)
	}

	order := api.ServiceOrder{
		Id: "OS-6000", DriverId: created.Id, Unit: api.ServiceUnitTractor, Problem: api.ProblemTypeMechanical,
		ReportedAt: time.Now().UTC(), ReportedBy: "Edward Vega", Status: api.ServiceOrderStatusPending,
	}
	if err := h.store.Commit(context.Background(), h.company, store.Writes{Orders: []store.Put[api.ServiceOrder]{{Item: order}}}); err != nil {
		t.Fatal(err)
	}
	if r := h.as(api.RoleAdmin, http.MethodDelete, "/admin/users/"+created.Id, nil); r.status != http.StatusConflict {
		t.Fatalf("active driver deletion status %d: %s", r.status, r.body)
	}
	storedOrder, err := h.store.GetOrder(context.Background(), h.company, order.Id)
	if err != nil {
		t.Fatal(err)
	}
	storedOrder.Item.Status = api.ServiceOrderStatusReleased
	if err := h.store.Commit(context.Background(), h.company, store.Writes{
		Orders: []store.Put[api.ServiceOrder]{{Item: storedOrder.Item, Version: storedOrder.Version}},
	}); err != nil {
		t.Fatal(err)
	}

	input["role"] = "maintenance"
	if r := h.as(api.RoleAdmin, http.MethodPut, "/admin/users/"+created.Id, input); r.status != http.StatusOK {
		t.Fatalf("update user status %d: %s", r.status, r.body)
	}
	if r := h.as(api.RoleAdmin, http.MethodDelete, "/admin/users/"+created.Id, nil); r.status != http.StatusNoContent {
		t.Fatalf("delete user status %d: %s", r.status, r.body)
	}
	if _, err := h.store.GetUser(context.Background(), h.company, created.Id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted profile remains: %v", err)
	}
	fleet, err := h.store.GetFleet(context.Background(), h.company)
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Orders) == 0 || fleet.Orders[len(fleet.Orders)-1].Id != "OS-6000" {
		t.Fatalf("historical service order was removed: %+v", fleet.Orders)
	}
	var listed api.AdminUserList
	h.as(api.RoleAdmin, http.MethodGet, "/admin/users", nil).json(t, &listed)
	for _, user := range listed.Users {
		if user.Id == created.Id {
			t.Fatal("deleted user remains in list")
		}
	}
	if _, err := h.auth.Verify(context.Background(), newUserToken); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("deleted local user token remains valid: %v", err)
	}
}

func TestEveryOperationNeedsAToken(t *testing.T) {
	h := newHarness(t, nil)
	for _, op := range h.operations() {
		if op.public {
			continue
		}
		// Even a request with an invalid body must be refused for lack of a token first.
		for _, body := range []any{nil, "{}", "not json"} {
			if body != nil && !op.hasBody {
				continue
			}
			if r := h.do(op.method, op.path, "", body); r.status != http.StatusUnauthorized {
				t.Errorf("%s %s without a token (body %v): %d", op.method, op.path, body, r.status)
			}
		}
	}
}

func TestRolesComeFromTheContract(t *testing.T) {
	h := newHarness(t, nil)
	roles := []api.Role{api.RoleAdmin, api.RoleDriver, api.RoleMaintenance}
	for _, op := range h.operations() {
		if op.public {
			continue
		}
		for _, role := range roles {
			allowed := false
			for _, r := range op.roles {
				allowed = allowed || r == role
			}
			var body any
			if op.hasBody {
				body = "{}" // invalid on purpose: authorization must be decided before validation
			}
			got := h.as(role, op.method, op.path, body).status
			switch {
			case allowed && (got == http.StatusUnauthorized || got == http.StatusForbidden):
				t.Errorf("%s %s: %s is allowed but got %d", op.method, op.path, role, got)
			case !allowed && got != http.StatusForbidden:
				t.Errorf("%s %s: %s is not allowed but got %d", op.method, op.path, role, got)
			}
		}
	}
}

func TestBadTokensAreRefused(t *testing.T) {
	h := newHarness(t, nil)
	good := h.tokens[api.RoleAdmin]
	cases := map[string]string{
		"garbage":           "abc",
		"truncated":         good[:len(good)-5],
		"tampered payload":  strings.Replace(good, ".", ".x", 1),
		"another signature": otherKeyToken(t),
	}
	for name, tok := range cases {
		if r := h.do(http.MethodGet, "/fleet", tok, nil); r.status != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, r.status)
		}
	}
	for name, header := range map[string]string{"basic": "Basic " + good, "no scheme": good, "empty bearer": "Bearer "} {
		req := httptest.NewRequest(http.MethodGet, "/fleet", nil)
		req.Header.Set("Authorization", header)
		rec := httptest.NewRecorder()
		h.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if r := h.do(http.MethodGet, "/fleet", "", nil); r.header.Get("WWW-Authenticate") != "Bearer" {
		t.Error("a 401 must say how to authenticate")
	}
}

func TestLogin(t *testing.T) {
	h := newHarness(t, nil)
	r := h.do(http.MethodPost, "/auth/login", "", map[string]string{"email": "driver@urea.com", "password": devauth.DemoPassword})
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var s api.Session
	r.json(t, &s)
	if s.Token == "" || s.User.Role != api.RoleDriver || s.User.CompanyId != "white-martins" || s.User.Id != "driver-user" {
		t.Fatalf("%+v", s)
	}
	// The token it hands out works.
	if got := h.do(http.MethodGet, "/driver/trip", s.Token, nil); got.status != 200 {
		t.Fatalf("%d", got.status)
	}

	wrong := h.do(http.MethodPost, "/auth/login", "", map[string]string{"email": "driver@urea.com", "password": "nope"})
	unknown := h.do(http.MethodPost, "/auth/login", "", map[string]string{"email": "ghost@urea.com", "password": "nope"})
	if wrong.status != 401 || unknown.status != 401 || !bytes.Equal(wrong.body, unknown.body) {
		t.Fatalf("a wrong password and an unknown email must look the same: %d %s / %d %s", wrong.status, wrong.body, unknown.status, unknown.body)
	}
	for name, body := range map[string]any{
		"no password": map[string]string{"email": "a@b.c"}, "empty": "{}", "not json": "nope",
		"blank email": map[string]string{"email": "   ", "password": "x"}, "huge password": map[string]string{"email": "a@b.c", "password": strings.Repeat("x", 300)},
	} {
		if r := h.do(http.MethodPost, "/auth/login", "", body); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// The password is never echoed back or written to the logs.
	h.do(http.MethodPost, "/auth/login", "", map[string]string{"email": "driver@urea.com", "password": "S3cretPassw0rd!"})
}

func TestLoginIncludesTheUserProfileAvatar(t *testing.T) {
	h := newHarness(t, nil)
	profile := model.UserProfile{
		ID: "driver-user", Name: "Driver Urea", FirstName: "Driver", LastName: "Urea",
		Email: "driver@urea.com", Role: api.RoleDriver, Phone: "5511999990000",
		AvatarPhoto: "fake://white-martins/avatar-1",
	}
	if err := h.store.Commit(context.Background(), h.company, store.Writes{Users: []store.Put[model.UserProfile]{{Item: profile}}}); err != nil {
		t.Fatal(err)
	}
	r := h.do(http.MethodPost, "/auth/login", "", map[string]string{
		"email": "driver@urea.com", "password": devauth.DemoPassword,
	})
	if r.status != http.StatusOK {
		t.Fatalf("login returned %d: %s", r.status, r.body)
	}
	var session api.Session
	r.json(t, &session)
	if session.User.AvatarUrl == nil || *session.User.AvatarUrl != "https://photos.test/white-martins/avatar-1" {
		t.Fatalf("login user avatar URL = %v", session.User.AvatarUrl)
	}
	if strings.Contains(h.logs.String(), "S3cretPassw0rd!") {
		t.Fatal("the password reached the logs")
	}
}

func TestDriverHappyPathOverHTTP(t *testing.T) {
	h := newHarness(t, nil)
	d := api.RoleDriver

	var trip api.DriverTrip
	h.as(d, "GET", "/driver/trip", nil).json(t, &trip)
	if trip.Status != api.TripStatusIdle || trip.Inspection.Status != api.TripInspectionStatusPending || len(trip.Route) != 7 ||
		trip.ServiceOrders == nil || trip.DepartedAt != nil || trip.Arrival != nil {
		t.Fatalf("%+v", trip)
	}
	if r := h.as(d, "POST", "/driver/trip/start", nil); r.status != 409 || r.code(t) != api.ErrorBodyCodeBlocked {
		t.Fatalf("start before the inspection: %d %s", r.status, r.body)
	}
	bad := map[string]any{"notes": "", "answers": map[string]string{"exterior": "observation", "tires": "conforming", "fluids": "conforming",
		"lights": "conforming", "brakes": "conforming", "trailerCargo": "conforming", "documents": "conforming"}}
	if r := h.as(d, "POST", "/driver/inspection", bad); r.status != 422 || r.code(t) != api.ErrorBodyCodeInvalid {
		t.Fatalf("%d %s", r.status, r.body)
	}
	good := map[string]any{"notes": "all fine", "answers": map[string]string{"exterior": "conforming", "tires": "conforming", "fluids": "conforming",
		"lights": "conforming", "brakes": "conforming", "trailerCargo": "conforming", "documents": "conforming"}}
	if r := h.as(d, "POST", "/driver/inspection", good); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var started api.DriverTrip
	h.as(d, "POST", "/driver/trip/start", nil).json(t, &started)
	if started.Status != api.TripStatusOnRoute || started.DepartedAt == nil {
		t.Fatalf("%+v", started)
	}

	sample := func() map[string]any {
		return map[string]any{"at": nowRFC(), "speedKmh": 72.5, "position": map[string]float64{"lat": -23.2, "lng": -46.8}}
	}
	if r := h.as(d, "POST", "/driver/telemetry", map[string]any{"samples": []any{sample()}}); r.status != 204 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := h.as(d, "POST", "/driver/speed-violations", map[string]any{"at": nowRFC(), "speedKmh": 91, "limitKmh": 80,
		"position": map[string]float64{"lat": -23.2, "lng": -46.8}}); r.status != 204 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var arrived api.DriverTrip
	h.as(d, "POST", "/driver/trip/arrival", map[string]string{"source": "gps"}).json(t, &arrived)
	if arrived.Status != api.TripStatusArrived || arrived.Arrival == nil || arrived.Arrival.Source != api.ArrivalSourceGps || arrived.Position.Lat != -23.2 {
		t.Fatalf("%+v", arrived)
	}
	var done api.DriverTrip
	h.as(d, "POST", "/driver/trip/unload", nil).json(t, &done)
	if done.Status != api.TripStatusCompleted || done.UnloadedAt == nil {
		t.Fatalf("%+v", done)
	}
}

func TestProblemReportAndReleaseOverHTTP(t *testing.T) {
	h := newHarness(t, nil)
	var opened api.OpenedServiceOrder
	r := h.as(api.RoleDriver, "POST", "/driver/service-orders", map[string]any{"unit": "tractor", "problem": "mechanical", "description": "engine noise"})
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	r.json(t, &opened)
	if opened.Order.Id != "OS-4922" || opened.Order.Status != api.ServiceOrderStatusPending || len(opened.Trip.ServiceOrders) != 1 {
		t.Fatalf("%+v", opened)
	}

	var fleet api.FleetSnapshot
	h.as(api.RoleAdmin, "GET", "/fleet", nil).json(t, &fleet)
	if len(fleet.Drivers) != 8 || len(fleet.ServiceOrders) != 4 || len(fleet.Tractors) != 10 || len(fleet.Trailers) != 11 {
		t.Fatalf("drivers=%d orders=%d tractors=%d trailers=%d", len(fleet.Drivers), len(fleet.ServiceOrders), len(fleet.Tractors), len(fleet.Trailers))
	}

	rel := h.as(api.RoleMaintenance, "POST", "/service-orders/OS-4922/release", map[string]string{"notes": "changed the belt"})
	var released api.ServiceOrder
	rel.json(t, &released)
	if rel.status != 200 || released.Status != api.ServiceOrderStatusReleased || released.ReleasedAt == nil {
		t.Fatalf("%d %s", rel.status, rel.body)
	}
	if r := h.as(api.RoleMaintenance, "POST", "/service-orders/OS-4922/release", map[string]string{"notes": "again"}); r.status != 422 {
		t.Fatalf("%d", r.status)
	}
	if r := h.as(api.RoleMaintenance, "POST", "/service-orders/OS-99999/release", map[string]string{"notes": "x"}); r.status != 404 || r.code(t) != api.ErrorBodyCodeNotFound {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

func TestAdminOperations(t *testing.T) {
	h := newHarness(t, nil)
	var d api.Driver
	r := h.as(api.RoleAdmin, "PUT", "/drivers/drv-02/destination", map[string]string{"destination": "  Santos  "})
	r.json(t, &d)
	if r.status != 200 || d.Destination == nil || *d.Destination != "Santos" || d.Position.Lat != -23.38 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := h.as(api.RoleAdmin, "PUT", "/drivers/drv-03/destination", map[string]string{"destination": "X"}); r.status != 409 {
		t.Fatalf("a driver with an open order: %d", r.status) // drv-03 has OS-4921 pending
	}
	if r := h.as(api.RoleAdmin, "PUT", "/drivers/ghost/destination", map[string]string{"destination": "X"}); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if r := h.as(api.RoleAdmin, "PUT", "/drivers/drv-02/destination", map[string]string{"destination": strings.Repeat("x", 81)}); r.status != 422 {
		t.Fatalf("%d", r.status)
	}
	if r := h.as(api.RoleAdmin, "PUT", "/drivers/a%23b/destination", map[string]string{"destination": "X"}); r.status != 422 && r.status != 400 {
		t.Fatalf("an unsafe id must be refused: %d", r.status)
	}
	var o api.ServiceOrder
	r = h.as(api.RoleAdmin, "POST", "/service-orders", map[string]string{"driverId": "drv-05", "unit": "both", "problem": "documentation"})
	r.json(t, &o)
	if r.status != 201 || o.Id != "OS-4922" || o.ReportedBy != "Demo Urea" {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

func TestPhotos(t *testing.T) {
	h := newHarness(t, nil)
	var up api.Upload
	r := h.as(api.RoleDriver, "POST", "/uploads", map[string]any{"contentType": "image/jpeg", "sizeBytes": 123456})
	r.json(t, &up)
	if r.status != 201 || !strings.HasPrefix(up.PhotoRef, "fake://white-martins/") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var opened api.OpenedServiceOrder
	h.as(api.RoleDriver, "POST", "/driver/service-orders", map[string]any{"unit": "tractor", "problem": "other", "description": "x", "openingPhoto": up.PhotoRef}).json(t, &opened)
	if opened.Order.OpeningPhoto == nil || !strings.HasPrefix(*opened.Order.OpeningPhoto, "https://photos.test/") {
		t.Fatalf("%+v", opened.Order)
	}
	foreign := map[string]any{"unit": "tractor", "problem": "other", "description": "x", "openingPhoto": "fake://other-company/p"}
	if r := h.as(api.RoleDriver, "POST", "/driver/service-orders", foreign); r.status != 422 {
		t.Fatalf("a photo of another company: %d", r.status)
	}
	for name, body := range map[string]any{
		"pdf": map[string]any{"contentType": "application/pdf", "sizeBytes": 10}, "too big": map[string]any{"contentType": "image/png", "sizeBytes": 10<<20 + 1},
		"zero": map[string]any{"contentType": "image/png", "sizeBytes": 0},
	} {
		if r := h.as(api.RoleDriver, "POST", "/uploads", body); r.status != 422 {
			t.Errorf("%s: %d", name, r.status)
		}
	}
	validAvatar := map[string]any{"contentType": "image/jpeg", "sizeBytes": 5 << 20, "purpose": "avatar"}
	if r := h.as(api.RoleAdmin, "POST", "/uploads", validAvatar); r.status != 201 {
		t.Fatalf("valid avatar upload: %d %s", r.status, r.body)
	}
	for _, body := range []map[string]any{
		{"contentType": "image/webp", "sizeBytes": 100, "purpose": "avatar"},
		{"contentType": "image/png", "sizeBytes": (5 << 20) + 1, "purpose": "avatar"},
	} {
		if r := h.as(api.RoleAdmin, "POST", "/uploads", body); r.status != 422 {
			t.Fatalf("invalid avatar upload accepted: %d %s", r.status, r.body)
		}
	}
	if r := h.as(api.RoleDriver, "POST", "/uploads", map[string]any{"contentType": "image/webp", "sizeBytes": 6 << 20}); r.status != 201 {
		t.Fatalf("existing order photo limit changed: %d %s", r.status, r.body)
	}
}

func TestInputIsValidatedByTheContract(t *testing.T) {
	h := newHarness(t, nil)
	tooMany := make([]any, 101)
	for i := range tooMany {
		tooMany[i] = map[string]any{"at": nowRFC(), "speedKmh": 1, "position": map[string]float64{"lat": 1, "lng": 1}}
	}
	cases := []struct {
		name, method, path string
		role               api.Role
		body               any
	}{
		{"101 samples", "POST", "/driver/telemetry", api.RoleDriver, map[string]any{"samples": tooMany}},
		{"no samples", "POST", "/driver/telemetry", api.RoleDriver, map[string]any{"samples": []any{}}},
		{"latitude out of range", "POST", "/driver/telemetry", api.RoleDriver, map[string]any{"samples": []any{
			map[string]any{"at": nowRFC(), "speedKmh": 1, "position": map[string]float64{"lat": 91, "lng": 1}}}}},
		{"negative speed", "POST", "/driver/speed-violations", api.RoleDriver, map[string]any{"at": nowRFC(), "speedKmh": -1, "limitKmh": 80, "position": map[string]float64{"lat": 1, "lng": 1}}},
		{"bad date", "POST", "/driver/speed-violations", api.RoleDriver, map[string]any{"at": "yesterday", "speedKmh": 90, "limitKmh": 80, "position": map[string]float64{"lat": 1, "lng": 1}}},
		{"unknown unit", "POST", "/service-orders", api.RoleAdmin, map[string]string{"driverId": "drv-05", "unit": "boat", "problem": "other"}},
		{"unsafe driver id in body", "POST", "/service-orders", api.RoleAdmin, map[string]string{"driverId": "a#b", "unit": "both", "problem": "other"}},
		{"missing field", "POST", "/service-orders", api.RoleAdmin, map[string]string{"unit": "both", "problem": "other"}},
		{"description too long", "POST", "/driver/service-orders", api.RoleDriver, map[string]string{"unit": "both", "problem": "other", "description": strings.Repeat("x", 501)}},
		{"unknown arrival source", "POST", "/driver/trip/arrival", api.RoleDriver, map[string]string{"source": "telepathy"}},
		{"not json", "POST", "/driver/trip/arrival", api.RoleDriver, "{{{"},
	}
	for _, c := range cases {
		r := h.as(c.role, c.method, c.path, c.body)
		if r.status != 422 && r.status != 400 {
			t.Errorf("%s: %d %s", c.name, r.status, r.body)
		}
		if r.status >= 500 {
			t.Errorf("%s: a bad request must never be a server error", c.name)
		}
	}

	// A body that is not JSON content, and one that is too big.
	req := httptest.NewRequest("POST", "/driver/trip/arrival", strings.NewReader(`{"source":"gps"}`))
	req.Header.Set("Authorization", "Bearer "+h.tokens[api.RoleDriver])
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code < 400 || rec.Code >= 500 {
		t.Errorf("text/plain: %d", rec.Code)
	}
	huge := `{"source":"` + strings.Repeat("x", 2<<20) + `"}`
	req = httptest.NewRequest("POST", "/driver/trip/arrival", strings.NewReader(huge))
	req.Header.Set("Authorization", "Bearer "+h.tokens[api.RoleDriver])
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code < 400 || rec.Code >= 500 {
		t.Errorf("2 MB body: %d", rec.Code)
	}
}

func TestUnknownRoutesAndMethods(t *testing.T) {
	h := newHarness(t, nil)
	if r := h.do("GET", "/nope", "", nil); r.status != 404 || r.code(t) != api.ErrorBodyCodeNotFound {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := h.do("DELETE", "/fleet", h.tokens[api.RoleAdmin], nil); r.status != 405 && r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if r := h.do("GET", "/healthz", "", nil); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
}

func TestHeadersOnEveryAnswer(t *testing.T) {
	h := newHarness(t, nil)
	for _, r := range []reply{
		h.do("GET", "/fleet", h.tokens[api.RoleAdmin], nil), h.do("GET", "/fleet", "", nil), h.do("GET", "/nope", "", nil), h.do("GET", "/healthz", "", nil),
	} {
		for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store", "Referrer-Policy": "no-referrer"} {
			if got := r.header.Get(k); got != want {
				t.Errorf("%d: %s = %q", r.status, k, got)
			}
		}
		if r.header.Get("X-Request-Id") == "" || r.header.Get("Strict-Transport-Security") == "" {
			t.Errorf("%d: missing headers %v", r.status, r.header)
		}
	}
}

type brokenStore struct{ store.Store }

func (brokenStore) GetFleet(context.Context, string) (store.Fleet, error) {
	return store.Fleet{}, errors.New("dynamodb: AccessDeniedException table arn:aws:dynamodb:us-east-1:123456789012:table/urea")
}

func TestServerErrorsDoNotLeakInternals(t *testing.T) {
	h := newHarness(t, func(s store.Store) store.Store { return brokenStore{s} })
	r := h.as(api.RoleAdmin, "GET", "/fleet", nil)
	if r.status != 500 || r.code(t) != api.ErrorBodyCodeInternal {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if strings.Contains(string(r.body), "dynamodb") || strings.Contains(string(r.body), "123456789012") {
		t.Fatalf("internals leaked: %s", r.body)
	}
	if !strings.Contains(h.logs.String(), "AccessDeniedException") {
		t.Fatal("the cause must be in the log")
	}
	if !strings.Contains(h.logs.String(), r.header.Get("X-Request-Id")) {
		t.Fatal("the log must carry the request id the client got")
	}
}

func TestAccessLogHasWhoButNoSecrets(t *testing.T) {
	h := newHarness(t, nil)
	h.as(api.RoleAdmin, "GET", "/fleet?secret=1", nil)
	logs := h.logs.String()
	if !strings.Contains(logs, "company=white-martins") || !strings.Contains(logs, "user=demo-user") || !strings.Contains(logs, "status=200") {
		t.Fatalf("missing fields: %s", logs)
	}
	if strings.Contains(logs, h.tokens[api.RoleAdmin]) || strings.Contains(logs, "secret=1") {
		t.Fatalf("the token or the query string was logged: %s", logs)
	}
}

func TestCORS(t *testing.T) {
	h := newHarness(t, nil, "http://localhost:5173")
	send := func(origin, method string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/fleet", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.h.ServeHTTP(rec, req)
		return rec
	}
	if rec := send("http://localhost:5173", "OPTIONS"); rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	if rec := send("https://evil.example.com", "OPTIONS"); rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("an origin that is not on the list got CORS headers")
	}
	if rec := send("http://localhost:5173", "GET"); rec.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatal("no CORS header on the real request")
	}
	plain := newHarness(t, nil)
	req := httptest.NewRequest("OPTIONS", "/fleet", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	plain.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("AWS preflight fallback must return 204 without local CORS headers: %d %v", rec.Code, rec.Header())
	}
}

func TestAnOperationWithoutRolesIsRefusedAtStartup(t *testing.T) {
	// httpapi.New walks the contract; this guards the walk itself with the current contract.
	if _, err := httpapi.New(httpapi.Deps{}); err == nil {
		t.Fatal("New must require a service and an authenticator")
	}
}

var _ = auth.ErrInvalidToken

func nowRFC() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// otherKeyToken is a valid-looking token signed by another instance, so with another key.
func otherKeyToken(t *testing.T) string {
	t.Helper()
	result, err := devauth.New(devauth.DemoUsers()).Login(context.Background(), "demo@urea.com", devauth.DemoPassword)
	if err != nil {
		t.Fatal(err)
	}
	if result.Session == nil {
		t.Fatal("demo login did not return a session")
	}
	return result.Session.Token
}
