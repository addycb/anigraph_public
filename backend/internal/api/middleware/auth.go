package middleware

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
)

var authLogger = logging.Component("auth_middleware")

type contextKey string

const (
	// UserIDKey is the context key for the authenticated user's UUID.
	UserIDKey contextKey = "userId"
	// UserEmailKey is the context key for the authenticated user's email.
	UserEmailKey contextKey = "userEmail"
	// UserNameKey is the context key for the authenticated user's display name.
	UserNameKey contextKey = "userName"
)

// GetUserID returns the authenticated user ID from context, or empty string.
func GetUserID(ctx context.Context) string {
	v, _ := ctx.Value(UserIDKey).(string)
	return v
}

// Auth is middleware that validates the anigraph_session cookie against the
// user_sessions table. On success it sets user info in the request context.
// If required is true, returns 401 when not authenticated.
func Auth(pg *pgxpool.Pool, required bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if pg == nil {
				if required {
					httputil.Error(w, http.StatusServiceUnavailable, "PostgreSQL is not ready yet")
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			sessionID := cookieValue(r, "anigraph_session")
			if sessionID == "" {
				if required {
					httputil.Error(w, http.StatusUnauthorized, "Authentication required")
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			var userID, email, name string
			err := pg.QueryRow(r.Context(),
				`SELECT s.user_id, COALESCE(u.email, ''), COALESCE(u.name, '')
				 FROM user_sessions s
				 JOIN users u ON s.user_id = u.user_id
				 WHERE s.session_id = $1 AND s.expires_at > NOW()`,
				sessionID,
			).Scan(&userID, &email, &name)

			if err != nil {
				if err == pgx.ErrNoRows {
					if required {
						httputil.Error(w, http.StatusUnauthorized, "Invalid or expired session")
						return
					}
					next.ServeHTTP(w, r)
					return
				}
				authLogger.Error("session validation failed", "error", err)
				if required {
					httputil.Error(w, http.StatusInternalServerError, "Session validation failed")
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			ctx := r.Context()
			ctx = context.WithValue(ctx, UserIDKey, userID)
			ctx = context.WithValue(ctx, UserEmailKey, email)
			ctx = context.WithValue(ctx, UserNameKey, name)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}
