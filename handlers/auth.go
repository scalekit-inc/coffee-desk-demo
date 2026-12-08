package handlers

// Authentication and authorization helpers shared by the API handlers.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/scalekit-inc/scalekit-sdk-go/v2"
	commons "github.com/scalekit-inc/scalekit-sdk-go/v2/pkg/grpc/scalekit/v1/commons"
	usersv1 "github.com/scalekit-inc/scalekit-sdk-go/v2/pkg/grpc/scalekit/v1/users"
)

const (
	accessTokenCookie  = "auth_access_token"
	refreshTokenCookie = "auth_refresh_token"
	idTokenCookie      = "id_token"
)

// verifyAccessToken checks the token's RS256 signature against the Scalekit
// environment's JWKS and its expiry, and only then returns its claims.
//
// Always read claims through this function: a JWT payload is only
// base64-encoded, so anyone can edit it. An invalid, expired, unsigned or
// tampered token returns an error.
func verifyAccessToken(ctx context.Context, token string) (map[string]interface{}, error) {
	client, err := GetScaleKitClient()
	if err != nil {
		return nil, err
	}
	claims, err := client.GetAccessTokenClaims(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("invalid access token: %w", err)
	}
	return claims.Claims, nil
}

// verifiedClaims returns the verified claims of the access token cookie.
func verifiedClaims(c *gin.Context) (map[string]interface{}, error) {
	token, err := c.Cookie(accessTokenCookie)
	if err != nil {
		return nil, fmt.Errorf("no access token cookie: %w", err)
	}
	return verifyAccessToken(c.Request.Context(), token)
}

// verifiedUserID returns the Scalekit user id (sub) of the verified access token cookie.
func verifiedUserID(c *gin.Context) (string, error) {
	claims, err := verifiedClaims(c)
	if err != nil {
		return "", err
	}
	return getStringClaim(claims, "sub")
}

// isAdminMembership reports whether a membership has an admin role.
func isAdminMembership(m *commons.OrganizationMembership) bool {
	for _, role := range m.GetRoles() {
		if strings.EqualFold(role.GetName(), "admin") || strings.EqualFold(role.GetName(), "administrator") {
			return true
		}
	}
	return false
}

// findMembership returns the user's membership in orgID (an org_… id), or nil.
func findMembership(user *usersv1.User, orgID string) *commons.OrganizationMembership {
	for _, m := range user.GetMemberships() {
		if m.GetOrganizationId() == orgID {
			return m
		}
	}
	return nil
}

// isNotFound reports whether a Scalekit API error means the user does not exist.
func isNotFound(err error) bool {
	code := connect.CodeOf(err)
	return code == connect.CodeNotFound || code == connect.CodeInvalidArgument
}

// isOrgMember reports whether the Scalekit user is a member of orgID.
// Organization membership lives only in Scalekit, not in the local database.
func isOrgMember(ctx context.Context, client scalekit.Scalekit, orgID, userID string) (bool, error) {
	resp, err := client.User().GetUser(ctx, userID)
	if isNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return findMembership(resp.GetUser(), orgID) != nil, nil
}

// requireOrgAdmin authenticates the caller and checks that they have an admin
// role in the organization of their token. If not, it writes the error
// response (401, 403 or 500) and returns nil.
func requireOrgAdmin(c *gin.Context) *UserInfo {
	userInfo, err := extractOrganizationID(c)
	if err != nil {
		handleAuthError(c, err)
		return nil
	}

	client, err := GetScaleKitClient()
	if err != nil {
		handleInternalError(c, err)
		return nil
	}
	resp, err := client.User().GetUser(c.Request.Context(), userInfo.UserID)
	if err != nil {
		handleInternalError(c, err)
		return nil
	}

	membership := findMembership(resp.GetUser(), userInfo.OrganizationID)
	if membership == nil || !isAdminMembership(membership) {
		log.Printf("User %s is not an admin of %s", userInfo.UserID, userInfo.OrganizationID)
		c.JSON(http.StatusForbidden, gin.H{"error": "Admin role required"})
		return nil
	}
	return userInfo
}

// setAuthCookie sets one of the auth cookies, or clears it when maxAge < 0.
// The cookies are HttpOnly (page scripts cannot read them), Secure except on
// http://localhost, and SameSite=Lax (other sites cannot send them on POSTs).
func setAuthCookie(c *gin.Context, name, value string, maxAge int) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(name, value, maxAge, "/", "", !isLocalHTTP(c), true)
}

// clearAuthCookies removes all three auth cookies.
func clearAuthCookies(c *gin.Context) {
	for _, name := range []string{accessTokenCookie, refreshTokenCookie, idTokenCookie} {
		setAuthCookie(c, name, "", -1)
	}
}

// isLocalHTTP reports whether the app runs on plain http://localhost, the
// only case where browsers would drop a Secure cookie that we need.
func isLocalHTTP(c *gin.Context) bool {
	u, err := url.Parse(getUIBaseURL(c))
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	return host == "localhost" || host == "127.0.0.1"
}

// errNotFound is returned by the org-scoped lookups when a record does not
// exist or belongs to another organization. Callers must not tell the two apart.
var errNotFound = errors.New("not found")
