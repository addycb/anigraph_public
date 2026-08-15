package middleware

import (
	"net"
	"net/http"
	"strings"
)

// ClientIP returns the client IP for rate-limit keys and logging.
// X-Real-IP is trusted because nginx always sets it from the
// connection address and the backend is not directly reachable in
// prod. X-Forwarded-For is a fallback: only the LAST entry is used,
// since nginx appends the real address ($proxy_add_x_forwarded_for)
// and any earlier entries are client-supplied and spoofable.
func ClientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
