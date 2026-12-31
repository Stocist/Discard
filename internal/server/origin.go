package server

import (
	"net/http"
	"strings"
)

var browserProtection = http.NewCrossOriginProtection()

// Tailscale authenticates the device. A browser on that device can also be
// running unrelated websites, so check the request's origin before auth.
func protectBrowserRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if (!readOnly || r.URL.Path == "/api/ws") && !allowedBrowserOrigin(r) {
			http.Error(w, "cross-origin request denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func allowedBrowserOrigin(r *http.Request) bool {
	// The standard library exempts GET. A WebSocket handshake is a GET
	// that grants write access, so apply the unsafe-method checks to it too.
	check := *r
	check.Method = http.MethodPost
	if browserProtection.Check(&check) != nil {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true // Non-browser clients need not send an Origin.
	}
	// Tailscale Serve and Vite preserve Host across TLS termination. Never
	// use a client-supplied X-Forwarded-Host to establish an allowed origin.
	return len(origins) == 1 && r.Host != "" &&
		(strings.EqualFold(origins[0], "https://"+r.Host) ||
			r.TLS == nil && strings.EqualFold(origins[0], "http://"+r.Host))
}
