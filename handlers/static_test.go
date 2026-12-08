package handlers

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
)

func newStaticRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(NoStoreAPI)
	r.SetHTMLTemplate(template.Must(template.New("main").Parse("<html>{{.Title}}</html>")))
	files := fstest.MapFS{"js/app.js": {Data: []byte("console.log(1)")}}
	r.StaticFS("/assets", NoDirListing(http.FS(files)))
	r.GET("/api/ping", func(c *gin.Context) { c.JSON(200, gin.H{"message": "pong"}) })
	r.NoRoute(NoRouteHandler)
	return r
}

func get(r http.Handler, path, accept string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return serve(r, req)
}

func TestStaticAndNotFound(t *testing.T) {
	r := newStaticRouter()
	html := "text/html,application/xhtml+xml"

	tests := []struct {
		path, accept string
		want         int
		wantJSON     bool
	}{
		{"/assets/js/app.js", "", 200, false},
		{"/assets/", html, 404, true},    // no directory listing
		{"/assets/js/", html, 404, true}, // no directory listing
		{"/assets/missing.js", html, 404, true},
		{"/uploads/missing.png", html, 404, true},
		{"/api/does-not-exist", html, 404, true},
		{"/api/does-not-exist", "application/json", 404, true},
		{"/dashboard", html, 200, false},              // SPA page route
		{"/dashboard", "application/json", 404, true}, // not a page request
		{"/", "", 200, false},                         // the app root, whatever Accept says
		{"/", "*/*", 200, false},
	}
	for _, tt := range tests {
		w := get(r, tt.path, tt.accept)
		isJSON := w.Header().Get("Content-Type") == "application/json; charset=utf-8"
		if w.Code != tt.want || isJSON != tt.wantJSON {
			t.Errorf("GET %s (Accept %q): status %d json=%v, want %d json=%v", tt.path, tt.accept, w.Code, isJSON, tt.want, tt.wantJSON)
		}
	}
}

func TestAPIResponsesAreNotCached(t *testing.T) {
	r := newStaticRouter()
	for _, path := range []string{"/api/ping", "/api/does-not-exist"} {
		if got := get(r, path, "").Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", path, got)
		}
	}
	if got := get(r, "/assets/js/app.js", "").Header().Get("Cache-Control"); got == "no-store" {
		t.Errorf("static asset should be cacheable")
	}
}
