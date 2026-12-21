package handlers

import (
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// NoDirListing wraps a file system so that directories return 404 instead of
// a listing of their files.
func NoDirListing(fs http.FileSystem) http.FileSystem {
	return noDirFS{fs}
}

type noDirFS struct{ http.FileSystem }

func (fs noDirFS) Open(name string) (http.File, error) {
	f, err := fs.FileSystem.Open(name)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || info.IsDir() {
		f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}

// NoStoreAPI stops browsers and proxies from caching API responses, which
// can contain user and session data.
func NoStoreAPI(c *gin.Context) {
	if strings.HasPrefix(c.Request.URL.Path, "/api/") {
		c.Header("Cache-Control", "no-store")
	}
	c.Next()
}

// NoRouteHandler answers requests that match no route. Page navigations get
// the React app, which does its own routing; anything else, including unknown
// /api, /assets and /uploads paths, gets a real 404.
func NoRouteHandler(c *gin.Context) {
	path := c.Request.URL.Path
	isGet := c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead
	// "/" is always the app, whatever Accept says (health checks, curl, crawlers).
	isPage := isGet && (path == "/" || strings.Contains(c.GetHeader("Accept"), "text/html")) &&
		!strings.HasPrefix(path, "/api/") &&
		!strings.HasPrefix(path, "/assets/") &&
		!strings.HasPrefix(path, "/uploads/")

	if !isPage {
		c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
		return
	}
	c.HTML(http.StatusOK, "main", gin.H{"Title": "Biz Beacon"})
}
