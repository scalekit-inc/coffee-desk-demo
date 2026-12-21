package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/scalekit-inc/scalekit-sdk-go/v2"
)

func TestVerifyAccessTokenRejectsBadTokens(t *testing.T) {
	useFakeScalekit(t)
	valid := accessToken(t, "usr_member", orgA)
	parts := strings.Split(valid, ".")

	// Same signature, payload edited to claim another organization.
	tampered := parts[0] + "." + b64(map[string]interface{}{
		"sub": "usr_member", "oid": orgB, "exp": time.Now().Add(time.Hour).Unix(),
	}) + "." + parts[2]

	// alg=none, no signature.
	unsigned := b64(map[string]string{"alg": "none", "typ": "JWT"}) + "." + b64(map[string]interface{}{
		"sub": "usr_admin", "oid": orgA, "exp": time.Now().Add(time.Hour).Unix(),
	}) + "."

	tests := map[string]string{
		"tampered payload":    tampered,
		"unsigned (alg=none)": unsigned,
		"signed with another key": signToken(t, otherKey, map[string]interface{}{
			"sub": "usr_admin", "oid": orgA, "exp": time.Now().Add(time.Hour).Unix(),
		}),
		"expired": signToken(t, signingKey, map[string]interface{}{
			"sub": "usr_admin", "oid": orgA, "exp": time.Now().Add(-time.Minute).Unix(),
		}),
		"no exp":  signToken(t, signingKey, map[string]interface{}{"sub": "usr_admin", "oid": orgA}),
		"garbage": "not.a.jwt",
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := verifyAccessToken(context.Background(), token); err == nil {
				t.Fatal("token was accepted")
			}
			// And a handler answers 401.
			w := request(GetWorkspaceMembersHandler, "GET", "/api/workspace/members", "/api/workspace/members", token, "")
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", w.Code)
			}
		})
	}

	claims, err := verifyAccessToken(context.Background(), valid)
	if err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if claims["oid"] != orgA || claims["sub"] != "usr_member" {
		t.Fatalf("unexpected claims: %v", claims)
	}
}

func TestCreateMemberRequiresAdmin(t *testing.T) {
	fake := useFakeScalekit(t)
	body := `{"email":"new@example.com","role":"admin"}`

	w := request(CreateWorkspaceMemberHandler, "POST", "/m", "/m", accessToken(t, "usr_member", orgA), body)
	if w.Code != http.StatusForbidden {
		t.Fatalf("member creating an admin: status = %d, want 403", w.Code)
	}

	// An admin of another organization is not an admin here.
	w = request(CreateWorkspaceMemberHandler, "POST", "/m", "/m", accessToken(t, "usr_admin", orgB), body)
	if w.Code != http.StatusForbidden {
		t.Fatalf("admin of another org: status = %d, want 403", w.Code)
	}

	w = request(CreateWorkspaceMemberHandler, "POST", "/m", "/m", accessToken(t, "usr_admin", orgA),
		`{"email":"new@example.com","role":"owner"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown role: status = %d, want 400", w.Code)
	}

	if len(fake.createdUsers) != 0 {
		t.Fatalf("a user was created: %v", fake.createdUsers)
	}
}

func TestCreateMemberAsAdmin(t *testing.T) {
	fake := useFakeScalekit(t)
	useTestDB(t)

	w := request(CreateWorkspaceMemberHandler, "POST", "/m", "/m", accessToken(t, "usr_admin", orgA),
		`{"email":"new@example.com","role":"member"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}
	if len(fake.createdUsers) != 1 || fake.createdUsers[0].Membership.Roles[0].Name != "member" {
		t.Fatalf("unexpected created users: %v", fake.createdUsers)
	}
}

func TestDeleteMember(t *testing.T) {
	route := "/api/workspace/members/:member_id"

	t.Run("member cannot delete", func(t *testing.T) {
		fake := useFakeScalekit(t)
		w := request(DeleteWorkspaceMemberHandler, "DELETE", "/api/workspace/members/usr_admin", route, accessToken(t, "usr_member", orgA), "")
		if w.Code != http.StatusForbidden || len(fake.deletedMembership) != 0 {
			t.Fatalf("status = %d, deleted = %v", w.Code, fake.deletedMembership)
		}
	})

	t.Run("user of another org is not found", func(t *testing.T) {
		fake := useFakeScalekit(t)
		for _, target := range []string{"usr_other", "usr_does_not_exist"} {
			w := request(DeleteWorkspaceMemberHandler, "DELETE", "/api/workspace/members/"+target, route, accessToken(t, "usr_admin", orgA), "")
			if w.Code != http.StatusNotFound {
				t.Fatalf("%s: status = %d, want 404", target, w.Code)
			}
		}
		if len(fake.deletedMembership) != 0 {
			t.Fatalf("deleted = %v", fake.deletedMembership)
		}
	})

	t.Run("admin removes only the membership in their org", func(t *testing.T) {
		fake := useFakeScalekit(t)
		w := request(DeleteWorkspaceMemberHandler, "DELETE", "/api/workspace/members/usr_both", route, accessToken(t, "usr_admin", orgA), "")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
		if got := strings.Join(fake.deletedMembership, ","); got != orgA+"/usr_both/cascade" {
			t.Fatalf("deleted = %s", got)
		}
		if _, ok := fake.users["usr_both"]; !ok {
			t.Fatal("user with another membership was deleted")
		}
	})
}

func TestResendInviteUsesTokenOrg(t *testing.T) {
	fake := useFakeScalekit(t)
	body := `{"organization_id":"` + orgB + `","user_id":"usr_other"}`

	w := request(ResendInviteHandler, "POST", "/r", "/r", accessToken(t, "usr_member", orgA), body)
	if w.Code != http.StatusForbidden {
		t.Fatalf("member: status = %d, want 403", w.Code)
	}

	w = request(ResendInviteHandler, "POST", "/r", "/r", accessToken(t, "usr_admin", orgA), body)
	if w.Code != http.StatusOK {
		t.Fatalf("admin: status = %d", w.Code)
	}
	if got := strings.Join(fake.resentInvites, ","); got != orgA+"/usr_other" {
		t.Fatalf("invite resent for %s, want the token's org %s", got, orgA)
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	fake := useFakeScalekit(t)
	t.Setenv("UI_URL", "https://app.example.com")

	r := newLogoutRouter()
	req, _ := http.NewRequest("GET", "/api/logout", nil)
	req.AddCookie(&http.Cookie{Name: accessTokenCookie, Value: accessToken(t, "usr_member", orgA)})
	// No id_token cookie: logout must still revoke and clear cookies.
	w := serve(r, req)

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", w.Code)
	}
	if strings.Join(fake.revokedSessions, ",") != "ses_usr_member" {
		t.Fatalf("revoked sessions = %v", fake.revokedSessions)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 3 {
		t.Fatalf("cleared %d cookies, want 3", len(cookies))
	}
	for _, c := range cookies {
		if c.MaxAge >= 0 || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("cookie %s: MaxAge=%d HttpOnly=%v Secure=%v SameSite=%v", c.Name, c.MaxAge, c.HttpOnly, c.Secure, c.SameSite)
		}
	}
}

func TestLogoutWithoutSidRevokesAllUserSessions(t *testing.T) {
	fake := useFakeScalekit(t)
	token := signToken(t, signingKey, map[string]interface{}{
		"sub": "usr_member", "oid": orgA, "aud": []string{testClientID},
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	req, _ := http.NewRequest("GET", "/api/logout", nil)
	req.AddCookie(&http.Cookie{Name: accessTokenCookie, Value: token})
	serve(newLogoutRouter(), req)

	if strings.Join(fake.revokedUsers, ",") != "usr_member" {
		t.Fatalf("revoked users = %v", fake.revokedUsers)
	}
}

func TestLogoutIgnoresForgedToken(t *testing.T) {
	fake := useFakeScalekit(t)
	forged := signToken(t, otherKey, map[string]interface{}{
		"sub": "usr_admin", "sid": "ses_victim", "exp": time.Now().Add(time.Hour).Unix(),
	})
	req, _ := http.NewRequest("GET", "/api/logout", nil)
	req.AddCookie(&http.Cookie{Name: accessTokenCookie, Value: forged})
	serve(newLogoutRouter(), req)

	if len(fake.revokedSessions)+len(fake.revokedUsers) != 0 {
		t.Fatalf("forged token revoked sessions: %v %v", fake.revokedSessions, fake.revokedUsers)
	}
}

func TestAuthCookieFlags(t *testing.T) {
	useFakeScalekit(t)
	for uiURL, wantSecure := range map[string]bool{
		"https://app.example.com": true,
		"http://localhost:8080":   false,
	} {
		t.Setenv("UI_URL", uiURL)
		req, _ := http.NewRequest("GET", "/api/logout", nil)
		w := serve(newLogoutRouter(), req)
		for _, c := range w.Result().Cookies() {
			if c.Secure != wantSecure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Errorf("%s: cookie %s Secure=%v HttpOnly=%v SameSite=%v", uiURL, c.Name, c.Secure, c.HttpOnly, c.SameSite)
			}
		}
	}
}

func TestVerifyAccessTokenRejectsOtherClient(t *testing.T) {
	useFakeScalekit(t)
	// Correctly signed by the environment, but issued to another client.
	token := signToken(t, signingKey, map[string]interface{}{
		"sub": "usr_admin", "oid": orgA, "aud": []string{"skc_other_app"},
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	if _, err := verifyAccessToken(context.Background(), token); err == nil {
		t.Fatal("token for another client was accepted")
	}
}

func TestExpiredAccessTokenIsRefreshed(t *testing.T) {
	fake := useFakeScalekit(t)
	expired := signToken(t, signingKey, map[string]interface{}{
		"sub": "usr_member", "oid": orgA, "aud": []string{testClientID},
		"exp": time.Now().Add(-time.Minute).Unix(),
	})
	fresh := accessToken(t, "usr_member", orgA)
	fake.refresh = func(refreshToken string) (*scalekit.TokenResponse, error) {
		if refreshToken != "good-refresh" {
			return nil, connect.NewError(connect.CodeUnauthenticated, nil)
		}
		return &scalekit.TokenResponse{AccessToken: fresh, RefreshToken: "next-refresh"}, nil
	}

	r := gin.New()
	r.GET("/me", func(c *gin.Context) {
		userID, err := verifiedUserID(c)
		if err != nil {
			c.Status(http.StatusUnauthorized)
			return
		}
		c.String(http.StatusOK, userID)
	})
	call := func(refreshToken string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/me", nil)
		req.AddCookie(&http.Cookie{Name: accessTokenCookie, Value: expired})
		req.AddCookie(&http.Cookie{Name: refreshTokenCookie, Value: refreshToken})
		return serve(r, req)
	}

	w := call("good-refresh")
	if w.Code != http.StatusOK || w.Body.String() != "usr_member" {
		t.Fatalf("status = %d body %q, want 200 usr_member", w.Code, w.Body.String())
	}
	cookies := map[string]string{}
	for _, c := range w.Result().Cookies() {
		cookies[c.Name] = c.Value
	}
	if cookies[accessTokenCookie] != fresh || cookies[refreshTokenCookie] != "next-refresh" {
		t.Fatalf("new tokens not stored in cookies: %v", cookies)
	}

	if w := call("revoked-refresh"); w.Code != http.StatusUnauthorized {
		t.Fatalf("with a rejected refresh token: status = %d, want 401", w.Code)
	}
}

func TestAdminOnlyEndpoints(t *testing.T) {
	useFakeScalekit(t)
	memberToken := accessToken(t, "usr_member", orgA)
	tests := []struct {
		name                string
		handler             gin.HandlerFunc
		method, path, route string
		body                string
	}{
		{"admin portal link", GetPortalLinkHandler, "GET", "/api/portal-link", "/api/portal-link", ""},
		{"rename workspace", UpdateWorkspaceHandler, "PUT", "/api/workspace", "/api/workspace", `{"name":"x"}`},
		{"add allowed domain", CreateDomainsHandler, "POST", "/api/workspace/domains", "/api/workspace/domains", `{"domains":["evil.example"]}`},
		{"delete allowed domain", DeleteDomainHandler, "DELETE", "/api/workspace/domains/dom_1", "/api/workspace/domains/:id", ""},
		{"onboarding", OnboardingHandler, "POST", "/api/onboarding", "/api/onboarding", `{"name":"x"}`},
	}
	for _, tt := range tests {
		if w := request(tt.handler, tt.method, tt.path, tt.route, memberToken, tt.body); w.Code != http.StatusForbidden {
			t.Errorf("%s as member: status = %d, want 403", tt.name, w.Code)
		}
	}
}

func TestCreateMemberRoleIgnoresCase(t *testing.T) {
	fake := useFakeScalekit(t)
	useTestDB(t)
	w := request(CreateWorkspaceMemberHandler, "POST", "/m", "/m", accessToken(t, "usr_admin", orgA),
		`{"email":"new@example.com","role":"Member"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("role \"Member\": status = %d, want 200: %s", w.Code, w.Body)
	}
	if got := fake.createdUsers[0].Membership.Roles[0].Name; got != "member" {
		t.Fatalf("role sent to Scalekit = %q, want \"member\"", got)
	}
}
