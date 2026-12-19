package apply

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gnmic-monitor/kube"
	"gnmic-monitor/settings"
)

const (
	testUser = "monitor-user"
	testPass = "pass-value-xyz"
)

// noValues fails when a secret value shows up in any ConfigMap or in the history.
func noValues(t *testing.T, f *fakeCluster, m *Manager) {
	t.Helper()
	for name, cm := range f.cms {
		for k, v := range cm.Data {
			if strings.Contains(v, testUser) || strings.Contains(v, testPass) {
				t.Errorf("ConfigMap %s key %s holds a secret value", name, k)
			}
		}
	}
	hist, err := m.History(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(hist), testPass) {
		t.Error("history holds the secret value")
	}
}

func TestCredentialChangeIsPendingUntilApply(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	before := f.deployments["gnmic"].Spec.Template.Metadata.Annotations[hashKey]

	if err := m.SetCredentials(ctx, "SWITCH", testUser, testPass, "test"); err != nil {
		t.Fatal(err)
	}
	sec := f.secrets[credentialsSecret]
	if string(sec.Data["SWITCH_USERNAME"]) != testUser || string(sec.Data["SWITCH_PASSWORD"]) != testPass {
		t.Fatalf("Secret %s not written: keys %v", credentialsSecret, sec.Data)
	}
	if f.deployments["gnmic"].Spec.Template.Metadata.Annotations[hashKey] != before {
		t.Error("a credential write rolled out before Apply")
	}

	diff, err := m.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "credentials changed: SWITCH by test") {
		t.Errorf("diff = %q, want the pending credential change", diff)
	}
	noValues(t, f, m)

	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatalf("apply without draft: %v", err)
	}
	if !slices.Contains(f.patches, "gnmic") {
		t.Errorf("patches = %v, want gnmic restarted", f.patches)
	}
	if f.deployments["gnmic"].Spec.Template.Metadata.Annotations[hashKey] == before {
		t.Error("gnmic hash did not change with the credentials")
	}
	if diff, _ := m.Diff(ctx); diff != "" {
		t.Errorf("diff after apply = %q, want empty", diff)
	}
	hist, _ := m.History(ctx)
	if len(hist) < 2 || !strings.Contains(hist[0].Summary, "credentials changed: SWITCH by test") || hist[0].Who != "test" {
		t.Errorf("history[0] = %+v, want the credential change", hist[0])
	}
	noValues(t, f, m)
}

func TestCredentialValidationAndDelete(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if err := m.SetCredentials(ctx, "SWITCH", "", testPass, "test"); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty username: err = %v, want ErrInvalid", err)
	}
	if err := m.SetCredentials(ctx, "SWITCH", testUser, strings.Repeat("x", maxSecretLen+1), "test"); !errors.Is(err, ErrInvalid) {
		t.Errorf("long password: err = %v, want ErrInvalid", err)
	}
	if err := m.SetCredentials(ctx, "NOPE", testUser, testPass, "test"); !errors.Is(err, ErrUnknownSet) {
		t.Errorf("unknown set: err = %v, want ErrUnknownSet", err)
	}

	s := settings.Default()
	s.CredentialSets["LAB"] = "LAB"
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err := m.SetCredentials(ctx, "LAB", testUser, testPass, "test"); err != nil {
		t.Fatal(err)
	}
	st, err := m.CredentialStatuses(ctx)
	if err != nil || !slices.ContainsFunc(st, func(c CredentialStatus) bool { return c.Name == "LAB" && c.Set }) {
		t.Errorf("statuses = %+v, %v, want LAB set", st, err)
	}
	if err := m.DeleteCredentials(ctx, "SWITCH", "test"); !errors.Is(err, ErrSetInUse) {
		t.Errorf("delete of a used set: err = %v, want ErrSetInUse", err)
	}
	if err := m.DeleteCredentials(ctx, "LAB", "test"); err != nil {
		t.Fatal(err)
	}
	st, _ = m.CredentialStatuses(ctx)
	if !slices.ContainsFunc(st, func(c CredentialStatus) bool { return c.Name == "LAB" && !c.Set }) {
		t.Errorf("statuses after delete = %+v, want LAB not set", st)
	}
	noValues(t, f, m)
}

func TestOtelTokenRestartsOnlyOtelCollector(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if ok, _ := m.OtelTokenSet(ctx); ok {
		t.Fatal("token reported set before a write")
	}
	if err := m.SetOtelToken(ctx, testPass, "test"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := m.OtelTokenSet(ctx); !ok {
		t.Fatal("token not reported set after a write")
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.patches, []string{"otel-collector"}) {
		t.Errorf("patches = %v, want only otel-collector", f.patches)
	}
	if string(f.secrets[otelSecret].Data[otelTokenKey]) != testPass {
		t.Error("token not stored under SPLUNK_HEC_TOKEN")
	}
	noValues(t, f, m)
}

func TestTestCredentialsOrder(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if _, _, err := m.TestCredentials(ctx, "SWITCH"); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("nothing stored: %v, want ErrNoCredentials", err)
	}
	if _, _, err := m.TestCredentials(ctx, "NOPE"); !errors.Is(err, ErrUnknownSet) {
		t.Fatalf("unknown set: %v, want ErrUnknownSet", err)
	}
	// Only gnmic-env has the set: its values are used.
	f.secrets[gnmicEnvSecret] = &kube.Secret{Data: map[string][]byte{"SWITCH_USERNAME": []byte("env-user"), "SWITCH_PASSWORD": []byte("env-pass")}}
	if u, p, err := m.TestCredentials(ctx, "SWITCH"); err != nil || u != "env-user" || p != "env-pass" {
		t.Fatalf("gnmic-env fallback: %q %q %v", u, p, err)
	}
	// mdt-credentials wins when it has both values.
	if err := m.SetCredentials(ctx, "SWITCH", "mdt-user", "mdt-pass", "test"); err != nil {
		t.Fatal(err)
	}
	if u, p, err := m.TestCredentials(ctx, "SWITCH"); err != nil || u != "mdt-user" || p != "mdt-pass" {
		t.Fatalf("mdt-credentials: %q %q %v", u, p, err)
	}
}
