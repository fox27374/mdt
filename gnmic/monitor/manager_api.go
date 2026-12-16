package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/settings"

	"gopkg.in/yaml.v3"
)

// maxDraftBytes limits a PUT /api/v1/draft body.
const maxDraftBytes = 1 << 20

// registerManagerAPI adds the manager's /api/v1 routes (MANAGER=k8s). Reads need no login. Writes need
// "Authorization: Bearer <token>" with the token of the mdt-admin Secret; phase 3 replaces this with a login.
func registerManagerAPI(mux *http.ServeMux, m *apply.Manager) {
	admin := func(h http.HandlerFunc) http.HandlerFunc { return requireAdmin(m, h) }
	mux.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Current(r.Context())
		writeSettings(w, s, err)
	})
	mux.HandleFunc("GET /api/v1/draft", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Draft(r.Context())
		writeSettings(w, s, err)
	})
	mux.HandleFunc("PUT /api/v1/draft", admin(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDraftBytes))
		if err != nil {
			apiError(w, http.StatusBadRequest, err)
			return
		}
		s, err := settings.Parse(body)
		if err != nil {
			apiError(w, http.StatusBadRequest, err)
			return
		}
		if err := m.SetDraft(s); err != nil {
			apiError(w, http.StatusBadRequest, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/diff", func(w http.ResponseWriter, r *http.Request) {
		d, err := m.Diff(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, d)
	})
	mux.HandleFunc("POST /api/v1/apply", admin(func(w http.ResponseWriter, r *http.Request) {
		e, err := m.Apply(r.Context(), "api")
		switch {
		case errors.Is(err, apply.ErrNoDraft):
			apiError(w, http.StatusConflict, err)
		case err != nil:
			apiError(w, http.StatusInternalServerError, err)
		default:
			writeJSON(w, http.StatusOK, e)
		}
	}))
	mux.HandleFunc("GET /api/v1/history", func(w http.ResponseWriter, r *http.Request) {
		hist, err := m.History(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		if hist == nil {
			hist = []apply.Entry{}
		}
		writeJSON(w, http.StatusOK, hist)
	})
	mux.HandleFunc("POST /api/v1/rollback/{id}", admin(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			apiError(w, http.StatusBadRequest, fmt.Errorf("id %q is not a number", r.PathValue("id")))
			return
		}
		e, err := m.Rollback(r.Context(), id, "api")
		switch {
		case errors.Is(err, apply.ErrNoVersion):
			apiError(w, http.StatusNotFound, err)
		case err != nil:
			apiError(w, http.StatusInternalServerError, err)
		default:
			writeJSON(w, http.StatusOK, e)
		}
	}))
	mux.HandleFunc("GET /api/v1/catalog", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, catalogView(m.Catalog()))
	})
}

// requireAdmin lets the request through only with the mdt-admin token. Without the Secret (or its token) the writes
// return 503, so the manager is readable before the admin is set up.
func requireAdmin(m *apply.Manager, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, err := m.AdminToken(r.Context())
		if err != nil {
			apiError(w, http.StatusServiceUnavailable, fmt.Errorf("admin token unavailable: %w", err))
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			apiError(w, http.StatusUnauthorized, errors.New("missing or wrong bearer token"))
			return
		}
		next(w, r)
	}
}

// apiError writes {"errors": [...]}. A joined error (settings validation) gives one entry per field error.
func apiError(w http.ResponseWriter, code int, err error) {
	msgs := []string{err.Error()}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		msgs = nil
		for _, e := range joined.Unwrap() {
			msgs = append(msgs, e.Error())
		}
	}
	writeJSON(w, code, map[string][]string{"errors": msgs})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("encode response: %v", err)
	}
}

// writeSettings writes settings as YAML, the file form that PUT /api/v1/draft accepts back.
func writeSettings(w http.ResponseWriter, s settings.Settings, err error) {
	if err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	b, err := yaml.Marshal(s)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Write(b)
}

type subscriptionInfo struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Interval    string   `json:"interval"`
	Dashboards  []string `json:"dashboards"`
	Default     bool     `json:"default"`
}

type profileInfo struct {
	Name          string   `json:"name"`
	Port          int      `json:"port"`
	Credentials   string   `json:"credentials"`
	Subscriptions []string `json:"subscriptions"`
}

// catalogView is the catalog without the subscription texts.
func catalogView(c *catalog.Catalog) map[string]any {
	subs := []subscriptionInfo{}
	for _, s := range c.Subscriptions {
		subs = append(subs, subscriptionInfo{Name: s.Name, Description: s.Description, Interval: s.Interval.String(),
			Dashboards: s.Dashboards, Default: s.Default})
	}
	profs := []profileInfo{}
	for _, p := range c.Profiles {
		profs = append(profs, profileInfo{Name: p.Name, Port: p.Port, Credentials: p.Credentials, Subscriptions: p.Subscriptions})
	}
	return map[string]any{"subscriptions": subs, "profiles": profs}
}
