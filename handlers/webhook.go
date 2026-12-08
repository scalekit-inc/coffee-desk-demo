package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	usersv1 "github.com/scalekit-inc/scalekit-sdk-go/v2/pkg/grpc/scalekit/v1/users"
	svix "github.com/svix/svix-webhooks/go"

	"coffee-desk-demo/database"
)

// Webhook event structures
type ScalekitWebhookEvent struct {
	ID             string          `json:"id"`
	Type           string          `json:"type"`
	SpecVersion    string          `json:"spec_version"`
	OccurredAt     time.Time       `json:"occurred_at"`
	EnvironmentID  string          `json:"environment_id"`
	OrganizationID string          `json:"organization_id"`
	Object         string          `json:"object"`
	Data           json.RawMessage `json:"data"`
}

type DirectoryUser struct {
	ID                string                 `json:"id"`
	OrganizationID    string                 `json:"organization_id"`
	DpID              string                 `json:"dp_id"`
	Email             string                 `json:"email"`
	Active            bool                   `json:"active"`
	Name              string                 `json:"name"`
	GivenName         string                 `json:"given_name"`
	FamilyName        string                 `json:"family_name"`
	PreferredUsername string                 `json:"preferred_username"`
	PhoneNumber       string                 `json:"phone_number"`
	Roles             []UserRole             `json:"roles"`
	Groups            []UserGroup            `json:"groups"`
	CustomAttributes  map[string]interface{} `json:"custom_attributes"`
	RawAttributes     map[string]interface{} `json:"raw_attributes"`
}

type UserRole struct {
	RoleName string `json:"role_name"`
}

type UserGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// maxWebhookBodyBytes caps how much of a webhook request body is read.
const maxWebhookBodyBytes = 1 << 20

// ScalekitWebhookHandler receives Scalekit webhook events. It processes an
// event only if its signature is valid and its id has not been seen before.
func ScalekitWebhookHandler(c *gin.Context) {
	// Without the secret we cannot tell real events from forged ones, so refuse
	// them all rather than process unsigned events.
	webhookSecret := os.Getenv("SCALEKIT_WEBHOOK_SECRET")
	if webhookSecret == "" {
		log.Printf("ERROR: SCALEKIT_WEBHOOK_SECRET is not set; refusing webhook")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Webhooks are not configured"})
		return
	}

	webhookID := c.GetHeader("webhook-id")

	// Read one byte past the cap so an oversized body is refused, not truncated.
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxWebhookBodyBytes+1))
	if err != nil {
		log.Printf("Webhook %q from %s: cannot read body: %v", webhookID, c.ClientIP(), err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Error reading request body"})
		return
	}
	if len(body) > maxWebhookBodyBytes {
		log.Printf("Webhook %q from %s: body over %d bytes", webhookID, c.ClientIP(), maxWebhookBodyBytes)
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "Request body too large"})
		return
	}

	wh, err := svix.NewWebhook(webhookSecret)
	if err != nil {
		log.Printf("ERROR: invalid SCALEKIT_WEBHOOK_SECRET: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
		return
	}

	// Verify checks the signature over the message id, timestamp and body, and
	// rejects timestamps more than 5 minutes away from now.
	if err := wh.Verify(body, c.Request.Header); err != nil {
		log.Printf("Webhook %q from %s: signature verification failed: %v", webhookID, c.ClientIP(), err)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid webhook signature"})
		return
	}

	var event ScalekitWebhookEvent
	if err := json.Unmarshal(body, &event); err != nil || event.ID == "" {
		log.Printf("Webhook %q from %s: malformed event (err=%v)", webhookID, c.ClientIP(), err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid event format"})
		return
	}

	// A signed request can be sent again within the 5-minute window (a replay,
	// or a retry after a lost response). Process each event id only once, and
	// answer 200 so the sender stops retrying.
	if !claimEvent(event.ID) {
		log.Printf("Webhook event %s already processed, ignoring", event.ID)
		c.JSON(http.StatusOK, gin.H{"status": "duplicate", "event_id": event.ID})
		return
	}

	log.Printf("Webhook event %s (%s) received", event.ID, event.Type)
	go processWebhookAsync(event)

	c.JSON(http.StatusOK, gin.H{"status": "received", "event_id": event.ID})
}

// Process webhook events asynchronously
func processWebhookAsync(event ScalekitWebhookEvent) {
	startTime := time.Now()
	log.Printf("\n⚙️  ═══════════════════════════════════════════════════")
	log.Printf("⚙️  ASYNC PROCESSING STARTED")
	log.Printf("   Event Type: %s", event.Type)
	log.Printf("   Event ID: %s", event.ID)
	log.Printf("   Organization: %s", event.OrganizationID)
	log.Printf("⚙️  ═══════════════════════════════════════════════════\n")

	defer func() {
		if r := recover(); r != nil {
			log.Printf("\n🚨 ═══════════════════════════════════════════════════")
			log.Printf("🚨 PANIC RECOVERED in async processing!")
			log.Printf("   Event Type: %s", event.Type)
			log.Printf("   Event ID: %s", event.ID)
			log.Printf("   Error: %v", r)
			log.Printf("🚨 ═══════════════════════════════════════════════════\n")
		}

		duration := time.Since(startTime)
		log.Printf("\n✅ ═══════════════════════════════════════════════════")
		log.Printf("✅ ASYNC PROCESSING COMPLETED")
		log.Printf("   Event Type: %s", event.Type)
		log.Printf("   Duration: %v", duration)
		log.Printf("✅ ═══════════════════════════════════════════════════\n")
	}()

	// Route to appropriate handler
	switch event.Type {
	case "organization.directory.user_created":
		log.Printf("📌 Routing to: handleUserCreated")
		handleUserCreated(event)

	case "organization.directory.user_updated":
		log.Printf("📌 Routing to: handleUserUpdated")
		handleUserUpdated(event)

	case "organization.directory.user_deleted":
		log.Printf("📌 Routing to: handleUserDeleted")
		handleUserDeleted(event)

	case "organization.directory_enabled":
		log.Printf("📌 Routing to: handleDirectoryEnabled")
		handleDirectoryEnabled(event)

	case "organization.directory_disabled":
		log.Printf("📌 Routing to: handleDirectoryDisabled")
		handleDirectoryDisabled(event)

	default:
		log.Printf("⚠️  UNHANDLED EVENT TYPE: %s", event.Type)
		log.Printf("   Available handlers:")
		log.Printf("   - organization.directory.user_created")
		log.Printf("   - organization.directory.user_updated")
		log.Printf("   - organization.directory.user_deleted")
		log.Printf("   - organization.directory_enabled")
		log.Printf("   - organization.directory_disabled")
	}
}

// ============================================
// Processed event ids, kept in memory for 10 minutes. Svix rejects deliveries
// whose timestamp is more than 5 minutes old, so a replay of a signed request
// falls inside that window. Ids are only deduplicated within those 10 minutes:
// an event delivered again later is processed again.
// If you run more than one instance, store ids in a shared database table with
// a unique constraint instead.
const processedEventTTL = 10 * time.Minute

var processedEvents = struct {
	sync.Mutex
	seen map[string]time.Time
}{seen: make(map[string]time.Time)}

// claimEvent records eventID and reports whether this is the first time it was
// seen. The check and the record happen under one lock, so two concurrent
// deliveries of the same event cannot both be processed.
func claimEvent(eventID string) bool {
	processedEvents.Lock()
	defer processedEvents.Unlock()

	now := time.Now()
	for id, seenAt := range processedEvents.seen {
		if now.Sub(seenAt) > processedEventTTL {
			delete(processedEvents.seen, id)
		}
	}

	if _, ok := processedEvents.seen[eventID]; ok {
		return false
	}
	processedEvents.seen[eventID] = now
	return true
}

// ============================================
// Event Handlers
// ============================================

func handleUserCreated(event ScalekitWebhookEvent) {
	log.Printf("👤 ═══ handleUserCreated START ═══")

	var directoryUser DirectoryUser
	if err := json.Unmarshal(event.Data, &directoryUser); err != nil {
		log.Printf("❌ Error parsing user data: %v", err)
		return
	}

	log.Printf("   User Email: %s", directoryUser.Email)
	log.Printf("   User ID: %s", directoryUser.ID)
	log.Printf("   Organization ID: %s", directoryUser.OrganizationID)

	// Ensure organization exists locally
	if err := ensureOrganizationExists(directoryUser.OrganizationID); err != nil {
		log.Printf("❌ Error ensuring organization exists: %v", err)
		return
	}

	// Get ScaleKit client
	scalekitClient, err := GetScaleKitClient()
	if err != nil {
		log.Printf("❌ Error getting ScaleKit client: %v", err)
		return
	}

	// Create user in ScaleKit
	createReq := &usersv1.CreateUser{
		Email:      directoryUser.Email,
		ExternalId: &directoryUser.ID,
	}

	_, err = scalekitClient.User().CreateUserAndMembership(
		context.Background(),
		directoryUser.OrganizationID,
		createReq,
		true, // send invitation email
	)
	if err != nil {
		log.Printf("❌ Error creating user in ScaleKit: %v", err)
		// continue, we can still sync locally
	}

	// Insert user into local DB if not exists
	var existingUser database.User
	result := database.DB.Where("external_id = ? OR email = ?", directoryUser.ID, directoryUser.Email).First(&existingUser)

	if result.Error == nil {
		log.Printf("ℹ️  User already exists locally (ID: %s)", existingUser.ID)
	} else {
		newUser := database.User{
			ExternalID: directoryUser.ID,
			Email:      directoryUser.Email,
		}
		if err := database.DB.Create(&newUser).Error; err != nil {
			log.Printf("❌ Error creating user locally: %v", err)
		} else {
			log.Printf("✅ User created locally (ID: %s)", newUser.ID)
		}
	}

	log.Printf("👤 ═══ handleUserCreated END ═══")
}

func handleUserUpdated(event ScalekitWebhookEvent) {
	log.Printf("🔄 ═══ handleUserUpdated START ═══")

	var directoryUser DirectoryUser
	if err := json.Unmarshal(event.Data, &directoryUser); err != nil {
		log.Printf("❌ Error parsing user data: %v", err)
		return
	}

	scalekitClient, err := GetScaleKitClient()
	if err != nil {
		log.Printf("❌ Error getting ScaleKit client: %v", err)
		return
	}

	// Update user in ScaleKit
	updateReq := &usersv1.UpdateUser{
		UserProfile: &usersv1.UpdateUserProfile{
			FirstName: &directoryUser.GivenName,
			LastName:  &directoryUser.FamilyName,
			Name:      &directoryUser.Name,
		},
	}

	_, err = scalekitClient.User().UpdateUser(
		context.Background(),
		directoryUser.ID,
		updateReq,
	)
	if err != nil {
		log.Printf("❌ Error updating user in ScaleKit: %v", err)
	}

	// Update local DB
	var user database.User
	result := database.DB.Where("external_id = ?", directoryUser.ID).First(&user)
	if result.Error != nil {
		log.Printf("⚠️  User not found locally, creating instead")
		handleUserCreated(event)
		return
	}

	user.Email = directoryUser.Email
	if err := database.DB.Save(&user).Error; err != nil {
		log.Printf("❌ Error updating user locally: %v", err)
	}

	log.Printf("🔄 ═══ handleUserUpdated END ═══")
}

func handleUserDeleted(event ScalekitWebhookEvent) {
	log.Printf("🗑️  ═══ handleUserDeleted START ═══")

	var userData struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(event.Data, &userData); err != nil {
		log.Printf("❌ Error parsing user data: %v", err)
		return
	}

	scalekitClient, err := GetScaleKitClient()
	if err != nil {
		log.Printf("❌ Error getting ScaleKit client: %v", err)
		return
	}

	if err := scalekitClient.User().DeleteUser(context.Background(), userData.ID); err != nil {
		log.Printf("❌ Error deleting user in ScaleKit: %v", err)
	}

	// Remove from local DB
	if err := database.DB.Where("external_id = ?", userData.ID).Delete(&database.User{}).Error; err != nil {
		log.Printf("❌ Error deleting user locally: %v", err)
	}

	log.Printf("🗑️  ═══ handleUserDeleted END ═══")
}

func handleDirectoryEnabled(event ScalekitWebhookEvent) {
	log.Printf("🟢 Directory sync enabled for org: %s", event.OrganizationID)

	if err := ensureOrganizationExists(event.OrganizationID); err != nil {
		log.Printf("❌ Error creating organization: %v", err)
	}
}

func handleDirectoryDisabled(event ScalekitWebhookEvent) {
	log.Printf("🔴 Directory sync disabled for org: %s", event.OrganizationID)
}

// ============================================
// Helper Functions
// ============================================

func ensureOrganizationExists(externalOrgID string) error {
	log.Printf("   🔍 Checking if organization exists: %s", externalOrgID)

	var org database.Organization
	result := database.DB.Where("external_id = ?", externalOrgID).First(&org)

	if result.Error == nil {
		log.Printf("   ✅ Organization already exists (ID: %s)", org.ID)
		return nil
	}

	log.Printf("   📝 Creating new organization...")
	org = database.Organization{
		ExternalID: externalOrgID,
		Name:       fmt.Sprintf("Organization %s", externalOrgID),
	}

	if err := database.DB.Create(&org).Error; err != nil {
		log.Printf("   ❌ Failed to create organization: %v", err)
		return err
	}

	log.Printf("   ✅ Organization created successfully (ID: %s)", org.ID)
	return nil
}
