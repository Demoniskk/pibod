package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/alexedwards/argon2id"
)

// Params from CLAUDE.md: tuned for an 8 GB Pi (~0.5–1 s per hash).
var HashParams = &argon2id.Params{Memory: 128 * 1024, Iterations: 3, Parallelism: 2, SaltLength: 16, KeyLength: 32}

const (
	cookieName  = "pibod_session"
	sessionTTL  = 7 * 24 * time.Hour
	loginLimit  = 5 // attempts per IP per minute
	loginWindow = time.Minute
)

type session struct {
	csrf    string
	expires time.Time
}

// Auth holds in-memory sessions; a restart logs everyone out, which is fine for one admin.
type Auth struct {
	hash     func() string // current password hash (read from config)
	mu       sync.Mutex
	sessions map[string]session
	attempts map[string][]time.Time
	hashSem  chan struct{} // at most 2 argon2 hashes at once (128 MiB each)
}

func NewAuth(hash func() string) *Auth {
	return &Auth{hash: hash, sessions: map[string]session{}, attempts: map[string][]time.Time{}, hashSem: make(chan struct{}, 2)}
}

func randToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// allow records a login attempt and reports whether the IP is under the limit.
func (a *Auth) allow(ip string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	recent := a.attempts[ip][:0]
	for _, t := range a.attempts[ip] {
		if now.Sub(t) < loginWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= loginLimit {
		a.attempts[ip] = recent
		return false
	}
	a.attempts[ip] = append(recent, now)
	return true
}

func (a *Auth) lookup(r *http.Request) (session, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	if ok && time.Now().After(s.expires) {
		delete(a.sessions, c.Value)
		return session{}, false
	}
	return s, ok
}

func (a *Auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !a.allow(clientIP(r), time.Now()) {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, "too many login attempts, wait a minute")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	hash := a.hash()
	if hash == "" {
		writeErr(w, http.StatusServiceUnavailable, "no admin password set; run `sudo pibod passwd` on the Pi")
		return
	}
	select {
	case a.hashSem <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	ok, err := argon2id.ComparePasswordAndHash(body.Password, hash)
	<-a.hashSem
	if err != nil || !ok {
		writeErr(w, http.StatusUnauthorized, "wrong password")
		return
	}
	token, s := randToken(), session{csrf: randToken(), expires: time.Now().Add(sessionTTL)}
	a.mu.Lock()
	a.sessions[token] = s
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
	writeJSON(w, map[string]string{"csrf": s.csrf})
}

func (a *Auth) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, map[string]bool{"ok": true})
}

// handleSession tells the UI whether it is logged in and hands it the CSRF token.
func (a *Auth) handleSession(w http.ResponseWriter, r *http.Request) {
	s, ok := a.lookup(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not logged in")
		return
	}
	writeJSON(w, map[string]string{"csrf": s.csrf})
}

// Require rejects requests without a valid session, and mutating requests without the CSRF header.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := a.lookup(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "not logged in")
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(s.csrf)) != 1 {
				writeErr(w, http.StatusForbidden, "bad csrf token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
