package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLoginWrongPasswordIsSlowAnd401(t *testing.T) {
	mux, _ := newAPI(t, true)
	start := time.Now()
	rec := do(t, mux, "POST", "/api/v1/login", `{"username":"admin","password":"nope"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong password: %d, want 401", rec.Code)
	}
	if d := time.Since(start); d < time.Second {
		t.Errorf("wrong password answered after %s, want at least 1s", d)
	}
	if rec := do(t, mux, "POST", "/api/v1/login", `{"username":"root","password":"`+testPassword+`"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong username: %d, want 401", rec.Code)
	}
}

func TestLoginCookieAndLogout(t *testing.T) {
	mux, _ := newAPI(t, true)
	rec := do(t, mux, "POST", "/api/v1/login", `{"username":"admin","password":"`+testPassword+`"}`, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mustChange":false`) {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "mdt_session" {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode ||
		cookie.Path != "/" || cookie.MaxAge != int(sessionTTL.Seconds()) || len(cookie.Value) < 40 {
		t.Fatalf("session cookie %+v", cookie)
	}
	if rec := doAs(t, mux, "GET", "/api/v1/me", "", cookie); rec.Code != http.StatusOK {
		t.Errorf("me with session: %d", rec.Code)
	}
	if rec := doAs(t, mux, "GET", "/api/v1/settings", "", cookie); rec.Code != http.StatusOK {
		t.Errorf("settings with session: %d", rec.Code)
	}
	if rec := doAs(t, mux, "GET", "/api/v1/me", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("me without session: %d, want 401", rec.Code)
	}
	if rec := doAs(t, mux, "POST", "/api/v1/logout", "", cookie); rec.Code != http.StatusNoContent {
		t.Errorf("logout: %d", rec.Code)
	}
	if rec := doAs(t, mux, "GET", "/api/v1/settings", "", cookie); rec.Code != http.StatusUnauthorized {
		t.Errorf("settings after logout: %d, want 401", rec.Code)
	}
}

func TestMustChangeBlocksSessionUntilPasswordChanged(t *testing.T) {
	mux, _ := newAPIMust(t, true, true)
	cookie := login(t, mux, testPassword)
	if rec := doAs(t, mux, "GET", "/api/v1/me", "", cookie); !strings.Contains(rec.Body.String(), `"mustChange":true`) {
		t.Errorf("me: %s, want mustChange true", rec.Body)
	}
	rec := doAs(t, mux, "PUT", "/api/v1/draft", "site: x\n", cookie)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "password change required") {
		t.Fatalf("write before password change: %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAs(t, mux, "GET", "/api/v1/settings", "", cookie); rec.Code != http.StatusForbidden {
		t.Errorf("read before password change: %d, want 403", rec.Code)
	}

	bad := []string{`{"old":"` + testPassword + `","new":"short"}`, `{"old":"` + testPassword + `","new":"` + testPassword + `"}`,
		`{"old":"wrong","new":"a new long password"}`}
	wantCode := []int{http.StatusBadRequest, http.StatusBadRequest, http.StatusUnauthorized}
	for i, body := range bad {
		if rec := doAs(t, mux, "POST", "/api/v1/password", body, cookie); rec.Code != wantCode[i] {
			t.Errorf("password %d: %d %s, want %d", i, rec.Code, rec.Body, wantCode[i])
		}
	}
	if rec := doAs(t, mux, "POST", "/api/v1/password", `{"old":"`+testPassword+`","new":"a new long password"}`, cookie); rec.Code != http.StatusNoContent {
		t.Fatalf("change password: %d %s", rec.Code, rec.Body)
	}
	if rec := doAs(t, mux, "PUT", "/api/v1/draft", "site: x\n", cookie); rec.Code == http.StatusForbidden {
		t.Errorf("write after password change still 403")
	}
	if rec := do(t, mux, "POST", "/api/v1/login", `{"username":"admin","password":"`+testPassword+`"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("old password still works: %d", rec.Code)
	}
	login(t, mux, "a new long password")
}

func TestBearerTokenIgnoresMustChange(t *testing.T) {
	mux, _ := newAPIMust(t, true, true)
	draft := do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String()
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret"); rec.Code != http.StatusNoContent {
		t.Errorf("PUT draft with token while must-change: %d %s", rec.Code, rec.Body)
	}
}

func TestHistoryWhoIsAdminOrToken(t *testing.T) {
	mux, _ := newAPI(t, true)
	cookie := login(t, mux, testPassword)
	// change edits the applied settings: each draft renames the metrics index of the previous apply.
	change := func(metrics string) string {
		s := do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String()
		return strings.Replace(s, "metrics: cisco_metrics", "metrics: "+metrics, 1)
	}
	if rec := doAs(t, mux, "PUT", "/api/v1/draft", change("by_session"), cookie); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	if rec := doAs(t, mux, "POST", "/api/v1/apply", "", cookie); rec.Code != http.StatusOK {
		t.Fatalf("apply by session: %d %s", rec.Code, rec.Body)
	}
	draft := strings.Replace(do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String(), "metrics: by_session", "metrics: by_token", 1)
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, mux, "POST", "/api/v1/apply", "", "s3cret"); rec.Code != http.StatusOK {
		t.Fatalf("apply by token: %d %s", rec.Code, rec.Body)
	}
	hist := do(t, mux, "GET", "/api/v1/history", "", "s3cret").Body.String()
	if !strings.Contains(hist, `"who":"admin"`) || !strings.Contains(hist, `"who":"token"`) || strings.Contains(hist, `"who":"api"`) {
		t.Errorf("history who: %s", hist)
	}
}
