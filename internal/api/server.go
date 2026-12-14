// Package api holds the HTTP handlers and auth middleware.
package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
)

var Version = "dev"

// New builds the full handler: public login/session endpoints, authed /api/*, and the static UI.
// Static pages hold no data; every API route except login/session needs a session.
func New(auth *Auth, static fs.FS) http.Handler {
	authed := http.NewServeMux()
	authed.HandleFunc("POST /api/logout", auth.handleLogout)
	authed.HandleFunc("GET /api/info", handleInfo)
	authed.HandleFunc("GET /api/stats/stream", handleStatsStream)
	authed.HandleFunc("GET /api/disks", handleDisks)
	authed.HandleFunc("GET /api/disks/io/stream", handleDiskIO)
	authed.HandleFunc("GET /api/disks/{name}/smart", handleDiskSmart)
	authed.HandleFunc("POST /api/disks/mount", handleDiskMount)
	authed.HandleFunc("POST /api/disks/unmount", handleDiskUnmount)
	authed.HandleFunc("POST /api/disks/format", handleDiskFormat)
	authed.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not found")
	})

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", auth.handleLogin)
	mux.HandleFunc("GET /api/session", auth.handleSession)
	mux.Handle("/api/", auth.Require(authed))
	mux.Handle("/", http.FileServerFS(static))
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func handleInfo(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	writeJSON(w, map[string]string{"hostname": host, "version": Version})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// readJSON requires a JSON content type, so plain cross-site form posts can't reach handlers.
func readJSON(r *http.Request, v any) error {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		return errors.New("content type must be application/json")
	}
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v)
}
