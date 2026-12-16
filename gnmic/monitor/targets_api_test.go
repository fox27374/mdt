package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/gnmiprobe"
	"gnmic-monitor/kube"

	"golang.org/x/crypto/bcrypt"
)

// TestTargetTestRouteInput: the input and credential errors of POST /api/v1/targets/test. The device is never dialed
// for these; the probe itself is tested in gnmiprobe.
func TestTargetTestRouteInput(t *testing.T) {
	mux, _ := newAPI(t, true)
	cases := []struct {
		body string
		code int
		want string
	}{
		{`{"platform":"iosxe","credentials":"SWITCH"}`, http.StatusBadRequest, "address"},
		{`{"address":"10.0.0.1","port":70000,"credentials":"SWITCH"}`, http.StatusBadRequest, "port"},
		{`{"address":"10.0.0.1","credentials":"SWITCH"}`, http.StatusBadRequest, "port"},
		{`{"address":"10.0.0.1","platform":"iosxe","credentials":"NOPE"}`, http.StatusNotFound, "no such credential set"},
		{`{"address":"10.0.0.1","platform":"iosxe","credentials":"SWITCH"}`, http.StatusConflict, "no username and password"},
	}
	for _, tc := range cases {
		rec := do(t, mux, "POST", "/api/v1/targets/test", tc.body, "s3cret")
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: %d %s, want %d with %q", tc.body, rec.Code, rec.Body, tc.code, tc.want)
		}
	}
	if rec := do(t, mux, "POST", "/api/v1/targets/test", `{"address":"10.0.0.1"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no login: %d, want 401", rec.Code)
	}
}

// TestPlatformPortDefault: a test without a port uses the platform's port (the answer is a probe result, so the
// unreachable device gives ok false, not a 400).
func TestPlatformPortDefault(t *testing.T) {
	mux, c := newAPI(t, true)
	c.secrets["mdt-credentials"] = &kube.Secret{Data: map[string][]byte{"FW_USERNAME": []byte("u"), "FW_PASSWORD": []byte("p")}}
	rec := do(t, mux, "POST", "/api/v1/targets/test", `{"address":"127.0.0.1","platform":"panos","credentials":"FW"}`, "s3cret")
	var res gnmiprobe.Result
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.OK || res.Error == "" {
		t.Errorf("panos without port: %d %s", rec.Code, rec.Body)
	}
}

// TestApplyAndRollbackKickConsulSync: the consul sync runs right after an apply and a rollback.
func TestApplyAndRollbackKickConsulSync(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	c := &memCluster{cms: map[string]*kube.ConfigMap{}, secrets: map[string]*kube.Secret{}, deployments: map[string]*kube.Deployment{}}
	for _, name := range []string{"gnmic", "gnmic-output", "otel-collector"} {
		c.deployments[name] = &kube.Deployment{}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	c.secrets["mdt-admin"] = &kube.Secret{Data: map[string][]byte{"password": hash, "must-change": []byte(strconv.FormatBool(false)), "token": []byte("s3cret")}}
	m := apply.New(c, cat)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	kicks := 0
	mux := http.NewServeMux()
	registerManagerAPI(mux, m, func() { kicks++ }, nil)
	if rec := do(t, mux, "POST", "/api/v1/apply", "", "s3cret"); rec.Code != http.StatusConflict || kicks != 0 {
		t.Fatalf("apply without draft: %d, kicks %d", rec.Code, kicks)
	}
	draft := do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String()
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft+"\n", "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, mux, "POST", "/api/v1/apply", "", "s3cret"); rec.Code != http.StatusOK || kicks != 1 {
		t.Errorf("apply: %d, kicks %d; want 200 and one kick", rec.Code, kicks)
	}
	if rec := do(t, mux, "POST", "/api/v1/rollback/1", "", "s3cret"); rec.Code != http.StatusOK || kicks != 2 {
		t.Errorf("rollback: %d, kicks %d; want 200 and two kicks", rec.Code, kicks)
	}
}
