// Package settings is the mdt manager's settings file: which subscriptions each profile runs, the credential sets,
// the targets, the target source and the Splunk side. It holds no secret values: credential sets name env prefixes.
package settings

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"time"
	_ "time/tzdata" // the PAN-OS timezone is checked on hosts without zoneinfo too

	"gnmic-monitor/catalog"

	"gopkg.in/yaml.v3"
)

// Settings is the whole settings file.
type Settings struct {
	Site           string             `yaml:"site"`            // default site of a target without one
	CredentialSets map[string]string  `yaml:"credential-sets"` // name -> env prefix: SWITCH means ${SWITCH_USERNAME}/${SWITCH_PASSWORD}
	Profiles       map[string]Profile `yaml:"profiles"`        // by catalog profile name
	Targets        []Target           `yaml:"targets"`         // manual targets (used from phase 4)
	TargetSource   TargetSource       `yaml:"target-source"`
	Otel           Otel               `yaml:"otel"`
}

// Profile is what a profile runs: its enabled subscriptions (a subset of the catalog's) and its credential set.
type Profile struct {
	Subscriptions []string `yaml:"subscriptions"`
	Credentials   string   `yaml:"credentials"` // a key of CredentialSets
}

// Target is a device to monitor with a profile. Site overrides the site of the name (used from phase 4).
type Target struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"`
	Port    int    `yaml:"port"`
	Profile string `yaml:"profile"`
	Site    string `yaml:"site,omitempty"`
}

// TargetSource says where devices come from besides the manual targets (types only for now).
type TargetSource struct {
	NetBox NetBox `yaml:"netbox"`
}

// NetBox is the device source in NetBox.
type NetBox struct {
	URL     string `yaml:"url"`
	Enabled bool   `yaml:"enabled"`
}

// Otel is the Splunk side of the bundled collector and the add-on.
type Otel struct {
	Enabled     bool    `yaml:"enabled"`
	HECEndpoint string  `yaml:"hec-endpoint,omitempty"` // empty: SPLUNK_HEC_ENDPOINT from the environment
	SkipVerify  bool    `yaml:"skip-verify"`
	Indexes     Indexes `yaml:"indexes"`
	Syslog      bool    `yaml:"syslog"`   // switch syslog receiver and its Splunk path
	DialOut     bool    `yaml:"dial-out"` // gRPC dial-out receiver and its metrics path
	PANTimezone string  `yaml:"pan-timezone"`
}

// Indexes are the Splunk indexes of the three paths.
type Indexes struct {
	Metrics string `yaml:"metrics"`
	Syslog  string `yaml:"syslog"`
	PAN     string `yaml:"pan"`
}

var (
	siteRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	setName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	envPrefix = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	index     = regexp.MustCompile(`^[a-z0-9_]+$`)
)

// Default is the configuration as deployed today: every catalog subscription marked default, both credential sets,
// the three indexes, otel on with syslog and dial-out, Europe/Vienna.
func Default() Settings {
	c, err := catalog.Load()
	if err != nil {
		panic("catalog: " + err.Error()) // embedded data; catalog_test covers it
	}
	s := Settings{
		Site:           "default",
		CredentialSets: map[string]string{"SWITCH": "SWITCH", "FW": "FW"},
		Profiles:       map[string]Profile{},
		Otel: Otel{
			Enabled: true, Syslog: true, DialOut: true, PANTimezone: "Europe/Vienna",
			Indexes: Indexes{Metrics: "cisco_metrics", Syslog: "cisco_syslog", PAN: "pan_logs"},
		},
	}
	for _, p := range c.Profiles {
		var subs []string
		for _, n := range p.Subscriptions {
			if sub, _ := c.Subscription(n); sub.Default {
				subs = append(subs, n)
			}
		}
		s.Profiles[p.Name] = Profile{Subscriptions: subs, Credentials: p.Credentials}
	}
	return s
}

// Validate checks the settings against the catalog. Every error names the field.
func (s Settings) Validate(c *catalog.Catalog) error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !siteRe.MatchString(s.Site) {
		bad("site: %q must be lower case letters, digits and dashes", s.Site)
	}
	for _, name := range sortedKeys(s.CredentialSets) {
		if !setName.MatchString(name) {
			bad("credential-sets.%s: name must start with a letter, then letters, digits, _ or -", name)
		}
		if !envPrefix.MatchString(s.CredentialSets[name]) {
			bad("credential-sets.%s: %q must be an env prefix (upper case letters, digits, _)", name, s.CredentialSets[name])
		}
	}
	if len(s.Profiles) == 0 {
		bad("profiles: at least one profile is required")
	}
	for _, name := range sortedKeys(s.Profiles) {
		p := s.Profiles[name]
		cp, ok := c.Profile(name)
		if !ok {
			bad("profiles.%s: not a profile in the catalog", name)
			continue
		}
		if _, ok := s.CredentialSets[p.Credentials]; !ok {
			bad("profiles.%s.credentials: %q is not a credential set", name, p.Credentials)
		}
		if len(p.Subscriptions) == 0 {
			bad("profiles.%s.subscriptions: at least one subscription is required", name)
		}
		seen := map[string]bool{}
		for i, sub := range p.Subscriptions {
			field := fmt.Sprintf("profiles.%s.subscriptions[%d]", name, i)
			if seen[sub] {
				bad("%s: %q is listed twice", field, sub)
			}
			seen[sub] = true
			if !slices.Contains(cp.Subscriptions, sub) {
				bad("%s: %q is not a subscription of the catalog profile %s", field, sub, name)
			}
		}
	}
	names := map[string]bool{}
	for i, t := range s.Targets {
		field := fmt.Sprintf("targets[%d]", i)
		switch {
		case t.Name == "":
			bad("%s.name: required", field)
		case names[t.Name]:
			bad("%s.name: %q is listed twice", field, t.Name)
		}
		names[t.Name] = true
		if t.Address == "" {
			bad("%s.address: required", field)
		}
		if t.Port < 1 || t.Port > 65535 {
			bad("%s.port: %d must be 1 to 65535", field, t.Port)
		}
		if _, ok := s.Profiles[t.Profile]; !ok {
			bad("%s.profile: %q is not a configured profile", field, t.Profile)
		}
		if t.Site != "" && !siteRe.MatchString(t.Site) {
			bad("%s.site: %q must be lower case letters, digits and dashes", field, t.Site)
		}
	}
	if s.TargetSource.NetBox.Enabled {
		if err := checkURL(s.TargetSource.NetBox.URL); err != nil {
			bad("target-source.netbox.url: %v", err)
		}
	}
	if s.Otel.HECEndpoint != "" {
		if err := checkURL(s.Otel.HECEndpoint); err != nil {
			bad("otel.hec-endpoint: %v", err)
		}
	}
	for _, ix := range []struct{ field, value string }{
		{"metrics", s.Otel.Indexes.Metrics}, {"syslog", s.Otel.Indexes.Syslog}, {"pan", s.Otel.Indexes.PAN},
	} {
		if !index.MatchString(ix.value) {
			bad("otel.indexes.%s: %q must be lower case letters, digits and _", ix.field, ix.value)
		}
	}
	if _, err := time.LoadLocation(s.Otel.PANTimezone); err != nil {
		bad("otel.pan-timezone: %q is not a time zone", s.Otel.PANTimezone)
	}
	return errors.Join(errs...)
}

// Load reads a settings file. Unknown fields are an error.
func Load(path string) (Settings, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	s, err := Parse(b)
	if err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// Parse reads settings from YAML or JSON (JSON is YAML). Unknown fields are an error.
func Parse(b []byte) (Settings, error) {
	var s Settings
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	err := dec.Decode(&s)
	return s, err
}

// Save writes the settings file. It holds no secrets, so the mode is the usual 0644.
func Save(path string, s Settings) error {
	b, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q must be an http or https URL", s)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
