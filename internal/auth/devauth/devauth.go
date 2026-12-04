// Package devauth is a login for local development and tests: a fixed list of users and tokens
// signed with a random key. It must never run in production, so it is not imported by cmd/lambda
// and cmd/server refuses to use it when APP_ENV=prod.
package devauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
)

// DemoPassword is the password of every demo user (same as the front-end mock).
const DemoPassword = "Urea1234"

type User struct {
	Claims   auth.Claims
	Password string
}

// DemoUsers mirrors MOCK_USERS of the front-end, so the web app works against a local server.
func DemoUsers() []User {
	mk := func(id, name, email string, role api.Role) User {
		return User{Password: DemoPassword, Claims: auth.Claims{
			UserID: id, Name: name, Email: email, Role: role, CompanyID: "white-martins",
		}}
	}
	return []User{
		mk("demo-user", "Demo Urea", "demo@urea.com", api.RoleAdmin),
		mk("driver-user", "Driver Urea", "driver@urea.com", api.RoleDriver),
		mk("maintenance-user", "Maintenance Urea", "maintenance@urea.com", api.RoleMaintenance),
	}
}

type Auth struct {
	users []User
	key   []byte
	now   func() time.Time
	ttl   time.Duration
}

var _ auth.Authenticator = (*Auth)(nil)

// New creates the authenticator. The signing key is random, so tokens stop working on restart.
func New(users []User) *Auth {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return &Auth{users: users, key: key, now: time.Now, ttl: 8 * time.Hour}
}

func (a *Auth) Login(_ context.Context, email, password string) (auth.LoginResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var found *User
	for i := range a.users {
		if strings.ToLower(a.users[i].Claims.Email) == email {
			found = &a.users[i]
		}
	}
	// Always compare, so a wrong email and a wrong password take the same time.
	want := DemoPassword
	if found != nil {
		want = found.Password
	}
	ok := subtle.ConstantTimeCompare([]byte(password), []byte(want)) == 1
	if found == nil || !ok {
		return auth.LoginResult{}, auth.ErrInvalidCredentials
	}
	c := found.Claims
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": c.UserID, "name": c.Name, "email": c.Email, "role": string(c.Role), "company": c.CompanyID,
		"exp": a.now().Add(a.ttl).Unix(), "iat": a.now().Unix(),
	})
	signed, err := tok.SignedString(a.key)
	if err != nil {
		return auth.LoginResult{}, err
	}
	session := api.Session{Token: signed, User: c.User()}
	return auth.LoginResult{Session: &session}, nil
}

func (a *Auth) CompleteNewPassword(_ context.Context, _ auth.PasswordChallenge, _ string) (api.Session, error) {
	return api.Session{}, auth.ErrInvalidChallenge
}

func (a *Auth) Verify(_ context.Context, token string) (auth.Claims, error) {
	parsed, err := jwt.Parse(token, func(*jwt.Token) (any, error) { return a.key, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(a.now))
	if err != nil || !parsed.Valid {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	m, _ := parsed.Claims.(jwt.MapClaims)
	str := func(k string) string { s, _ := m[k].(string); return s }
	c := auth.Claims{
		UserID: str("sub"), Name: str("name"), Email: str("email"), Role: api.Role(str("role")), CompanyID: str("company"),
	}
	if c.UserID == "" || c.CompanyID == "" || !auth.ValidRole(c.Role) {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	return c, nil
}
