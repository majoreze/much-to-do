package database

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

// ConnectMongo establishes a connection to MongoDB using the provided URI.
func ConnectMongo(uri, dbName string) (*mongo.Client, error) {
	// Set a timeout for the connection attempt.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("create MongoDB client: %w", err)
	}

	// Ping the primary node to verify that the connection is alive.
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		// Clean up the client if the connection check fails.
		cleanupCtx, cleanupCancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cleanupCancel()

		if disconnectErr := client.Disconnect(cleanupCtx); disconnectErr != nil {
			return nil, fmt.Errorf(
				"ping MongoDB: %w; additionally failed to disconnect client: %v",
				err,
				disconnectErr,
			)
		}

		return nil, fmt.Errorf("ping MongoDB: %w", err)
	}

	return client, nil
}
