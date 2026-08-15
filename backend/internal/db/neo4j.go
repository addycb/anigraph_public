package db

import (
	"context"
	"os"
	"time"

	"anigraph/backend/internal/logging"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/config"
)

var neo4jLogger = logging.Component("neo4j")

// NewNeo4jDriver creates a Neo4j driver using environment variables.
// Env vars: NEO4J_URI (default bolt://localhost:7687), NEO4J_USER (default neo4j), NEO4J_PASSWORD (default password).
func NewNeo4jDriver(_ context.Context) (neo4j.DriverWithContext, error) {
	uri := os.Getenv("NEO4J_URI")
	if uri == "" {
		uri = "bolt://localhost:7687"
	}
	user := os.Getenv("NEO4J_USER")
	if user == "" {
		user = "neo4j"
	}
	password := os.Getenv("NEO4J_PASSWORD")
	if password == "" {
		password = "password"
	}

	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""), func(c *config.Config) {
		c.MaxConnectionPoolSize = 50
		c.MaxConnectionLifetime = 3 * time.Hour
	})
	if err != nil {
		return nil, err
	}

	neo4jLogger.Info("driver initialized (lazy)", "uri", uri)
	return driver, nil
}
