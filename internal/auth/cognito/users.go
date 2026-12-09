package cognito

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
)

type UserAdminIDP interface {
	ListUsers(ctx context.Context, in *cognitoidentityprovider.ListUsersInput, opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.ListUsersOutput, error)
	AdminCreateUser(ctx context.Context, in *cognitoidentityprovider.AdminCreateUserInput, opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminCreateUserOutput, error)
	AdminUpdateUserAttributes(ctx context.Context, in *cognitoidentityprovider.AdminUpdateUserAttributesInput, opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminUpdateUserAttributesOutput, error)
	AdminDisableUser(ctx context.Context, in *cognitoidentityprovider.AdminDisableUserInput, opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminDisableUserOutput, error)
	AdminEnableUser(ctx context.Context, in *cognitoidentityprovider.AdminEnableUserInput, opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminEnableUserOutput, error)
	AdminDeleteUser(ctx context.Context, in *cognitoidentityprovider.AdminDeleteUserInput, opts ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminDeleteUserOutput, error)
}

type ManagedUser = auth.ManagedUser

type UserDirectory struct {
	poolID string
	client UserAdminIDP
	mu     sync.RWMutex
	users  map[string]ManagedUser
}

func NewUserDirectory(poolID string, client UserAdminIDP) (*UserDirectory, error) {
	if poolID == "" || client == nil {
		return nil, errors.New("cognito: user pool id and admin client are required")
	}
	return &UserDirectory{poolID: poolID, client: client, users: map[string]ManagedUser{}}, nil
}

func attributes(values map[string]string) []types.AttributeType {
	out := make([]types.AttributeType, 0, len(values))
	for name, value := range values {
		out = append(out, types.AttributeType{Name: aws.String(name), Value: aws.String(value)})
	}
	return out
}

func readAttributes(user types.UserType) map[string]string {
	out := make(map[string]string, len(user.Attributes))
	for _, attr := range user.Attributes {
		if attr.Name != nil && attr.Value != nil {
			out[*attr.Name] = *attr.Value
		}
	}
	return out
}

func managedUser(user types.UserType) (ManagedUser, bool) {
	attrs := readAttributes(user)
	role := api.Role(attrs["custom:role"])
	id := attrs["sub"]
	company := attrs["custom:companyId"]
	if id == "" || company == "" || !auth.ValidRole(role) {
		return ManagedUser{}, false
	}
	created := time.Now().UTC()
	if user.UserCreateDate != nil {
		created = user.UserCreateDate.UTC()
	}
	return ManagedUser{
		ID: id, Username: aws.ToString(user.Username), CompanyID: company,
		FirstName: attrs["given_name"], LastName: attrs["family_name"], Email: attrs["email"],
		Role: role, CreatedAt: created, Enabled: user.Enabled,
	}, true
}

func (d *UserDirectory) List(ctx context.Context, companyID string) ([]ManagedUser, error) {
	var out []ManagedUser
	var token *string
	for {
		page, err := d.client.ListUsers(ctx, &cognitoidentityprovider.ListUsersInput{
			UserPoolId: aws.String(d.poolID), Limit: aws.Int32(60), PaginationToken: token,
		})
		if err != nil {
			return nil, fmt.Errorf("cognito: list users: %w", err)
		}
		for _, user := range page.Users {
			managed, ok := managedUser(user)
			if ok && managed.CompanyID == companyID {
				out = append(out, managed)
				d.mu.Lock()
				d.users[managed.ID] = managed
				d.mu.Unlock()
			}
		}
		if page.PaginationToken == nil || *page.PaginationToken == "" {
			return out, nil
		}
		token = page.PaginationToken
	}
}

func (d *UserDirectory) find(ctx context.Context, companyID, userID string) (ManagedUser, error) {
	users, err := d.List(ctx, companyID)
	if err != nil {
		return ManagedUser{}, err
	}
	for _, user := range users {
		if user.ID == userID {
			return user, nil
		}
	}
	d.mu.RLock()
	cached, ok := d.users[userID]
	d.mu.RUnlock()
	if ok && cached.CompanyID == companyID {
		return cached, nil
	}
	return ManagedUser{}, auth.ErrManagedUserNotFound
}

func cognitoAttrs(companyID string, firstName, lastName, email string, role api.Role) []types.AttributeType {
	return attributes(map[string]string{
		"email": email, "given_name": firstName, "family_name": lastName,
		"name":        strings.TrimSpace(firstName + " " + lastName),
		"custom:role": string(role), "custom:companyId": companyID,
	})
}

func (d *UserDirectory) Create(ctx context.Context, companyID, firstName, lastName, email string, role api.Role) (ManagedUser, error) {
	result, err := d.client.AdminCreateUser(ctx, &cognitoidentityprovider.AdminCreateUserInput{
		UserPoolId: aws.String(d.poolID), Username: aws.String(email),
		DesiredDeliveryMediums: []types.DeliveryMediumType{types.DeliveryMediumTypeEmail},
		UserAttributes:         cognitoAttrs(companyID, firstName, lastName, email, role),
	})
	if err != nil {
		var exists *types.UsernameExistsException
		if errors.As(err, &exists) {
			return ManagedUser{}, auth.ErrUserExists
		}
		return ManagedUser{}, fmt.Errorf("cognito: create user: %w", err)
	}
	if result.User == nil {
		return ManagedUser{}, errors.New("cognito: create user returned no user")
	}
	user, ok := managedUser(*result.User)
	if !ok {
		return ManagedUser{}, errors.New("cognito: created user is missing required attributes")
	}
	d.mu.Lock()
	d.users[user.ID] = user
	d.mu.Unlock()
	return user, nil
}

func (d *UserDirectory) Update(ctx context.Context, companyID, userID, firstName, lastName, email string, role api.Role) (ManagedUser, error) {
	user, err := d.find(ctx, companyID, userID)
	if err != nil {
		return ManagedUser{}, err
	}
	_, err = d.client.AdminUpdateUserAttributes(ctx, &cognitoidentityprovider.AdminUpdateUserAttributesInput{
		UserPoolId: aws.String(d.poolID), Username: aws.String(user.Username),
		UserAttributes: cognitoAttrs(companyID, firstName, lastName, email, role),
	})
	if err != nil {
		var notFound *types.UserNotFoundException
		if errors.As(err, &notFound) {
			return ManagedUser{}, auth.ErrManagedUserNotFound
		}
		var exists *types.UsernameExistsException
		if errors.As(err, &exists) {
			return ManagedUser{}, auth.ErrUserExists
		}
		return ManagedUser{}, fmt.Errorf("cognito: update user: %w", err)
	}
	user.FirstName, user.LastName, user.Email, user.Role = firstName, lastName, email, role
	d.mu.Lock()
	d.users[userID] = user
	d.mu.Unlock()
	return user, nil
}

func (d *UserDirectory) Disable(ctx context.Context, companyID, userID string) error {
	user, err := d.find(ctx, companyID, userID)
	if err != nil {
		return err
	}
	_, err = d.client.AdminDisableUser(ctx, &cognitoidentityprovider.AdminDisableUserInput{
		UserPoolId: aws.String(d.poolID), Username: aws.String(user.Username),
	})
	if err != nil {
		return fmt.Errorf("cognito: disable user: %w", err)
	}
	return nil
}

func (d *UserDirectory) Enable(ctx context.Context, companyID, userID string) error {
	user, err := d.find(ctx, companyID, userID)
	if err != nil {
		return err
	}
	_, err = d.client.AdminEnableUser(ctx, &cognitoidentityprovider.AdminEnableUserInput{
		UserPoolId: aws.String(d.poolID), Username: aws.String(user.Username),
	})
	if err != nil {
		return fmt.Errorf("cognito: re-enable user: %w", err)
	}
	return nil
}

func (d *UserDirectory) Delete(ctx context.Context, companyID, userID string) error {
	user, err := d.find(ctx, companyID, userID)
	if err != nil {
		return err
	}
	_, err = d.client.AdminDeleteUser(ctx, &cognitoidentityprovider.AdminDeleteUserInput{
		UserPoolId: aws.String(d.poolID), Username: aws.String(user.Username),
	})
	if err != nil {
		var notFound *types.UserNotFoundException
		if errors.As(err, &notFound) {
			return auth.ErrManagedUserNotFound
		}
		return fmt.Errorf("cognito: delete user: %w", err)
	}
	d.mu.Lock()
	delete(d.users, userID)
	d.mu.Unlock()
	return nil
}
