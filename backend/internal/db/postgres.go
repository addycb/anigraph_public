package db

import (
	"context"
	"fmt"
	"os"
	"time"

	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5/pgxpool"
)

var pgLogger = logging.Component("postgres")

// NewPostgresPool creates a pgxpool connection pool from environment variables.
// Reads from env: POSTGRES_HOST, POSTGRES_PORT, POSTGRES_DB, POSTGRES_USER, POSTGRES_PASSWORD.
func NewPostgresPool(ctx context.Context) (*pgxpool.Pool, error) {
	host := envOrDefault("POSTGRES_HOST", "localhost")
	port := envOrDefault("POSTGRES_PORT", "5432")
	db := envOrDefault("POSTGRES_DB", "anigraph")
	user := envOrDefault("POSTGRES_USER", "anigraph")
	password := envOrDefault("POSTGRES_PASSWORD", "anigraph")

	dsn := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, password, host, port, db)

	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres config: %w", err)
	}

	config.MaxConns = 50
	config.MaxConnIdleTime = 30 * time.Second
	config.ConnConfig.ConnectTimeout = 10 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create postgres pool: %w", err)
	}

	cfg := retry.DefaultConfig(8)
	cfg.BaseDelay = 1 * time.Second
	cfg.MaxDelay = 10 * time.Second
	cfg.Jitter = false
	cfg.LogFunc = func(format string, args ...any) {
		pgLogger.Info(fmt.Sprintf(format, args...))
	}
	if err := retry.Do(cfg, func(_ int) error { return pool.Ping(ctx) }); err != nil {
		pgLogger.Warn("startup ping failed; continuing in degraded mode", "error", err)
		return pool, fmt.Errorf("ping postgres: %w", err)
	}

	pgLogger.Info("connected", "host", host, "port", port, "database", db, "max_conns", config.MaxConns)
	return pool, nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
