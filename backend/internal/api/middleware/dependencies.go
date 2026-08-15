package middleware

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/httputil"
)

const (
	dependencyPollInterval = 1 * time.Second
	dependencyCheckTimeout = 1 * time.Second
)

type dependencyStatus struct {
	mu             sync.Mutex
	ready          bool
	failedChecks   int
}

func (s *dependencyStatus) recordCheck(success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if success {
		s.ready = true
		s.failedChecks = 0
		return
	}

	s.failedChecks++
	if s.failedChecks >= 2 {
		s.ready = false
	}
}

func (s *dependencyStatus) isReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

func startDependencyMonitor(ctx context.Context, status *dependencyStatus, check func(context.Context) error) {
	runCheck := func() {
		checkCtx, cancel := context.WithTimeout(ctx, dependencyCheckTimeout)
		defer cancel()
		status.recordCheck(check(checkCtx) == nil)
	}

	runCheck()

	ticker := time.NewTicker(dependencyPollInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runCheck()
			}
		}
	}()
}

func newPostgresDependencyStatus(ctx context.Context, pg *pgxpool.Pool) *dependencyStatus {
	status := &dependencyStatus{ready: pg != nil}
	if pg == nil {
		status.ready = false
		return status
	}
	startDependencyMonitor(ctx, status, func(checkCtx context.Context) error { return pg.Ping(checkCtx) })
	return status
}

func newElasticsearchDependencyStatus(ctx context.Context, es *elasticsearch.Client) *dependencyStatus {
	status := &dependencyStatus{ready: es != nil}
	if es == nil {
		status.ready = false
		return status
	}
	startDependencyMonitor(ctx, status, func(checkCtx context.Context) error {
		res, err := es.Info(es.Info.WithContext(checkCtx))
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		if res.IsError() {
			return errors.New(res.Status())
		}
		return nil
	})
	return status
}

// RequirePostgres blocks requests while PostgreSQL is unavailable.
func RequirePostgres(ctx context.Context, pg *pgxpool.Pool) func(http.Handler) http.Handler {
	status := newPostgresDependencyStatus(ctx, pg)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if pg == nil {
				httputil.Error(w, http.StatusServiceUnavailable, "PostgreSQL is not ready yet")
				return
			}
			if !status.isReady() {
				httputil.Error(w, http.StatusServiceUnavailable, "PostgreSQL is not ready yet")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireElasticsearch blocks requests while Elasticsearch is unavailable.
func RequireElasticsearch(ctx context.Context, es *elasticsearch.Client) func(http.Handler) http.Handler {
	status := newElasticsearchDependencyStatus(ctx, es)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if es == nil {
				httputil.Error(w, http.StatusServiceUnavailable, "Elasticsearch is not ready yet")
				return
			}
			if !status.isReady() {
				httputil.Error(w, http.StatusServiceUnavailable, "Elasticsearch is not ready yet")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
