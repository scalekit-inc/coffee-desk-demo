package handlers

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	svix "github.com/svix/svix-webhooks/go"
)

var testWebhookSecret = "whsec_" + base64.StdEncoding.EncodeToString([]byte("test-webhook-secret-0123456789ab"))

// postWebhook sends body signed with secret (unsigned if secret is "").
func postWebhook(t *testing.T, secret, msgID string, timestamp time.Time, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest("POST", "/api/webhooks/scalekit", strings.NewReader(body))
	req.Header.Set("webhook-id", msgID)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(timestamp.Unix(), 10))
	if secret != "" {
		wh, err := svix.NewWebhook(secret)
		if err != nil {
			t.Fatal(err)
		}
		signature, err := wh.Sign(msgID, timestamp, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("webhook-signature", signature)
	}
	r := gin.New()
	r.POST("/api/webhooks/scalekit", ScalekitWebhookHandler)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// An event type with no handler, so processing has no side effects.
const testEvent = `{"id":"evt_1","type":"test.noop","organization_id":"org_111","data":{}}`

func TestWebhookWithoutSecretIsRefused(t *testing.T) {
	t.Setenv("SCALEKIT_WEBHOOK_SECRET", "")
	w := postWebhook(t, "", "msg_1", time.Now(), testEvent)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

func TestWebhookWithBadSignatureIsRefused(t *testing.T) {
	t.Setenv("SCALEKIT_WEBHOOK_SECRET", testWebhookSecret)
	otherSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("some-other-secret-0123456789abcd"))

	cases := map[string]*httptest.ResponseRecorder{
		"unsigned":        postWebhook(t, "", "msg_2", time.Now(), testEvent),
		"wrong secret":    postWebhook(t, otherSecret, "msg_3", time.Now(), testEvent),
		"stale timestamp": postWebhook(t, testWebhookSecret, "msg_4", time.Now().Add(-10*time.Minute), testEvent),
	}
	for name, w := range cases {
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, w.Code)
		}
	}
}

func TestWebhookReplayIsNotProcessedTwice(t *testing.T) {
	t.Setenv("SCALEKIT_WEBHOOK_SECRET", testWebhookSecret)
	event := `{"id":"evt_replay","type":"test.noop","organization_id":"org_111","data":{}}`
	now := time.Now()

	first := postWebhook(t, testWebhookSecret, "msg_5", now, event)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"received"`) {
		t.Fatalf("first delivery: %d %s", first.Code, first.Body)
	}

	// The exact same signed request, sent again.
	replay := postWebhook(t, testWebhookSecret, "msg_5", now, event)
	if !strings.Contains(replay.Body.String(), `"duplicate"`) {
		t.Fatalf("replay was processed: %d %s", replay.Code, replay.Body)
	}
}

func TestWebhookOversizedBodyIsRefused(t *testing.T) {
	t.Setenv("SCALEKIT_WEBHOOK_SECRET", testWebhookSecret)
	body := `{"id":"evt_big","type":"test.noop","data":{"pad":"` + strings.Repeat("x", maxWebhookBodyBytes) + `"}}`
	w := postWebhook(t, testWebhookSecret, "msg_big", time.Now(), body)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", w.Code)
	}
}
