package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/gnmiprobe"
	"gnmic-monitor/netbox"
	"gnmic-monitor/render"
	"gnmic-monitor/settings"

	"gopkg.in/yaml.v3"
)

// maxDraftBytes limits a PUT /api/v1/draft body.
const maxDraftBytes = 1 << 20

// maxAuthBytes limits the small JSON bodies of the login and password routes.
const (
	maxAuthBytes   = 4 << 10
	minPasswordLen = 12
)

// authedHandler is a route behind a login. who is the name in the history: "admin" for a session, "token" for the
// Bearer token.
type authedHandler func(w http.ResponseWriter, r *http.Request, who string)

// registerManagerAPI adds the manager's /api/v1 routes (MANAGER=k8s). Reads and writes need a login: a session from
// POST /api/v1/login, or the "Authorization: Bearer <token>" of the mdt-admin Secret. The login, logout and password
// routes take a session only. kick (may be nil) is called after each apply and rollback: the consul sync runs then.
// nb is the NetBox importer (the NetBox routes need it).
func registerManagerAPI(mux *http.ServeMux, m *apply.Manager, kick func(), nb *netbox.Importer) {
	sess := newSessions()
	auth := func(h authedHandler) http.HandlerFunc { return authenticate(m, sess, h) }
	read := func(h http.HandlerFunc) http.HandlerFunc {
		return auth(func(w http.ResponseWriter, r *http.Request, _ string) { h(w, r) })
	}
	afterApply := func() {
		if kick != nil {
			kick()
		}
	}
	mux.HandleFunc("POST /api/v1/login", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		ok, err := m.CheckPassword(r.Context(), in.Password)
		if err != nil {
			apiError(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok || in.Username != "admin" {
			time.Sleep(time.Second) // slows down guessing
			apiError(w, http.StatusUnauthorized, errors.New("wrong username or password"))
			return
		}
		tok, err := sess.create()
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		setCookie(w, tok, int(sessionTTL.Seconds()))
		writeMe(w, r, m)
	})
	mux.HandleFunc("POST /api/v1/logout", func(w http.ResponseWriter, r *http.Request) {
		sess.drop(r)
		setCookie(w, "", -1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/me", sessionOnly(sess, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeMe(w, r, m)
	}))
	mux.HandleFunc("POST /api/v1/password", sessionOnly(sess, func(w http.ResponseWriter, r *http.Request, _ string) {
		var in struct {
			Old string `json:"old"`
			New string `json:"new"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if len(in.New) < minPasswordLen {
			apiError(w, http.StatusBadRequest, fmt.Errorf("new password needs at least %d characters", minPasswordLen))
			return
		}
		if len(in.New) > 72 { // bcrypt input limit
			apiError(w, http.StatusBadRequest, errors.New("new password is longer than 72 bytes"))
			return
		}
		if in.New == in.Old {
			apiError(w, http.StatusBadRequest, errors.New("new password must differ from the old one"))
			return
		}
		ok, err := m.CheckPassword(r.Context(), in.Old)
		if err != nil {
			apiError(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			time.Sleep(time.Second) // slows down guessing
			apiError(w, http.StatusUnauthorized, errors.New("old password is wrong"))
			return
		}
		if err := m.SetPassword(r.Context(), in.New); err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/settings", read(func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Current(r.Context())
		writeSettings(w, r, s, err)
	}))
	mux.HandleFunc("GET /api/v1/draft", read(func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Draft(r.Context())
		writeSettings(w, r, s, err)
	}))
	mux.HandleFunc("PUT /api/v1/draft", auth(func(w http.ResponseWriter, r *http.Request, _ string) {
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
		if err := m.SetDraft(r.Context(), s); err != nil {
			apiError(w, http.StatusBadRequest, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/draft", auth(func(w http.ResponseWriter, r *http.Request, _ string) {
		if err := m.DiscardDraft(r.Context()); err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// ?format=json gives the diff with its per-section summary and total; the default is the diff text.
	mux.HandleFunc("GET /api/v1/diff", read(func(w http.ResponseWriter, r *http.Request) {
		c, err := m.Changes(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		if r.URL.Query().Get("format") == "json" {
			writeJSON(w, http.StatusOK, c)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, c.Diff)
	}))
	mux.HandleFunc("POST /api/v1/apply", auth(func(w http.ResponseWriter, r *http.Request, who string) {
		e, err := m.Apply(r.Context(), who)
		switch {
		case errors.Is(err, apply.ErrNoDraft):
			apiError(w, http.StatusConflict, err)
		case err != nil:
			apiError(w, http.StatusInternalServerError, err)
		default:
			afterApply()
			writeJSON(w, http.StatusOK, e)
		}
	}))
	mux.HandleFunc("GET /api/v1/history", read(func(w http.ResponseWriter, r *http.Request) {
		hist, err := m.History(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		if hist == nil {
			hist = []apply.Entry{}
		}
		writeJSON(w, http.StatusOK, hist)
	}))
	mux.HandleFunc("POST /api/v1/rollback/{id}", auth(func(w http.ResponseWriter, r *http.Request, who string) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			apiError(w, http.StatusBadRequest, fmt.Errorf("id %q is not a number", r.PathValue("id")))
			return
		}
		e, err := m.Rollback(r.Context(), id, who)
		switch {
		case errors.Is(err, apply.ErrNoVersion):
			apiError(w, http.StatusNotFound, err)
		case err != nil:
			apiError(w, http.StatusInternalServerError, err)
		default:
			afterApply()
			writeJSON(w, http.StatusOK, e)
		}
	}))
	mux.HandleFunc("GET /api/v1/catalog", read(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, catalogView(m.Catalog()))
	}))
	// Write-only values (secrets.go): reads say whether a value is set, never the value.
	mux.HandleFunc("GET /api/v1/credentials", read(func(w http.ResponseWriter, r *http.Request) {
		st, err := m.CredentialStatuses(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	}))
	mux.HandleFunc("PUT /api/v1/credentials/{name}", auth(func(w http.ResponseWriter, r *http.Request, who string) {
		var in struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if err := m.SetCredentials(r.Context(), r.PathValue("name"), in.Username, in.Password, who); err != nil {
			secretError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/v1/credentials/{name}", auth(func(w http.ResponseWriter, r *http.Request, who string) {
		if err := m.DeleteCredentials(r.Context(), r.PathValue("name"), who); err != nil {
			secretError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// Test connection: gNMI Capabilities with the credential set's values. The answer is 200 with ok false for a device
	// failure; 400 for the input, 404 for an unknown set, 409 when the set has no values stored.
	mux.HandleFunc("POST /api/v1/targets/test", auth(func(w http.ResponseWriter, r *http.Request, _ string) {
		var in struct {
			Address     string `json:"address"`
			Port        int    `json:"port"`
			Platform    string `json:"platform"`
			Credentials string `json:"credentials"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if in.Address == "" {
			apiError(w, http.StatusBadRequest, errors.New("address: required"))
			return
		}
		port := in.Port
		if p, ok := m.Catalog().Profile(in.Platform); port == 0 && ok {
			port = p.Port
		}
		if port < 1 || port > 65535 {
			apiError(w, http.StatusBadRequest, fmt.Errorf("port: %d must be 1 to 65535 (or a platform, for its port)", in.Port))
			return
		}
		user, pass, err := m.TestCredentials(r.Context(), in.Credentials)
		if err != nil {
			secretError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, gnmiprobe.Capabilities(r.Context(), in.Address, port, user, pass))
	}))
	// NetBox: the import (read from the stored result, resolved with the draft), the token (write-only) and Sync now.
	mux.HandleFunc("GET /api/v1/netbox", read(func(w http.ResponseWriter, r *http.Request) {
		v, err := netboxView(r.Context(), m)
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}))
	mux.HandleFunc("POST /api/v1/netbox/sync", auth(func(w http.ResponseWriter, r *http.Request, _ string) {
		nb.Sync(r.Context()) // the failure is in the view below
		v, err := netboxView(r.Context(), m)
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}))
	mux.HandleFunc("GET /api/v1/netbox/token", read(func(w http.ResponseWriter, r *http.Request) {
		tok, err := m.NetBoxToken(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"set": tok != ""})
	}))
	mux.HandleFunc("PUT /api/v1/netbox/token", auth(func(w http.ResponseWriter, r *http.Request, _ string) {
		var in struct {
			Token string `json:"token"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if err := m.SetNetBoxToken(r.Context(), in.Token); err != nil {
			secretError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/otel/token", read(func(w http.ResponseWriter, r *http.Request) {
		set, err := m.OtelTokenSet(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"set": set})
	}))
	mux.HandleFunc("PUT /api/v1/otel/token", auth(func(w http.ResponseWriter, r *http.Request, who string) {
		var in struct {
			Token string `json:"token"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if err := m.SetOtelToken(r.Context(), in.Token, who); err != nil {
			secretError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// The add-on file for an existing collector, rendered from the draft (or the applied settings).
	mux.HandleFunc("GET /api/v1/render/otel-addon.yaml", read(func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Draft(r.Context())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		files, err := render.Render(s, m.Catalog())
		if err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		b, ok := files["otel-addon.yaml"]
		if !ok {
			apiError(w, http.StatusNotFound, errors.New("otel is off in the draft: no add-on file"))
			return
		}
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("Content-Disposition", `attachment; filename="otel-addon.yaml"`)
		w.Write(b)
	}))
}

// secretError maps the errors of the secret writes to status codes.
func secretError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, apply.ErrInvalid):
		apiError(w, http.StatusBadRequest, err)
	case errors.Is(err, apply.ErrUnknownSet):
		apiError(w, http.StatusNotFound, err)
	case errors.Is(err, apply.ErrSetInUse), errors.Is(err, apply.ErrNoCredentials):
		apiError(w, http.StatusConflict, err)
	default:
		apiError(w, http.StatusInternalServerError, err)
	}
}

// authenticate lets a request through with the Bearer token ("token") or a session ("admin"). Without the token
// (no mdt-admin Secret or no token key) Bearer auth is off. The manager not initialized, or a failed read of the
// Secret, is 503 with the reason. A session whose password must still change gets 403 (see sessionOnly for the
// routes that stay open to it).
func authenticate(m *apply.Manager, sess *sessions, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := m.Status(); err != nil {
			apiError(w, http.StatusServiceUnavailable, fmt.Errorf("manager unavailable: %w", err))
			return
		}
		if got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			tok, err := m.AdminToken(r.Context())
			switch {
			case errors.Is(err, apply.ErrNoToken):
			case err != nil:
				apiError(w, http.StatusServiceUnavailable, fmt.Errorf("admin token unavailable: %w", err))
				return
			case subtle.ConstantTimeCompare([]byte(got), []byte(tok)) == 1:
				next(w, r, "token")
				return
			}
		}
		if sess.valid(r) {
			must, err := m.MustChange(r.Context())
			if err != nil {
				apiError(w, http.StatusServiceUnavailable, err)
				return
			}
			if must {
				apiError(w, http.StatusForbidden, errors.New("password change required"))
				return
			}
			next(w, r, "admin")
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		apiError(w, http.StatusUnauthorized, errors.New("log in first, or send the bearer token"))
	}
}

// sessionOnly lets a request through with a valid session, also while the password must change.
func sessionOnly(sess *sessions, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !sess.valid(r) {
			apiError(w, http.StatusUnauthorized, errors.New("log in first"))
			return
		}
		next(w, r, "admin")
	}
}

// writeMe writes the session's user and whether its password must change.
func writeMe(w http.ResponseWriter, r *http.Request, m *apply.Manager) {
	must, err := m.MustChange(r.Context())
	if err != nil {
		apiError(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": "admin", "mustChange": must})
}

// decodeJSON reads a small JSON body into v. On error it writes the 400 and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAuthBytes)).Decode(v); err != nil {
		apiError(w, http.StatusBadRequest, fmt.Errorf("body: %w", err))
		return false
	}
	return true
}

// runManager runs Init until it succeeds, retrying every `every`. The result is the "manager" component of the status
// view. A failure does not stop the monitor: the status view stays up and the write endpoints answer 503 with the
// reason until a retry works.
func runManager(ctx context.Context, st *Store, m *apply.Manager, every time.Duration) {
	for {
		err := m.Init(ctx)
		if err == nil {
			st.SetComponent(Component{Name: "manager", OK: true, Detail: "ready"})
			return
		}
		log.Printf("manager: %v (retry in %s)", err, every)
		st.SetComponent(Component{Name: "manager", OK: false, Detail: err.Error()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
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

// writeSettings writes settings as YAML, the file form that PUT /api/v1/draft accepts back. ?format=json gives the
// same document as JSON (keys as in the YAML), the form the GUI edits.
func writeSettings(w http.ResponseWriter, r *http.Request, s settings.Settings, err error) {
	if err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	b, err := yaml.Marshal(s)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	if r.URL.Query().Get("format") == "json" {
		var doc any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			apiError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, doc)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Write(b)
}

// netboxTarget is a NetBox device as the Targets and Matrix tabs show it: its effective values.
type netboxTarget struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	Platform    string `json:"platform"`
	Profile     string `json:"profile"`
	Credentials string `json:"credentials"`
	Site        string `json:"site"`
}

// netboxView is the NetBox part of the GUI: the last import, resolved with the draft's settings (targets, warnings).
func netboxView(ctx context.Context, m *apply.Manager) (map[string]any, error) {
	s, err := m.Draft(ctx)
	if err != nil {
		return nil, err
	}
	r, err := m.NetBoxResult(ctx)
	if err != nil {
		return nil, err
	}
	targets, warns := netbox.Resolve(s, r, m.Catalog())
	rows := []netboxTarget{}
	for _, t := range targets {
		rows = append(rows, netboxTarget{Name: t.Name, Address: t.Address, Port: t.Port, Platform: t.Platform,
			Profile: t.Profile, Credentials: t.Credentials, Site: t.Site})
	}
	if warns == nil {
		warns = []string{}
	}
	return map[string]any{"enabled": s.TargetSource.NetBox.Enabled, "targets": rows, "skipped": r.Skipped,
		"fetchedAt": r.FetchedAt, "error": r.Error, "warnings": warns, "defaultFilter": settings.DefaultNetBoxFilter}, nil
}

type subscriptionInfo struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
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
		subs = append(subs, subscriptionInfo{Name: s.Name, Title: s.Title, Description: s.Description, Interval: s.Interval.String(),
			Dashboards: s.Dashboards, Default: s.Default})
	}
	profs := []profileInfo{}
	for _, p := range c.Profiles {
		profs = append(profs, profileInfo{Name: p.Name, Port: p.Port, Credentials: p.Credentials, Subscriptions: p.Subscriptions})
	}
	return map[string]any{"subscriptions": subs, "profiles": profs}
}
