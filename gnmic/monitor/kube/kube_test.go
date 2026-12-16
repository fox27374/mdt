package kube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAPI serves one request per call and records what the client sent.
type fakeAPI struct {
	method   string
	path     string
	query    string
	auth     string
	ctype    string
	body     string
	status   int
	response string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.method, f.path, f.query = r.Method, r.URL.Path, r.URL.RawQuery
	f.auth, f.ctype = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
	b, _ := io.ReadAll(r.Body)
	f.body = string(b)
	if f.status == 0 {
		f.status = http.StatusOK
	}
	w.WriteHeader(f.status)
	io.WriteString(w, f.response)
}

// newTestClient starts a server for f and returns a client with a token file holding "tok\n".
func newTestClient(t *testing.T, f *fakeAPI) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewClient(srv.URL, "mdt", tok, srv.Client())
}

func TestGetConfigMap(t *testing.T) {
	f := &fakeAPI{response: `{"metadata":{"name":"mdt-settings"},"data":{"settings.yaml":"site: x\n"}}`}
	c := newTestClient(t, f)
	cm, err := c.GetConfigMap(context.Background(), "mdt-settings")
	if err != nil {
		t.Fatal(err)
	}
	if f.method != "GET" || f.path != "/api/v1/namespaces/mdt/configmaps/mdt-settings" {
		t.Errorf("request %s %s", f.method, f.path)
	}
	if f.auth != "Bearer tok" {
		t.Errorf("Authorization = %q, want the trimmed token", f.auth)
	}
	if cm.Data["settings.yaml"] != "site: x\n" {
		t.Errorf("data = %v", cm.Data)
	}
}

func TestNotFound(t *testing.T) {
	c := newTestClient(t, &fakeAPI{status: http.StatusNotFound})
	if _, err := c.GetSecret(context.Background(), "mdt-admin"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestCreateAndUpdateConfigMap(t *testing.T) {
	f := &fakeAPI{response: `{}`}
	c := newTestClient(t, f)
	cm := &ConfigMap{Metadata: ObjectMeta{Name: "mdt-otel-config"}, Data: map[string]string{"config.yaml": "a"}}
	if err := c.CreateConfigMap(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
	if f.method != "POST" || f.path != "/api/v1/namespaces/mdt/configmaps" {
		t.Errorf("create: %s %s", f.method, f.path)
	}
	if err := c.UpdateConfigMap(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
	if f.method != "PUT" || f.path != "/api/v1/namespaces/mdt/configmaps/mdt-otel-config" {
		t.Errorf("update: %s %s", f.method, f.path)
	}
	var got ConfigMap
	if err := json.Unmarshal([]byte(f.body), &got); err != nil || got.Data["config.yaml"] != "a" || got.Metadata.Name != "mdt-otel-config" {
		t.Errorf("update body %q: %v", f.body, err)
	}
}

func TestGetSecretDecodesBase64(t *testing.T) {
	c := newTestClient(t, &fakeAPI{response: `{"data":{"token":"c2VjcmV0"}}`})
	s, err := c.GetSecret(context.Background(), "mdt-admin")
	if err != nil {
		t.Fatal(err)
	}
	if string(s.Data["token"]) != "secret" {
		t.Errorf("token = %q", s.Data["token"])
	}
}

func TestListPodsSelector(t *testing.T) {
	f := &fakeAPI{response: `{"items":[{"metadata":{"name":"gnmic-abc"},"status":{"phase":"Running","podIP":"10.1.2.3"}}]}`}
	c := newTestClient(t, f)
	pods, err := c.ListPods(context.Background(), "app=gnmic")
	if err != nil {
		t.Fatal(err)
	}
	if f.query != "labelSelector=app%3Dgnmic" {
		t.Errorf("query = %q", f.query)
	}
	if len(pods) != 1 || pods[0].Metadata.Name != "gnmic-abc" || pods[0].Status.PodIP != "10.1.2.3" {
		t.Errorf("pods = %+v", pods)
	}
}

func TestPatchDeploymentUsesAppsGroup(t *testing.T) {
	f := &fakeAPI{response: `{}`}
	c := newTestClient(t, f)
	if err := c.PatchDeployment(context.Background(), "gnmic", map[string]string{"mdt/config-hash": "abc"}); err != nil {
		t.Fatal(err)
	}
	if f.method != "PATCH" || f.path != "/apis/apps/v1/namespaces/mdt/deployments/gnmic" {
		t.Errorf("request %s %s, want PATCH on the apps/v1 path", f.method, f.path)
	}
	if f.ctype != "application/strategic-merge-patch+json" {
		t.Errorf("content type %q", f.ctype)
	}
	if !strings.Contains(f.body, `"spec":{"template":{"metadata":{"annotations":{"mdt/config-hash":"abc"}}}}`) {
		t.Errorf("patch body %s", f.body)
	}
}

func TestGetDeploymentUsesAppsGroup(t *testing.T) {
	f := &fakeAPI{response: `{"spec":{"template":{"metadata":{"annotations":{"mdt/config-hash":"abc"}}}}}`}
	c := newTestClient(t, f)
	d, err := c.GetDeployment(context.Background(), "gnmic")
	if err != nil {
		t.Fatal(err)
	}
	if f.method != "GET" || f.path != "/apis/apps/v1/namespaces/mdt/deployments/gnmic" {
		t.Errorf("request %s %s", f.method, f.path)
	}
	if d.Spec.Template.Metadata.Annotations["mdt/config-hash"] != "abc" {
		t.Errorf("annotations = %v", d.Spec.Template.Metadata.Annotations)
	}
}

func TestErrorStatusIsReturned(t *testing.T) {
	c := newTestClient(t, &fakeAPI{status: http.StatusForbidden, response: `{"message":"forbidden"}`})
	err := c.CreateConfigMap(context.Background(), &ConfigMap{Metadata: ObjectMeta{Name: "x"}})
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "403") {
		t.Errorf("err = %v, want a 403 error", err)
	}
}

func TestInClusterNeedsServiceEnv(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, err := InCluster(); err == nil {
		t.Error("InCluster outside a cluster: want error")
	}
}
