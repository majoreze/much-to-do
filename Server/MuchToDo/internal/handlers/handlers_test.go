//go:build integration

package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	redisClient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/suite"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/mongodb"
	redisContainerModule "github.com/testcontainers/testcontainers-go/modules/redis"
	"go.mongodb.org/mongo-driver/mongo"

	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/auth"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/cache"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/config"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/database"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/handlers"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/logger"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/middleware"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/models"
	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/routes"
)

// UserHandlerIntegrationTestSuite is the suite for integration tests.
type UserHandlerIntegrationTestSuite struct {
	suite.Suite

	db           *mongo.Client
	cacheService cache.Cache
	redisClient  *redisClient.Client
	router       *gin.Engine
	cfg          config.Config
	tokenService *auth.TokenService

	// Containers
	mongoContainer *mongodb.MongoDBContainer
	redisContainer *redisContainerModule.RedisContainer
}

// SetupSuite runs once before all tests in the suite.
func (s *UserHandlerIntegrationTestSuite) SetupSuite() {
	ctx := context.Background()

	// Initialize Logger
	logger.InitLogger(config.Config{LogLevel: "debug", LogFormat: "text"})
	slog.Info("Setting up integration test suite...")

	// Start MongoDB container
	mongoContainer, err := mongodb.RunContainer(
		ctx,
		testcontainers.WithImage("mongo:6.0"),
		mongodb.WithReplicaSet("rs0"),
	)
	s.Require().NoError(err, "Failed to start MongoDB container")
	s.mongoContainer = mongoContainer

	// Start Redis container
	redisContainer, err := redisContainerModule.RunContainer(ctx, testcontainers.WithImage("redis:7"))
	s.Require().NoError(err, "Failed to start Redis container")
	s.redisContainer = redisContainer

	// Get the connection strings from the containers
	mongoURI, err := mongoContainer.ConnectionString(ctx)
	s.Require().NoError(err)
	mongoURI += "&directConnection=true"
	redisFullURI, err := redisContainer.ConnectionString(ctx)
	s.Require().NoError(err)

	// --- FIX: Parse the full Redis URI to get just host:port ---
	redisURL, err := url.Parse(redisFullURI)
	s.Require().NoError(err, "Failed to parse Redis URI")
	redisAddr := redisURL.Host // This extracts "localhost:xxxxx"

	// Create a direct Redis client for integration test management.
	s.redisClient = redisClient.NewClient(&redisClient.Options{
		Addr: redisAddr,
	})

	// Verify Redis connectivity.
	err = s.redisClient.Ping(ctx).Err()
	s.Require().NoError(err, "Failed to connect to Redis test container")

	// Create a test config
	s.cfg = config.Config{
		MongoURI:           mongoURI,
		DBName:             "testdb",
		EnableCache:        true,
		RedisAddr:          redisAddr, // Use the corrected address
		JWTSecretKey:       "a-secure-test-secret-key-that-is-long",
		JWTExpirationHours: 1,
	}

	// Connect to the test database
	dbClient, err := database.ConnectMongo(s.cfg.MongoURI, s.cfg.DBName)
	s.Require().NoError(err, "Failed to connect to test MongoDB")
	s.db = dbClient

	// Initialize services
	s.cacheService = cache.NewCacheService(s.cfg)

	// Verify that the integration test is using a real Redis cache.
	_, isRedisCache := s.cacheService.(*cache.RedisCache)

	s.Require().True(
		isRedisCache,
		"Integration tests must use RedisCache, not NoOpCache",
	)

	// Verify Redis connectivity through the cache service.
	s.Require().NoError(
		s.cacheService.Ping(ctx),
		"Cache service should connect successfully to Redis",
	)

	s.tokenService = auth.NewTokenService(s.cfg.JWTSecretKey, s.cfg.JWTExpirationHours)

	// Setup router
	gin.SetMode(gin.TestMode)
	s.router = gin.Default()

	userCollection := s.db.Database(s.cfg.DBName).Collection("users")
	todoCollection := s.db.Database(s.cfg.DBName).Collection("todos")

	// Initialise application handlers

	userHandler := handlers.NewUserHandler(
		userCollection,
		todoCollection,
		s.tokenService,
		s.cacheService,
		s.db,
		s.cfg,
	)

	todoHandler := handlers.NewTodoHandler(todoCollection)

	healthHandler := handlers.NewHealthHandler(
		s.db,
		s.cacheService,
		s.cfg.EnableCache,
	)

	// Initialise authentication middleware
	authMiddleware := middleware.AuthMiddleware(s.tokenService, s.cfg)

	// Register the application's actual routes
	routes.RegisterRoutes(
		s.router,
		userHandler,
		todoHandler,
		healthHandler,
		authMiddleware,
	)
}

// TearDownSuite runs once after all tests in the suite have finished.
func (s *UserHandlerIntegrationTestSuite) TearDownSuite() {
	slog.Info("Tearing down integration test suite...")

	ctx := context.Background()

	// Close the direct Redis client.
	if s.redisClient != nil {
		if err := s.redisClient.Close(); err != nil {
			s.T().Errorf("Failed to close Redis client: %v", err)
		}
	}

	// Close the application's cache service.
	if s.cacheService != nil {
		if err := s.cacheService.Close(); err != nil {
			s.T().Errorf("Failed to close cache service: %v", err)
		}
	}

	// Disconnect MongoDB.
	if s.db != nil {
		if err := s.db.Disconnect(ctx); err != nil {
			s.T().Errorf("Failed to disconnect MongoDB: %v", err)
		}
	}

	// Terminate MongoDB container.
	if s.mongoContainer != nil {
		if err := s.mongoContainer.Terminate(ctx); err != nil {
			s.T().Errorf("Failed to terminate MongoDB container: %v", err)
		}
	}

	// Terminate Redis container.
	if s.redisContainer != nil {
		if err := s.redisContainer.Terminate(ctx); err != nil {
			s.T().Errorf("Failed to terminate Redis container: %v", err)
		}
	}
}

// TearDownTest cleans up test data after each test.
func (s *UserHandlerIntegrationTestSuite) TearDownTest() {
	ctx := context.Background()
	db := s.db.Database(s.cfg.DBName)

	// Remove users created during the test.
	_, err := db.Collection("users").DeleteMany(ctx, gin.H{})
	s.Require().NoError(err)

	// Remove todos created during the test.
	_, err = db.Collection("todos").DeleteMany(ctx, gin.H{})
	s.Require().NoError(err)

	// Clear Redis data to prevent cache leakage between tests.
	err = s.redisClient.FlushDB(ctx).Err()
	s.Require().NoError(err)
}

// TestUserHandlerIntegrationTestSuite runs the entire suite.
func TestUserHandlerIntegrationTestSuite(t *testing.T) {
	if os.Getenv("INTEGRATION") == "" {
		t.Skip("Skipping integration tests: set INTEGRATION environment variable to run")
	}
	suite.Run(t, new(UserHandlerIntegrationTestSuite))
}

// TestRegisterUser tests the user registration endpoint.
func (s *UserHandlerIntegrationTestSuite) TestRegisterUser_Success() {
	// Define the payload
	payload := models.RegisterUserDTO{
		FirstName: "John",
		LastName:  "Doe",
		Username:  "johndoe",
		Password:  "password123",
	}
	body, err := json.Marshal(payload)
	s.Require().NoError(err)

	// Create the request
	req, err := http.NewRequest(
		http.MethodPost,
		"/api/auth/register",
		bytes.NewBuffer(body),
	)
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")

	// Perform the request
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)

	// Assert the response
	s.Equal(http.StatusCreated, w.Code, "Expected status code 201")

	var response map[string]interface{}
	err = json.Unmarshal(w.Body.Bytes(), &response)
	s.Require().NoError(err)
	s.Equal("User registered successfully", response["message"])
	// s.NotNil(response["user"])

	// Verify the user was created in the database
	ctx := context.Background()
	userCollection := s.db.Database(s.cfg.DBName).Collection("users")
	var user models.User
	err = userCollection.FindOne(ctx, gin.H{"username": "johndoe"}).Decode(&user)
	s.Require().NoError(err, "User should exist in the database after registration")
	s.Equal("John", user.FirstName)
}
