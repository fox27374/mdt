package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/kube"
	"gnmic-monitor/settings"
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

func (c *memCluster) CreateSecret(_ context.Context, sec *kube.Secret) error {
	c.secrets[sec.Metadata.Name] = sec
	return nil
}

func (c *memCluster) UpdateSecret(_ context.Context, sec *kube.Secret) error {
	c.secrets[sec.Metadata.Name] = sec
	return nil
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

// testPassword is the admin password newAPI sets; the token is "s3cret" when withToken is set.
const testPassword = "correct horse battery"

func newAPI(t *testing.T, withToken bool) (*http.ServeMux, *memCluster) {
	t.Helper()
	return newAPIMust(t, withToken, false)
}

// newAPIMust is newAPI with the must-change flag of the admin password set.
func newAPIMust(t *testing.T, withToken, mustChange bool) (*http.ServeMux, *memCluster) {
	t.Helper()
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
	data := map[string][]byte{"password": hash, "must-change": []byte(strconv.FormatBool(mustChange))}
	if withToken {
		data["token"] = []byte("s3cret")
	}
	c.secrets["mdt-admin"] = &kube.Secret{Data: data}
	m := apply.New(c, cat)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerManagerAPI(mux, m, nil, nil)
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

// doAs is do with a session cookie (nil for none).
func doAs(t *testing.T, h http.Handler, method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// login logs in as admin with pw and returns the session cookie.
func login(t *testing.T, h http.Handler, pw string) *http.Cookie {
	t.Helper()
	rec := do(t, h, "POST", "/api/v1/login", fmt.Sprintf(`{"username":"admin","password":%q}`, pw), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "mdt_session" {
			return c
		}
	}
	t.Fatal("login set no mdt_session cookie")
	return nil
}

func TestManagerAPIReadsNeedLogin(t *testing.T) {
	mux, _ := newAPI(t, true)
	for _, path := range []string{"/api/v1/settings", "/api/v1/draft", "/api/v1/diff", "/api/v1/diff?format=json", "/api/v1/history", "/api/v1/catalog"} {
		if rec := do(t, mux, "GET", path, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without login = %d, want 401", path, rec.Code)
		}
		if rec := do(t, mux, "GET", path, "", "s3cret"); rec.Code != http.StatusOK {
			t.Errorf("GET %s with token = %d", path, rec.Code)
		}
	}
	// The status view stays open.
	status := http.NewServeMux()
	status.HandleFunc("GET /api/status", statusHandler(NewStore(time.Now())))
	if rec := do(t, status, "GET", "/api/status", "", ""); rec.Code != http.StatusOK {
		t.Errorf("GET /api/status = %d, want 200", rec.Code)
	}
	rec := do(t, mux, "GET", "/api/v1/catalog", "", "s3cret")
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
	if rec := do(t, mux, "POST", "/api/v1/apply", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no login: %d, want 401", rec.Code)
	}
	if rec := do(t, mux, "PUT", "/api/v1/draft", "", "s3cret"); rec.Code != http.StatusUnauthorized {
		t.Errorf("token without token key: %d, want 401 (Bearer auth is off)", rec.Code)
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
	rec := do(t, mux, "GET", "/api/v1/settings", "", "s3cret")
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
	draft := strings.Replace(do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String(),
		"metrics: cisco_metrics", "metrics: other_metrics", 1)
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	if d := do(t, mux, "GET", "/api/v1/diff", "", "s3cret").Body.String(); !strings.Contains(d, "other_metrics") {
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
	if h := do(t, mux, "GET", "/api/v1/history", "", "s3cret").Body.String(); !strings.Contains(h, `"summary"`) || !strings.Contains(h, `"who":"token"`) {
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
	}}, cat), nil, nil)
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

func TestNetBoxTokenIsWriteOnlyAndViewHasNoSecret(t *testing.T) {
	mux, _ := newAPI(t, true)
	const secret = "nb-token-value-never-echoed"
	if rec := do(t, mux, "GET", "/api/v1/netbox/token", "", "s3cret"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"set":false`) {
		t.Fatalf("token before the first write: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, mux, "PUT", "/api/v1/netbox/token", `{"token":""}`, "s3cret"); rec.Code != http.StatusBadRequest {
		t.Errorf("empty token: %d", rec.Code)
	}
	if rec := do(t, mux, "PUT", "/api/v1/netbox/token", `{"token":"`+secret+`"}`, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("put token: %d %s", rec.Code, rec.Body)
	}
	rec := do(t, mux, "GET", "/api/v1/netbox/token", "", "s3cret")
	if !strings.Contains(rec.Body.String(), `"set":true`) || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("token after the write: %s", rec.Body)
	}
	rec = do(t, mux, "GET", "/api/v1/netbox", "", "s3cret")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), secret) || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("netbox view: %d %s", rec.Code, rec.Body)
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view["defaultFilter"] != settings.DefaultNetBoxFilter {
		t.Errorf("netbox view has no default filter: %s", rec.Body)
	}
	if rec := do(t, mux, "GET", "/api/v1/netbox", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("netbox view without login: %d", rec.Code)
	}
}

func TestManagerAPIDiscardDraftAndChangeSummary(t *testing.T) {
	mux, _ := newAPI(t, true)
	if rec := do(t, mux, "DELETE", "/api/v1/draft", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("DELETE draft without login = %d, want 401", rec.Code)
	}
	draft := strings.Replace(do(t, mux, "GET", "/api/v1/settings", "", "s3cret").Body.String(),
		"metrics: cisco_metrics", "metrics: other_metrics", 1)
	if rec := do(t, mux, "PUT", "/api/v1/draft", draft, "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT draft: %d %s", rec.Code, rec.Body)
	}
	var c apply.Changes
	rec := do(t, mux, "GET", "/api/v1/diff?format=json", "", "s3cret")
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || c.Total == 0 || len(c.Summary) == 0 || !strings.Contains(c.Diff, "other_metrics") {
		t.Fatalf("diff json: %v %s", err, rec.Body)
	}
	if rec := do(t, mux, "DELETE", "/api/v1/draft", "", "s3cret"); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE draft: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, mux, "GET", "/api/v1/diff?format=json", "", "s3cret")
	if !strings.Contains(rec.Body.String(), `"summary":[]`) || !strings.Contains(rec.Body.String(), `"total":0`) {
		t.Errorf("diff json after discard: %s", rec.Body)
	}
}
