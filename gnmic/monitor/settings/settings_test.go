package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gnmic-monitor/catalog"

	"gopkg.in/yaml.v3"
)

func mustCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDefaultValidates(t *testing.T) {
	if err := Default().Validate(mustCatalog(t)); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultEnablesEverySubscription(t *testing.T) {
	c := mustCatalog(t)
	s := Default()
	for _, p := range c.Profiles {
		sp := s.SubscriptionProfiles[p.Name+"-default"]
		if len(sp.Subscriptions) != len(p.Subscriptions) {
			t.Errorf("profile %s: %d enabled, catalog has %d", p.Name, len(sp.Subscriptions), len(p.Subscriptions))
		}
	}
}

// The shape before the target model converts to the defaults: every platform's subscriptions become its
// <platform>-default profile, and its credential set the platform default.
func TestLegacyShapeConvertsToDefault(t *testing.T) {
	d := Default()
	profiles := map[string]Profile{}
	for platform, pd := range d.PlatformDefaults {
		profiles[platform] = Profile{Subscriptions: d.SubscriptionProfiles[pd.Profile].Subscriptions, Credentials: pd.Credentials}
	}
	legacy, err := yaml.Marshal(map[string]any{
		"site": d.Site, "credential-sets": d.CredentialSets, "profiles": profiles, "otel": d.Otel,
		"targets": []map[string]any{{"name": "sw1", "address": "10.0.0.1", "profile": "iosxe"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if got.Profiles != nil {
		t.Error("legacy profiles kept after conversion")
	}
	if !reflect.DeepEqual(got.SubscriptionProfiles, d.SubscriptionProfiles) || !reflect.DeepEqual(got.PlatformDefaults, d.PlatformDefaults) {
		t.Errorf("converted profiles differ from the defaults:\n got %+v\n%+v", got.SubscriptionProfiles, got.PlatformDefaults)
	}
	tg := got.Targets[0]
	if tg.Platform != "iosxe" || tg.Profile != "iosxe-default" || tg.Credentials != "SWITCH" || tg.Port != 57400 {
		t.Errorf("converted target: %+v", tg)
	}
	if err := got.Validate(mustCatalog(t)); err != nil {
		t.Errorf("converted settings invalid: %v", err)
	}
}

func TestLegacyAndNewShapeCannotMix(t *testing.T) {
	_, err := Parse([]byte("profiles: {}\nsubscription-profiles: {x: {platform: iosxe, subscriptions: [xe_cpu_stats]}}\n"))
	if err == nil {
		t.Error("mixed shapes accepted")
	}
}

func TestServiceNames(t *testing.T) {
	s := Default()
	s.SubscriptionProfiles["iosxe-cpu"] = SubscriptionProfile{Platform: "iosxe", Subscriptions: []string{"xe_cpu_stats"}}
	cases := map[[2]string]string{
		{"iosxe-default", "SWITCH"}: "gnmi-iosxe",
		{"iosxe-default", "FW"}:     "gnmi-iosxe-default--fw",
		{"iosxe-cpu", "SWITCH"}:     "gnmi-iosxe-cpu--switch",
		{"panos-default", "FW"}:     "gnmi-panos",
	}
	for in, want := range cases {
		if got := s.ServiceName(in[0], in[1]); got != want {
			t.Errorf("ServiceName(%s, %s) = %s, want %s", in[0], in[1], got, want)
		}
	}
}

func TestServicesAreUsedCombinationsInCatalogOrder(t *testing.T) {
	c := mustCatalog(t)
	s := Default()
	if got := len(s.Services(c)); got != 4 {
		t.Fatalf("defaults: %d services, want 4 (one per platform)", got)
	}
	s.Sites["site2"] = Site{}
	s.SubscriptionProfiles["iosxe-cpu"] = SubscriptionProfile{Platform: "iosxe", Subscriptions: []string{"xe_cpu_stats"}}
	s.Targets = []Target{
		{Name: "sw2", Address: "10.0.0.2", Port: 57400, Platform: "iosxe", Profile: "iosxe-cpu", Credentials: "FW", Site: "site2"},
		{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"},
		{Name: "fw1", Address: "10.0.0.3", Port: 9339, Platform: "panos", Profile: "panos-default", Credentials: "FW"},
	}
	var names []string
	for _, sv := range s.Services(c) {
		names = append(names, sv.Name)
	}
	want := []string{"gnmi-iosxe-cpu--fw", "gnmi-iosxe", "gnmi-nxos", "gnmi-wlc", "gnmi-panos"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("services %v, want %v", names, want)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		field  string
		mutate func(*Settings)
	}{
		{"site", func(s *Settings) { s.Site = "Site 1" }},
		{"credential-sets.FW", func(s *Settings) { s.CredentialSets["FW"] = "fw-lower" }},
		{"subscription-profiles.iosxe-default.subscriptions[0]", func(s *Settings) {
			p := s.SubscriptionProfiles["iosxe-default"]
			p.Subscriptions = append([]string{"panos_if_stats"}, p.Subscriptions[1:]...)
			s.SubscriptionProfiles["iosxe-default"] = p
		}},
		{"subscription-profiles.nxos-default.subscriptions", func(s *Settings) {
			p := s.SubscriptionProfiles["nxos-default"]
			p.Subscriptions = nil
			s.SubscriptionProfiles["nxos-default"] = p
		}},
		{"subscription-profiles.Bad Name", func(s *Settings) {
			s.SubscriptionProfiles["Bad Name"] = SubscriptionProfile{Platform: "iosxe", Subscriptions: []string{"xe_cpu_stats"}}
		}},
		{"subscription-profiles.cpu.platform", func(s *Settings) {
			s.SubscriptionProfiles["cpu"] = SubscriptionProfile{Platform: "cisco", Subscriptions: []string{"xe_cpu_stats"}}
		}},
		{"platform-defaults.iosxe.credentials", func(s *Settings) {
			d := s.PlatformDefaults["iosxe"]
			d.Credentials = "NOPE"
			s.PlatformDefaults["iosxe"] = d
		}},
		{"platform-defaults.nxos.profile", func(s *Settings) {
			s.PlatformDefaults["nxos"] = PlatformDefault{Profile: "iosxe-default", Credentials: "SWITCH"}
		}},
		{"targets[0].port", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 70000, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"}}
		}},
		{"targets[0].profile", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "gone", Credentials: "SWITCH"}}
		}},
		{"targets[0].profile", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "panos-default", Credentials: "SWITCH"}}
		}},
		{"targets[0].credentials", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "NOPE"}}
		}},
		{"targets[0].site", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH", Site: "nowhere"}}
		}},
		{"targets[0].name", func(s *Settings) {
			s.Targets = []Target{{Name: "SW1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"}}
		}},
		{"targets[1].name", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"},
				{Name: "sw1", Address: "10.0.0.2", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"}}
		}},
		{"target-source.netbox.url", func(s *Settings) {
			s.TargetSource.NetBox = NetBox{URL: "netbox.example.com", Enabled: true}
		}},
		{"otel.hec-endpoint", func(s *Settings) { s.Otel.HECEndpoint = "ftp://hec" }},
		{"otel.indexes.syslog", func(s *Settings) { s.Otel.Indexes.Syslog = "Cisco Syslog" }},
		{"otel.pan-timezone", func(s *Settings) { s.Otel.PANTimezone = "Mars/Olympus" }},
	}
	c := mustCatalog(t)
	for _, tc := range cases {
		s := Default()
		tc.mutate(&s)
		err := s.Validate(c)
		if err == nil {
			t.Errorf("%s: accepted", tc.field)
			continue
		}
		if !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: error does not name the field: %v", tc.field, err)
		}
	}
}

func TestPortDefaultsFromPlatform(t *testing.T) {
	s, err := Parse([]byte("targets:\n  - {name: fw1, address: 10.0.0.9, platform: panos, profile: panos-default, credentials: FW}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Targets[0].Port != 9339 {
		t.Errorf("panos port %d, want 9339", s.Targets[0].Port)
	}
}

func TestLoadSaveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	want := Default()
	want.Sites = map[string]Site{"site2": {Description: "Site two"}}
	want.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH", Site: "site2"}}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip changed the settings:\n got %+v\nwant %+v", got, want)
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	if err := writeFile(path, "site: default\nsite-name: x\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("unknown field accepted")
	}
}

func writeFile(path, text string) error {
	return os.WriteFile(path, []byte(text), 0o600)
}

func TestNetBoxDefaultsSurviveParse(t *testing.T) {
	// A settings file from before skip-verify and filter existed keeps their defaults.
	s, err := Parse([]byte("target-source:\n  netbox:\n    enabled: true\n    url: https://netbox.example.com\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n := s.TargetSource.NetBox; !n.SkipVerify || n.Filter != DefaultNetBoxFilter || !n.Enabled {
		t.Errorf("netbox %+v, want skip-verify on and the default filter", n)
	}
	s, err = Parse([]byte("target-source:\n  netbox:\n    skip-verify: false\n    filter: tag=other\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n := s.TargetSource.NetBox; n.SkipVerify || n.Filter != "tag=other" {
		t.Errorf("explicit values lost: %+v", n)
	}
	if !Default().TargetSource.NetBox.SkipVerify {
		t.Error("Default: skip-verify off")
	}
}

func TestValidateNetBoxAssignments(t *testing.T) {
	c := mustCatalog(t)
	s := Default()
	s.NetBoxAssignments = map[string]NetBoxAssignment{
		"site1-sw01": {Profile: "iosxe-default", Credentials: "SWITCH", Site: "branch1"},
	}
	if err := s.Validate(c); err == nil || !strings.Contains(err.Error(), "netbox-assignments.site1-sw01.site") {
		t.Fatalf("unknown site: %v", err)
	}
	s.Sites = map[string]Site{"branch1": {}}
	if err := s.Validate(c); err != nil {
		t.Fatalf("valid assignment: %v", err)
	}
	s.NetBoxAssignments["site1-sw01"] = NetBoxAssignment{Profile: "nope", Credentials: "NOPE"}
	err := s.Validate(c)
	if err == nil || !strings.Contains(err.Error(), "netbox-assignments.site1-sw01.profile") || !strings.Contains(err.Error(), "netbox-assignments.site1-sw01.credentials") {
		t.Fatalf("bad profile and set: %v", err)
	}
}
