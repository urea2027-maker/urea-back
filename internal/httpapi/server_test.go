package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/service"
	"github.com/urea2027-maker/urea-back/internal/service/servicetest"
	"github.com/urea2027-maker/urea-back/internal/store/memstore"
)

type challengeAuthenticator struct {
	loginResult  auth.LoginResult
	completed    api.Session
	completeErr  error
	gotChallenge auth.PasswordChallenge
	gotPassword  string
}

func (a *challengeAuthenticator) Login(context.Context, string, string) (auth.LoginResult, error) {
	return a.loginResult, nil
}

func (a *challengeAuthenticator) CompleteNewPassword(_ context.Context, challenge auth.PasswordChallenge, password string) (api.Session, error) {
	a.gotChallenge = challenge
	a.gotPassword = password
	return a.completed, a.completeErr
}

func (*challengeAuthenticator) Verify(context.Context, string) (auth.Claims, error) {
	return auth.Claims{}, auth.ErrInvalidToken
}

func TestNewPasswordChallengeHandlers(t *testing.T) {
	challenge := &auth.PasswordChallenge{Username: "canonical-user", Session: "challenge-session"}
	completed := api.Session{
		Token: "id-token",
		User:  api.User{Id: "user-id", Name: "Test Admin", Email: "admin@example.com", Role: api.RoleAdmin, CompanyId: "white-martins"},
	}
	authenticator := &challengeAuthenticator{
		loginResult: auth.LoginResult{Challenge: challenge},
		completed:   completed,
	}
	s := &server{auth: authenticator, svc: service.New(service.Config{Store: memstore.New(), Photos: servicetest.FakePhotos{}})}

	loginResponse, err := s.Login(context.Background(), api.LoginRequestObject{
		Body: &api.LoginRequest{Email: "admin@example.com", Password: "temporary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	loginChallenge, ok := loginResponse.(api.Login202JSONResponse)
	if !ok || loginChallenge.Challenge != "new_password_required" || loginChallenge.Username != challenge.Username || loginChallenge.Session != challenge.Session {
		t.Fatalf("unexpected login response: %#v", loginResponse)
	}

	passwordResponse, err := s.CompleteNewPassword(context.Background(), api.CompleteNewPasswordRequestObject{
		Body: &api.NewPasswordRequest{Username: challenge.Username, Session: challenge.Session, NewPassword: "Str0ngNewPassw0rd!"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := passwordResponse.(api.CompleteNewPassword200JSONResponse); !ok || api.Session(got).Token != completed.Token {
		t.Fatalf("unexpected password-change response: %#v", passwordResponse)
	}
	if authenticator.gotChallenge != *challenge || authenticator.gotPassword != "Str0ngNewPassw0rd!" {
		t.Fatalf("unexpected completion request: challenge=%+v password=%q", authenticator.gotChallenge, authenticator.gotPassword)
	}
}

func TestCompleteNewPasswordMapsInvalidChallenge(t *testing.T) {
	s := &server{auth: &challengeAuthenticator{completeErr: auth.ErrInvalidChallenge}}
	response, err := s.CompleteNewPassword(context.Background(), api.CompleteNewPasswordRequestObject{
		Body: &api.NewPasswordRequest{Username: "u", Session: "expired", NewPassword: "Str0ngNewPassw0rd!"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := response.(api.CompleteNewPassword401JSONResponse); !ok {
		t.Fatalf("unexpected response: %#v", response)
	}

	s.auth = &challengeAuthenticator{completeErr: auth.ErrInvalidPassword}
	response, err = s.CompleteNewPassword(context.Background(), api.CompleteNewPasswordRequestObject{
		Body: &api.NewPasswordRequest{Username: "u", Session: "session", NewPassword: "weak"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := response.(api.CompleteNewPassword422JSONResponse); !ok {
		t.Fatalf("unexpected response: %#v", response)
	}

	s.auth = &challengeAuthenticator{completeErr: errors.New("unexpected")}
	if _, err = s.CompleteNewPassword(context.Background(), api.CompleteNewPasswordRequestObject{
		Body: &api.NewPasswordRequest{Username: "u", Session: "session", NewPassword: "Str0ngNewPassw0rd!"},
	}); err == nil {
		t.Fatal("unexpected completion errors must remain visible")
	}
}
