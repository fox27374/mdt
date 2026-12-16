package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gnmic-monitor/catalog"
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
		if len(s.Profiles[p.Name].Subscriptions) != len(p.Subscriptions) {
			t.Errorf("profile %s: %d enabled, catalog has %d", p.Name, len(s.Profiles[p.Name].Subscriptions), len(p.Subscriptions))
		}
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		field  string
		mutate func(*Settings)
	}{
		{"site", func(s *Settings) { s.Site = "Site 1" }},
		{"credential-sets.FW", func(s *Settings) { s.CredentialSets["FW"] = "fw-lower" }},
		{"profiles.iosxe.credentials", func(s *Settings) {
			p := s.Profiles["iosxe"]
			p.Credentials = "NOPE"
			s.Profiles["iosxe"] = p
		}},
		{"profiles.iosxe.subscriptions[0]", func(s *Settings) {
			p := s.Profiles["iosxe"]
			p.Subscriptions = append([]string{"panos_if_stats"}, p.Subscriptions[1:]...)
			s.Profiles["iosxe"] = p
		}},
		{"profiles.nxos.subscriptions", func(s *Settings) {
			p := s.Profiles["nxos"]
			p.Subscriptions = nil
			s.Profiles["nxos"] = p
		}},
		{"profiles.cisco", func(s *Settings) { s.Profiles["cisco"] = Profile{Credentials: "SWITCH"} }},
		{"targets[0].port", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 70000, Profile: "iosxe"}}
		}},
		{"targets[0].profile", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Profile: "x"}}
		}},
		{"targets[1].name", func(s *Settings) {
			s.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Profile: "iosxe"},
				{Name: "sw1", Address: "10.0.0.2", Port: 57400, Profile: "iosxe"}}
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

func TestLoadSaveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	want := Default()
	want.Targets = []Target{{Name: "sw1", Address: "10.0.0.1", Port: 57400, Profile: "iosxe", Site: "site2"}}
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
