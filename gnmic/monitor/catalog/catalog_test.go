package catalog

import (
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// The data files are copies of gnmic/config: this fails when one of them drifts.
func TestDataCopiesMatchConfig(t *testing.T) {
	for _, name := range []string{"mdt.yaml", "consul-groups.yaml", "otel.yaml", "output.yaml"} {
		want, err := os.ReadFile("../../config/" + name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := files.ReadFile("data/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("data/%s differs from gnmic/config/%s: copy the file again", name, name)
		}
	}
}

func TestLoad(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Subscriptions) != 36 {
		t.Errorf("subscriptions: got %d, want 36", len(c.Subscriptions))
	}
	var names []string
	for _, p := range c.Profiles {
		names = append(names, p.Name)
	}
	if want := []string{"iosxe", "nxos", "wlc", "panos"}; !slices.Equal(names, want) {
		t.Errorf("profiles: got %v, want %v", names, want)
	}
	for _, s := range c.Subscriptions {
		if s.Interval == 0 || s.Text == "" {
			t.Errorf("%s: no interval or text", s.Name)
		}
	}
	if sub, _ := c.Subscription("xe_if_stats"); sub.Interval.Seconds() != 30 {
		t.Errorf("xe_if_stats interval: got %v, want 30s", sub.Interval)
	}
}

// Every subscription in mdt.yaml has a metadata entry and the other way round.
func TestMetadataMatchesSubscriptions(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := files.ReadFile("data/meta.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := yaml.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	for _, s := range c.Subscriptions {
		if _, ok := meta[s.Name]; !ok {
			t.Errorf("%s: no entry in meta.yaml", s.Name)
		}
		if s.Title == "" {
			t.Errorf("%s: no title", s.Name)
		}
		if s.Description == "" {
			t.Errorf("%s: no description", s.Name)
		}
	}
	for name := range meta {
		if _, ok := c.Subscription(name); !ok {
			t.Errorf("meta.yaml: %s is not a subscription in mdt.yaml", name)
		}
	}
}

func TestProfilesUseCatalogSubscriptions(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Profiles {
		for _, n := range p.Subscriptions {
			if _, ok := c.Subscription(n); !ok {
				t.Errorf("profile %s: %s is not a subscription", p.Name, n)
			}
		}
	}
	// xe_cpu_stats is in iosxe and wlc, as in consul-groups.yaml.
	var in []string
	for _, p := range c.Profiles {
		if slices.Contains(p.Subscriptions, "xe_cpu_stats") {
			in = append(in, p.Name)
		}
	}
	if want := []string{"iosxe", "wlc"}; !slices.Equal(in, want) {
		t.Errorf("xe_cpu_stats in %v, want %v", in, want)
	}
}
