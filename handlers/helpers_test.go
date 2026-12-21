package handlers

// Test helpers: a fake Scalekit client that verifies tokens with the SDK's
// real ValidateToken against a test key, token signing, and an optional
// Postgres database for the handlers that need one.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"coffee-desk-demo/database"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/go-jose/go-jose/v4"
	"github.com/scalekit-inc/scalekit-sdk-go/v2"
	commons "github.com/scalekit-inc/scalekit-sdk-go/v2/pkg/grpc/scalekit/v1/commons"
	usersv1 "github.com/scalekit-inc/scalekit-sdk-go/v2/pkg/grpc/scalekit/v1/users"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	orgA = "org_111"
	orgB = "org_222"
)

var (
	signingKey = mustRSAKey()
	otherKey   = mustRSAKey()
)

func mustRSAKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// signToken returns an RS256 JWT with the given claims, signed by key.
func signToken(t *testing.T, key *rsa.PrivateKey, claims map[string]interface{}) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{
		Algorithm: jose.RS256,
		Key:       jose.JSONWebKey{Key: key, KeyID: "test-key"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	token, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// accessToken returns a valid access token for userID in orgID.
func accessToken(t *testing.T, userID, orgID string) string {
	return signToken(t, signingKey, map[string]interface{}{
		"sub": userID,
		"oid": orgID,
		"sid": "ses_" + userID,
		"aud": []string{testClientID},
		"exp": time.Now().Add(time.Hour).Unix(),
	})
}

// testClientID is the SCALEKIT_CLIENT_ID useFakeScalekit sets.
const testClientID = "skc_test"

func b64(v interface{}) string {
	data, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(data)
}

// fakeScalekit implements the parts of scalekit.Scalekit the handlers use.
// Calling any other method panics (nil embedded interface).
type fakeScalekit struct {
	scalekit.Scalekit

	mu                sync.Mutex
	users             map[string]*usersv1.User
	deletedMembership []string // "org/user/cascade"
	createdUsers      []*usersv1.CreateUser
	resentInvites     []string // "org/user"
	revokedSessions   []string
	revokedUsers      []string
	// refresh, when set, answers RefreshAccessToken; otherwise it fails.
	refresh func(refreshToken string) (*scalekit.TokenResponse, error)
}

func (f *fakeScalekit) GetAccessTokenClaims(ctx context.Context, token string) (*scalekit.AccessTokenClaims, error) {
	jwks := &jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &signingKey.PublicKey, KeyID: "test-key", Algorithm: "RS256", Use: "sig"},
	}}
	return scalekit.ValidateToken[scalekit.AccessTokenClaims](ctx, token,
		func(context.Context) (*jose.JSONWebKeySet, error) { return jwks, nil })
}

func (f *fakeScalekit) GetLogoutUrl(opts scalekit.LogoutUrlOptions) (*url.URL, error) {
	return url.Parse("https://auth.example.com/oidc/logout?id_token_hint=" + opts.IdTokenHint)
}

func (f *fakeScalekit) RefreshAccessToken(ctx context.Context, refreshToken string) (*scalekit.TokenResponse, error) {
	if f.refresh != nil {
		return f.refresh(refreshToken)
	}
	return nil, connect.NewError(connect.CodeUnauthenticated, nil)
}

func (f *fakeScalekit) User() scalekit.UserService       { return fakeUsers{f: f} }
func (f *fakeScalekit) Session() scalekit.SessionService { return fakeSessions{f: f} }

type fakeUsers struct {
	scalekit.UserService
	f *fakeScalekit
}

func (u fakeUsers) GetUser(ctx context.Context, userID string) (*scalekit.GetUserResponse, error) {
	u.f.mu.Lock()
	defer u.f.mu.Unlock()
	user, ok := u.f.users[userID]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, nil)
	}
	return &scalekit.GetUserResponse{User: user}, nil
}

// ListOrganizationUsers returns the org's members one per page, to exercise
// paging.
func (u fakeUsers) ListOrganizationUsers(ctx context.Context, orgID string, options *scalekit.ListUsersOptions) (*scalekit.ListOrganizationUsersResponse, error) {
	u.f.mu.Lock()
	defer u.f.mu.Unlock()
	var members []*usersv1.User
	for _, id := range sortedKeys(u.f.users) {
		if findMembership(u.f.users[id], orgID) != nil {
			members = append(members, u.f.users[id])
		}
	}
	page := 0
	if options != nil && options.PageToken != "" {
		page, _ = strconv.Atoi(options.PageToken)
	}
	resp := &scalekit.ListOrganizationUsersResponse{}
	if page < len(members) {
		resp.Users = members[page : page+1]
	}
	if page+1 < len(members) {
		resp.NextPageToken = strconv.Itoa(page + 1)
	}
	return resp, nil
}

func sortedKeys(m map[string]*usersv1.User) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (u fakeUsers) DeleteMembership(ctx context.Context, orgID, userID string, cascade bool) error {
	u.f.mu.Lock()
	defer u.f.mu.Unlock()
	u.f.deletedMembership = append(u.f.deletedMembership, orgID+"/"+userID+"/"+map[bool]string{true: "cascade", false: "keep"}[cascade])
	user := u.f.users[userID]
	var kept []*commons.OrganizationMembership
	for _, m := range user.Memberships {
		if m.OrganizationId != orgID {
			kept = append(kept, m)
		}
	}
	user.Memberships = kept
	if cascade && len(kept) == 0 {
		delete(u.f.users, userID)
	}
	return nil
}

func (u fakeUsers) CreateUserAndMembership(ctx context.Context, orgID string, user *usersv1.CreateUser, sendInvite bool) (*scalekit.CreateUserAndMembershipResponse, error) {
	u.f.mu.Lock()
	defer u.f.mu.Unlock()
	u.f.createdUsers = append(u.f.createdUsers, user)
	return &scalekit.CreateUserAndMembershipResponse{User: &usersv1.User{Id: "usr_new", Email: user.Email}}, nil
}

func (u fakeUsers) UpdateUser(ctx context.Context, userID string, update *usersv1.UpdateUser) (*scalekit.UpdateUserResponse, error) {
	return &scalekit.UpdateUserResponse{User: &usersv1.User{Id: userID}}, nil
}

func (u fakeUsers) ResendInvite(ctx context.Context, orgID, userID string) (*usersv1.ResendInviteResponse, error) {
	u.f.mu.Lock()
	defer u.f.mu.Unlock()
	u.f.resentInvites = append(u.f.resentInvites, orgID+"/"+userID)
	return &usersv1.ResendInviteResponse{}, nil
}

type fakeSessions struct {
	scalekit.SessionService
	f *fakeScalekit
}

func (s fakeSessions) RevokeSession(ctx context.Context, sessionID string) (*scalekit.RevokeSessionResponse, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.revokedSessions = append(s.f.revokedSessions, sessionID)
	return &scalekit.RevokeSessionResponse{}, nil
}

func (s fakeSessions) RevokeAllUserSessions(ctx context.Context, userID string) (*scalekit.RevokeAllUserSessionsResponse, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.revokedUsers = append(s.f.revokedUsers, userID)
	return &scalekit.RevokeAllUserSessionsResponse{}, nil
}

// member returns a Scalekit user with the given role in each organization.
func member(id string, roles map[string]string) *usersv1.User {
	user := &usersv1.User{Id: id, Email: id + "@example.com"}
	for org, role := range roles {
		user.Memberships = append(user.Memberships, &commons.OrganizationMembership{
			OrganizationId: org,
			Roles:          []*commons.Role{{Name: role}},
		})
	}
	return user
}

// useFakeScalekit makes GetScaleKitClient return a fake with these users:
//
//	usr_admin:  admin of orgA
//	usr_member: member of orgA
//	usr_other:  member of orgB only
//	usr_both:   member of orgA and orgB
func useFakeScalekit(t *testing.T) *fakeScalekit {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Setenv("SCALEKIT_CLIENT_ID", testClientID)
	fake := &fakeScalekit{users: map[string]*usersv1.User{
		"usr_admin":  member("usr_admin", map[string]string{orgA: "admin"}),
		"usr_member": member("usr_member", map[string]string{orgA: "member"}),
		"usr_other":  member("usr_other", map[string]string{orgB: "member"}),
		"usr_both":   member("usr_both", map[string]string{orgA: "member", orgB: "member"}),
	}}
	clientOnce.Do(func() {}) // skip the real client setup
	previous := globalClient
	globalClient = fake
	t.Cleanup(func() { globalClient = previous })
	return fake
}

// request runs one request through handler and returns the recorder.
func request(handler gin.HandlerFunc, method, path, routePath, token, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Handle(method, routePath, handler)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.AddCookie(&http.Cookie{Name: accessTokenCookie, Value: token})
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// useTestDB connects database.DB to TEST_DATABASE_URL with empty tables, or
// skips the test when it is not set. Example:
//
//	TEST_DATABASE_URL=postgres://postgres:password@127.0.0.1:5432/coffeedesk_test go test ./...
func useTestDB(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	database.DB = db
	if err := database.AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	db.Exec("TRUNCATE tasks, projects, users, organizations")
	t.Cleanup(func() { database.DB = nil })
}

func newLogoutRouter() *gin.Engine {
	r := gin.New()
	r.GET("/api/logout", LogoutHandler)
	return r
}

func serve(r http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}
