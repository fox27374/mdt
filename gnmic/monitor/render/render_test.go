package render

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gnmic-monitor/catalog"
	"gnmic-monitor/settings"

	"gopkg.in/yaml.v3"
)

func renderDefault(t *testing.T, s settings.Settings) map[string][]byte {
	t.Helper()
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	files, err := Render(s, c)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func parse(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return v
}

var group = regexp.MustCompile(`\(([^()]*)\)([^|]*)`)

// alternatives expands (a|b)_x groups and sorts the alternatives: the same matches, whatever the order or spelling.
func alternatives(re string) string {
	re = group.ReplaceAllStringFunc(re, func(m string) string {
		g := group.FindStringSubmatch(m)
		parts := strings.Split(g[1], "|")
		for i := range parts {
			parts[i] += g[2]
		}
		return strings.Join(parts, "|")
	})
	alts := strings.Split(re, "|")
	sort.Strings(alts)
	return strings.Join(alts, "|")
}

// canonical rewrites the regex of every relabel rule (the only regexes compared loosely).
func canonical(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["source_labels"]; ok {
			if re, ok := x["regex"].(string); ok {
				x["regex"] = alternatives(re)
			}
		}
		for k, c := range x {
			x[k] = canonical(c)
		}
	case []any:
		for i, c := range x {
			x[i] = canonical(c)
		}
	}
	return v
}

// The committed files are the golden: the render of the default settings must equal them as data.
func TestGoldenDefaultMatchesCommittedFiles(t *testing.T) {
	files := renderDefault(t, settings.Default())
	golden := map[string]string{
		"mdt-consul.yaml": "../../k8s/files/mdt-consul.yaml",
		"output.yaml":     "../../config/output.yaml",
		"config.yaml":     "../../k8s/components/otel/files/config.yaml",
		"otel-addon.yaml": "../../config/otel-addon.yaml",
	}
	for name, path := range golden {
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := files[name]
		if !ok {
			t.Errorf("%s: not rendered", name)
			continue
		}
		w, g := canonical(parse(t, want)), canonical(parse(t, got))
		if !reflect.DeepEqual(g, w) {
			gb, _ := yaml.Marshal(g)
			wb, _ := yaml.Marshal(w)
			t.Errorf("%s differs from %s:\n%s", name, path, firstDiff(string(wb), string(gb)))
		}
	}
}

func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		if i < len(w) && i < len(g) && w[i] == g[i] {
			continue
		}
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return fmt.Sprintf("first difference at line %d of the data:\n want %s\n  got %s", i+1, a, b)
		}
	}
	return "no line differs"
}

// scrapeRegexes returns the relabel regex of each scrape job of the bundled collector, by job name.
func scrapeRegexes(t *testing.T, b []byte) map[string]string {
	t.Helper()
	var cfg struct {
		Receivers struct {
			Prometheus struct {
				Config struct {
					ScrapeConfigs []struct {
						JobName string `yaml:"job_name"`
						Relabel []struct {
							Regex string `yaml:"regex"`
						} `yaml:"metric_relabel_configs"`
					} `yaml:"scrape_configs"`
				} `yaml:"config"`
			} `yaml:"prometheus/gnmic"`
		} `yaml:"receivers"`
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, j := range cfg.Receivers.Prometheus.Config.ScrapeConfigs {
		if len(j.Relabel) > 0 {
			out[j.JobName] = j.Relabel[0].Regex
		} else {
			out[j.JobName] = ""
		}
	}
	return out
}

func TestDisabledSubscriptionIsGone(t *testing.T) {
	s := settings.Default()
	// xe_cdp_info is only in iosxe, and samples every 60s.
	p := s.SubscriptionProfiles["iosxe-default"]
	p.Subscriptions = without(p.Subscriptions, "xe_cdp_info")
	s.SubscriptionProfiles["iosxe-default"] = p
	files := renderDefault(t, s)

	mdt := string(files["mdt-consul.yaml"])
	if strings.Contains(mdt, "\n  xe_cdp_info:\n") {
		t.Error("definition of xe_cdp_info still in mdt-consul.yaml")
	}
	consul := parse(t, files["mdt-consul.yaml"]).(map[string]any)["loader"].(map[string]any)
	for _, svc := range consul["services"].([]any) {
		m := svc.(map[string]any)
		if m["name"] == "gnmi-iosxe" {
			for _, n := range m["config"].(map[string]any)["subscriptions"].([]any) {
				if n == "xe_cdp_info" {
					t.Error("xe_cdp_info still in the iosxe profile")
				}
			}
		}
	}
	rx := scrapeRegexes(t, files["config.yaml"])
	if strings.Contains(rx["gnmic-60s"], "xe_cdp_info") || strings.Contains(rx["gnmic-300s"], "xe_cdp_info") {
		t.Errorf("xe_cdp_info still in a scrape regex: %v", rx)
	}
	if !strings.Contains(rx["gnmic-60s"], "xe_cpu_stats") {
		t.Errorf("60s job lost xe_cpu_stats: %v", rx)
	}
}

// A custom subscription profile with a second credential set: one service per combination in use, the default
// names kept, the custom one named by profile and set, and the subscriptions of the profile only.
func TestCustomProfileAndCredentialSet(t *testing.T) {
	s := settings.Default()
	s.CredentialSets["LAB"] = "LAB"
	s.Sites = map[string]settings.Site{"lab": {}}
	s.SubscriptionProfiles["iosxe-cpu"] = settings.SubscriptionProfile{Platform: "iosxe", Subscriptions: []string{"xe_cpu_stats"}}
	s.Targets = []settings.Target{{Name: "sw9", Address: "10.9.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-cpu",
		Credentials: "LAB", Site: "lab"}}
	files := renderDefault(t, s)

	consul := parse(t, files["mdt-consul.yaml"]).(map[string]any)["loader"].(map[string]any)
	got := map[string]map[string]any{}
	for _, svc := range consul["services"].([]any) {
		m := svc.(map[string]any)
		got[m["name"].(string)] = m["config"].(map[string]any)
	}
	if len(got) != 5 {
		t.Fatalf("services %v, want the four defaults and gnmi-iosxe-cpu--lab", keys(got))
	}
	custom, ok := got["gnmi-iosxe-cpu--lab"]
	if !ok {
		t.Fatalf("no gnmi-iosxe-cpu--lab in %v", keys(got))
	}
	if custom["username"] != "${LAB_USERNAME}" || custom["password"] != "${LAB_PASSWORD}" {
		t.Errorf("custom service credentials: %v", custom)
	}
	subs := custom["subscriptions"].([]any)
	if len(subs) != 1 || subs[0] != "xe_cpu_stats" {
		t.Errorf("custom service subscriptions: %v", subs)
	}
	if _, ok := got["gnmi-iosxe"]; !ok {
		t.Error("default iosxe service gone")
	}
	if nx := got["gnmi-nxos"]; nx["skip-verify"] != true {
		t.Errorf("nxos extra field lost: %v", nx)
	}
	if strings.Contains(string(files["mdt-consul.yaml"]), "xe_cdp_info") == false {
		t.Error("xe_cdp_info is in the default profile and must stay")
	}
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func without(list []string, x string) []string {
	var out []string
	for _, v := range list {
		if v != x {
			out = append(out, v)
		}
	}
	return out
}

func TestOtelSyslogOff(t *testing.T) {
	s := settings.Default()
	s.Otel.Syslog = false
	files := renderDefault(t, s)
	cfg := parse(t, files["config.yaml"]).(map[string]any)
	add := parse(t, files["otel-addon.yaml"]).(map[string]any)
	for _, doc := range []map[string]any{cfg, add} {
		for _, section := range []string{"receivers", "processors", "exporters"} {
			for name := range doc[section].(map[string]any) {
				if strings.Contains(name, "syslog") {
					t.Errorf("%s still has %s", section, name)
				}
			}
		}
		for name := range doc["service"].(map[string]any)["pipelines"].(map[string]any) {
			if strings.Contains(name, "syslog") {
				t.Errorf("pipeline %s still there", name)
			}
		}
	}
	if !strings.Contains(string(files["config.yaml"]), "splunk_hec/mdt:") {
		t.Error("metrics exporter missing")
	}
}

func TestOtelOff(t *testing.T) {
	s := settings.Default()
	s.Otel.Enabled = false
	files := renderDefault(t, s)
	if _, ok := files["config.yaml"]; ok {
		t.Error("config.yaml rendered with otel off")
	}
	if _, ok := files["otel-addon.yaml"]; ok {
		t.Error("otel-addon.yaml rendered with otel off")
	}
	if _, ok := files["mdt-consul.yaml"]; !ok {
		t.Error("gnmic config missing")
	}
}

func TestInvalidSettingsNotRendered(t *testing.T) {
	s := settings.Default()
	s.Otel.PANTimezone = "Mars/Olympus"
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Render(s, c); err == nil || !strings.Contains(err.Error(), "otel.pan-timezone") {
		t.Errorf("want an error naming otel.pan-timezone, got %v", err)
	}
}

func TestDeterministic(t *testing.T) {
	a := renderDefault(t, settings.Default())
	b := renderDefault(t, settings.Default())
	for name := range a {
		if !bytes.Equal(a[name], b[name]) {
			t.Errorf("%s differs between two renders", name)
		}
	}
}
