// Package cognito is the production Authenticator. Passwords never reach this code's storage: Amazon
// Cognito checks them, locks accounts after repeated failures and owns password recovery. The API
// receives Cognito's ID token and verifies it on every request against the pool's public keys.
//
// The pool must give each user the custom attributes `custom:role` and `custom:companyId`. A token
// without them is rejected: the API never guesses a role or a company.
package cognito

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
	"github.com/golang-jwt/jwt/v5"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/store"
)

// IDP is the part of the Cognito client this package uses.
type IDP interface {
	InitiateAuth(ctx context.Context, in *cognitoidentityprovider.InitiateAuthInput,
		opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.InitiateAuthOutput, error)
	RespondToAuthChallenge(ctx context.Context, in *cognitoidentityprovider.RespondToAuthChallengeInput,
		opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.RespondToAuthChallengeOutput, error)
}

type Config struct {
	Region     string
	UserPoolID string
	ClientID   string // an app client WITHOUT secret, with USER_PASSWORD_AUTH enabled
	Client     IDP
	Log        *slog.Logger
	// JWKSURL and Now exist for tests; leave them empty in production.
	JWKSURL string
	Now     func() time.Time
}

type Auth struct {
	cfg    Config
	issuer string
	log    *slog.Logger

	mu   sync.Mutex
	keys keyfunc.Keyfunc
}

var _ auth.Authenticator = (*Auth)(nil)

func New(cfg Config) (*Auth, error) {
	if cfg.Region == "" || cfg.UserPoolID == "" || cfg.ClientID == "" || cfg.Client == nil {
		return nil, errors.New("cognito: region, user pool id, client id and client are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	issuer := fmt.Sprintf("https://cognito-idp.%s.amazonaws.com/%s", cfg.Region, cfg.UserPoolID)
	if cfg.JWKSURL == "" {
		cfg.JWKSURL = issuer + "/.well-known/jwks.json"
	}
	return &Auth{cfg: cfg, issuer: issuer, log: cfg.Log}, nil
}

// keyfunc loads the public keys on first use (and again after a failure), so a cold start never
// fails just because the keys could not be fetched yet.
func (a *Auth) keyfunc(ctx context.Context) (keyfunc.Keyfunc, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.keys != nil {
		return a.keys, nil
	}
	k, err := keyfunc.NewDefaultCtx(ctx, []string{a.cfg.JWKSURL})
	if err != nil {
		return nil, fmt.Errorf("cognito: loading signing keys: %w", err)
	}
	a.keys = k
	return k, nil
}

func (a *Auth) Login(ctx context.Context, email, password string) (auth.LoginResult, error) {
	out, err := a.cfg.Client.InitiateAuth(ctx, &cognitoidentityprovider.InitiateAuthInput{
		AuthFlow:       types.AuthFlowTypeUserPasswordAuth,
		ClientId:       &a.cfg.ClientID,
		AuthParameters: map[string]string{"USERNAME": strings.TrimSpace(email), "PASSWORD": password},
	})
	if err != nil {
		var (
			notAuthorized *types.NotAuthorizedException
			notFound      *types.UserNotFoundException
			notConfirmed  *types.UserNotConfirmedException
			resetNeeded   *types.PasswordResetRequiredException
			tooMany       *types.TooManyRequestsException
			limit         *types.LimitExceededException
		)
		switch {
		case errors.As(err, &notAuthorized), errors.As(err, &notFound), errors.As(err, &notConfirmed), errors.As(err, &resetNeeded):
			return auth.LoginResult{}, auth.ErrInvalidCredentials
		case errors.As(err, &tooMany), errors.As(err, &limit):
			return auth.LoginResult{}, auth.ErrRateLimited
		}
		return auth.LoginResult{}, fmt.Errorf("cognito: sign in: %w", err)
	}
	if out.AuthenticationResult != nil && out.AuthenticationResult.IdToken != nil {
		session, err := a.sessionFromIDToken(ctx, *out.AuthenticationResult.IdToken)
		if err != nil {
			return auth.LoginResult{}, err
		}
		return auth.LoginResult{Session: &session}, nil
	}
	if out.ChallengeName == types.ChallengeNameTypeNewPasswordRequired {
		if out.Session == nil || *out.Session == "" {
			return auth.LoginResult{}, errors.New("cognito: new-password challenge did not include a session")
		}
		username := strings.TrimSpace(out.ChallengeParameters["USER_ID_FOR_SRP"])
		if username == "" {
			username = strings.TrimSpace(out.ChallengeParameters["USERNAME"])
		}
		if username == "" {
			username = strings.TrimSpace(email)
		}
		challenge := auth.PasswordChallenge{Username: username, Session: *out.Session}
		return auth.LoginResult{Challenge: &challenge}, nil
	}
	a.log.Warn("cognito: sign in ended in an unsupported challenge", "challenge", string(out.ChallengeName))
	return auth.LoginResult{}, auth.ErrInvalidCredentials
}

func (a *Auth) CompleteNewPassword(ctx context.Context, challenge auth.PasswordChallenge, newPassword string) (api.Session, error) {
	if strings.TrimSpace(challenge.Username) == "" || challenge.Session == "" || newPassword == "" {
		return api.Session{}, auth.ErrInvalidChallenge
	}
	out, err := a.cfg.Client.RespondToAuthChallenge(ctx, &cognitoidentityprovider.RespondToAuthChallengeInput{
		ChallengeName: types.ChallengeNameTypeNewPasswordRequired,
		ClientId:      &a.cfg.ClientID,
		Session:       &challenge.Session,
		ChallengeResponses: map[string]string{
			"USERNAME":     challenge.Username,
			"NEW_PASSWORD": newPassword,
		},
	})
	if err != nil {
		var (
			codeMismatch     *types.CodeMismatchException
			notAuthorized    *types.NotAuthorizedException
			userNotFound     *types.UserNotFoundException
			invalidParameter *types.InvalidParameterException
			invalidPassword  *types.InvalidPasswordException
			tooMany          *types.TooManyRequestsException
			limit            *types.LimitExceededException
		)
		switch {
		case errors.As(err, &invalidPassword):
			return api.Session{}, auth.ErrInvalidPassword
		case errors.As(err, &codeMismatch), errors.As(err, &notAuthorized), errors.As(err, &userNotFound), errors.As(err, &invalidParameter):
			return api.Session{}, auth.ErrInvalidChallenge
		case errors.As(err, &tooMany), errors.As(err, &limit):
			return api.Session{}, auth.ErrRateLimited
		}
		return api.Session{}, fmt.Errorf("cognito: completing new-password challenge: %w", err)
	}
	if out.AuthenticationResult == nil || out.AuthenticationResult.IdToken == nil {
		return api.Session{}, auth.ErrInvalidChallenge
	}
	return a.sessionFromIDToken(ctx, *out.AuthenticationResult.IdToken)
}

func (a *Auth) sessionFromIDToken(ctx context.Context, token string) (api.Session, error) {
	claims, err := a.Verify(ctx, token)
	if err != nil {
		return api.Session{}, fmt.Errorf("cognito: the token that was just issued is not valid: %w", err)
	}
	return api.Session{Token: token, User: claims.User()}, nil
}

func (a *Auth) Verify(ctx context.Context, token string) (auth.Claims, error) {
	kf, err := a.keyfunc(ctx)
	if err != nil {
		return auth.Claims{}, err
	}
	parsed, err := jwt.Parse(token, kf.Keyfunc,
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(a.issuer), jwt.WithAudience(a.cfg.ClientID),
		jwt.WithExpirationRequired(), jwt.WithTimeFunc(a.cfg.Now))
	if err != nil || !parsed.Valid {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	m, _ := parsed.Claims.(jwt.MapClaims)
	str := func(k string) string { s, _ := m[k].(string); return s }
	if str("token_use") != "id" { // never accept an access token in place of an ID token
		return auth.Claims{}, auth.ErrInvalidToken
	}
	c := auth.Claims{
		UserID: str("sub"), Name: str("name"), Email: str("email"), AvatarURL: str("picture"),
		Role: api.Role(str("custom:role")), CompanyID: str("custom:companyId"),
	}
	if c.UserID == "" || !auth.ValidRole(c.Role) || !store.ValidCompany(c.CompanyID) {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	return c, nil
}
