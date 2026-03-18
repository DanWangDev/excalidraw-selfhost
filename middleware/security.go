package middleware

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const defaultContentSecurityPolicy = "default-src 'self'; connect-src 'self' https: wss:; img-src 'self' data: blob: https:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; worker-src 'self' blob:; font-src 'self' data:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'"

func LoadAllowedOriginsFromEnv() ([]string, error) {
	raw := strings.TrimSpace(os.Getenv("APP_ALLOWED_ORIGINS"))
	if raw == "" {
		return nil, fmt.Errorf("APP_ALLOWED_ORIGINS must be set")
	}

	allowedOrigins := make([]string, 0)
	seen := make(map[string]struct{})
	for _, value := range strings.Split(raw, ",") {
		origin, err := normalizeOrigin(value)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		allowedOrigins = append(allowedOrigins, origin)
	}

	if len(allowedOrigins) == 0 {
		return nil, fmt.Errorf("APP_ALLOWED_ORIGINS must contain at least one valid origin")
	}
	return allowedOrigins, nil
}

func StrictOrigin(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		allowed[origin] = struct{}{}
	}

	allowedMethods := "GET, POST, PUT, DELETE, OPTIONS"
	allowedHeaders := "Accept, Authorization, Content-Type, Content-Length, X-CSRF-Token, Origin, X-Requested-With"

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}

			normalizedOrigin, err := normalizeOrigin(origin)
			if err != nil {
				http.Error(w, "Origin not allowed", http.StatusForbidden)
				return
			}
			if _, ok := allowed[normalizedOrigin]; !ok {
				http.Error(w, "Origin not allowed", http.StatusForbidden)
				return
			}

			headers := w.Header()
			headers.Set("Access-Control-Allow-Origin", normalizedOrigin)
			headers.Set("Access-Control-Allow-Credentials", "true")
			headers.Set("Access-Control-Allow-Methods", allowedMethods)
			headers.Set("Access-Control-Allow-Headers", allowedHeaders)
			headers.Set("Access-Control-Max-Age", "300")
			headers.Add("Vary", "Origin")

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func SecurityHeaders(next http.Handler) http.Handler {
	csp := strings.TrimSpace(os.Getenv("CONTENT_SECURITY_POLICY"))
	if csp == "" {
		csp = defaultContentSecurityPolicy
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := w.Header()
		headers.Set("Content-Security-Policy", csp)
		headers.Set("Referrer-Policy", "same-origin")
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("X-Frame-Options", "DENY")
		headers.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		headers.Set("Cross-Origin-Opener-Policy", "same-origin")
		headers.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func normalizeOrigin(raw string) (string, error) {
	origin := strings.TrimSpace(raw)
	if origin == "" {
		return "", fmt.Errorf("origin cannot be empty")
	}

	u, err := url.Parse(origin)
	if err != nil {
		return "", fmt.Errorf("invalid origin %q: %w", origin, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("invalid origin %q: scheme must be http or https", origin)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid origin %q: host is required", origin)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("invalid origin %q: path is not allowed", origin)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid origin %q: query strings and fragments are not allowed", origin)
	}

	return u.Scheme + "://" + u.Host, nil
}
