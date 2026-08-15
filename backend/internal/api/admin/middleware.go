package admin

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"

	"anigraph/backend/internal/logging"
)

var logger = logging.Component("admin_auth")

// RequireAdmin is middleware that validates the admin API key.
// It checks the Authorization header (Bearer token) or request body adminKey field.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if requestID == "" {
			requestID = logging.NewRequestID()
		}
		w.Header().Set("X-Request-ID", requestID)
		r = r.WithContext(logging.WithRequestID(r.Context(), requestID))

		reqLogger := logger.With(
			"request_id", requestID,
			"path", r.URL.Path,
			"method", r.Method,
		)

		adminKey := os.Getenv("ADMIN_API_KEY")
		if adminKey == "" {
			reqLogger.Error("ADMIN_API_KEY not set in environment")
			http.Error(w, `{"error":"Admin authentication not configured"}`, http.StatusInternalServerError)
			return
		}

		// Only accept Bearer token in Authorization header.
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, `{"error":"Admin authentication required. Provide Bearer token in Authorization header."}`, http.StatusUnauthorized)
			return
		}
		providedKey := strings.TrimPrefix(auth, "Bearer ")

		clientIP := r.Header.Get("X-Forwarded-For")
		if first, _, ok := strings.Cut(clientIP, ","); ok {
			clientIP = strings.TrimSpace(first)
		}
		if clientIP == "" {
			clientIP = r.RemoteAddr
		}

		// Constant-time comparison to prevent timing attacks.
		if subtle.ConstantTimeCompare([]byte(providedKey), []byte(adminKey)) != 1 {
			reqLogger.Warn("failed admin authentication attempt", "client_ip", clientIP)
			http.Error(w, `{"error":"Invalid admin key"}`, http.StatusForbidden)
			return
		}

		reqLogger.Info("admin endpoint accessed", "client_ip", clientIP)
		next.ServeHTTP(w, r)
	})
}
