package cognito

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
)

type fakeUserAdmin struct {
	users       []types.UserType
	listErr     error
	createInput *cognitoidentityprovider.AdminCreateUserInput
	createOut   *cognitoidentityprovider.AdminCreateUserOutput
	createErr   error
	updateInput *cognitoidentityprovider.AdminUpdateUserAttributesInput
	updateErr   error
	disableIn   *cognitoidentityprovider.AdminDisableUserInput
	deleteIn    *cognitoidentityprovider.AdminDeleteUserInput
}

func (f *fakeUserAdmin) ListUsers(_ context.Context, _ *cognitoidentityprovider.ListUsersInput, _ ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.ListUsersOutput, error) {
	return &cognitoidentityprovider.ListUsersOutput{Users: f.users}, f.listErr
}

func (f *fakeUserAdmin) AdminCreateUser(_ context.Context, in *cognitoidentityprovider.AdminCreateUserInput, _ ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminCreateUserOutput, error) {
	f.createInput = in
	return f.createOut, f.createErr
}

func (f *fakeUserAdmin) AdminUpdateUserAttributes(_ context.Context, in *cognitoidentityprovider.AdminUpdateUserAttributesInput, _ ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminUpdateUserAttributesOutput, error) {
	f.updateInput = in
	return &cognitoidentityprovider.AdminUpdateUserAttributesOutput{}, f.updateErr
}

func (f *fakeUserAdmin) AdminDisableUser(_ context.Context, in *cognitoidentityprovider.AdminDisableUserInput, _ ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminDisableUserOutput, error) {
	f.disableIn = in
	return &cognitoidentityprovider.AdminDisableUserOutput{}, nil
}

func (f *fakeUserAdmin) AdminEnableUser(context.Context, *cognitoidentityprovider.AdminEnableUserInput, ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminEnableUserOutput, error) {
	return &cognitoidentityprovider.AdminEnableUserOutput{}, nil
}

func (f *fakeUserAdmin) AdminDeleteUser(_ context.Context, in *cognitoidentityprovider.AdminDeleteUserInput, _ ...func(*cognitoidentityprovider.Options)) (*cognitoidentityprovider.AdminDeleteUserOutput, error) {
	f.deleteIn = in
	return &cognitoidentityprovider.AdminDeleteUserOutput{}, nil
}

func fakeCognitoUser(username, id, company string, role api.Role) types.UserType {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return types.UserType{
		Username: aws.String(username), Enabled: true, UserCreateDate: &created,
		Attributes: []types.AttributeType{
			{Name: aws.String("sub"), Value: aws.String(id)},
			{Name: aws.String("custom:companyId"), Value: aws.String(company)},
			{Name: aws.String("custom:role"), Value: aws.String(string(role))},
			{Name: aws.String("email"), Value: aws.String(username)},
			{Name: aws.String("given_name"), Value: aws.String("Ana")},
			{Name: aws.String("family_name"), Value: aws.String("Pérez")},
		},
	}
}

func TestUserDirectoryScopesAndInvites(t *testing.T) {
	created := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	admin := fakeCognitoUser("admin@example.com", "admin-1", "white-martins", api.RoleAdmin)
	other := fakeCognitoUser("other@example.com", "other-1", "other-company", api.RoleDriver)
	idp := &fakeUserAdmin{
		users: []types.UserType{admin, other},
		createOut: &cognitoidentityprovider.AdminCreateUserOutput{User: func() *types.UserType {
			user := fakeCognitoUser("new@example.com", "new-1", "white-martins", api.RoleDriver)
			user.UserCreateDate = &created
			return &user
		}()},
	}
	directory, err := NewUserDirectory(pool, idp)
	if err != nil {
		t.Fatal(err)
	}
	users, err := directory.List(context.Background(), "white-martins")
	if err != nil || len(users) != 1 || users[0].ID != "admin-1" {
		t.Fatalf("scoped users %+v, error %v", users, err)
	}
	createdUser, err := directory.Create(context.Background(), "white-martins", "New", "Driver", "new@example.com", api.RoleDriver)
	if err != nil || createdUser.ID != "new-1" || createdUser.CreatedAt != created {
		t.Fatalf("created user %+v, error %v", createdUser, err)
	}
	if idp.createInput == nil || aws.ToString(idp.createInput.UserPoolId) != pool || aws.ToString(idp.createInput.Username) != "new@example.com" ||
		len(idp.createInput.DesiredDeliveryMediums) != 1 || idp.createInput.DesiredDeliveryMediums[0] != types.DeliveryMediumTypeEmail {
		t.Fatalf("invitation input %+v", idp.createInput)
	}
	attributes := make(map[string]string)
	for _, attr := range idp.createInput.UserAttributes {
		attributes[aws.ToString(attr.Name)] = aws.ToString(attr.Value)
	}
	if attributes["custom:companyId"] != "white-martins" || attributes["custom:role"] != "driver" || attributes["given_name"] != "New" {
		t.Fatalf("invitation attributes %+v", attributes)
	}
}

func TestUserDirectoryFindsBySubjectAndReportsMissingUsers(t *testing.T) {
	idp := &fakeUserAdmin{users: []types.UserType{fakeCognitoUser("ana@example.com", "subject-1", "white-martins", api.RoleMaintenance)}}
	directory, err := NewUserDirectory(pool, idp)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := directory.Update(context.Background(), "white-martins", "subject-1", "Ana María", "Pérez", "new@example.com", api.RoleDriver)
	if err != nil || updated.Email != "new@example.com" || updated.Role != api.RoleDriver {
		t.Fatalf("updated user %+v, error %v", updated, err)
	}
	if aws.ToString(idp.updateInput.Username) != "ana@example.com" {
		t.Fatalf("update used username %q", aws.ToString(idp.updateInput.Username))
	}
	if _, err := directory.Update(context.Background(), "other-company", "subject-1", "x", "y", "x@y.com", api.RoleDriver); !errors.Is(err, auth.ErrManagedUserNotFound) {
		t.Fatalf("cross-company update error %v", err)
	}
	if err := directory.Disable(context.Background(), "white-martins", "subject-1"); err != nil || aws.ToString(idp.disableIn.Username) != "ana@example.com" {
		t.Fatalf("disable request %+v, error %v", idp.disableIn, err)
	}
	if err := directory.Delete(context.Background(), "white-martins", "subject-1"); err != nil || aws.ToString(idp.deleteIn.Username) != "ana@example.com" {
		t.Fatalf("delete request %+v, error %v", idp.deleteIn, err)
	}
}

func TestUserDirectoryMapsDuplicateEmail(t *testing.T) {
	idp := &fakeUserAdmin{createErr: &types.UsernameExistsException{}}
	directory, err := NewUserDirectory(pool, idp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := directory.Create(context.Background(), "white-martins", "Ana", "Pérez", "ana@example.com", api.RoleDriver); !errors.Is(err, auth.ErrUserExists) {
		t.Fatalf("duplicate email error %v", err)
	}
}
