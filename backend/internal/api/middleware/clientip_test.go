package middleware

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	tests := []struct {
		name   string
		realIP string
		xff    string
		remote string
		want   string
	}{
		{
			name:   "trusts X-Real-IP first",
			realIP: "203.0.113.7",
			xff:    "198.51.100.1, 203.0.113.7",
			remote: "172.18.0.2:41234",
			want:   "203.0.113.7",
		},
		{
			name:   "takes last XFF entry, not spoofable first",
			xff:    "1.2.3.4, 203.0.113.7",
			remote: "172.18.0.2:41234",
			want:   "203.0.113.7",
		},
		{
			name:   "single XFF entry",
			xff:    "203.0.113.7",
			remote: "172.18.0.2:41234",
			want:   "203.0.113.7",
		},
		{
			name:   "falls back to RemoteAddr without port",
			remote: "203.0.113.7:41234",
			want:   "203.0.113.7",
		},
		{
			name:   "RemoteAddr without port passes through",
			remote: "203.0.113.7",
			want:   "203.0.113.7",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.remote
			if tt.realIP != "" {
				r.Header.Set("X-Real-IP", tt.realIP)
			}
			if tt.xff != "" {
				r.Header.Set("X-Forwarded-For", tt.xff)
			}
			if got := ClientIP(r); got != tt.want {
				t.Errorf("ClientIP() = %q, want %q", got, tt.want)
			}
		})
	}
}
