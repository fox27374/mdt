package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"gnmic-monitor/catalog"
	"gnmic-monitor/kube"
	"gnmic-monitor/render"
	"gnmic-monitor/settings"
)

// fakeCluster keeps the ConfigMaps, Secrets and Deployments in memory and records the patched Deployments.
// failPatch makes the patch of a named Deployment fail.
type fakeCluster struct {
	cms         map[string]*kube.ConfigMap
	secrets     map[string]*kube.Secret
	deployments map[string]*kube.Deployment
	patches     []string
	failPatch   map[string]bool
}

func newFakeCluster() *fakeCluster {
	f := &fakeCluster{
		cms:         map[string]*kube.ConfigMap{},
		secrets:     map[string]*kube.Secret{},
		deployments: map[string]*kube.Deployment{},
		failPatch:   map[string]bool{},
	}
	for _, name := range []string{"gnmic", "gnmic-output", "otel-collector"} {
		f.deployments[name] = &kube.Deployment{}
	}
	return f
}

func (f *fakeCluster) GetConfigMap(_ context.Context, name string) (*kube.ConfigMap, error) {
	cm, ok := f.cms[name]
	if !ok {
		return nil, kube.ErrNotFound
	}
	return cm, nil
}

func (f *fakeCluster) CreateConfigMap(_ context.Context, cm *kube.ConfigMap) error {
	if _, ok := f.cms[cm.Metadata.Name]; ok {
		return errors.New("already exists")
	}
	f.cms[cm.Metadata.Name] = cm
	return nil
}

func (f *fakeCluster) UpdateConfigMap(_ context.Context, cm *kube.ConfigMap) error {
	if _, ok := f.cms[cm.Metadata.Name]; !ok {
		return kube.ErrNotFound
	}
	f.cms[cm.Metadata.Name] = cm
	return nil
}

func (f *fakeCluster) GetSecret(_ context.Context, name string) (*kube.Secret, error) {
	s, ok := f.secrets[name]
	if !ok {
		return nil, kube.ErrNotFound
	}
	return s, nil
}

func (f *fakeCluster) CreateSecret(_ context.Context, sec *kube.Secret) error {
	if _, ok := f.secrets[sec.Metadata.Name]; ok {
		return errors.New("already exists")
	}
	f.secrets[sec.Metadata.Name] = sec
	return nil
}

func (f *fakeCluster) UpdateSecret(_ context.Context, sec *kube.Secret) error {
	if _, ok := f.secrets[sec.Metadata.Name]; !ok {
		return kube.ErrNotFound
	}
	f.secrets[sec.Metadata.Name] = sec
	return nil
}

func (f *fakeCluster) GetDeployment(_ context.Context, name string) (*kube.Deployment, error) {
	d, ok := f.deployments[name]
	if !ok {
		return nil, kube.ErrNotFound
	}
	return d, nil
}

func (f *fakeCluster) PatchDeployment(_ context.Context, name string, annotations map[string]string) error {
	if f.failPatch[name] {
		return errors.New("forbidden")
	}
	d := f.deployments[name]
	if d.Spec.Template.Metadata.Annotations == nil {
		d.Spec.Template.Metadata.Annotations = map[string]string{}
	}
	for k, v := range annotations {
		d.Spec.Template.Metadata.Annotations[k] = v
	}
	f.patches = append(f.patches, name)
	return nil
}

func newTestManager(t *testing.T) (*Manager, *fakeCluster) {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeCluster()
	m := New(f, cat)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.patches = nil // Init sets the hashes of the first start; the tests count what they do after it
	return m, f
}

// drop returns the default settings with the last subscription of the profile iosxe removed (a fixed choice: the
// profiles are a map, and the test must not depend on its order).
func drop(t *testing.T) settings.Settings {
	t.Helper()
	s := settings.Default()
	p := s.SubscriptionProfiles["iosxe-default"]
	if len(p.Subscriptions) < 2 {
		t.Fatal("profile iosxe-default has fewer than two subscriptions in the defaults")
	}
	p.Subscriptions = p.Subscriptions[:len(p.Subscriptions)-1]
	s.SubscriptionProfiles["iosxe-default"] = p
	return s
}

func TestInitCreatesSettingsAndConfigs(t *testing.T) {
	m, f := newTestManager(t)
	for _, name := range []string{settingsMap, gnmicMap, otelMap} {
		if _, ok := f.cms[name]; !ok {
			t.Errorf("ConfigMap %s not created", name)
		}
	}
	if hist, _ := m.History(context.Background()); len(hist) != 1 || hist[0].Summary != "baseline" {
		t.Errorf("history at start = %+v, want the baseline entry", hist)
	}
	cur, err := m.Current(context.Background())
	if err != nil || cur.Site != settings.Default().Site {
		t.Errorf("current = %+v, %v", cur, err)
	}
	// A second start keeps what is there.
	f.cms[settingsMap].Data[settingsKey] = strings.Replace(f.cms[settingsMap].Data[settingsKey], "site: default", "site: keep", 1)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cur, _ := m.Current(context.Background()); cur.Site != "keep" {
		t.Errorf("second Init overwrote the settings: site %q", cur.Site)
	}
}

func TestApplyWithoutDraft(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.Apply(context.Background(), "test"); !errors.Is(err, ErrNoDraft) {
		t.Errorf("err = %v, want ErrNoDraft", err)
	}
}

func TestSetDraftNamesInvalidField(t *testing.T) {
	m, _ := newTestManager(t)
	s := settings.Default()
	s.Site = "BAD SITE"
	err := m.SetDraft(context.Background(), s)
	if err == nil || !strings.Contains(err.Error(), "site:") {
		t.Errorf("err = %v, want a site error", err)
	}
}

func TestDiffAndApplyRestartsOnlyChanged(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if d, err := m.Diff(ctx); err != nil || d != "" {
		t.Fatalf("diff without draft = %q, %v", d, err)
	}

	// Dropping a subscription changes the gnmic config only.
	if err := m.SetDraft(context.Background(), drop(t)); err != nil {
		t.Fatal(err)
	}
	d, err := m.Diff(ctx)
	if err != nil || !strings.Contains(d, "--- deployed/mdt-consul.yaml") || strings.Contains(d, "output.yaml") {
		t.Errorf("diff = %q, %v; want only mdt-consul.yaml", d, err)
	}
	if !strings.Contains(d, "\n-") {
		t.Errorf("diff has no removed line: %q", d)
	}
	e, err := m.Apply(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.patches, []string{"gnmic"}) {
		t.Errorf("restarts = %v, want [gnmic]", f.patches)
	}
	if e.ID != 2 || e.Who != "test" || e.Summary != "draft: changed settings, mdt-consul.yaml" {
		t.Errorf("entry = %+v", e)
	}
	if _, err := m.Apply(ctx, "test"); !errors.Is(err, ErrNoDraft) {
		t.Errorf("second apply: %v, want ErrNoDraft (the draft is cleared)", err)
	}

	// An otel setting changes config.yaml only.
	f.patches = nil
	s, err := m.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.Otel.Indexes.Metrics = "other_metrics"
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.patches, []string{"otel-collector"}) {
		t.Errorf("restarts = %v, want [otel-collector]", f.patches)
	}
}

func TestHistoryKeepsLastTen(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	for i := 0; i < 12; i++ {
		s := settings.Default()
		s.Site = fmt.Sprintf("site%d", i)
		if err := m.SetDraft(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Apply(ctx, "test"); err != nil {
			t.Fatal(err)
		}
	}
	hist, err := m.History(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != historyKeep || hist[0].ID != 13 || hist[len(hist)-1].ID != 4 {
		t.Fatalf("history ids: got %d entries, newest %d", len(hist), hist[0].ID)
	}
	if hist[0].Settings.Site != "" {
		t.Error("History must not return the settings")
	}
}

func TestRollbackAppliesOldVersion(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	s := settings.Default()
	s.Site = "first"
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	s.Site = "second"
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	e, err := m.Rollback(ctx, 2, "test")
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != 4 || !strings.HasPrefix(e.Summary, "rollback to 2: ") {
		t.Errorf("rollback entry = %+v", e)
	}
	if cur, _ := m.Current(ctx); cur.Site != "first" {
		t.Errorf("site after rollback = %q, want first", cur.Site)
	}
	if _, err := m.Rollback(ctx, 99, "test"); !errors.Is(err, ErrNoVersion) {
		t.Errorf("rollback 99: %v, want ErrNoVersion", err)
	}
}

func TestAdminToken(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if _, err := m.AdminToken(ctx); !errors.Is(err, ErrNoToken) {
		t.Errorf("no secret: %v, want ErrNoToken", err)
	}
	f.secrets[adminSecret] = &kube.Secret{Data: map[string][]byte{adminTokenKey: []byte("t0k")}}
	if tok, err := m.AdminToken(ctx); err != nil || tok != "t0k" {
		t.Errorf("token = %q, %v", tok, err)
	}
}

func TestInitSetsConfigHashes(t *testing.T) {
	_, f := newTestManager(t)
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	files, err := render.Render(settings.Default(), cat)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"gnmic": "mdt-consul.yaml", "gnmic-output": "output.yaml", "otel-collector": "config.yaml"}
	for dep, file := range want {
		got := f.deployments[dep].Spec.Template.Metadata.Annotations[hashKey]
		if got != configHash(files[file], "") {
			t.Errorf("%s: hash %q, want the hash of %s", dep, got, file)
		}
	}
}

func TestApplyRetryAfterFailedPatch(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	f.failPatch["gnmic"] = true
	if err := m.SetDraft(context.Background(), drop(t)); err != nil {
		t.Fatal(err)
	}
	_, err := m.Apply(ctx, "test")
	if err == nil || !strings.Contains(err.Error(), "configs are written") || !strings.Contains(err.Error(), "gnmic: forbidden") {
		t.Fatalf("err = %v, want the written-configs message naming gnmic", err)
	}
	if hist, _ := m.History(ctx); len(hist) != 2 {
		t.Fatalf("history after failed rollout has %d entries, want 2", len(hist))
	}

	// Retry: the draft is kept, the ConfigMaps are unchanged, the rollout still happens and no history entry is added.
	f.failPatch["gnmic"] = false
	if m.draft == nil {
		t.Fatal("draft cleared by a failed apply")
	}
	if err := m.SetDraft(context.Background(), drop(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.patches, []string{"gnmic"}) {
		t.Errorf("patches on retry = %v, want [gnmic]", f.patches)
	}
	if hist, _ := m.History(ctx); len(hist) != 2 {
		t.Errorf("history after retry has %d entries, want 2", len(hist))
	}

	// Same settings again: nothing changed, nothing patched.
	f.patches = nil
	if err := m.SetDraft(context.Background(), drop(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if len(f.patches) != 0 {
		t.Errorf("unchanged apply patched %v", f.patches)
	}
}

func TestSettingsOnlyChangeAddsHistory(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	// A target changes the settings but no rendered file (phase 4 targets come from consul).
	s := settings.Default()
	s.Targets = []settings.Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"}}
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	e, err := m.Apply(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != 2 || e.Summary != "draft: changed settings" {
		t.Errorf("entry = %d %q, want id 2 with summary for settings only", e.ID, e.Summary)
	}
	if len(f.patches) != 0 {
		t.Errorf("settings-only apply patched %v", f.patches)
	}
	if hist, _ := m.History(ctx); len(hist) != 2 {
		t.Errorf("history has %d entries, want 2 (baseline and the change)", len(hist))
	}

	// The same settings again change nothing: no entry.
	if err := m.SetDraft(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if hist, _ := m.History(ctx); len(hist) != 2 {
		t.Errorf("no-op apply added history: %d entries", len(hist))
	}
}

func TestStatusReportsInitResult(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeCluster()
	delete(f.deployments, "gnmic") // the reconcile fails: the gnmic Deployment is missing
	m := New(f, cat)
	if !errors.Is(m.Status(), ErrNotInitialized) {
		t.Errorf("status before Init = %v", m.Status())
	}
	if err := m.Init(context.Background()); err == nil || !strings.Contains(err.Error(), "gnmic") {
		t.Fatalf("Init = %v, want an error naming gnmic", err)
	}
	if m.Status() == nil {
		t.Error("status after failed Init is nil")
	}
	f.deployments["gnmic"] = &kube.Deployment{}
	if err := m.Init(context.Background()); err != nil || m.Status() != nil {
		t.Errorf("retry Init = %v, status %v; want success", err, m.Status())
	}
}

// TestInitBaselineOnlyWhenHistoryEmpty: the first Init writes the starting settings as entry 1, later Inits write
// nothing.
func TestInitBaselineOnlyWhenHistoryEmpty(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	hist, err := m.History(ctx)
	if err != nil || len(hist) != 1 || hist[0].ID != 1 || hist[0].Summary != "baseline" {
		t.Fatalf("first Init history = %+v, %v; want entry 1 baseline", hist, err)
	}
	before := f.cms[historyMap].Data

	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if hist, _ := m.History(ctx); len(hist) != 1 {
		t.Errorf("second Init history has %d entries, want 1", len(hist))
	}
	if !maps.Equal(before, f.cms[historyMap].Data) {
		t.Error("second Init changed the history ConfigMap")
	}
}
