package handlers

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/scalekit-inc/scalekit-sdk-go/v2"
)

// SessionHandler verifies the user's session and returns their information
func SessionHandler(c *gin.Context) {
	// Get the global ScaleKit client
	scalekitClient, err := GetScaleKitClient()
	if err != nil {
		log.Printf("Failed to get ScaleKit client: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
		return
	}

	// Verify the access token (signature and expiry) and read its claims
	claims, err := verifiedClaims(c)
	if err != nil {
		log.Printf("Access token is invalid (%v), attempting to refresh", err)

		refreshToken, cookieErr := c.Cookie(refreshTokenCookie)
		if cookieErr != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Not authenticated"})
			return
		}

		refreshResponse, err := scalekitClient.RefreshAccessToken(c.Request.Context(), refreshToken)
		if err != nil {
			log.Printf("Error refreshing token: %v", err)
			// If refresh fails, call LogoutHandler
			LogoutHandler(c)
			return
		}

		claims, err = verifyAccessToken(c.Request.Context(), refreshResponse.AccessToken)
		if err != nil {
			log.Printf("Refreshed access token is invalid: %v", err)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Not authenticated"})
			return
		}

		// Update cookies with new tokens
		setAuthCookie(c, accessTokenCookie, refreshResponse.AccessToken, 86400)
		setAuthCookie(c, refreshTokenCookie, refreshResponse.RefreshToken, 2592000)
	}

	userId, ok := claims["sub"].(string)
	if !ok {
		log.Printf("No sub claim found in token")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid token claims"})
		return
	}

	externalOrgId, ok := claims["xoid"].(string)
	if !ok {
		log.Printf("No oid claim found in token")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid token claims"})
		return
	}

	// Extract permissions from access token claims
	var permissions []string
	if permissionsClaim, exists := claims["permissions"]; exists {
		if permissionsList, ok := permissionsClaim.([]interface{}); ok {
			for _, perm := range permissionsList {
				if permStr, ok := perm.(string); ok {
					permissions = append(permissions, permStr)
				}
			}
		}
	} else if scopeClaim, exists := claims["scope"]; exists {
		// If permissions are in scope claim (space-separated)
		if scopeStr, ok := scopeClaim.(string); ok {
			permissions = strings.Fields(scopeStr)
		}
	} else if rolesClaim, exists := claims["roles"]; exists {
		// If permissions are in roles claim
		if rolesList, ok := rolesClaim.([]interface{}); ok {
			for _, role := range rolesList {
				if roleStr, ok := role.(string); ok {
					permissions = append(permissions, roleStr)
				}
			}
		}
	}

	// Get user information using the SDK
	userResponse, err := scalekitClient.User().GetUser(context.Background(), userId)
	if err != nil {
		log.Printf("Error getting user info: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to get user information"})
		return
	}

	// Get user roles for the current organization
	var userRoles []string
	var isAdmin bool

	for _, membership := range userResponse.User.Memberships {
		externalId, err := toExternalWorkspaceID(membership.OrganizationId)
		if err != nil {
			continue
		}

		// Check if this is the current organization
		if externalId == externalOrgId {
			// Extract roles from membership
			if membership.Roles != nil {
				for _, role := range membership.Roles {
					userRoles = append(userRoles, role.Name)
				}
			}
			isAdmin = isAdminMembership(membership)
			break
		}
	}

	// Create simplified user object with required fields
	user := gin.H{
		"id":          userResponse.User.Id,
		"email":       userResponse.User.Email,
		"first_name":  userResponse.User.UserProfile.FirstName,
		"last_name":   userResponse.User.UserProfile.LastName,
		"name":        userResponse.User.UserProfile.Name,
		"roles":       userRoles,
		"is_admin":    isAdmin,
		"permissions": permissions,
	}

	// Create workspaces list from memberships
	workspaces := make([]gin.H, 0)
	for _, membership := range userResponse.User.Memberships {
		externalId, err := toExternalWorkspaceID(membership.OrganizationId)
		if err != nil {
			continue
		}

		workspace := gin.H{
			"id":           membership.OrganizationId,
			"display_name": membership.Name,
			"is_current":   externalId == externalOrgId,
		}
		workspaces = append(workspaces, workspace)
	}

	// Return the simplified response
	c.JSON(http.StatusOK, gin.H{
		"authenticated": true,
		"user":          user,
		"workspaces":    workspaces,
	})
}

// LogoutHandler revokes the user's Scalekit session, clears the session
// cookies and redirects to the Scalekit logout URL.
func LogoutHandler(c *gin.Context) {
	scalekitClient, err := GetScaleKitClient()
	if err != nil {
		log.Printf("Failed to get ScaleKit client: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
		return
	}

	// Revoke first: clearing cookies alone leaves copied tokens working.
	revokeCurrentSession(c, scalekitClient)

	idToken, _ := c.Cookie(idTokenCookie)
	clearAuthCookies(c)

	uiURL := getUIBaseURL(c)
	if idToken == "" {
		// No ID token to hint the Scalekit logout with; the session is
		// already revoked, so go straight back to the app.
		c.Redirect(http.StatusFound, uiURL)
		return
	}

	logoutURL, err := scalekitClient.GetLogoutUrl(scalekit.LogoutUrlOptions{
		IdTokenHint:           idToken,
		PostLogoutRedirectUri: uiURL,
	})
	if err != nil {
		log.Printf("Error generating logout URL: %v", err)
		c.Redirect(http.StatusFound, uiURL)
		return
	}

	// Redirect to ScaleKit logout URL
	c.Redirect(http.StatusFound, logoutURL.String())
}

// revokeCurrentSession revokes the Scalekit session behind the request's
// tokens, so its access and refresh tokens stop working everywhere.
func revokeCurrentSession(c *gin.Context, client scalekit.Scalekit) {
	ctx := c.Request.Context()

	claims, err := verifiedClaims(c)
	if err != nil {
		// Access tokens are short-lived. If it has expired, use the refresh
		// token to get a current one, so we can still find the session.
		refreshToken, cookieErr := c.Cookie(refreshTokenCookie)
		if cookieErr != nil {
			log.Printf("Logout: no valid token, nothing to revoke (%v)", err)
			return
		}
		tokens, err := client.RefreshAccessToken(ctx, refreshToken)
		if err != nil {
			log.Printf("Logout: refresh token is no longer valid, nothing to revoke (%v)", err)
			return
		}
		if claims, err = verifyAccessToken(ctx, tokens.AccessToken); err != nil {
			log.Printf("Logout: refreshed access token is invalid: %v", err)
			return
		}
	}

	// Scalekit access tokens carry the session id in the "sid" claim.
	if sessionID, err := getStringClaim(claims, "sid"); err == nil {
		if _, err := client.Session().RevokeSession(ctx, sessionID); err != nil {
			log.Printf("Logout: failed to revoke session %s: %v", sessionID, err)
		}
		return
	}

	userID, err := getStringClaim(claims, "sub")
	if err != nil {
		return
	}
	log.Printf("Logout: access token has no sid claim, revoking all sessions of user %s", userID)
	if _, err := client.Session().RevokeAllUserSessions(ctx, userID); err != nil {
		log.Printf("Logout: failed to revoke sessions of user %s: %v", userID, err)
	}
}
