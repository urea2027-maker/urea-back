// Package devauth is a login for local development and tests: an in-memory list of users and tokens
// signed with a random key. It must never run in production, so it is not imported by cmd/lambda
// and cmd/server refuses to use it when APP_ENV=prod.
package devauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
)

// DemoPassword is the password of every demo user (same as the front-end mock).
const DemoPassword = "Urea1234"

type User struct {
	Claims    auth.Claims
	Password  string
	Disabled  bool
	CreatedAt time.Time
}

// DemoUsers mirrors MOCK_USERS of the front-end, so the web app works against a local server.
func DemoUsers() []User {
	mk := func(id, name, email string, role api.Role) User {
		return User{Password: DemoPassword, CreatedAt: time.Now().UTC(), Claims: auth.Claims{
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
	mu    sync.RWMutex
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
	return &Auth{users: append([]User(nil), users...), key: key, now: time.Now, ttl: 8 * time.Hour}
}

func (a *Auth) Login(_ context.Context, email, password string) (auth.LoginResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var found *User
	a.mu.RLock()
	for i := range a.users {
		if !a.users[i].Disabled && strings.ToLower(a.users[i].Claims.Email) == email {
			user := a.users[i]
			found = &user
			break
		}
	}
	a.mu.RUnlock()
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
	a.mu.RLock()
	active := false
	for _, user := range a.users {
		if user.Claims.UserID == c.UserID && !user.Disabled {
			active = true
			break
		}
	}
	a.mu.RUnlock()
	if !active {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	return c, nil
}

var _ interface {
	List(context.Context, string) ([]auth.ManagedUser, error)
	Create(context.Context, string, string, string, string, api.Role) (auth.ManagedUser, error)
	Update(context.Context, string, string, string, string, string, api.Role) (auth.ManagedUser, error)
	Disable(context.Context, string, string) error
	Enable(context.Context, string, string) error
	Delete(context.Context, string, string) error
} = (*Auth)(nil)

func (a *Auth) managed(user User) auth.ManagedUser {
	parts := strings.Fields(user.Claims.Name)
	firstName, lastName := "", ""
	if len(parts) > 0 {
		firstName, lastName = parts[0], strings.Join(parts[1:], " ")
	}
	return auth.ManagedUser{
		ID: user.Claims.UserID, Username: user.Claims.Email, CompanyID: user.Claims.CompanyID,
		FirstName: firstName, LastName: lastName, Email: user.Claims.Email, Role: user.Claims.Role,
		CreatedAt: user.CreatedAt, Enabled: !user.Disabled,
	}
}

func (a *Auth) List(_ context.Context, companyID string) ([]auth.ManagedUser, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	users := make([]auth.ManagedUser, 0, len(a.users))
	for _, user := range a.users {
		if user.Claims.CompanyID == companyID {
			users = append(users, a.managed(user))
		}
	}
	return users, nil
}

func (a *Auth) Create(_ context.Context, companyID, firstName, lastName, email string, role api.Role) (auth.ManagedUser, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, user := range a.users {
		if strings.EqualFold(user.Claims.Email, email) {
			return auth.ManagedUser{}, auth.ErrUserExists
		}
	}
	user := User{
		Password: DemoPassword, CreatedAt: time.Now().UTC(),
		Claims: auth.Claims{
			UserID: uuid.NewString(), Name: strings.TrimSpace(firstName + " " + lastName), Email: email,
			Role: role, CompanyID: companyID,
		},
	}
	a.users = append(a.users, user)
	return a.managed(user), nil
}

func (a *Auth) Update(_ context.Context, companyID, userID, firstName, lastName, email string, role api.Role) (auth.ManagedUser, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.users {
		if a.users[i].Claims.UserID == userID && a.users[i].Claims.CompanyID == companyID {
			for j, existing := range a.users {
				if j != i && strings.EqualFold(existing.Claims.Email, email) {
					return auth.ManagedUser{}, auth.ErrUserExists
				}
			}
			a.users[i].Claims.Name = strings.TrimSpace(firstName + " " + lastName)
			a.users[i].Claims.Email = email
			a.users[i].Claims.Role = role
			return a.managed(a.users[i]), nil
		}
	}
	return auth.ManagedUser{}, auth.ErrManagedUserNotFound
}

func (a *Auth) setDisabled(companyID, userID string, disabled bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.users {
		if a.users[i].Claims.UserID == userID && a.users[i].Claims.CompanyID == companyID {
			a.users[i].Disabled = disabled
			return nil
		}
	}
	return auth.ErrManagedUserNotFound
}

func (a *Auth) Disable(_ context.Context, companyID, userID string) error {
	return a.setDisabled(companyID, userID, true)
}

func (a *Auth) Enable(_ context.Context, companyID, userID string) error {
	return a.setDisabled(companyID, userID, false)
}

func (a *Auth) Delete(_ context.Context, companyID, userID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.users {
		if a.users[i].Claims.UserID == userID && a.users[i].Claims.CompanyID == companyID {
			a.users = append(a.users[:i], a.users[i+1:]...)
			return nil
		}
	}
	return auth.ErrManagedUserNotFound
}
