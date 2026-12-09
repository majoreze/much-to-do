package cache

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/Innocent9712/much-to-do/Server/MuchToDo/internal/config"
	"github.com/redis/go-redis/v9"
)

// Cache defines the interface for a caching service.
type Cache interface {
	Get(ctx context.Context, key string, dest interface{}) error
	Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error
	SetMany(ctx context.Context, data map[string]interface{}, expiration time.Duration) error
	Delete(ctx context.Context, key string) error
	Ping(ctx context.Context) error
	Close() error
}

// RedisCache is the Redis implementation of the Cache interface.
type RedisCache struct {
	client *redis.Client
}

// NewCacheService creates and returns a cache service based on the app config.
func NewCacheService(cfg config.Config) Cache {
	if !cfg.EnableCache {
		log.Println("Caching is disabled.")
		return &NoOpCache{}
	}

	log.Println("Caching is enabled. Connecting to Redis...")

	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
		DB:       0,
	})

	// Ping Redis to check the connection.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Printf("Could not connect to Redis: %v. Falling back to NoOpCache.", err)

		if closeErr := rdb.Close(); closeErr != nil {
			log.Printf("Could not close Redis client: %v", closeErr)
		}

		return &NoOpCache{}
	}

	log.Println("Successfully connected to Redis.")
	return &RedisCache{client: rdb}
}

func (r *RedisCache) Get(ctx context.Context, key string, dest interface{}) error {
	val, err := r.client.Get(ctx, key).Result()
	if err != nil {
		return err
	}

	return json.Unmarshal([]byte(val), dest)
}

func (r *RedisCache) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error {
	p, err := json.Marshal(value)
	if err != nil {
		return err
	}

	return r.client.Set(ctx, key, p, expiration).Err()
}

// SetMany stores multiple key-value pairs using a pipeline.
func (r *RedisCache) SetMany(ctx context.Context, data map[string]interface{}, expiration time.Duration) error {
	pipe := r.client.Pipeline()

	for key, value := range data {
		p, err := json.Marshal(value)
		if err != nil {
			log.Printf("Error marshalling value for key %s: %v", key, err)
			continue
		}

		pipe.Set(ctx, key, p, expiration)
	}

	_, err := pipe.Exec(ctx)
	return err
}

func (r *RedisCache) Delete(ctx context.Context, key string) error {
	return r.client.Del(ctx, key).Err()
}

// Ping checks the connection to Redis.
func (r *RedisCache) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

// Close releases the Redis client connection.
func (r *RedisCache) Close() error {
	return r.client.Close()
}

// --- NoOpCache ---

// NoOpCache is a dummy implementation used when caching is disabled.
type NoOpCache struct{}

func (n *NoOpCache) Get(ctx context.Context, key string, dest interface{}) error {
	return redis.Nil
}

func (n *NoOpCache) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error {
	return nil
}

func (n *NoOpCache) SetMany(ctx context.Context, data map[string]interface{}, expiration time.Duration) error {
	return nil
}

func (n *NoOpCache) Delete(ctx context.Context, key string) error {
	return nil
}

// Ping for NoOpCache always succeeds.
func (n *NoOpCache) Ping(ctx context.Context) error {
	return nil
}

// Close is a no-op because NoOpCache has no external connection.
func (n *NoOpCache) Close() error {
	return nil
}
