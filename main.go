package main

import (
	"coffee-desk-demo/config"
	"coffee-desk-demo/database"
	"coffee-desk-demo/handlers"
	"coffee-desk-demo/internal/templates"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

func main() {
	config.LoadEnv()

	// Initialize the global ScaleKit client
	if err := handlers.InitializeScaleKitClient(); err != nil {
		panic(fmt.Sprintf("Failed to initialize ScaleKit client: %v", err))
	}

	// Initialize connections handler
	connectionsHandler, err := handlers.NewConnectionsHandler()
	if err != nil {
		panic(fmt.Sprintf("Failed to initialize connections handler: %v", err))
	}

	// Initialize connected accounts handler
	connectedAccountsHandler, err := handlers.NewConnectedAccountsHandler()
	if err != nil {
		panic(fmt.Sprintf("Failed to initialize connected accounts handler: %v", err))
	}

	// Initialize database
	if err := database.InitDatabase(); err != nil {
		panic(fmt.Sprintf("Failed to initialize database: %v", err))
	}

	// Run database migrations
	if err := database.AutoMigrate(); err != nil {
		panic(fmt.Sprintf("Failed to run database migrations: %v", err))
	}

	port := config.GetEnv("PORT", "8080")

	r := gin.Default()

	// The React app is served from this same origin, so CORS is only needed
	// when UI_URL points elsewhere. Never combine credentials with "*".
	if uiURL := config.GetEnv("UI_URL", ""); uiURL != "" {
		r.Use(cors.New(cors.Config{
			AllowOrigins:     []string{strings.TrimSuffix(uiURL, "/")},
			AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
			AllowHeaders:     []string{"Origin", "Content-Type", "Accept", "Authorization"},
			ExposeHeaders:    []string{"Content-Length"},
			AllowCredentials: true,
			MaxAge:           12 * time.Hour,
		}))
	}

	// API responses carry user data: never cache them
	r.Use(handlers.NoStoreAPI)

	// Enforce HTTPS
	r.Use(func(c *gin.Context) {
		if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
			c.Writer.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	})

	// Set up HTML renderer with templates
	r.SetHTMLTemplate(templates.Templates)

	// Serve static assets (CSS, JS, images from React build)
	assets, err := templates.Assets()
	if err != nil {
		panic(err)
	}
	r.StaticFS("/assets", handlers.NoDirListing(http.FS(assets)))

	// Serve uploads (logos, images, etc.)
	uploads, err := templates.Uploads()
	if err != nil {
		panic(err)
	}
	r.StaticFS("/uploads", handlers.NoDirListing(http.FS(uploads)))

	// Serve specific root files
	rootFiles, err := templates.RootFiles()
	if err != nil {
		panic(err)
	}

	// Serve favicon.ico (using SVG format - modern browsers support it)
	r.GET("/favicon.ico", func(c *gin.Context) {
		// Serve the coffee desk favicon SVG from uploads
		file, err := uploads.Open("coffee-desk-favicon.svg")
		if err != nil {
			c.Status(404)
			return
		}
		defer file.Close()
		c.DataFromReader(200, -1, "image/svg+xml", file, nil)
	})

	// Serve robots.txt
	r.GET("/robots.txt", func(c *gin.Context) {
		file, err := rootFiles.Open("robots.txt")
		if err != nil {
			c.Status(404)
			return
		}
		defer file.Close()
		c.DataFromReader(200, -1, "text/plain", file, nil)
	})

	// Add logging middleware
	r.Use(func(c *gin.Context) {
		log.Printf("📍 REQUEST: %s %s", c.Request.Method, c.Request.URL.Path)
		c.Next()
	})

	// API routes
	api := r.Group("/api")
	{
		api.GET("/ping", func(c *gin.Context) {
			c.JSON(200, gin.H{"message": "pong"})
		})
		api.GET("/authorize", handlers.AuthorizeHandler)
		api.GET("/login/initiate", handlers.IdpInitiatedLoginHandler)
		api.GET("/scalekit/callback", handlers.CallbackHandler)
		api.GET("/session", handlers.SessionHandler)
		api.GET("/logout", handlers.LogoutHandler)
		api.POST("/webhooks/scalekit", handlers.ScalekitWebhookHandler)
		api.GET("/workspace/members", handlers.GetWorkspaceMembersHandler)
		api.POST("/workspace/members", handlers.CreateWorkspaceMemberHandler)
		api.DELETE("/workspace/members/:member_id", handlers.DeleteWorkspaceMemberHandler)
		api.POST("/workspace/members/resend-invite", handlers.ResendInviteHandler)
		api.PUT("/workspace", handlers.UpdateWorkspaceHandler)
		api.POST("/workspace/create", handlers.CreateWorkspaceHandler)
		api.GET("/workspace/domains", handlers.GetDomainsHandler)
		api.POST("/workspace/domains", handlers.CreateDomainsHandler)
		api.DELETE("/workspace/domains/:domain_id", handlers.DeleteDomainHandler)
		api.PUT("/user/profile", handlers.UpdateUserProfileHandler)
		api.GET("/portal/link", handlers.GetPortalLinkHandler)
		api.GET("/scalekit/environment-url", handlers.GetScaleKitEnvironmentURLHandler)
		api.GET("/scalekit/passkeys", handlers.RedirectToPasskeysHandler)
		api.GET("/scalekit/settings", handlers.RedirectToSettingsHandler)
		api.POST("/workspace/onboarding", handlers.OnboardingHandler)

		//
		// Connections routes - registers /api/connections/* endpoints
		connectionsHandler.RegisterRoutes(api)

		// Connected accounts routes - registers GET /api/connections?connector=slack|github
		connectedAccountsHandler.RegisterRoutes(api)

		// Project Management API routes
		api.GET("/projects", handlers.GetProjectsHandler)
		api.POST("/projects", handlers.CreateProjectHandler)
		api.GET("/projects/:id", handlers.GetProjectHandler)
		api.PUT("/projects/:id", handlers.UpdateProjectHandler)
		api.DELETE("/projects/:id", handlers.DeleteProjectHandler)
		api.GET("/tasks", handlers.GetTasksHandler)
		api.POST("/tasks", handlers.CreateTaskHandler)
		api.GET("/tasks/:id", handlers.GetTaskHandler)
		api.PUT("/tasks/:id", handlers.UpdateTaskHandler)
		api.DELETE("/tasks/:id", handlers.DeleteTaskHandler)
	}

	// Serve the React app for page routes, and a JSON 404 for everything else
	r.NoRoute(handlers.NoRouteHandler)

	r.Run(":" + port)
}
