package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/kube"
)

// memCluster is an in-memory apply.Cluster for the API tests.
type memCluster struct {
	mu          sync.Mutex // the retry test adds a Deployment while runManager reads them
	cms         map[string]*kube.ConfigMap
	secrets     map[string]*kube.Secret
	deployments map[string]*kube.Deployment
}

func (c *memCluster) GetConfigMap(_ context.Context, name string) (*kube.ConfigMap, error) {
	if cm, ok := c.cms[name]; ok {
		return cm, nil
	}
	return nil, kube.ErrNotFound
}

func (c *memCluster) CreateConfigMap(_ context.Context, cm *kube.ConfigMap) error {
	c.cms[cm.Metadata.Name] = cm
	return nil
}

func (c *memCluster) UpdateConfigMap(_ context.Context, cm *kube.ConfigMap) error {
	c.cms[cm.Metadata.Name] = cm
	return nil
}

func (c *memCluster) GetSecret(_ context.Context, name string) (*kube.Secret, error) {
	if s, ok := c.secrets[name]; ok {
		return s, nil
	}
	return nil, kube.ErrNotFound
}

func (c *memCluster) GetDeployment(_ context.Context, name string) (*kube.Deployment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.deployments[name]; ok {
		return d, nil
	}
	return nil, kube.ErrNotFound
}

func (c *memCluster) PatchDeployment(_ context.Context, name string, annotations map[string]string) error {
	d := c.deployments[name]
	if d.Spec.Template.Metadata.Annotations == nil {
		d.Spec.Template.Metadata.Annotations = map[string]string{}
	}
	for k, v := range annotations {
		d.Spec.Template.Metadata.Annotations[k] = v
	}
	return nil
}

func newAPI(t *testing.T, withToken bool) (*http.ServeMux, *memCluster) {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	c := &memCluster{cms: map[string]*kube.ConfigMap{}, secrets: map[string]*kube.Secret{}, deployments: map[string]*kube.Deployment{}}
	for _, name := range []string{"gnmic", "gnmic-output", "otel-collector"} {
		c.deployments[name] = &kube.Deployment{}
	}
	if withToken {
		c.secrets["mdt-admin"] = &kube.Secret{Data: map[string][]byte{"token": []byte("s3cret")}}
	}
	m := apply.New(c, cat)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerManagerAPI(mux, m)
	return mux, c
}

func do(t *testing.T, h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestManagerAPIReadsNeedNoToken(t *testing.T) {
	mux, _ := newAPI(t, false)
	for _, path := range []string{"/api/v1/settings", "/api/v1/draft", "/api/v1/diff", "/api/v1/history", "/api/v1/catalog"} {
		if rec := do(t, mux, "GET", path, "", ""); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}
	rec := do(t, mux, "GET", "/api/v1/catalog", "", "")
	var cat struct {
		Subscriptions []map[string]any `json:"subscriptions"`
		Profiles      []map[string]any `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil || len(cat.Subscriptions) == 0 || len(cat.Profiles) == 0 {
		t.Errorf("catalog: %v %s", err, rec.Body)
	}
}

func TestManagerAPIWritesNeedAdminToken(t *testing.T) {
	mux, _ := newAPI(t, false)
	if rec := do(t, mux, "POST", "/api/v1/apply", "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no Secret: %d, want 503", rec.Code)
	}
	mux, _ = newAPI(t, true)
	if rec := do(t, mux, "POST", "/api/v1/apply", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", rec.Code)
	}
	if rec := do(t, mux, "PUT", "/api/v1/draft", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d, want 401", rec.Code)
	}
}

func TestManagerAPIDraftValidation(t *testing.T) {
	mux, _ := newAPI(t, true)
	bad := "site: BAD SITE\nunknown-field: 1\n"
	if rec := do(t, mux, "PUT", "/api/v1/draft", bad, "s3cret"); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: %d, want 400", rec.Code)
	}
	rec := do(t, mux, "GET", "/api/v1/settings", "", "")
	draft := strings.Replace(rec.Body.String(), "site: default", "site: BAD SITE", 1)
	rec = do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "site:") {
		t.Errorf("bad site: %d %s, want 400 naming site", rec.Code, rec.Body)
	}
}

func TestManagerAPIApplyFlow(t *testing.T) {
	mux, _ := newAPI(t, true)
	if rec := do(t, mux, "POST", "/api/v1/apply", "", "s3cret"); rec.Code != http.StatusConflict {
		t.Errorf("apply without draft: %d, want 409", rec.Code)
	}
	draft := strings.Replace(do(t, mux, "GET", "/api/v1/settings", "", "").Body.String(),
		"metrics: cisco_metrics", "metrics: other_metrics", 1)
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	if d := do(t, mux, "GET", "/api/v1/diff", "", "").Body.String(); !strings.Contains(d, "other_metrics") {
		t.Errorf("diff has no change:\n%s", d)
	}
	rec := do(t, mux, "POST", "/api/v1/apply", "", "s3cret")
	var e apply.Entry
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.ID != 2 {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, mux, "POST", "/api/v1/rollback/7", "", "s3cret"); rec.Code != http.StatusNotFound {
		t.Errorf("rollback 7: %d, want 404", rec.Code)
	}
	if rec := do(t, mux, "POST", "/api/v1/rollback/1", "", "s3cret"); rec.Code != http.StatusOK {
		t.Errorf("rollback 1: %d %s", rec.Code, rec.Body)
	}
	if h := do(t, mux, "GET", "/api/v1/history", "", "").Body.String(); !strings.Contains(h, `"summary"`) {
		t.Errorf("history: %s", h)
	}
}

func TestRunManagerReportsAndRecovers(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	c := &memCluster{cms: map[string]*kube.ConfigMap{}, secrets: map[string]*kube.Secret{}, deployments: map[string]*kube.Deployment{}}
	c.deployments["gnmic-output"] = &kube.Deployment{}
	c.deployments["otel-collector"] = &kube.Deployment{}
	m := apply.New(c, cat)
	st := NewStore(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runManager(ctx, st, m, 10*time.Millisecond)

	// gnmic is missing: the component says so, the monitor keeps running.
	component := func() Component {
		for _, comp := range st.Snapshot(time.Now()).Components {
			if comp.Name == "manager" {
				return comp
			}
		}
		return Component{}
	}
	waitFor(t, func() bool { c := component(); return !c.OK && strings.Contains(c.Detail, "gnmic") })
	if err := m.Status(); err == nil {
		t.Error("manager status is ok while gnmic is missing")
	}

	c.mu.Lock()
	c.deployments["gnmic"] = &kube.Deployment{}
	c.mu.Unlock()
	waitFor(t, func() bool { return component().OK && m.Status() == nil })
}

func TestWritesReturnReasonBeforeInit(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerManagerAPI(mux, apply.New(&memCluster{secrets: map[string]*kube.Secret{
		"mdt-admin": {Data: map[string][]byte{"token": []byte("s3cret")}},
	}}, cat))
	rec := do(t, mux, "PUT", "/api/v1/draft", "site: x\n", "s3cret")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "not initialized") {
		t.Errorf("PUT draft before Init: %d %s, want 503 with the reason", rec.Code, rec.Body)
	}
}

// waitFor polls cond for up to 2 seconds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
