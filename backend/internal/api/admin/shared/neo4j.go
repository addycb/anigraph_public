package shared

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"anigraph/backend/internal/db"
	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/retry"
)

var logger = logging.Component("admin_neo4j")

const neo4jContainer = "anigraph-neo4j"

// neo4jContainerState returns "running", "exited", "created", etc., or "" if
// the container does not exist.
func neo4jContainerState(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Status}}", neo4jContainer).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func neo4jNetworkName() string {
	return envOr("COMPOSE_NETWORK", "anigraph_anigraph-network")
}

func ensureDockerNetwork(ctx context.Context, network string) error {
	if err := exec.CommandContext(ctx, "docker", "network", "inspect", network).Run(); err == nil {
		return nil
	}
	logger.Info("neo4j docker network missing; creating", "network", network)
	out, err := exec.CommandContext(ctx, "docker", "network", "create", "--driver", "bridge", "--ipv6", network).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker network create failed: %w — %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ensureNeo4jImage checks whether the Neo4j image exists locally and builds it
// from the mounted build context if it does not.
func ensureNeo4jImage(ctx context.Context, image string) error {
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", image).Run(); err == nil {
		return nil // image exists
	}
	buildCtx := envOr("NEO4J_BUILD_CONTEXT", "/app/neo4j-build")
	logger.Info("neo4j image missing locally; building", "image", image, "build_context", buildCtx)
	out, err := exec.CommandContext(ctx, "docker", "build", "-t", image, buildCtx).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker build failed: %w — %s", err, strings.TrimSpace(string(out)))
	}
	logger.Info("neo4j image built successfully", "image", image)
	return nil
}

// createNeo4jContainer creates the neo4j container using docker create, reusing
// existing named volumes so no data is lost. Builds the image automatically if
// it is not present.
func createNeo4jContainer(ctx context.Context) error {
	image := envOr("NEO4J_IMAGE", "anigraph-neo4j")
	if err := ensureNeo4jImage(ctx, image); err != nil {
		return err
	}
	network := neo4jNetworkName()
	if err := ensureDockerNetwork(ctx, network); err != nil {
		return err
	}
	dataVol := envOr("NEO4J_DATA_VOLUME", "anigraph_neo4j-data")
	logsVol := envOr("NEO4J_LOGS_VOLUME", "anigraph_neo4j-logs")
	importDir := envOr("NEO4J_IMPORT_HOST_DIR", "/app/data/neo4j_import")

	args := []string{
		"create",
		"--name", neo4jContainer,
		"--network", network,
		"--network-alias", "neo4j",
		"--restart", "unless-stopped",
		"--memory", "5g",
		"--cpus", "1.0",
		"-p", "7475:7475",
		"-v", dataVol + ":/data",
		"-v", logsVol + ":/logs",
		"-v", importDir + ":/var/lib/neo4j/import",
		"-e", "NEO4J_AUTH=none",
		"-e", "NEO4J_PLUGINS=[\"apoc\",\"apoc-extended\"]",
		"-e", "NEO4J_dbms_security_procedures_unrestricted=apoc.*",
		"-e", "NEO4J_dbms_security_procedures_allowlist=apoc.*",
		"-e", "NEO4J_apoc_import_file_enabled=true",
		"-e", "NEO4J_apoc_export_file_enabled=true",
		"-e", "NEO4J_apoc_extended=true",
		"-e", "NEO4J_apoc_import_file_use__neo4j__config=true",
		"-e", "NEO4J_dbms_memory_heap_initial__size=2g",
		"-e", "NEO4J_dbms_memory_heap_max__size=2g",
		"-e", "NEO4J_server_memory_pagecache_size=2g",
		"-e", "RESET_PORT=7475",
		image,
	}

	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker create failed: %w — %s", err, strings.TrimSpace(string(out)))
	}
	logger.Info("neo4j container created", "image", image)
	return nil
}

func startNeo4jContainer(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "docker", "start", neo4jContainer).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker start failed: %w — %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func isMissingDockerNetworkError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "failed to set up container networking") &&
		strings.Contains(msg, "network") &&
		strings.Contains(msg, "not found")
}

func recreateNeo4jContainer(ctx context.Context) error {
	logger.Warn("neo4j container has stale docker network attachment; recreating container")
	out, err := exec.CommandContext(ctx, "docker", "rm", neo4jContainer).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker rm failed: %w — %s", err, strings.TrimSpace(string(out)))
	}
	if err := createNeo4jContainer(ctx); err != nil {
		return err
	}
	if err := startNeo4jContainer(ctx); err != nil {
		return fmt.Errorf("docker start after recreate failed: %w", err)
	}
	logger.Info("neo4j container recreated and started")
	return nil
}

// EnsureNeo4j starts the Neo4j Docker container (creating it if needed) and
// ensures the driver is connected. If d.Neo4j was nil at startup, it lazily
// initializes the driver.
func (d *Deps) EnsureNeo4j(ctx context.Context) error {
	state := neo4jContainerState(ctx)

	switch state {
	case "":
		logger.Info("neo4j container missing; creating")
		if err := createNeo4jContainer(ctx); err != nil {
			return err
		}
		if err := startNeo4jContainer(ctx); err != nil {
			return fmt.Errorf("docker start after create failed: %w", err)
		}
		logger.Info("neo4j container started")
	case "running":
		logger.Info("neo4j container already running")
	default:
		logger.Info("neo4j container starting from existing state", "state", state)
		if err := startNeo4jContainer(ctx); err != nil {
			if isMissingDockerNetworkError(err) {
				if recreateErr := recreateNeo4jContainer(ctx); recreateErr != nil {
					return fmt.Errorf("docker start failed with missing network; recreate failed: %w", recreateErr)
				}
				break
			}
			return err
		}
	}

	retryCfg := retry.Config{
		MaxAttempts: 40,
		BaseDelay:   3 * time.Second,
		MaxDelay:    3 * time.Second,
		LogFunc: func(format string, args ...any) {
			logger.Info("neo4j readiness retry", "message", fmt.Sprintf(format, args...))
		},
	}

	if d.Neo4j == nil {
		logger.Info("neo4j driver nil at startup; attempting lazy init")
		return retry.Do(retryCfg, func(_ int) error {
			driver, err := db.NewNeo4jDriver(ctx)
			if err != nil {
				return err
			}
			if err := driver.VerifyConnectivity(ctx); err != nil {
				_ = driver.Close(ctx)
				return err
			}
			d.Neo4j = driver
			logger.Info("neo4j lazy init succeeded")
			return nil
		})
	}

	return retry.Do(retryCfg, func(_ int) error {
		if err := d.Neo4j.VerifyConnectivity(ctx); err != nil {
			return err
		}
		logger.Info("neo4j is ready")
		return nil
	})
}

// StopNeo4j stops the Neo4j Docker container.
func (d *Deps) StopNeo4j(ctx context.Context) error {
	if state := neo4jContainerState(ctx); state != "running" {
		logger.Info("neo4j container stop skipped", "state", state)
		return nil
	}
	if out, err := exec.CommandContext(ctx, "docker", "stop", neo4jContainer).CombinedOutput(); err != nil {
		return fmt.Errorf("docker stop failed: %w — %s", err, strings.TrimSpace(string(out)))
	}
	logger.Info("neo4j container stopped")
	return nil
}
