package cognito

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
	"github.com/golang-jwt/jwt/v5"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
)

const (
	region = "us-east-1"
	pool   = "us-east-1_TEST"
	client = "client-123"
)

type fakeIDP struct {
	out *cognitoidentityprovider.InitiateAuthOutput
	err error
	in  *cognitoidentityprovider.InitiateAuthInput
}

func (f *fakeIDP) InitiateAuth(_ context.Context, in *cognitoidentityprovider.InitiateAuthInput,
	_ ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.InitiateAuthOutput, error) {
	f.in = in
	return f.out, f.err
}

type fixture struct {
	key  *rsa.PrivateKey
	auth *Auth
	idp  *fakeIDP
	now  time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
		"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
	}}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)

	f := &fixture{key: key, idp: &fakeIDP{}, now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	f.auth, err = New(Config{Region: region, UserPoolID: pool, ClientID: client, Client: f.idp, JWKSURL: srv.URL,
		Now: func() time.Time { return f.now }})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) token(mutate func(jwt.MapClaims)) string {
	c := jwt.MapClaims{
		"iss": "https://cognito-idp." + region + ".amazonaws.com/" + pool, "aud": client, "token_use": "id",
		"sub": "u-1", "name": "Ana Pérez", "email": "ana@x.com", "custom:role": "maintenance", "custom:companyId": "white-martins",
		"exp": f.now.Add(time.Hour).Unix(), "iat": f.now.Unix(),
	}
	if mutate != nil {
		mutate(c)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(f.key)
	if err != nil {
		panic(err)
	}
	return s
}

func TestVerify(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	c, err := f.auth.Verify(ctx, f.token(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.UserID != "u-1" || c.Role != api.RoleMaintenance || c.CompanyID != "white-martins" || c.Name != "Ana Pérez" {
		t.Fatalf("%+v", c)
	}

	bad := map[string]func(jwt.MapClaims){
		"expired":             func(m jwt.MapClaims) { m["exp"] = f.now.Add(-time.Minute).Unix() },
		"no expiry":           func(m jwt.MapClaims) { delete(m, "exp") },
		"wrong issuer":        func(m jwt.MapClaims) { m["iss"] = "https://evil.example.com" },
		"wrong audience":      func(m jwt.MapClaims) { m["aud"] = "other-client" },
		"access token":        func(m jwt.MapClaims) { m["token_use"] = "access" },
		"no role":             func(m jwt.MapClaims) { delete(m, "custom:role") },
		"unknown role":        func(m jwt.MapClaims) { m["custom:role"] = "superuser" },
		"no company":          func(m jwt.MapClaims) { delete(m, "custom:companyId") },
		"unsafe company":      func(m jwt.MapClaims) { m["custom:companyId"] = "a#b" },
		"no subject":          func(m jwt.MapClaims) { delete(m, "sub") },
		"not yet valid (nbf)": func(m jwt.MapClaims) { m["nbf"] = f.now.Add(time.Hour).Unix() },
	}
	for name, mutate := range bad {
		if _, err := f.auth.Verify(ctx, f.token(mutate)); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: got %v, want ErrInvalidToken", name, err)
		}
	}

	// A token signed with another key, and one that claims no signature at all.
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	forged := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": f.auth.issuer, "aud": client, "token_use": "id",
		"sub": "u", "custom:role": "admin", "custom:companyId": "white-martins", "exp": f.now.Add(time.Hour).Unix()})
	forged.Header["kid"] = "k1"
	s, _ := forged.SignedString(other)
	if _, err := f.auth.Verify(ctx, s); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("forged signature: %v", err)
	}
	none := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"sub": "u", "custom:role": "admin", "custom:companyId": "white-martins"})
	s, _ = none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := f.auth.Verify(ctx, s); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("alg none: %v", err)
	}
	for _, junk := range []string{"", "abc", "a.b.c", "Bearer x"} {
		if _, err := f.auth.Verify(ctx, junk); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%q: %v", junk, err)
		}
	}
}

func TestLogin(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	id := f.token(nil)
	f.idp.out = &cognitoidentityprovider.InitiateAuthOutput{AuthenticationResult: &types.AuthenticationResultType{IdToken: &id}}
	s, err := f.auth.Login(ctx, " ana@x.com ", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if s.Token != id || s.User.Id != "u-1" || s.User.Role != api.RoleMaintenance || s.User.CompanyId != "white-martins" {
		t.Fatalf("%+v", s)
	}
	if f.idp.in.AuthParameters["USERNAME"] != "ana@x.com" || *f.idp.in.ClientId != client {
		t.Fatalf("%+v", f.idp.in)
	}

	cases := map[string]struct {
		err  error
		want error
	}{
		"wrong password": {&types.NotAuthorizedException{}, auth.ErrInvalidCredentials},
		"unknown user":   {&types.UserNotFoundException{}, auth.ErrInvalidCredentials},
		"not confirmed":  {&types.UserNotConfirmedException{}, auth.ErrInvalidCredentials},
		"reset required": {&types.PasswordResetRequiredException{}, auth.ErrInvalidCredentials},
		"too many":       {&types.TooManyRequestsException{}, auth.ErrRateLimited},
		"limit exceeded": {&types.LimitExceededException{}, auth.ErrRateLimited},
	}
	for name, c := range cases {
		f.idp.out, f.idp.err = nil, c.err
		if _, err := f.auth.Login(ctx, "a@x.com", "pw"); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}

	f.idp.err = errors.New("network down")
	_, err = f.auth.Login(ctx, "a@x.com", "pw")
	if err == nil || errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrRateLimited) {
		t.Errorf("an infrastructure error must not look like a wrong password: %v", err)
	}

	f.idp.err = nil
	f.idp.out = &cognitoidentityprovider.InitiateAuthOutput{ChallengeName: types.ChallengeNameTypeNewPasswordRequired}
	if _, err := f.auth.Login(ctx, "a@x.com", "pw"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("challenge: %v", err)
	}

	// Cognito issued a token the API itself cannot accept (no role): do not hand it to the client.
	noRole := f.token(func(m jwt.MapClaims) { delete(m, "custom:role") })
	f.idp.out = &cognitoidentityprovider.InitiateAuthOutput{AuthenticationResult: &types.AuthenticationResultType{IdToken: &noRole}}
	if _, err := f.auth.Login(ctx, "a@x.com", "pw"); err == nil {
		t.Error("a token without role was returned")
	}
}

func TestNewRequiresConfig(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("expected an error")
	}
}
