package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("auth")

type Handler struct {
	pg      *pgxpool.Pool
	limiter *middleware.RateLimiter
}

func NewHandler(pg *pgxpool.Pool) *Handler {
	return &Handler{
		pg:      pg,
		limiter: middleware.NewRateLimiter(),
	}
}

// googleUserInfo mirrors the response from Google's userinfo endpoint.
type googleUserInfo struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	VerifiedEmail bool   `json:"verified_email"`
	Name          string `json:"name"`
	GivenName     string `json:"given_name"`
	FamilyName    string `json:"family_name"`
	Picture       string `json:"picture"`
	Locale        string `json:"locale"`
}

// ---------- GET /api/auth/google/login ----------

func (h *Handler) GoogleLogin(w http.ResponseWriter, r *http.Request) {
	clientID := os.Getenv("GOOGLE_CLIENT_ID")
	if clientID == "" {
		httputil.Error(w, http.StatusInternalServerError, "Google OAuth not configured")
		return
	}

	state, err := randomHex(32)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "Failed to generate state")
		return
	}

	localhost := isLocalhost(r)

	// Store state in cookie for CSRF validation in callback.
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    state,
		Path:     "/",
		MaxAge:   600, // 10 minutes
		HttpOnly: true,
		Secure:   !localhost,
		SameSite: http.SameSiteLaxMode,
	})

	redirectURI := buildRedirectURI(r, localhost)

	authURL := "https://accounts.google.com/o/oauth2/v2/auth" +
		"?client_id=" + url.QueryEscape(clientID) +
		"&redirect_uri=" + url.QueryEscape(redirectURI) +
		"&response_type=code" +
		"&scope=" + url.QueryEscape("email profile") +
		"&access_type=offline" +
		"&prompt=consent" +
		"&state=" + url.QueryEscape(state)

	http.Redirect(w, r, authURL, http.StatusFound)
}

// ---------- GET /api/auth/google/callback ----------

func (h *Handler) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	if h.pg == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "PostgreSQL is not ready yet")
		return
	}

	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")

	if code == "" {
		httputil.Error(w, http.StatusBadRequest, "Authorization code missing")
		return
	}

	// Validate state parameter (CSRF).
	storedState := cookieVal(r, "oauth_state")
	if state == "" || storedState == "" || state != storedState {
		// If state cookie was already consumed but user has a valid session,
		// this is a duplicate/replayed callback — just redirect home.
		if sessionID := cookieVal(r, "anigraph_session"); sessionID != "" {
			var exists bool
			_ = h.pg.QueryRow(r.Context(),
				`SELECT EXISTS(SELECT 1 FROM user_sessions WHERE session_id = $1 AND expires_at > NOW())`,
				sessionID,
			).Scan(&exists)
			if exists {
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}
		httputil.Error(w, http.StatusForbidden, "Invalid state parameter - possible CSRF attack")
		return
	}

	// Clear state cookie.
	http.SetCookie(w, &http.Cookie{Name: "oauth_state", Value: "", MaxAge: -1, Path: "/"})

	// Rate limit OAuth callbacks.
	clientIP := middleware.ClientIP(r)
	if !h.limiter.Allow("oauth-callback:"+clientIP, 10, 5*time.Minute) {
		httputil.Error(w, http.StatusTooManyRequests, "Too many requests. Please try again later.")
		return
	}

	localhost := isLocalhost(r)
	redirectURI := buildRedirectURI(r, localhost)

	// Exchange code for access token.
	tokenData, err := exchangeCodeForToken(code, redirectURI)
	if err != nil {
		logger.Error("oauth token exchange failed", "client_ip", clientIP, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "OAuth failed: "+err.Error())
		return
	}

	accessToken, _ := tokenData["access_token"].(string)
	if accessToken == "" {
		httputil.Error(w, http.StatusInternalServerError, "OAuth failed: no access token")
		return
	}

	// Fetch Google user info.
	googleUser, err := fetchGoogleUserInfo(accessToken)
	if err != nil {
		logger.Error("oauth user info fetch failed", "client_ip", clientIP, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "OAuth failed: "+err.Error())
		return
	}

	// Find or create user in database.
	userID, err := h.findOrCreateGoogleUser(r.Context(), googleUser)
	if err != nil {
		logger.Error("oauth user upsert failed", "client_ip", clientIP, "email", googleUser.Email, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "OAuth failed: "+err.Error())
		return
	}

	// Create session.
	sessionID, err := h.createSession(r.Context(), userID, 30)
	if err != nil {
		logger.Error("oauth session creation failed", "client_ip", clientIP, "user_id", userID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "OAuth failed: session creation")
		return
	}

	// Set session cookie.
	http.SetCookie(w, &http.Cookie{
		Name:     "anigraph_session",
		Value:    sessionID,
		Path:     "/",
		MaxAge:   30 * 24 * 60 * 60,
		HttpOnly: true,
		Secure:   !localhost,
		SameSite: http.SameSiteLaxMode,
	})

	// Set CSRF token.
	csrfToken, _ := middleware.GenerateCSRFToken()
	middleware.SetCSRFCookie(w, r, csrfToken)

	// Redirect to return URL or home.
	returnURL := cookieVal(r, "oauth_return_url")
	redirectPath := "/"
	if returnURL != "" {
		if decoded, err := url.QueryUnescape(returnURL); err == nil {
			redirectPath = decoded
		} else {
			redirectPath = returnURL
		}
		// Prevent open redirects: must be a relative path
		if !strings.HasPrefix(redirectPath, "/") || strings.Contains(redirectPath, "://") {
			redirectPath = "/"
		}
		http.SetCookie(w, &http.Cookie{Name: "oauth_return_url", Value: "", MaxAge: -1, Path: "/"})
	}

	protocol := "https"
	if localhost {
		protocol = "http"
	}
	host := r.Host
	sep := "?"
	if strings.Contains(redirectPath, "?") {
		sep = "&"
	}
	http.Redirect(w, r, fmt.Sprintf("%s://%s%s%slogin=success", protocol, host, redirectPath, sep), http.StatusFound)
}

// ---------- GET /api/auth/me ----------

func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	if h.pg == nil {
		httputil.JSON(w, http.StatusServiceUnavailable, map[string]any{
			"authenticated": false,
			"user":          nil,
			"message":       "PostgreSQL is not ready yet",
		})
		return
	}

	sessionID := cookieVal(r, "anigraph_session")
	if sessionID == "" {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"user":          nil,
		})
		return
	}

	// Validate session.
	var userID string
	err := h.pg.QueryRow(r.Context(),
		`SELECT user_id FROM user_sessions
		 WHERE session_id = $1 AND expires_at > NOW()`,
		sessionID,
	).Scan(&userID)

	if err != nil {
		if err == pgx.ErrNoRows {
			// Expired or invalid — clear cookie.
			http.SetCookie(w, &http.Cookie{Name: "anigraph_session", Value: "", MaxAge: -1, Path: "/"})
		}
		httputil.JSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"user":          nil,
		})
		return
	}

	// Get user info.
	var email, name, picture *string
	var createdAt time.Time

	err = h.pg.QueryRow(r.Context(),
		`SELECT email, name, picture, created_at
		 FROM users WHERE user_id = $1`,
		userID,
	).Scan(&email, &name, &picture, &createdAt)

	if err != nil {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"user":          nil,
		})
		return
	}

	// Fold preferences into the auth bootstrap so the client doesn't need a
	// second serial round trip (/user/preferences) before auth resolves — that
	// chain gates first paint on personalized pages. No row -> defaults
	// (mirrors GET /api/user/preferences). A real query error OMITS the field
	// entirely: the client then falls back to the separate fetch, whose failure
	// path preserves the user's localStorage values instead of overriding them
	// with defaults.
	resp := map[string]any{
		"authenticated": true,
		"user": map[string]any{
			"userId":    userID,
			"email":     email,
			"name":      name,
			"picture":   picture,
			"createdAt": createdAt,
		},
	}
	theme := "scholar-light"
	includeAdult := false
	prefErr := h.pg.QueryRow(r.Context(),
		`SELECT theme_id, include_adult FROM user_preferences WHERE user_id = $1`,
		userID,
	).Scan(&theme, &includeAdult)
	if prefErr == nil || prefErr == pgx.ErrNoRows {
		resp["preferences"] = map[string]any{
			"theme":        theme,
			"includeAdult": includeAdult,
		}
	}

	httputil.JSON(w, http.StatusOK, resp)
}

// ---------- GET /api/auth/csrf-token ----------

func (h *Handler) CSRFToken(w http.ResponseWriter, r *http.Request) {
	token := cookieVal(r, "anigraph_csrf")
	if token == "" {
		var err error
		token, err = middleware.GenerateCSRFToken()
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "Failed to generate CSRF token")
			return
		}
		middleware.SetCSRFCookie(w, r, token)
	}
	httputil.JSON(w, http.StatusOK, map[string]any{"token": token})
}

// ---------- POST /api/auth/logout ----------

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	if h.pg == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "PostgreSQL is not ready yet")
		return
	}

	// CSRF is validated by RequireCSRF middleware on the route group.
	sessionID := cookieVal(r, "anigraph_session")
	if sessionID != "" {
		_, err := h.pg.Exec(r.Context(),
			`DELETE FROM user_sessions WHERE session_id = $1`, sessionID)
		if err != nil {
			logger.Error("logout session delete failed", "error", err)
		}
	}

	http.SetCookie(w, &http.Cookie{Name: "anigraph_session", Value: "", MaxAge: -1, Path: "/"})
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Logged out successfully",
	})
}

// ======================== helpers ========================

func (h *Handler) createSession(ctx context.Context, userID string, days int) (string, error) {
	sessionID, err := randomHex(32)
	if err != nil {
		return "", err
	}
	expiresAt := time.Now().AddDate(0, 0, days)
	_, err = h.pg.Exec(ctx,
		`INSERT INTO user_sessions (session_id, user_id, expires_at)
		 VALUES ($1, $2, $3)`,
		sessionID, userID, expiresAt,
	)
	return sessionID, err
}

func (h *Handler) findOrCreateGoogleUser(ctx context.Context, gu *googleUserInfo) (string, error) {
	tx, err := h.pg.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Check by Google ID.
	var userID string
	err = tx.QueryRow(ctx,
		`SELECT user_id FROM users WHERE google_id = $1`, gu.ID,
	).Scan(&userID)

	if err == nil {
		// Existing user — update info.
		_, _ = tx.Exec(ctx,
			`UPDATE users SET name = $1, email = $2, picture = $3, last_active = CURRENT_TIMESTAMP
			 WHERE google_id = $4`,
			gu.Name, gu.Email, gu.Picture, gu.ID,
		)
		h.ensureFavoritesList(ctx, tx, userID)
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return userID, nil
	}
	if err != pgx.ErrNoRows {
		return "", fmt.Errorf("lookup by google_id: %w", err)
	}

	// Check by email.
	err = tx.QueryRow(ctx,
		`SELECT user_id FROM users WHERE email = $1`, gu.Email,
	).Scan(&userID)

	if err == nil {
		// Link Google account to existing user.
		_, _ = tx.Exec(ctx,
			`UPDATE users SET google_id = $1, name = $2, picture = $3, last_active = CURRENT_TIMESTAMP
			 WHERE email = $4`,
			gu.ID, gu.Name, gu.Picture, gu.Email,
		)
		h.ensureFavoritesList(ctx, tx, userID)
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return userID, nil
	}
	if err != pgx.ErrNoRows {
		return "", fmt.Errorf("lookup by email: %w", err)
	}

	// Create new user.
	err = tx.QueryRow(ctx,
		`INSERT INTO users (google_id, email, name, picture)
		 VALUES ($1, $2, $3, $4) RETURNING user_id`,
		gu.ID, gu.Email, gu.Name, gu.Picture,
	).Scan(&userID)
	if err != nil {
		return "", fmt.Errorf("insert user: %w", err)
	}

	_, _ = tx.Exec(ctx,
		`INSERT INTO user_lists (user_id, name, description, list_type, is_public, share_token)
		 VALUES ($1, 'Favorites', 'Your favorite anime', 'favorites', FALSE, gen_random_uuid()::text)`,
		userID,
	)

	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return userID, nil
}

func (h *Handler) ensureFavoritesList(ctx context.Context, tx pgx.Tx, userID string) {
	_, _ = tx.Exec(ctx,
		`INSERT INTO user_lists (user_id, name, description, list_type, is_public, share_token)
		 SELECT $1::varchar, 'Favorites', 'Your favorite anime', 'favorites', FALSE, gen_random_uuid()::text
		 WHERE NOT EXISTS (
		   SELECT 1 FROM user_lists WHERE user_id = $1 AND list_type = 'favorites'
		 )`,
		userID,
	)
}

// exchangeCodeForToken calls Google's token endpoint.
func exchangeCodeForToken(code, redirectURI string) (map[string]any, error) {
	data := url.Values{
		"code":          {code},
		"client_id":     {os.Getenv("GOOGLE_CLIENT_ID")},
		"client_secret": {os.Getenv("GOOGLE_CLIENT_SECRET")},
		"redirect_uri":  {redirectURI},
		"grant_type":    {"authorization_code"},
	}

	resp, err := http.Post("https://oauth2.googleapis.com/token",
		"application/x-www-form-urlencoded", strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token response %d: %s", resp.StatusCode, body)
	}

	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("token decode: %w", err)
	}
	return result, nil
}

// fetchGoogleUserInfo calls Google's userinfo endpoint.
func fetchGoogleUserInfo(accessToken string) (*googleUserInfo, error) {
	req, _ := http.NewRequest("GET", "https://www.googleapis.com/oauth2/v2/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("userinfo request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo response %d: %s", resp.StatusCode, body)
	}

	var info googleUserInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("userinfo decode: %w", err)
	}
	return &info, nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func cookieVal(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func isLocalhost(r *http.Request) bool {
	host := r.Host
	if host == "" {
		host = r.Header.Get("Host")
	}
	return strings.Contains(host, "localhost")
}

func buildRedirectURI(r *http.Request, localhost bool) string {
	protocol := "https"
	host := r.Host
	if localhost {
		protocol = "http"
	}
	return protocol + "://" + host + "/api/auth/google/callback"
}
