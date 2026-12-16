package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	apiUser  = "u-api-value"
	apiPass  = "p-api-value"
	apiToken = "tok-api-value"
)

func TestCredentialsAPIIsWriteOnly(t *testing.T) {
	mux, c := newAPI(t, false)
	ck := login(t, mux, testPassword)
	body := `{"username":"` + apiUser + `","password":"` + apiPass + `"}`

	if rec := doAs(t, mux, "PUT", "/api/v1/credentials/SWITCH", body, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("PUT without login: %d, want 401", rec.Code)
	}
	if rec := doAs(t, mux, "PUT", "/api/v1/credentials/SWITCH", `{"username":"","password":"x"}`, ck); rec.Code != http.StatusBadRequest {
		t.Errorf("empty username: %d, want 400", rec.Code)
	}
	if rec := doAs(t, mux, "PUT", "/api/v1/credentials/NOPE", body, ck); rec.Code != http.StatusNotFound {
		t.Errorf("unknown set: %d, want 404", rec.Code)
	}
	if rec := doAs(t, mux, "PUT", "/api/v1/credentials/SWITCH", body, ck); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT credentials: %d %s", rec.Code, rec.Body)
	}
	if got := string(c.secrets["mdt-credentials"].Data["SWITCH_PASSWORD"]); got != apiPass {
		t.Errorf("Secret holds %q, want the password", got)
	}

	// No read returns the values: the status is names and set/not set only.
	reads := []string{"/api/v1/credentials", "/api/v1/draft", "/api/v1/draft?format=json", "/api/v1/settings",
		"/api/v1/history", "/api/v1/diff", "/api/v1/otel/token"}
	for _, path := range reads {
		rec := doAs(t, mux, "GET", path, "", ck)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), apiPass) || strings.Contains(rec.Body.String(), apiUser) {
			t.Errorf("GET %s returns a credential value", path)
		}
	}
	rec := doAs(t, mux, "GET", "/api/v1/credentials", "", ck)
	if !strings.Contains(rec.Body.String(), `{"name":"SWITCH","set":true}`) {
		t.Errorf("credentials = %s, want SWITCH set", rec.Body)
	}
	if rec := doAs(t, mux, "GET", "/api/v1/diff", "", ck); !strings.Contains(rec.Body.String(), "credentials changed: SWITCH by admin") {
		t.Errorf("diff = %s, want the pending credential change", rec.Body)
	}

	if rec := doAs(t, mux, "DELETE", "/api/v1/credentials/SWITCH", "", ck); rec.Code != http.StatusConflict {
		t.Errorf("DELETE of a used set: %d, want 409", rec.Code)
	}
}

func TestOtelTokenAndAddonAPI(t *testing.T) {
	mux, c := newAPI(t, true)
	if rec := do(t, mux, "PUT", "/api/v1/otel/token", `{"token":""}`, "s3cret"); rec.Code != http.StatusBadRequest {
		t.Errorf("empty token: %d, want 400", rec.Code)
	}
	if rec := do(t, mux, "PUT", "/api/v1/otel/token", `{"token":"`+apiToken+`"}`, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT token: %d %s", rec.Code, rec.Body)
	}
	if got := string(c.secrets["mdt-otel"].Data["SPLUNK_HEC_TOKEN"]); got != apiToken {
		t.Error("token not stored in mdt-otel")
	}
	rec := do(t, mux, "GET", "/api/v1/otel/token", "", "s3cret")
	if rec.Body.String() != `{"set":true}`+"\n" {
		t.Errorf("token status = %s, want set", rec.Body)
	}
	rec = do(t, mux, "GET", "/api/v1/render/otel-addon.yaml", "", "s3cret")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "receivers:") {
		t.Fatalf("add-on: %d %.200s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), apiToken) {
		t.Error("add-on file holds the token")
	}

	// Otel off in the draft: there is no add-on file.
	draft := strings.Replace(do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String(),
		"enabled: true", "enabled: false", 1)
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, mux, "GET", "/api/v1/render/otel-addon.yaml", "", "s3cret"); rec.Code != http.StatusNotFound {
		t.Errorf("add-on with otel off: %d, want 404", rec.Code)
	}
}

// TestDraftJSONSubscriptionToggle is the GUI round trip: read the draft as JSON, change a subscription, PUT it back,
// and the diff shows the change. A profile without subscriptions is refused with the field named.
func TestDraftJSONSubscriptionToggle(t *testing.T) {
	mux, _ := newAPI(t, true)
	rec := do(t, mux, "GET", "/api/v1/draft?format=json", "", "s3cret")
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("draft is not JSON: %v", err)
	}
	iosxe := doc["subscription-profiles"].(map[string]any)["iosxe-default"].(map[string]any)
	subs := iosxe["subscriptions"].([]any)
	removed := subs[len(subs)-1].(string)
	iosxe["subscriptions"] = subs[:len(subs)-1]
	b, _ := json.Marshal(doc)
	if rec := do(t, mux, "PUT", "/api/v1/draft", string(b), "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT toggled draft: %d %s", rec.Code, rec.Body)
	}
	diff := do(t, mux, "GET", "/api/v1/diff", "", "s3cret").Body.String()
	if !strings.Contains(diff, removed) {
		t.Errorf("diff does not show the removed subscription %s:\n%s", removed, diff)
	}

	iosxe["subscriptions"] = []any{}
	b, _ = json.Marshal(doc)
	rec = do(t, mux, "PUT", "/api/v1/draft", string(b), "s3cret")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "subscription-profiles.iosxe-default.subscriptions") {
		t.Errorf("no subscriptions: %d %s, want 400 naming the field", rec.Code, rec.Body)
	}
	iosxe["subscriptions"] = []any{"no_such_subscription"}
	b, _ = json.Marshal(doc)
	rec = do(t, mux, "PUT", "/api/v1/draft", string(b), "s3cret")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no_such_subscription") {
		t.Errorf("unknown subscription: %d %s, want 400", rec.Code, rec.Body)
	}
}
