package db

import (
	"context"
	"fmt"
	"os"
	"time"

	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/retry"

	"github.com/elastic/go-elasticsearch/v8"
)

var esLogger = logging.Component("elasticsearch")

// NewElasticsearchClient creates an Elasticsearch client from environment variables.
// It retries the connection up to 10 times with exponential backoff (max ~60s total wait).
func NewElasticsearchClient() (*elasticsearch.Client, error) {
	node := os.Getenv("ELASTICSEARCH_NODE")
	if node == "" {
		node = "http://localhost:9200"
	}

	client, err := elasticsearch.NewClient(elasticsearch.Config{
		Addresses:  []string{node},
		MaxRetries: 3,
		Transport:  nil, // use default
	})
	if err != nil {
		return nil, fmt.Errorf("create elasticsearch client: %w", err)
	}

	cfg := retry.DefaultConfig(10)
	cfg.BaseDelay = 1 * time.Second
	cfg.MaxDelay = 10 * time.Second
	cfg.Jitter = false
	cfg.LogFunc = func(format string, args ...any) {
		esLogger.Info(fmt.Sprintf(format, args...))
	}
	if err := retry.Do(cfg, func(_ int) error {
		return pingES(client)
	}); err != nil {
		esLogger.Warn("startup ping failed, continuing in degraded mode", "error", err)
		return client, fmt.Errorf("elasticsearch: %w", err)
	}
	esLogger.Info("connected", "node", node)
	return client, nil
}

func pingES(client *elasticsearch.Client) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := client.Info(client.Info.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("elasticsearch info: %w", err)
	}
	_ = res.Body.Close()
	if res.IsError() {
		return fmt.Errorf("elasticsearch info: status %s", res.Status())
	}
	return nil
}
