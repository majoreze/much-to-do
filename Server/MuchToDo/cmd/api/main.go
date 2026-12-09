// @title           MuchToDo API
// @version         1.0
// @description     This is an API for MuchToDo application with user authentication.
// @termsOfService  http://swagger.io/terms/
// @contact.name   API Support - Innocent
// @contact.url    https://github.com/Innocent9712
// @contact.email  innocent@altschoolafrica.com
// @license.name  Apache 2.0
// @license.url   http://www.apache.org/licenses/LICENSE-2.0.html
// @BasePath  /
// @securityDefinitions.apikey ApiKeyAuth
// @in header
// @name Authorization
// @description "Type 'Bearer' followed by a space and a JWT token."
package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/redis/go-redis/v9"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/auth"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/cache"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/config"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/database"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/handlers"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/logger"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/middleware"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/routes"

	// Swagger imports
	_ "github.com/Innocent9712/much-to-do/Server/MuchToDo/docs" // This is required for swag to find your docs
)

const usernameCacheSentinelKey = "username_cache_initialized"
const usernameCacheTTL = 24 * time.Hour

func main() {
	if err := run(); err != nil {
		slog.Error("Application exited with an error", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadConfig(".")
	if err != nil {
		return fmt.Errorf("could not load config: %w", err)
	}

	logger.InitLogger(cfg)
	slog.Info("Logger initialized", "level", cfg.LogLevel, "format", cfg.LogFormat)

	dbClient, err := database.ConnectMongo(cfg.MongoURI, cfg.DBName)
	if err != nil {
		return fmt.Errorf("could not connect to MongoDB: %w", err)
	}

	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := dbClient.Disconnect(ctx); err != nil {
			slog.Error("Error disconnecting from MongoDB", slog.Any("error", err))
		}
	}()

	slog.Info("Successfully connected to MongoDB.")

	cacheService := cache.NewCacheService(cfg)

	defer func() {
		if err := cacheService.Close(); err != nil {
			slog.Error("Error closing cache service", slog.Any("error", err))
		}
	}()

	tokenService := auth.NewTokenService(cfg.JWTSecretKey, cfg.JWTExpirationHours)

	preloadUsernamesIntoCache(dbClient, cacheService, cfg)

	router := setupRouter(dbClient, cfg, tokenService, cacheService)

	if err := startServer(router, cfg.ServerPort); err != nil {
		return fmt.Errorf("API server error: %w", err)
	}

	return nil
}

// preloadUsernamesIntoCache queries for all usernames and loads them into the cache,
// but only if caching is enabled and the sentinel key does not exist.
func preloadUsernamesIntoCache(db *mongo.Client, cacheSvc cache.Cache, cfg config.Config) {
	if !cfg.EnableCache {
		slog.Info("Caching is disabled. Skipping username preloading.")
		return
	}

	// Check whether username preloading has already been completed.
	cacheCtx, cacheCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cacheCancel()

	var sentinelVal string
	err := cacheSvc.Get(cacheCtx, usernameCacheSentinelKey, &sentinelVal)

	if err == nil {
		slog.Info("Username cache already initialized. Skipping preload.")
		return
	}

	if !errors.Is(err, redis.Nil) {
		slog.Error("Could not check username cache sentinel", slog.Any("error", err))
		return
	}

	slog.Info("Preloading usernames into cache...")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	userCollection := db.Database(cfg.DBName).Collection("users")

	// Retrieve only the username field to reduce database overhead.
	opts := options.Find().SetProjection(bson.M{"username": 1})

	cursor, err := userCollection.Find(ctx, bson.D{}, opts)
	if err != nil {
		slog.Error("Error querying for usernames to preload", slog.Any("error", err))
		return
	}
	defer cursor.Close(ctx)

	// Prepare username entries for batch insertion into Redis.
	usernamesToCache := make(map[string]interface{})

	for cursor.Next(ctx) {
		var result struct {
			Username string `bson:"username"`
		}

		if err := cursor.Decode(&result); err != nil {
			slog.Warn("Error decoding username during preload", slog.Any("error", err))
			continue
		}

		if result.Username != "" {
			cacheKey := fmt.Sprintf("username-taken:%s", result.Username)
			usernamesToCache[cacheKey] = true
		}
	}

	if err := cursor.Err(); err != nil {
		slog.Error("Cursor error during username preload", slog.Any("error", err))
		return
	}

	// Insert usernames only when there are entries to cache.
	if len(usernamesToCache) > 0 {
		if err := cacheSvc.SetMany(ctx, usernamesToCache, usernameCacheTTL); err != nil {
			slog.Error("Error preloading usernames into cache", slog.Any("error", err))
			return
		}
	}

	// Mark the preload as completed, including when no usernames were found.
	if err := cacheSvc.Set(ctx, usernameCacheSentinelKey, "true", usernameCacheTTL); err != nil {
		slog.Error("Could not set username cache sentinel", slog.Any("error", err))
		return
	}

	slog.Info("Username cache preloading completed", "count", len(usernamesToCache))
}

// setupRouter initializes the Gin router and sets up the routes.
func setupRouter(db *mongo.Client, cfg config.Config, tokenSvc *auth.TokenService, cacheSvc cache.Cache) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.Default()

	// Initialize collections
	todoCollection := db.Database(cfg.DBName).Collection("todos")
	userCollection := db.Database(cfg.DBName).Collection("users")

	// Initialize handlers
	todoHandler := handlers.NewTodoHandler(todoCollection)
	userHandler := handlers.NewUserHandler(userCollection, todoCollection, tokenSvc, cacheSvc, db, cfg)
	healthHandler := handlers.NewHealthHandler(db, cacheSvc, cfg.EnableCache)

	// Middleware
	corsMiddleware := middleware.CORSMiddleware(cfg.AllowedOrigins)
	// corsMiddleware := middleware.CORSMiddleware2()
	authMiddleware := middleware.AuthMiddleware(tokenSvc, cfg)

	// Apply CORS middleware to the router
	router.Use(corsMiddleware)

	// Register all routes
	routes.RegisterRoutes(router, userHandler, todoHandler, healthHandler, authMiddleware)

	// A simple ping route for health checks
	router.GET("/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "pong"})
	})

	router.GET("/", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "Welcome to MuchToDo API"})
	})

	// Test route to debug /todos issue
	router.GET("/test-todos", func(c *gin.Context) {
		println("=== TEST TODOS ROUTE HIT ===")
		c.JSON(http.StatusOK, gin.H{"message": "Test todos route works!"})
	})

	// Handle 404
	router.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Route not found"})
	})

	return router
}

// startServer starts the HTTP server and handles graceful shutdown.
func startServer(router *gin.Engine, port string) error {
	srv := &http.Server{
		Addr:    ":" + port,
		Handler: router,
	}

	// Reserve the network address before starting the server.
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("could not listen on %s: %w", srv.Addr, err)
	}

	serverErr := make(chan error, 1)

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	// Start serving HTTP requests using the existing listener.
	go func() {
		slog.Info("Server starting", "port", port)

		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		return fmt.Errorf("HTTP server failed: %w", err)

	case sig := <-quit:
		slog.Info("Shutting down server...", "signal", sig)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("Graceful shutdown failed", slog.Any("error", err))

		if closeErr := srv.Close(); closeErr != nil {
			return fmt.Errorf(
				"graceful shutdown failed: %w; forced close also failed: %v",
				err,
				closeErr,
			)
		}

		return fmt.Errorf("graceful shutdown failed: %w", err)
	}

	slog.Info("Server exiting.")
	return nil
}
