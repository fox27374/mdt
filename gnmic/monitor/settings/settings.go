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
	"strings"
	"time"
	_ "time/tzdata" // the PAN-OS timezone is checked on hosts without zoneinfo too

	"gnmic-monitor/catalog"

	"gopkg.in/yaml.v3"
)

// Settings is the whole settings file.
type Settings struct {
	Site                 string                         `yaml:"site"`            // default site of a target without one
	CredentialSets       map[string]string              `yaml:"credential-sets"` // name -> env prefix: SWITCH means ${SWITCH_USERNAME}/${SWITCH_PASSWORD}
	PlatformDefaults     map[string]PlatformDefault     `yaml:"platform-defaults"`
	SubscriptionProfiles map[string]SubscriptionProfile `yaml:"subscription-profiles"`
	Sites                map[string]Site                `yaml:"sites"`
	Targets              []Target                       `yaml:"targets"`
	TargetSource         TargetSource                   `yaml:"target-source"`
	NetBoxAssignments    map[string]NetBoxAssignment    `yaml:"netbox-assignments,omitempty"` // NetBox device name -> choice
	Otel                 Otel                           `yaml:"otel"`
	// Profiles is the shape before the target model (2.8 and older): converted by Parse, never written.
	Profiles map[string]Profile `yaml:"profiles,omitempty"`
}

// SubscriptionProfile is a named subset of one platform's catalog subscriptions.
type SubscriptionProfile struct {
	Platform      string   `yaml:"platform"`      // a catalog platform (profile) name
	Subscriptions []string `yaml:"subscriptions"` // of that platform in the catalog
}

// PlatformDefault is the subscription profile and credential set a new target of the platform gets.
type PlatformDefault struct {
	Profile     string `yaml:"profile"`     // a key of SubscriptionProfiles
	Credentials string `yaml:"credentials"` // a key of CredentialSets
}

// Site is a place a target belongs to: its telemetry_site.
type Site struct {
	Description string `yaml:"description,omitempty"`
}

// Profile is the shape before the target model: subscriptions and credential set per platform.
type Profile struct {
	Subscriptions []string `yaml:"subscriptions"`
	Credentials   string   `yaml:"credentials"`
}

// Target is a device to monitor. Platform is a catalog platform, Profile a subscription profile of that platform,
// Credentials a credential set and Site a key of Sites (empty: the site of the hostname). Port 0 is the platform's port.
type Target struct {
	Name        string `yaml:"name"`
	Address     string `yaml:"address"`
	Port        int    `yaml:"port"`
	Platform    string `yaml:"platform"`
	Profile     string `yaml:"profile"`
	Credentials string `yaml:"credentials"`
	Site        string `yaml:"site,omitempty"`
}

// NetBoxAssignment is the Targets page choice for a NetBox device: its profile, credential set and site (empty: no site).
// Without one, the platform default applies and the site is the device's telemetry_site.
type NetBoxAssignment struct {
	Profile     string `yaml:"profile"`
	Credentials string `yaml:"credentials"`
	Site        string `yaml:"site,omitempty"`
}

// TargetSource says where devices come from besides the manual targets.
type TargetSource struct {
	NetBox NetBox `yaml:"netbox"`
}

// DefaultNetBoxFilter selects the devices the monitoring tag marks and that are active.
const DefaultNetBoxFilter = "tag=monitoring&status=active"

// NetBox is the device source in NetBox. The API token is not here: it is in the mdt-netbox Secret.
type NetBox struct {
	URL     string `yaml:"url"`
	Enabled bool   `yaml:"enabled"`
	// SkipVerify turns the certificate check off. On by default: NetBox often has an internal certificate
	// that does not match NETBOX_URL. Turn it off once the certificate matches the host.
	SkipVerify bool   `yaml:"skip-verify"`
	Filter     string `yaml:"filter"` // query of GET /api/dcim/devices/ without limit
}

// defaultTargetSource is the target source of a new settings file. Parse starts from it, so a file from before a
// field existed keeps the field's default.
func defaultTargetSource() TargetSource {
	return TargetSource{NetBox: NetBox{SkipVerify: true, Filter: DefaultNetBoxFilter}}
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
	profName  = regexp.MustCompile(`^[a-z0-9_-]+$`)
	hostName  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// Default is the configuration as deployed today: every catalog subscription marked default, both credential sets,
// the three indexes, otel on with syslog and dial-out, Europe/Vienna. Each platform gets its <platform>-default
// subscription profile and is its own default credential set; there are no targets.
func Default() Settings {
	c, err := catalog.Load()
	if err != nil {
		panic("catalog: " + err.Error()) // embedded data; catalog_test covers it
	}
	s := Settings{
		Site:                 "default",
		CredentialSets:       map[string]string{"SWITCH": "SWITCH", "FW": "FW"},
		PlatformDefaults:     map[string]PlatformDefault{},
		SubscriptionProfiles: map[string]SubscriptionProfile{},
		Sites:                map[string]Site{},
		TargetSource:         defaultTargetSource(),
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
		name := p.Name + "-default"
		s.SubscriptionProfiles[name] = SubscriptionProfile{Platform: p.Name, Subscriptions: subs}
		s.PlatformDefaults[p.Name] = PlatformDefault{Profile: name, Credentials: p.Credentials}
	}
	return s
}

// ServiceName is the consul service of a subscription profile with a credential set. The default profile of a
// platform with the platform's default credential set keeps the name gnmi-<platform> (the targets.hcl registrations
// use it); every other combination is gnmi-<profile>--<credentials, lower case>.
func (s Settings) ServiceName(profile, credentials string) string {
	platform := s.SubscriptionProfiles[profile].Platform
	if profile == platform+"-default" && s.PlatformDefaults[platform].Credentials == credentials {
		return "gnmi-" + platform
	}
	return "gnmi-" + profile + "--" + strings.ToLower(credentials)
}

// Service is one consul loader service: a subscription profile with a credential set, used by a target or by a
// platform default.
type Service struct {
	Name, Profile, Credentials string
}

// Services returns the services the settings need, in catalog platform order, then by profile and credential set.
func (s Settings) Services(c *catalog.Catalog) []Service {
	seen := map[Service]bool{}
	var out []Service
	add := func(profile, credentials string) {
		sv := Service{Name: s.ServiceName(profile, credentials), Profile: profile, Credentials: credentials}
		if !seen[sv] {
			seen[sv] = true
			out = append(out, sv)
		}
	}
	for _, d := range s.PlatformDefaults {
		add(d.Profile, d.Credentials)
	}
	for _, t := range s.Targets {
		add(t.Profile, t.Credentials)
	}
	order := func(profile string) int {
		platform := s.SubscriptionProfiles[profile].Platform
		for i, p := range c.Profiles {
			if p.Name == platform {
				return i
			}
		}
		return len(c.Profiles)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if oa, ob := order(a.Profile), order(b.Profile); oa != ob {
			return oa < ob
		}
		if a.Profile != b.Profile {
			return a.Profile < b.Profile
		}
		return a.Credentials < b.Credentials
	})
	return out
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
	for _, name := range sortedKeys(s.Sites) {
		if !siteRe.MatchString(name) {
			bad("sites.%s: name must be lower case letters, digits and dashes", name)
		}
	}
	if len(s.SubscriptionProfiles) == 0 {
		bad("subscription-profiles: at least one subscription profile is required")
	}
	for _, name := range sortedKeys(s.SubscriptionProfiles) {
		p := s.SubscriptionProfiles[name]
		field := "subscription-profiles." + name
		if !profName.MatchString(name) {
			bad("%s: name must be lower case letters, digits, _ or -", field)
		}
		cp, ok := c.Profile(p.Platform)
		if !ok {
			bad("%s.platform: %q is not a platform in the catalog", field, p.Platform)
			continue
		}
		if len(p.Subscriptions) == 0 {
			bad("%s.subscriptions: at least one subscription is required", field)
		}
		seen := map[string]bool{}
		for i, sub := range p.Subscriptions {
			subField := fmt.Sprintf("%s.subscriptions[%d]", field, i)
			if seen[sub] {
				bad("%s: %q is listed twice", subField, sub)
			}
			seen[sub] = true
			if !slices.Contains(cp.Subscriptions, sub) {
				bad("%s: %q is not a subscription of platform %s", subField, sub, p.Platform)
			}
		}
	}
	for _, platform := range sortedKeys(s.PlatformDefaults) {
		d := s.PlatformDefaults[platform]
		field := "platform-defaults." + platform
		if _, ok := c.Profile(platform); !ok {
			bad("%s: %q is not a platform in the catalog", field, platform)
		}
		sp, ok := s.SubscriptionProfiles[d.Profile]
		switch {
		case !ok:
			bad("%s.profile: %q is not a subscription profile", field, d.Profile)
		case sp.Platform != platform:
			bad("%s.profile: %q is a profile of platform %s, not %s", field, d.Profile, sp.Platform, platform)
		}
		if _, ok := s.CredentialSets[d.Credentials]; !ok {
			bad("%s.credentials: %q is not a credential set", field, d.Credentials)
		}
	}
	names := map[string]bool{}
	for i, t := range s.Targets {
		field := fmt.Sprintf("targets[%d]", i)
		switch {
		case t.Name == "":
			bad("%s.name: required", field)
		case !hostName.MatchString(t.Name):
			bad("%s.name: %q must be lower case letters, digits, dots, _ or - (a hostname)", field, t.Name)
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
		if _, ok := c.Profile(t.Platform); !ok {
			bad("%s.platform: %q is not a platform in the catalog", field, t.Platform)
		}
		sp, ok := s.SubscriptionProfiles[t.Profile]
		switch {
		case !ok:
			bad("%s.profile: %q is not a subscription profile", field, t.Profile)
		case ok && sp.Platform != t.Platform:
			bad("%s.profile: %q is a profile of platform %s, not %s", field, t.Profile, sp.Platform, t.Platform)
		}
		if _, ok := s.CredentialSets[t.Credentials]; !ok {
			bad("%s.credentials: %q is not a credential set", field, t.Credentials)
		}
		if t.Site != "" {
			if _, ok := s.Sites[t.Site]; !ok {
				bad("%s.site: %q is not a site", field, t.Site)
			}
		}
	}
	for _, name := range sortedKeys(s.NetBoxAssignments) {
		a := s.NetBoxAssignments[name]
		field := "netbox-assignments." + name
		if !hostName.MatchString(name) {
			bad("%s: name must be a lower case host name", field)
		}
		if _, ok := s.SubscriptionProfiles[a.Profile]; !ok {
			bad("%s.profile: %q is not a subscription profile", field, a.Profile)
		}
		if _, ok := s.CredentialSets[a.Credentials]; !ok {
			bad("%s.credentials: %q is not a credential set", field, a.Credentials)
		}
		if _, ok := s.Sites[a.Site]; a.Site != "" && !ok {
			bad("%s.site: %q is not a site", field, a.Site)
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

// Parse reads settings from YAML or JSON (JSON is YAML). Unknown fields are an error. The shape before the target
// model is converted: each platform's subscriptions become its <platform>-default profile, and its credential set
// the platform default. A target without a port gets the platform's port.
func Parse(b []byte) (Settings, error) {
	s := Settings{TargetSource: defaultTargetSource()}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return s, err
	}
	if s.Profiles != nil {
		if len(s.SubscriptionProfiles) > 0 || len(s.PlatformDefaults) > 0 {
			return s, errors.New("profiles: the old shape cannot be mixed with subscription-profiles or platform-defaults")
		}
		s = convert(s)
	}
	c, err := catalog.Load()
	if err != nil {
		return s, err
	}
	for i := range s.Targets {
		if p, ok := c.Profile(s.Targets[i].Platform); ok && s.Targets[i].Port == 0 {
			s.Targets[i].Port = p.Port
		}
	}
	return s, nil
}

// convert turns the shape before the target model into the current one. A target's profile names its platform then.
func convert(s Settings) Settings {
	s.SubscriptionProfiles = map[string]SubscriptionProfile{}
	s.PlatformDefaults = map[string]PlatformDefault{}
	for platform, p := range s.Profiles {
		name := platform + "-default"
		s.SubscriptionProfiles[name] = SubscriptionProfile{Platform: platform, Subscriptions: p.Subscriptions}
		s.PlatformDefaults[platform] = PlatformDefault{Profile: name, Credentials: p.Credentials}
	}
	for i := range s.Targets {
		platform := s.Targets[i].Profile
		s.Targets[i].Platform = platform
		s.Targets[i].Profile = platform + "-default"
		s.Targets[i].Credentials = s.Profiles[platform].Credentials
	}
	s.Profiles = nil
	return s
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
