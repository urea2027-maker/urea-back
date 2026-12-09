// Package auth defines how the API knows who is calling. Two implementations exist: Cognito (the
// real one, package cognito) and a development one with fixed users (package devauth) that is never
// linked into the Lambda binary.
package auth

import (
	"context"
	"errors"
	"time"

	"github.com/urea2027-maker/urea-back/internal/api"
)

var (
	// ErrInvalidCredentials: wrong email or password, or an account that cannot sign in. The two
	// cases are never told apart, so the API cannot be used to find out which emails exist.
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	// ErrRateLimited: too many attempts; the identity provider asked to wait.
	ErrRateLimited = errors.New("auth: too many attempts")
	// ErrInvalidToken: missing, malformed, expired or badly signed token, or one without the claims
	// the API needs (role, company).
	ErrInvalidToken = errors.New("auth: invalid token")
	// ErrInvalidChallenge: the temporary Cognito session expired or cannot complete the challenge.
	ErrInvalidChallenge = errors.New("auth: invalid or expired password challenge")
	// ErrInvalidPassword: the new password does not satisfy the user pool policy.
	ErrInvalidPassword     = errors.New("auth: new password does not satisfy policy")
	ErrUserExists          = errors.New("auth: a user with this email already exists")
	ErrManagedUserNotFound = errors.New("auth: managed user not found")
)

// Claims is who is calling. It only ever comes from a verified token.
type Claims struct {
	UserID    string
	Name      string
	Email     string
	Role      api.Role
	CompanyID string
	AvatarURL string
}

// User is the public view of the claims, used in the login response.
func (c Claims) User() api.User {
	u := api.User{Id: c.UserID, Name: c.Name, Email: c.Email, Role: c.Role, CompanyId: c.CompanyID}
	if c.AvatarURL != "" {
		u.AvatarUrl = &c.AvatarURL
	}
	return u
}

type Authenticator interface {
	Login(ctx context.Context, email, password string) (LoginResult, error)
	CompleteNewPassword(ctx context.Context, challenge PasswordChallenge, newPassword string) (api.Session, error)
	Verify(ctx context.Context, token string) (Claims, error)
}

type LoginResult struct {
	Session   *api.Session
	Challenge *PasswordChallenge
}

type PasswordChallenge struct {
	Username string
	Session  string
}

type ManagedUser struct {
	ID        string
	Username  string
	CompanyID string
	FirstName string
	LastName  string
	Email     string
	Role      api.Role
	CreatedAt time.Time
	Enabled   bool
}

// ValidRole reports whether r is one of the roles of the contract.
func ValidRole(r api.Role) bool {
	return r == api.RoleAdmin || r == api.RoleDriver || r == api.RoleMaintenance
}

type ctxKey struct{}

func WithClaims(ctx context.Context, c Claims) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

func FromContext(ctx context.Context) (Claims, bool) {
	c, ok := ctx.Value(ctxKey{}).(Claims)
	return c, ok
}
