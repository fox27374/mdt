package main

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const (
	sessionCookie = "mdt_session"
	sessionTTL    = 12 * time.Hour
)

// sessions holds the login sessions of the manager (MANAGER=k8s).
// shortcut: sessions live in memory, so a monitor restart logs everyone out, upgrade: keep them in a Secret if
// restarts must not log out.
type sessions struct {
	mu  sync.Mutex
	exp map[string]time.Time // token -> expiry
}

func newSessions() *sessions {
	return &sessions{exp: map[string]time.Time{}}
}

// create starts a session and returns its cookie value (32 random bytes).
func (s *sessions) create() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exp[tok] = time.Now().Add(sessionTTL)
	return tok, nil
}

// valid reports whether the request carries a live session cookie. An expired session is removed.
func (s *sessions) valid(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.exp[c.Value]
	if ok && time.Now().After(exp) {
		delete(s.exp, c.Value)
		return false
	}
	return ok
}

// drop ends the session of the request's cookie, if any.
func (s *sessions) drop(r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.exp, c.Value)
}

// setCookie sets the session cookie to value; maxAge -1 expires it.
func setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}
