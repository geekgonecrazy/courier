package controllers

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/core/auth"
	courierv1 "github.com/geekgonecrazy/courier/models/courier/v1"
	"github.com/geekgonecrazy/courier/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// AuthController implements courierv1.AuthServiceServer.
type AuthController struct {
	courierv1.UnimplementedAuthServiceServer
	Store  store.Store
	Keys   *auth.KeySet
	Issuer string // canonical URL, stamped into JWTs
	Cfg    config.AuthConfig
	Cookie CookieOptions
	Now    func() time.Time
}

func NewAuthController(s store.Store, keys *auth.KeySet, issuer string, cfg config.AuthConfig, cookie CookieOptions) *AuthController {
	return &AuthController{Store: s, Keys: keys, Issuer: issuer, Cfg: cfg, Cookie: cookie, Now: time.Now}
}

func (c *AuthController) Register(ctx context.Context, req *courierv1.RegisterRequest) (*courierv1.RegisterResponse, error) {
	if !c.Cfg.RegistrationOpen {
		return nil, status.Error(codes.PermissionDenied, "registration is closed")
	}
	email := strings.TrimSpace(strings.ToLower(req.GetEmail()))
	if email == "" || !strings.Contains(email, "@") {
		return nil, status.Error(codes.InvalidArgument, "valid email is required")
	}
	if len(req.GetPassword()) < 8 {
		return nil, status.Error(codes.InvalidArgument, "password must be at least 8 characters")
	}

	hash, err := auth.HashPassword(req.GetPassword())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "hash password: %v", err)
	}
	u, err := c.Store.Users().Create(ctx, email, hash, strings.TrimSpace(req.GetName()))
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, status.Error(codes.AlreadyExists, "email already registered")
		}
		return nil, status.Errorf(codes.Internal, "create user: %v", err)
	}
	return &courierv1.RegisterResponse{User: userToProto(u)}, nil
}

func (c *AuthController) Login(ctx context.Context, req *courierv1.LoginRequest) (*courierv1.LoginResponse, error) {
	email := strings.TrimSpace(strings.ToLower(req.GetEmail()))
	u, err := c.Store.Users().GetByEmail(ctx, email)
	if err != nil {
		// Don't leak whether the email exists.
		return nil, status.Error(codes.Unauthenticated, "invalid credentials")
	}
	if err := auth.VerifyPassword(u.PasswordHash, req.GetPassword()); err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid credentials")
	}

	if err := c.issueTokens(ctx, u.ID, "", req.GetRememberMe()); err != nil {
		return nil, status.Errorf(codes.Internal, "issue tokens: %v", err)
	}
	return &courierv1.LoginResponse{User: userToProto(u)}, nil
}

func (c *AuthController) Refresh(ctx context.Context, _ *courierv1.RefreshRequest) (*courierv1.RefreshResponse, error) {
	tok := IncomingMetadataValue(ctx, MDRefreshTokenKey)
	if tok == "" {
		return nil, status.Error(codes.Unauthenticated, "no refresh token")
	}
	hash := auth.HashRefreshToken(tok)

	rec, err := c.Store.RefreshTokens().GetByHash(ctx, hash)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid refresh token")
	}
	now := c.Now()

	// Reuse of an already-revoked refresh token = potential theft. Revoke the entire family.
	if rec.RevokedAt != nil {
		_ = c.Store.RefreshTokens().RevokeFamily(ctx, rec.FamilyID, now)
		return nil, status.Error(codes.Unauthenticated, "refresh token reused; session terminated")
	}
	if !now.Before(rec.ExpiresAt) {
		return nil, status.Error(codes.Unauthenticated, "refresh token expired")
	}

	// Revoke the old, mint a new one in the same family.
	if err := c.Store.RefreshTokens().Revoke(ctx, rec.ID, now); err != nil {
		return nil, status.Errorf(codes.Internal, "revoke: %v", err)
	}
	if err := c.issueTokens(ctx, rec.UserID, rec.FamilyID, true); err != nil {
		return nil, status.Errorf(codes.Internal, "issue tokens: %v", err)
	}
	return &courierv1.RefreshResponse{}, nil
}

func (c *AuthController) Logout(ctx context.Context, _ *courierv1.LogoutRequest) (*courierv1.LogoutResponse, error) {
	tok := IncomingMetadataValue(ctx, MDRefreshTokenKey)
	if tok != "" {
		if rec, err := c.Store.RefreshTokens().GetByHash(ctx, auth.HashRefreshToken(tok)); err == nil {
			_ = c.Store.RefreshTokens().Revoke(ctx, rec.ID, c.Now())
		}
	}
	if err := SetAuthCookies(ctx, "", "", 0, 0, c.Cookie); err != nil {
		return nil, status.Errorf(codes.Internal, "clear cookies: %v", err)
	}
	return &courierv1.LogoutResponse{}, nil
}

func (c *AuthController) Me(ctx context.Context, _ *courierv1.MeRequest) (*courierv1.MeResponse, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "not signed in")
	}
	u, err := c.Store.Users().GetByID(ctx, uid)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "load user: %v", err)
	}
	return &courierv1.MeResponse{User: userToProto(u)}, nil
}

// ListConnectedApps reports OAuth clients (AI agents) holding this user's
// tokens, with activity state.
func (c *AuthController) ListConnectedApps(ctx context.Context, _ *courierv1.ListConnectedAppsRequest) (*courierv1.ListConnectedAppsResponse, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "not signed in")
	}
	sums, err := c.Store.RefreshTokens().ClientSummaries(ctx, uid)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connected apps: %v", err)
	}
	resp := &courierv1.ListConnectedAppsResponse{}
	for _, s := range sums {
		resp.Apps = append(resp.Apps, &courierv1.ConnectedApp{
			ClientId:     s.ClientID,
			Name:         s.Name,
			ConnectedAt:  timestamppb.New(s.ConnectedAt),
			LastActiveAt: timestamppb.New(s.LastActiveAt),
			Active:       s.Active,
		})
	}
	return resp, nil
}

// RevokeConnectedApp kills every refresh token family granted to a client.
// In-flight access tokens die within their short TTL (≤15 min).
func (c *AuthController) RevokeConnectedApp(ctx context.Context, req *courierv1.RevokeConnectedAppRequest) (*courierv1.RevokeConnectedAppResponse, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "not signed in")
	}
	clientID := strings.TrimSpace(req.GetClientId())
	if clientID == "" {
		return nil, status.Error(codes.InvalidArgument, "client_id is required")
	}
	owns, err := c.Store.RefreshTokens().HasClient(ctx, uid, clientID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "check client: %v", err)
	}
	if !owns {
		return nil, status.Error(codes.NotFound, "no such connected app")
	}
	if err := c.Store.RefreshTokens().RevokeByClient(ctx, clientID, c.Now()); err != nil {
		return nil, status.Errorf(codes.Internal, "revoke: %v", err)
	}
	return &courierv1.RevokeConnectedAppResponse{}, nil
}

// UpdateMe changes the signed-in user's profile (name, email).
func (c *AuthController) UpdateMe(ctx context.Context, req *courierv1.UpdateMeRequest) (*courierv1.UpdateMeResponse, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "not signed in")
	}
	email := strings.ToLower(strings.TrimSpace(req.GetEmail()))
	if email == "" || !strings.Contains(email, "@") {
		return nil, status.Error(codes.InvalidArgument, "valid email is required")
	}
	u, err := c.Store.Users().Update(ctx, uid, email, strings.TrimSpace(req.GetName()))
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, status.Error(codes.AlreadyExists, "email already in use")
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "user gone")
		}
		return nil, status.Errorf(codes.Internal, "update user: %v", err)
	}
	return &courierv1.UpdateMeResponse{User: userToProto(u)}, nil
}

// ChangePassword verifies the current password, rotates the hash, and revokes
// every refresh token (all devices + connected apps). The current session
// gets a fresh token pair in the response cookies.
func (c *AuthController) ChangePassword(ctx context.Context, req *courierv1.ChangePasswordRequest) (*courierv1.ChangePasswordResponse, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "not signed in")
	}
	if len(req.GetNewPassword()) < 8 {
		return nil, status.Error(codes.InvalidArgument, "new password must be at least 8 characters")
	}
	u, err := c.Store.Users().GetByID(ctx, uid)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "load user: %v", err)
	}
	if err := auth.VerifyPassword(u.PasswordHash, req.GetCurrentPassword()); err != nil {
		return nil, status.Error(codes.Unauthenticated, "current password is incorrect")
	}
	hash, err := auth.HashPassword(req.GetNewPassword())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "hash password: %v", err)
	}
	if err := c.Store.Users().UpdatePassword(ctx, uid, hash); err != nil {
		return nil, status.Errorf(codes.Internal, "update password: %v", err)
	}
	// Kill every existing session + connected app; issue a fresh pair for
	// THIS device below so the current tab stays signed in.
	if err := c.Store.RefreshTokens().RevokeAllForUser(ctx, uid, c.Now()); err != nil {
		return nil, status.Errorf(codes.Internal, "revoke sessions: %v", err)
	}
	if err := c.issueTokens(ctx, uid, "", true); err != nil {
		return nil, status.Errorf(codes.Internal, "issue tokens: %v", err)
	}
	return &courierv1.ChangePasswordResponse{}, nil
}

// RevokeAllSessions revokes every refresh token for the user — browser
// sessions and OAuth clients. The calling device signs out too.
func (c *AuthController) RevokeAllSessions(ctx context.Context, _ *courierv1.RevokeAllSessionsRequest) (*courierv1.RevokeAllSessionsResponse, error) {
	uid, err := auth.UserIDFromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "not signed in")
	}
	if err := c.Store.RefreshTokens().RevokeAllForUser(ctx, uid, c.Now()); err != nil {
		return nil, status.Errorf(codes.Internal, "revoke sessions: %v", err)
	}
	return &courierv1.RevokeAllSessionsResponse{}, nil
}

// issueTokens mints a new access JWT + refresh token, persists the refresh
// record (continuing the given familyID, or starting a new family if empty),
// and sets the cookies on the outgoing response.
func (c *AuthController) issueTokens(ctx context.Context, userID int64, familyID string, longSession bool) error {
	now := c.Now()
	access, err := auth.IssueAccessToken(c.Keys, c.Issuer, userID, c.Cfg.AccessTokenTTL, now)
	if err != nil {
		return err
	}
	refresh, refreshHash, err := auth.GenerateRefreshToken()
	if err != nil {
		return err
	}
	if familyID == "" {
		familyID, err = auth.NewFamilyID()
		if err != nil {
			return err
		}
	}

	refreshTTL := c.Cfg.RefreshTokenTTL
	if !longSession {
		// "Don't remember me" → cap to one day.
		if refreshTTL > 24*time.Hour {
			refreshTTL = 24 * time.Hour
		}
	}

	if _, err := c.Store.RefreshTokens().Create(ctx, &store.RefreshToken{
		UserID:    userID,
		TokenHash: refreshHash,
		FamilyID:  familyID,
		ExpiresAt: now.Add(refreshTTL),
		CreatedAt: now,
		UserAgent: IncomingMetadataValue(ctx, MDUserAgentKey),
	}); err != nil {
		return err
	}

	return SetAuthCookies(ctx, access, refresh, c.Cfg.AccessTokenTTL, refreshTTL, c.Cookie)
}
