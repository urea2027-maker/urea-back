package service

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"sort"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

var adminPhonePattern = regexp.MustCompile(`^[0-9]{8,15}$`)
var adminEmailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func (s *Service) UserWithProfileAvatar(ctx context.Context, user api.User) (api.User, error) {
	profile, err := s.store.GetUser(ctx, user.CompanyId, user.Id)
	if errors.Is(err, store.ErrNotFound) {
		return user, nil
	}
	if err != nil {
		return api.User{}, err
	}
	if profile.Item.AvatarPhoto == "" {
		return user, nil
	}
	url, err := s.photos.URL(ctx, profile.Item.AvatarPhoto)
	if err != nil {
		return api.User{}, fmt.Errorf("service: signing session avatar: %w", err)
	}
	user.AvatarUrl = &url
	return user, nil
}

func normalizeAdminUser(in api.SaveAdminUser) (api.SaveAdminUser, error) {
	in.FirstName = strings.TrimSpace(in.FirstName)
	in.LastName = strings.TrimSpace(in.LastName)
	in.Email = openapi_types.Email(strings.ToLower(strings.TrimSpace(string(in.Email))))
	in.Phone = strings.TrimSpace(in.Phone)
	if in.FirstName == "" || len([]rune(in.FirstName)) > 80 || in.LastName == "" || len([]rune(in.LastName)) > 80 {
		return in, fail(ErrInvalid, "first and last name are required and must not exceed 80 characters")
	}
	parsedEmail, err := mail.ParseAddress(string(in.Email))
	if err != nil || parsedEmail.Address != string(in.Email) || !adminEmailPattern.MatchString(string(in.Email)) || len(in.Email) > 254 {
		return in, fail(ErrInvalid, "email is invalid")
	}
	if !adminPhonePattern.MatchString(in.Phone) {
		return in, fail(ErrInvalid, "phone must contain 8 to 15 international digits")
	}
	if !auth.ValidRole(in.Role) {
		return in, fail(ErrInvalid, "role is invalid")
	}
	if in.RemoveAvatar != nil && *in.RemoveAvatar && in.AvatarPhotoRef != nil && *in.AvatarPhotoRef != "" {
		return in, fail(ErrInvalid, "avatar cannot be replaced and removed in the same request")
	}
	return in, nil
}

func (s *Service) validateAvatar(companyID string, in api.SaveAdminUser) error {
	if in.AvatarPhotoRef == nil {
		return nil
	}
	if *in.AvatarPhotoRef == "" {
		return fail(ErrInvalid, "avatar reference")
	}
	if err := s.photos.Validate(companyID, *in.AvatarPhotoRef); err != nil {
		return fail(ErrInvalid, "avatar reference")
	}
	return nil
}

func fullName(first, last string) string { return strings.TrimSpace(first + " " + last) }

func profileFrom(user auth.ManagedUser, in api.SaveAdminUser, avatar string) model.UserProfile {
	return model.UserProfile{
		ID: user.ID, Name: fullName(in.FirstName, in.LastName), FirstName: in.FirstName, LastName: in.LastName,
		Email: string(in.Email), Role: in.Role, Phone: in.Phone, AvatarPhoto: avatar,
		CreatedAt: user.CreatedAt,
	}
}

func (s *Service) adminUserView(ctx context.Context, user auth.ManagedUser, profile *model.UserProfile) (api.AdminUser, error) {
	firstName, lastName, phone := user.FirstName, user.LastName, ""
	createdAt := user.CreatedAt
	var avatar *string
	if profile != nil {
		if profile.FirstName != "" {
			firstName = profile.FirstName
		}
		if profile.LastName != "" {
			lastName = profile.LastName
		}
		if firstName == "" && lastName == "" && profile.Name != "" {
			parts := strings.Fields(profile.Name)
			if len(parts) > 0 {
				firstName = parts[0]
				lastName = strings.Join(parts[1:], " ")
			}
		}
		phone = profile.Phone
		if !profile.CreatedAt.IsZero() {
			createdAt = profile.CreatedAt
		}
		if profile.AvatarPhoto != "" {
			url, err := s.photos.URL(ctx, profile.AvatarPhoto)
			if err != nil {
				return api.AdminUser{}, fmt.Errorf("service: signing user avatar: %w", err)
			}
			avatar = &url
		}
	}
	if createdAt.IsZero() {
		createdAt = s.now()
	}
	return api.AdminUser{
		Id: user.ID, FirstName: firstName, LastName: lastName, Email: openapi_types.Email(user.Email),
		Phone: phone, Role: user.Role, AvatarUrl: avatar, CreatedAt: createdAt,
	}, nil
}

func (s *Service) ListAdminUsers(ctx context.Context, c auth.Claims) (api.AdminUserList, error) {
	if s.users == nil {
		return api.AdminUserList{}, errors.New("service: user directory is unavailable")
	}
	users, err := s.users.List(ctx, c.CompanyID)
	if err != nil {
		return api.AdminUserList{}, err
	}
	profiles, err := s.store.ListUserProfiles(ctx, c.CompanyID)
	if err != nil {
		return api.AdminUserList{}, err
	}
	profilesByID := make(map[string]model.UserProfile, len(profiles))
	for _, profile := range profiles {
		profilesByID[profile.ID] = profile
	}
	out := api.AdminUserList{Users: make([]api.AdminUser, 0, len(users))}
	for _, user := range users {
		var profile *model.UserProfile
		if found, ok := profilesByID[user.ID]; ok {
			profile = &found
		}
		view, err := s.adminUserView(ctx, user, profile)
		if err != nil {
			return api.AdminUserList{}, err
		}
		out.Users = append(out.Users, view)
	}
	sort.Slice(out.Users, func(i, j int) bool { return out.Users[i].CreatedAt.After(out.Users[j].CreatedAt) })
	return out, nil
}

func (s *Service) CreateAdminUser(ctx context.Context, c auth.Claims, raw api.SaveAdminUser) (api.AdminUser, error) {
	if s.users == nil {
		return api.AdminUser{}, errors.New("service: user directory is unavailable")
	}
	in, err := normalizeAdminUser(raw)
	if err != nil {
		return api.AdminUser{}, err
	}
	if in.RemoveAvatar != nil && *in.RemoveAvatar {
		return api.AdminUser{}, fail(ErrInvalid, "a new user cannot remove an avatar that does not exist")
	}
	if err := s.validateAvatar(c.CompanyID, in); err != nil {
		return api.AdminUser{}, err
	}
	user, err := s.users.Create(ctx, c.CompanyID, in.FirstName, in.LastName, string(in.Email), in.Role)
	if err != nil {
		if errors.Is(err, auth.ErrUserExists) {
			return api.AdminUser{}, fail(ErrBlocked, "email already exists")
		}
		return api.AdminUser{}, err
	}
	createdAt := user.CreatedAt
	if createdAt.IsZero() {
		createdAt = s.now()
		user.CreatedAt = createdAt
	}
	avatar := ""
	if in.AvatarPhotoRef != nil {
		avatar = *in.AvatarPhotoRef
	}
	profile := profileFrom(user, in, avatar)
	if err := s.store.Commit(ctx, c.CompanyID, store.Writes{Users: []store.Put[model.UserProfile]{{Item: profile}}}); err != nil {
		if cleanupErr := s.users.Delete(ctx, c.CompanyID, user.ID); cleanupErr != nil {
			s.log.Error("user creation compensation failed", "user", user.ID, "err", cleanupErr)
			return api.AdminUser{}, fmt.Errorf("save user profile: %w; Cognito cleanup failed: %v", err, cleanupErr)
		}
		return api.AdminUser{}, fmt.Errorf("save user profile: %w", err)
	}
	return s.adminUserView(ctx, user, &profile)
}

func (s *Service) UpdateAdminUser(ctx context.Context, c auth.Claims, userID string, raw api.SaveAdminUser) (api.AdminUser, error) {
	if s.users == nil {
		return api.AdminUser{}, errors.New("service: user directory is unavailable")
	}
	if !store.ValidID(userID) {
		return api.AdminUser{}, fail(ErrNotFound, "user")
	}
	in, err := normalizeAdminUser(raw)
	if err != nil {
		return api.AdminUser{}, err
	}
	if err := s.validateAvatar(c.CompanyID, in); err != nil {
		return api.AdminUser{}, err
	}
	old, err := s.users.List(ctx, c.CompanyID)
	if err != nil {
		return api.AdminUser{}, err
	}
	var previous auth.ManagedUser
	found := false
	for _, user := range old {
		if user.ID == userID {
			previous, found = user, true
			break
		}
	}
	if !found {
		return api.AdminUser{}, fail(ErrNotFound, "user")
	}
	if !strings.EqualFold(string(in.Email), previous.Email) {
		return api.AdminUser{}, fail(ErrInvalid, "email cannot be changed without user verification")
	}
	in.Email = openapi_types.Email(previous.Email)
	if previous.Enabled && previous.Role == api.RoleAdmin && in.Role != api.RoleAdmin {
		admins := 0
		for _, user := range old {
			if user.Enabled && user.Role == api.RoleAdmin {
				admins++
			}
		}
		if admins <= 1 {
			return api.AdminUser{}, fail(ErrBlocked, "the last company administrator cannot lose admin role")
		}
	}
	profileVersion, profileErr := s.store.GetUser(ctx, c.CompanyID, userID)
	if profileErr != nil && !errors.Is(profileErr, store.ErrNotFound) {
		return api.AdminUser{}, profileErr
	}
	profile := model.UserProfile{ID: userID, CreatedAt: previous.CreatedAt}
	version := int64(0)
	if profileErr == nil {
		profile, version = profileVersion.Item, profileVersion.Version
	}
	if profile.CreatedAt.IsZero() {
		profile.CreatedAt = previous.CreatedAt
	}
	profile.FirstName, profile.LastName = in.FirstName, in.LastName
	profile.Name, profile.Email, profile.Role, profile.Phone = fullName(in.FirstName, in.LastName), string(in.Email), in.Role, in.Phone
	if in.AvatarPhotoRef != nil {
		profile.AvatarPhoto = *in.AvatarPhotoRef
	}
	if in.RemoveAvatar != nil && *in.RemoveAvatar {
		profile.AvatarPhoto = ""
	}
	updated, err := s.users.Update(ctx, c.CompanyID, userID, in.FirstName, in.LastName, string(in.Email), in.Role)
	if err != nil {
		if errors.Is(err, auth.ErrUserExists) {
			return api.AdminUser{}, fail(ErrBlocked, "email already exists")
		}
		if errors.Is(err, auth.ErrManagedUserNotFound) {
			return api.AdminUser{}, fail(ErrNotFound, "user")
		}
		return api.AdminUser{}, err
	}
	if err := s.store.Commit(ctx, c.CompanyID, store.Writes{Users: []store.Put[model.UserProfile]{{Item: profile, Version: version}}}); err != nil {
		if _, restoreErr := s.users.Update(ctx, c.CompanyID, userID, previous.FirstName, previous.LastName, previous.Email, previous.Role); restoreErr != nil {
			s.log.Error("user update compensation failed", "user", userID, "err", restoreErr)
			return api.AdminUser{}, fmt.Errorf("save user profile: %w; Cognito restore failed: %v", err, restoreErr)
		}
		return api.AdminUser{}, fmt.Errorf("save user profile: %w", err)
	}
	return s.adminUserView(ctx, updated, &profile)
}

func (s *Service) DeleteAdminUser(ctx context.Context, c auth.Claims, userID string) error {
	if s.users == nil {
		return errors.New("service: user directory is unavailable")
	}
	if !store.ValidID(userID) {
		return fail(ErrNotFound, "user")
	}
	users, err := s.users.List(ctx, c.CompanyID)
	if err != nil {
		return err
	}
	var target auth.ManagedUser
	found, admins := false, 0
	for _, user := range users {
		if user.Enabled && user.Role == api.RoleAdmin {
			admins++
		}
		if user.ID == userID {
			target, found = user, true
		}
	}
	if !found {
		return fail(ErrNotFound, "user")
	}
	if userID == c.UserID {
		return fail(ErrInvalid, "an administrator cannot delete their own account")
	}
	if target.Enabled && target.Role == api.RoleAdmin && admins <= 1 {
		return fail(ErrBlocked, "the last company administrator cannot be deleted")
	}
	orders, err := s.store.ListOrdersByDriver(ctx, c.CompanyID, userID)
	if err != nil {
		return err
	}
	for _, order := range orders {
		if order.Status != api.ServiceOrderStatusReleased {
			return fail(ErrBlocked, "driver has an active service order")
		}
	}
	var deletes []store.Delete
	profile, profileErr := s.store.GetUser(ctx, c.CompanyID, userID)
	if profileErr == nil {
		deletes = append(deletes, store.Delete{Kind: store.DeleteUser, ID: userID, Version: profile.Version})
	} else if !errors.Is(profileErr, store.ErrNotFound) {
		return profileErr
	}
	driver, driverErr := s.store.GetDriver(ctx, c.CompanyID, userID)
	if driverErr == nil {
		deletes = append(deletes, store.Delete{Kind: store.DeleteDriver, ID: userID, Version: driver.Version})
	} else if !errors.Is(driverErr, store.ErrNotFound) {
		return driverErr
	}
	if err := s.users.Disable(ctx, c.CompanyID, userID); err != nil {
		if errors.Is(err, auth.ErrManagedUserNotFound) {
			return fail(ErrNotFound, "user")
		}
		return err
	}
	if len(deletes) > 0 {
		if err := s.store.Commit(ctx, c.CompanyID, store.Writes{Deletes: deletes}); err != nil {
			if restoreErr := s.users.Enable(ctx, c.CompanyID, userID); restoreErr != nil {
				s.log.Error("user deletion compensation failed", "user", userID, "err", restoreErr)
				return fmt.Errorf("remove user data: %w; Cognito re-enable failed: %v", err, restoreErr)
			}
			return fmt.Errorf("remove user data: %w", err)
		}
	}
	if err := s.users.Delete(ctx, c.CompanyID, userID); err != nil {
		return fmt.Errorf("delete disabled Cognito user: %w", err)
	}
	return nil
}
