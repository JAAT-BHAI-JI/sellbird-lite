// Package dashboard serves Sellbird'\''s loopback-authenticated local web UI and JSON API.
package dashboard

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// AuthTokens holds the operator and agent bearer tokens for dashboard API requests.
type AuthTokens struct {
	UserToken  string
	AgentToken string
	InstanceID string
}

// EnsureTokens loads or creates owner-only dashboard and agent tokens under <home>/data/.
func EnsureTokens(home string) (AuthTokens, error) {
	dataDir := filepath.Join(home, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return AuthTokens{}, err
	}
	ut, err := loadOrCreateToken(filepath.Join(dataDir, "dashboard-token"))
	if err != nil {
		return AuthTokens{}, err
	}
	at, err := loadOrCreateToken(filepath.Join(dataDir, "agent-token"))
	if err != nil {
		return AuthTokens{}, err
	}
	return AuthTokens{
		UserToken:  ut,
		AgentToken: at,
		InstanceID: randToken(16),
	}, nil
}

func loadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if len(tok) >= 43 {
			return tok, nil
		}
	}
	tok := randToken(32)
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

func randToken(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func isLoopbackHost(hostHeader string) bool {
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" || host == "::1" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Guard wraps an http.Handler with loopback host verification, security headers, and Bearer auth.
func Guard(tokens AuthTokens, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if orig := r.Header.Get("Origin"); orig != "" {
			if u, err := url.Parse(orig); err != nil || !isLoopbackHost(u.Host) {
				http.Error(w, "cross-origin forbidden", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")

		p := r.URL.Path
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			(p == "/" || p == "/api/instance" || strings.HasPrefix(p, "/static/")) {
			next.ServeHTTP(w, r)
			return
		}
		if p == "/api/pane/redeem" && r.Method == http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}

		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		cand := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		uOK := subtle.ConstantTimeCompare([]byte(cand), []byte(tokens.UserToken)) == 1
		aOK := subtle.ConstantTimeCompare([]byte(cand), []byte(tokens.AgentToken)) == 1
		if !uOK && !aOK {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
