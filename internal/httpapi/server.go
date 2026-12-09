// Package httpapi turns the service into the HTTP API of the contract (api/openapi.yaml).
//
// Every request goes through the same chain: request id, panic recovery, access log, security
// headers, body size limit, authentication (token -> claims) and then the OpenAPI validator, which
// checks the route, the schema of the body and the roles allowed by `x-roles`. A route without
// `x-roles` is refused for everybody, so a new endpoint is closed until someone opens it on purpose.
package httpapi

import (
	"context"
	"errors"
	"strings"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/service"
)

var errUnauthenticated = errors.New("unauthenticated")

type server struct {
	svc  *service.Service
	auth auth.Authenticator
}

var _ api.StrictServerInterface = (*server)(nil)

// claims returns who is calling. The validator already refused anonymous calls to every route that
// needs a user, so a missing value here is a bug and is answered with 401, never with someone's data.
func claims(ctx context.Context) (auth.Claims, error) {
	c, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Claims{}, errUnauthenticated
	}
	return c, nil
}

func errBody(code api.ErrorBodyCode, msg string) api.ErrorBody {
	b := api.ErrorBody{Code: code}
	if msg != "" {
		b.Message = &msg
	}
	return b
}

func (s *server) Login(ctx context.Context, req api.LoginRequestObject) (api.LoginResponseObject, error) {
	email := strings.TrimSpace(req.Body.Email)
	if email == "" {
		return api.Login400JSONResponse(errBody(api.ErrorBodyCodeInvalid, "email is required")), nil
	}
	result, err := s.auth.Login(ctx, email, req.Body.Password)
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		return api.Login401JSONResponse(errBody(api.ErrorBodyCodeUnauthorized, "")), nil
	case errors.Is(err, auth.ErrRateLimited):
		return api.Login429JSONResponse(errBody(api.ErrorBodyCodeRateLimited, "")), nil
	case err != nil:
		return nil, err
	}
	if (result.Session == nil) == (result.Challenge == nil) {
		return nil, errors.New("authenticator returned an invalid login result")
	}
	if result.Challenge != nil {
		return api.Login202JSONResponse(api.PasswordChangeChallenge{
			Challenge: "new_password_required",
			Username:  result.Challenge.Username,
			Session:   result.Challenge.Session,
		}), nil
	}
	if result.Session == nil {
		return nil, errors.New("authenticator returned an empty login result")
	}
	session := *result.Session
	session.User, err = s.svc.UserWithProfileAvatar(ctx, session.User)
	if err != nil {
		return nil, err
	}
	return api.Login200JSONResponse(session), nil
}

func (s *server) CompleteNewPassword(ctx context.Context, req api.CompleteNewPasswordRequestObject) (api.CompleteNewPasswordResponseObject, error) {
	session, err := s.auth.CompleteNewPassword(ctx, auth.PasswordChallenge{
		Username: req.Body.Username,
		Session:  req.Body.Session,
	}, req.Body.NewPassword)
	switch {
	case errors.Is(err, auth.ErrInvalidChallenge):
		return api.CompleteNewPassword401JSONResponse{
			UnauthorizedJSONResponse: api.UnauthorizedJSONResponse(errBody(api.ErrorBodyCodeUnauthorized, "")),
		}, nil
	case errors.Is(err, auth.ErrInvalidPassword):
		return api.CompleteNewPassword422JSONResponse(errBody(api.ErrorBodyCodeInvalid, "")), nil
	case errors.Is(err, auth.ErrRateLimited):
		return api.CompleteNewPassword429JSONResponse{
			RateLimitedJSONResponse: api.RateLimitedJSONResponse(errBody(api.ErrorBodyCodeRateLimited, "")),
		}, nil
	case err != nil:
		return nil, err
	}
	session.User, err = s.svc.UserWithProfileAvatar(ctx, session.User)
	if err != nil {
		return nil, err
	}
	return api.CompleteNewPassword200JSONResponse(session), nil
}

func (s *server) GetFleet(ctx context.Context, _ api.GetFleetRequestObject) (api.GetFleetResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.GetFleet(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.GetFleet200JSONResponse(out), nil
}

func (s *server) AssignDestination(ctx context.Context, req api.AssignDestinationRequestObject) (api.AssignDestinationResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.AssignDestination(ctx, c, req.DriverId, req.Body.Destination)
	if err != nil {
		return nil, err
	}
	return api.AssignDestination200JSONResponse(out), nil
}

func (s *server) CreateServiceOrder(ctx context.Context, req api.CreateServiceOrderRequestObject) (api.CreateServiceOrderResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.CreateServiceOrder(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateServiceOrder201JSONResponse(out), nil
}

func (s *server) ReleaseServiceOrder(ctx context.Context, req api.ReleaseServiceOrderRequestObject) (api.ReleaseServiceOrderResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.ReleaseServiceOrder(ctx, c, req.OrderId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.ReleaseServiceOrder200JSONResponse(out), nil
}

func (s *server) GetTrip(ctx context.Context, _ api.GetTripRequestObject) (api.GetTripResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.GetTrip(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.GetTrip200JSONResponse{TripJSONResponse: api.TripJSONResponse(out)}, nil
}

func (s *server) SubmitInspection(ctx context.Context, req api.SubmitInspectionRequestObject) (api.SubmitInspectionResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.SubmitInspection(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.SubmitInspection200JSONResponse{TripJSONResponse: api.TripJSONResponse(out)}, nil
}

func (s *server) OpenDriverServiceOrder(ctx context.Context, req api.OpenDriverServiceOrderRequestObject) (api.OpenDriverServiceOrderResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.OpenDriverServiceOrder(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.OpenDriverServiceOrder201JSONResponse(out), nil
}

func (s *server) StartTrip(ctx context.Context, _ api.StartTripRequestObject) (api.StartTripResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.StartTrip(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.StartTrip200JSONResponse{TripJSONResponse: api.TripJSONResponse(out)}, nil
}

func (s *server) ConfirmArrival(ctx context.Context, req api.ConfirmArrivalRequestObject) (api.ConfirmArrivalResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.ConfirmArrival(ctx, c, req.Body.Source)
	if err != nil {
		return nil, err
	}
	return api.ConfirmArrival200JSONResponse{TripJSONResponse: api.TripJSONResponse(out)}, nil
}

func (s *server) ConfirmUnload(ctx context.Context, _ api.ConfirmUnloadRequestObject) (api.ConfirmUnloadResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.ConfirmUnload(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.ConfirmUnload200JSONResponse{TripJSONResponse: api.TripJSONResponse(out)}, nil
}

func (s *server) RecordSpeedViolation(ctx context.Context, req api.RecordSpeedViolationRequestObject) (api.RecordSpeedViolationResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.RecordSpeedViolation(ctx, c, *req.Body); err != nil {
		return nil, err
	}
	return api.RecordSpeedViolation204Response{}, nil
}

func (s *server) SendTelemetry(ctx context.Context, req api.SendTelemetryRequestObject) (api.SendTelemetryResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.SendTelemetry(ctx, c, req.Body.Samples); err != nil {
		return nil, err
	}
	return api.SendTelemetry204Response{}, nil
}

func (s *server) ListAdminUsers(ctx context.Context, _ api.ListAdminUsersRequestObject) (api.ListAdminUsersResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.ListAdminUsers(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.ListAdminUsers200JSONResponse(out), nil
}

func (s *server) CreateAdminUser(ctx context.Context, req api.CreateAdminUserRequestObject) (api.CreateAdminUserResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.CreateAdminUser(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateAdminUser201JSONResponse(out), nil
}

func (s *server) UpdateAdminUser(ctx context.Context, req api.UpdateAdminUserRequestObject) (api.UpdateAdminUserResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.UpdateAdminUser(ctx, c, req.UserId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateAdminUser200JSONResponse(out), nil
}

func (s *server) DeleteAdminUser(ctx context.Context, req api.DeleteAdminUserRequestObject) (api.DeleteAdminUserResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.DeleteAdminUser(ctx, c, req.UserId); err != nil {
		return nil, err
	}
	return api.DeleteAdminUser204Response{}, nil
}

func (s *server) ListAdminFleetUnits(ctx context.Context, _ api.ListAdminFleetUnitsRequestObject) (api.ListAdminFleetUnitsResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.ListAdminFleetUnits(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.ListAdminFleetUnits200JSONResponse(out), nil
}

func (s *server) CreateAdminFleetUnit(ctx context.Context, req api.CreateAdminFleetUnitRequestObject) (api.CreateAdminFleetUnitResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.CreateAdminFleetUnit(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateAdminFleetUnit201JSONResponse(out), nil
}

func (s *server) UpdateAdminFleetUnit(ctx context.Context, req api.UpdateAdminFleetUnitRequestObject) (api.UpdateAdminFleetUnitResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.UpdateAdminFleetUnit(ctx, c, string(req.UnitId), *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateAdminFleetUnit200JSONResponse(out), nil
}

func (s *server) DeleteAdminFleetUnit(ctx context.Context, req api.DeleteAdminFleetUnitRequestObject) (api.DeleteAdminFleetUnitResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.svc.DeleteAdminFleetUnit(ctx, c, string(req.UnitId)); err != nil {
		return nil, err
	}
	return api.DeleteAdminFleetUnit204Response{}, nil
}

func (s *server) GetAdminDispatchAssignments(ctx context.Context, _ api.GetAdminDispatchAssignmentsRequestObject) (api.GetAdminDispatchAssignmentsResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.ListAdminDispatchAssignments(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.GetAdminDispatchAssignments200JSONResponse(out), nil
}

func (s *server) CreateAdminDispatchAssignment(ctx context.Context, req api.CreateAdminDispatchAssignmentRequestObject) (api.CreateAdminDispatchAssignmentResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.CreateAdminDispatchAssignment(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateAdminDispatchAssignment201JSONResponse(out), nil
}

func (s *server) CreateUpload(ctx context.Context, req api.CreateUploadRequestObject) (api.CreateUploadResponseObject, error) {
	c, err := claims(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.svc.CreateUpload(ctx, c, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateUpload201JSONResponse(out), nil
}
