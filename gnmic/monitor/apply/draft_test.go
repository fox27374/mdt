package apply

import (
	"context"
	"reflect"
	"testing"

	"gnmic-monitor/catalog"
)

// reopen starts a new manager over the same cluster, as a monitor restart does.
func reopen(t *testing.T, f *fakeCluster) *Manager {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := New(f, cat)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestChangesSummarizesSections(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	if c, err := m.Changes(ctx); err != nil || c.Total != 0 || c.Summary == nil || len(c.Summary) != 0 {
		t.Fatalf("changes without draft = %+v, %v; want no summary", c, err)
	}
	if err := m.SetDraft(context.Background(), drop(t)); err != nil {
		t.Fatal(err)
	}
	c, err := m.Changes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Section{{Section: "subscription-profiles", Changed: 1}}
	if !reflect.DeepEqual(c.Summary, want) || c.Total != 1 {
		t.Errorf("summary = %+v total %d, want %+v total 1", c.Summary, c.Total, want)
	}
}

func TestCountEntries(t *testing.T) {
	a := []any{map[string]any{"name": "a", "port": 1}, map[string]any{"name": "b", "port": 2}}
	b := []any{map[string]any{"name": "b", "port": 3}, map[string]any{"name": "c", "port": 4}}
	if added, changed, removed := countEntries(a, b); added != 1 || changed != 1 || removed != 1 {
		t.Errorf("targets: added %d changed %d removed %d, want 1 1 1", added, changed, removed)
	}
	ma := map[string]any{"x": "1", "y": "2"}
	mb := map[string]any{"y": "2", "z": "3"}
	if added, changed, removed := countEntries(ma, mb); added != 1 || changed != 0 || removed != 1 {
		t.Errorf("map: added %d changed %d removed %d, want 1 0 1", added, changed, removed)
	}
	if added, changed, removed := countEntries(nil, ma); added != 2 || changed != 0 || removed != 0 {
		t.Errorf("missing collection: added %d changed %d removed %d, want 2 0 0", added, changed, removed)
	}
}

func TestDraftPersistsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if err := m.SetDraft(ctx, drop(t)); err != nil {
		t.Fatal(err)
	}
	d, err := reopen(t, f).Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(d.SubscriptionProfiles["iosxe-default"].Subscriptions); n != len(drop(t).SubscriptionProfiles["iosxe-default"].Subscriptions) {
		t.Errorf("restarted manager has %d subscriptions in the draft, want the stored draft", n)
	}
}

func TestDiscardAndApplyClearStoredDraft(t *testing.T) {
	ctx := context.Background()
	m, f := newTestManager(t)
	if err := m.SetDraft(ctx, drop(t)); err != nil {
		t.Fatal(err)
	}
	if err := m.DiscardDraft(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := m.Changes(ctx); c.Total != 0 || c.Diff != "" {
		t.Errorf("after discard: total %d, diff %q", c.Total, c.Diff)
	}
	if reopen(t, f).draft != nil {
		t.Error("discarded draft came back after restart")
	}

	if err := m.SetDraft(ctx, drop(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if reopen(t, f).draft != nil {
		t.Error("applied draft is still stored")
	}
}
