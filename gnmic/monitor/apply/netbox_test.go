package apply

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gnmic-monitor/kube"
	"gnmic-monitor/netbox"
)

func TestNetBoxTokenIsWriteOnlyWithFallback(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	f.secrets["gnmic-env"] = &kube.Secret{Data: map[string][]byte{"NETBOX_TOKEN": []byte("from-gnmic-env")}}
	if tok, err := m.NetBoxToken(ctx); err != nil || tok != "from-gnmic-env" {
		t.Fatalf("fallback: %q, %v", tok, err)
	}
	if err := m.SetNetBoxToken(ctx, "from-manager"); err != nil {
		t.Fatal(err)
	}
	if tok, _ := m.NetBoxToken(ctx); tok != "from-manager" {
		t.Errorf("mdt-netbox does not win: %q", tok)
	}
	if got := string(f.secrets["mdt-netbox"].Data["NETBOX_TOKEN"]); got != "from-manager" {
		t.Errorf("secret value %q", got)
	}
	if err := m.SetNetBoxToken(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty token: %v", err)
	}
	if len(f.patches) != 0 {
		t.Errorf("a NetBox token restarted a deployment: %v", f.patches)
	}
}

func TestNetBoxResultRoundTrip(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	if r, err := m.NetBoxResult(ctx); err != nil || len(r.Targets) != 0 {
		t.Fatalf("before the first import: %+v, %v", r, err)
	}
	want := netbox.Result{FetchedAt: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), Error: "NetBox answered 503",
		Skipped: 2, Targets: []netbox.Device{{Name: "site1-sw01", Address: "192.0.2.10", Platform: "iosxe", Site: "site1"}}}
	if err := m.SaveNetBoxResult(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := m.NetBoxResult(ctx)
	if err != nil || !got.FetchedAt.Equal(want.FetchedAt) || got.Error != want.Error || got.Skipped != 2 || len(got.Targets) != 1 || got.Targets[0] != want.Targets[0] {
		t.Errorf("round trip: %+v, %v", got, err)
	}
}

func TestDiffShowsSettingsFirst(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	s := drop(t)
	s.TargetSource.NetBox.Filter = "tag=lab"
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	d, err := m.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d, "--- settings\n+++ draft/settings\n@@\n") || !strings.Contains(d, "+        filter: tag=lab\n") {
		t.Errorf("diff does not start with the settings: %q", d)
	}
}
