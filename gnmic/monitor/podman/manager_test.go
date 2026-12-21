package podman_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gnmic-monitor/apply"
	"gnmic-monitor/catalog"
	"gnmic-monitor/podman"
	"gnmic-monitor/settings"
)

// The manager over the podman backend: Init renders the files, an apply writes them and the restart marker for the
// Deployments whose config changed.
func TestManagerOverPodman(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	b, err := podman.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := apply.New(b, cat)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	for _, f := range []string{"mdt-gnmic-config/mdt-consul.yaml", "mdt-gnmic-config/output.yaml", "mdt-otel-config/config.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("Init did not render %s: %v", f, err)
		}
	}
	// The first Init restarts the services once: compose started them before their config was rendered.
	first, err := os.ReadFile(filepath.Join(dir, "restart"))
	if err != nil || string(first) != "gnmic-1\ngnmic-2\ngnmic-output\notel-collector\n" {
		t.Fatalf("first Init restart marker = %q, %v", first, err)
	}
	if err := os.Remove(filepath.Join(dir, "restart")); err != nil {
		t.Fatal(err)
	}

	// A second start without changes writes no marker.
	if err := m.Init(ctx); err != nil {
		t.Fatalf("second Init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "restart")); !os.IsNotExist(err) {
		t.Fatalf("restart of the monitor wrote a marker: %v", err)
	}

	// Credentials: the env file for compose, and the change is pending until Apply.
	s := settings.Default()
	prefix := s.CredentialSets["SWITCH"]
	if err := m.SetCredentials(ctx, "SWITCH", "alice", "secret", "test"); err != nil {
		t.Fatalf("SetCredentials: %v", err)
	}
	env, err := os.ReadFile(filepath.Join(dir, "credentials.env"))
	if err != nil || !strings.Contains(string(env), prefix+"_USERNAME=alice\n") {
		t.Fatalf("credentials.env = %q, %v", env, err)
	}

	// A subscription change is a gnmic restart: the marker names both gnmic services.
	p := s.SubscriptionProfiles["iosxe-default"]
	p.Subscriptions = p.Subscriptions[:len(p.Subscriptions)-1]
	s.SubscriptionProfiles["iosxe-default"] = p
	if err := m.SetDraft(ctx, s); err != nil {
		t.Fatalf("SetDraft: %v", err)
	}
	c, err := m.Changes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.RestartPending != nil {
		t.Fatal("restart pending before the apply")
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	marker, err := os.ReadFile(filepath.Join(dir, "restart"))
	if err != nil {
		t.Fatalf("no restart marker after Apply: %v", err)
	}
	if !strings.Contains(string(marker), "gnmic-1\ngnmic-2\n") {
		t.Fatalf("marker = %q", marker)
	}
	c, err = m.Changes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.RestartPending == nil {
		t.Fatal("Changes does not report the pending restart")
	}
	rendered, err := os.ReadFile(filepath.Join(dir, "mdt-gnmic-config", "mdt-consul.yaml"))
	if err != nil || !strings.Contains(string(rendered), "consul") {
		t.Fatalf("rendered mdt-consul.yaml: %v", err)
	}
}
