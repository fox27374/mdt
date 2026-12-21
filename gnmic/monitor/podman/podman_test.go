package podman

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gnmic-monitor/kube"
)

func mustBackend(t *testing.T) (*Backend, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	b, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return b, dir
}

func TestConfigMapRoundTrip(t *testing.T) {
	b, dir := mustBackend(t)
	ctx := context.Background()
	if _, err := b.GetConfigMap(ctx, "mdt-gnmic-config"); !errors.Is(err, kube.ErrNotFound) {
		t.Fatalf("missing ConfigMap: got %v, want ErrNotFound", err)
	}
	cm := &kube.ConfigMap{Metadata: kube.ObjectMeta{Name: "mdt-gnmic-config"}, Data: map[string]string{"a.yaml": "x: 1\n", "b": "y"}}
	if err := b.CreateConfigMap(ctx, cm); err != nil {
		t.Fatal(err)
	}
	got, err := b.GetConfigMap(ctx, "mdt-gnmic-config")
	if err != nil {
		t.Fatal(err)
	}
	if got.Data["a.yaml"] != "x: 1\n" || got.Data["b"] != "y" || len(got.Data) != 2 {
		t.Fatalf("round trip: %v", got.Data)
	}
	// An update replaces the keys: b goes, c comes.
	cm.Data = map[string]string{"a.yaml": "x: 2\n", "c": "z"}
	if err := b.UpdateConfigMap(ctx, cm); err != nil {
		t.Fatal(err)
	}
	got, _ = b.GetConfigMap(ctx, "mdt-gnmic-config")
	if _, ok := got.Data["b"]; ok || got.Data["a.yaml"] != "x: 2\n" || got.Data["c"] != "z" {
		t.Fatalf("update: %v", got.Data)
	}
	if fi, err := os.Stat(filepath.Join(dir, "mdt-gnmic-config", "a.yaml")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("config file mode: %v %v", fi, err)
	}
	// Annotations survive; a ConfigMap without them has none.
	cm.Metadata.Annotations = map[string]string{"mdt/managed": "true"}
	if err := b.UpdateConfigMap(ctx, cm); err != nil {
		t.Fatal(err)
	}
	got, _ = b.GetConfigMap(ctx, "mdt-gnmic-config")
	if got.Metadata.Annotations["mdt/managed"] != "true" {
		t.Fatalf("annotations: %v", got.Metadata.Annotations)
	}
}

func TestSecretEnvFileAndMode(t *testing.T) {
	b, dir := mustBackend(t)
	ctx := context.Background()
	s := &kube.Secret{Metadata: kube.ObjectMeta{Name: "mdt-credentials"}, Data: map[string][]byte{
		"SWITCH_USERNAME": []byte("alice"),
		"SWITCH_PASSWORD": []byte(`p"w$1#x`),
	}}
	if err := b.CreateSecret(ctx, s); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(dir, "credentials.env"))
	if err != nil {
		t.Fatal(err)
	}
	want := "SWITCH_PASSWORD=p\"w$1#x\nSWITCH_USERNAME=alice\n"
	if string(env) != want {
		t.Fatalf("env file = %q, want %q", env, want)
	}
	for _, p := range []string{filepath.Join(dir, "credentials.env"), filepath.Join(dir, "secrets", "mdt-credentials", "SWITCH_USERNAME")} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: mode %v, %v", p, fi, err)
		}
	}
	got, err := b.GetSecret(ctx, "mdt-credentials")
	if err != nil || string(got.Data["SWITCH_USERNAME"]) != "alice" {
		t.Fatalf("GetSecret: %v %v", got, err)
	}
	// A line break cannot go into an env file: nothing is written.
	bad := &kube.Secret{Metadata: kube.ObjectMeta{Name: "mdt-otel"}, Data: map[string][]byte{"SPLUNK_HEC_TOKEN": []byte("a\nb")}}
	if err := b.UpdateSecret(ctx, bad); err == nil {
		t.Fatal("line break in an env value: want error")
	}
	if _, err := os.Stat(filepath.Join(dir, "otel.env")); !os.IsNotExist(err) {
		t.Fatalf("otel.env written despite error: %v", err)
	}
	if _, err := b.GetSecret(ctx, "mdt-otel"); !errors.Is(err, kube.ErrNotFound) {
		t.Fatalf("mdt-otel after refused write: %v", err)
	}
}

func TestPatchDeploymentRestartsOnFirstPatchAndChange(t *testing.T) {
	b, dir := mustBackend(t)
	ctx := context.Background()
	marker := filepath.Join(dir, "restart")
	patch := func(name, hash string) {
		t.Helper()
		if err := b.PatchDeployment(ctx, name, map[string]string{"mdt/config-hash": hash}); err != nil {
			t.Fatal(err)
		}
	}
	// The first patch of each Deployment restarts its services once: compose started them before the config was rendered.
	patch("gnmic", "h1")
	patch("gnmic-output", "o1")
	patch("otel-collector", "c1")
	raw, err := os.ReadFile(marker)
	if err != nil || string(raw) != "gnmic-1\ngnmic-2\ngnmic-output\notel-collector\n" {
		t.Fatalf("first patch marker = %q, %v", raw, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	d, err := b.GetDeployment(ctx, "gnmic")
	if err != nil || d.Spec.Template.Metadata.Annotations["mdt/config-hash"] != "h1" {
		t.Fatalf("GetDeployment: %+v %v", d, err)
	}
	// Same hash: nothing.
	patch("gnmic", "h1")
	if _, pending := b.RestartPending(); pending {
		t.Fatal("unchanged hash wrote the marker")
	}
	// A change: gnmic is two services, deduplicated and sorted.
	patch("gnmic", "h2")
	patch("gnmic", "h3")
	patch("gnmic-output", "o2")
	raw, err = os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "gnmic-1\ngnmic-2\ngnmic-output\n" {
		t.Fatalf("marker = %q", raw)
	}
	since, pending := b.RestartPending()
	if !pending || time.Since(since) > time.Minute {
		t.Fatalf("RestartPending = %v, %v", since, pending)
	}
	if err := b.PatchDeployment(ctx, "unknown", map[string]string{"x": "1"}); err == nil {
		t.Fatal("unknown Deployment: want error")
	}
}

func TestGetDeploymentMissingIsEmpty(t *testing.T) {
	b, _ := mustBackend(t)
	d, err := b.GetDeployment(context.Background(), "otel-collector")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Spec.Template.Metadata.Annotations) != 0 {
		t.Fatalf("annotations of a new Deployment: %v", d.Spec.Template.Metadata.Annotations)
	}
}

// An empty directory, as podman creates it for a bind mount before the monitor writes it, is not a ConfigMap.
func TestEmptyDirIsNotFound(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "mdt-gnmic-config"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetConfigMap(context.Background(), "mdt-gnmic-config"); !errors.Is(err, kube.ErrNotFound) {
		t.Fatalf("empty dir: got %v, want ErrNotFound", err)
	}
}
