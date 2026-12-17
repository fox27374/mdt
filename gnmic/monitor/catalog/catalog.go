// Package catalog is the built-in part of the mdt manager: the gnmic subscriptions, processors, telemetry profiles and
// the otel config that settings are rendered from. The data files are copies of gnmic/config (mdt.yaml,
// consul-groups.yaml, otel.yaml, output.yaml) plus meta.yaml; catalog_test fails when a copy drifts.
package catalog

import (
	"embed"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed data
var files embed.FS

// Subscription is one gnmic subscription from mdt.yaml with its catalog metadata.
type Subscription struct {
	Name        string
	Title       string        // human-friendly name the GUI shows
	Interval    time.Duration // sample-interval of the definition
	Description string
	Dashboards  []string // Splunk views that query its metrics directly
	Default     bool     // on in a new installation
	Text        string   // definition as written in mdt.yaml, its comments included
}

// Profile is a telemetry profile: one consul service (gnmi-<name>) with a port, extra target fields, a default
// credential set and the subscriptions it may use.
type Profile struct {
	Name          string
	Port          int
	Extra         map[string]any
	Credentials   string   // default credential set name
	Subscriptions []string // in consul-groups.yaml order
}

// Catalog is everything the renderer reads from the embedded files.
type Catalog struct {
	Subscriptions []Subscription // mdt.yaml order
	Profiles      []Profile      // consul-groups.yaml order
	Head          string         // mdt.yaml up to the loader: global and clustering settings, Targets banner
	Tail          string         // mdt.yaml from the processors banner on: processors and outputs
	Otel          string         // otel.yaml
	Output        string         // output.yaml
}

// Subscription returns the subscription with this name.
func (c *Catalog) Subscription(name string) (Subscription, bool) {
	for _, s := range c.Subscriptions {
		if s.Name == name {
			return s, true
		}
	}
	return Subscription{}, false
}

// Profile returns the profile with this name.
func (c *Catalog) Profile(name string) (Profile, bool) {
	for _, p := range c.Profiles {
		if p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

var subHeader = regexp.MustCompile(`^  ([a-z][a-z0-9_]*):$`)

// Load parses the embedded files.
func Load() (*Catalog, error) {
	read := func(name string) (string, error) {
		b, err := files.ReadFile("data/" + name)
		return string(b), err
	}
	mdt, err := read("mdt.yaml")
	if err != nil {
		return nil, err
	}
	head := strings.Index(mdt, "# NetBox target source")
	subs := strings.Index(mdt, "\nsubscriptions:\n")
	// nx_arp_info sits below the Processors banner in mdt.yaml, so the subscriptions run up to the processors key.
	procs := strings.Index(mdt, "\nprocessors:\n") + 1
	if head < 0 || subs < 0 || procs <= subs {
		return nil, fmt.Errorf("mdt.yaml: want the Targets, subscriptions and processors sections in this order")
	}
	c := &Catalog{Head: mdt[:head], Tail: mdt[procs:]}
	section := mdt[subs+len("\nsubscriptions:\n") : procs]

	var defs map[string]struct {
		Interval string `yaml:"sample-interval"`
	}
	if err := yaml.Unmarshal([]byte(section), &defs); err != nil {
		return nil, fmt.Errorf("mdt.yaml subscriptions: %w", err)
	}
	var meta map[string]struct {
		Title       string   `yaml:"title"`
		Description string   `yaml:"description"`
		Dashboards  []string `yaml:"dashboards"`
		Default     bool     `yaml:"default"`
	}
	metaText, err := read("meta.yaml")
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal([]byte(metaText), &meta); err != nil {
		return nil, fmt.Errorf("meta.yaml: %w", err)
	}
	names, texts := splitSubscriptions(section)
	for i, name := range names {
		iv, err := time.ParseDuration(defs[name].Interval)
		if err != nil {
			return nil, fmt.Errorf("mdt.yaml %s: sample-interval: %w", name, err)
		}
		m := meta[name]
		c.Subscriptions = append(c.Subscriptions, Subscription{
			Name: name, Title: m.Title, Interval: iv, Description: m.Description, Dashboards: m.Dashboards, Default: m.Default, Text: texts[i],
		})
	}

	groups, err := read("consul-groups.yaml")
	if err != nil {
		return nil, err
	}
	// The file is JSON with # comment lines, which yaml.v3 reads too; the Node keeps the profile order.
	var doc struct {
		Profiles yaml.Node `yaml:"profiles"`
	}
	if err := yaml.Unmarshal([]byte(groups), &doc); err != nil {
		return nil, fmt.Errorf("consul-groups.yaml: %w", err)
	}
	for i := 0; i+1 < len(doc.Profiles.Content); i += 2 {
		var p struct {
			Port          int            `yaml:"port"`
			Subscriptions []string       `yaml:"subscriptions"`
			Extra         map[string]any `yaml:"extra"`
			Credentials   string         `yaml:"credentials"`
		}
		if err := doc.Profiles.Content[i+1].Decode(&p); err != nil {
			return nil, fmt.Errorf("consul-groups.yaml profile %s: %w", doc.Profiles.Content[i].Value, err)
		}
		c.Profiles = append(c.Profiles, Profile{
			Name: doc.Profiles.Content[i].Value, Port: p.Port, Extra: p.Extra, Credentials: p.Credentials, Subscriptions: p.Subscriptions,
		})
	}
	if c.Otel, err = read("otel.yaml"); err != nil {
		return nil, err
	}
	if c.Output, err = read("output.yaml"); err != nil {
		return nil, err
	}
	return c, nil
}

// splitSubscriptions cuts the subscriptions section into one text per subscription. Comment lines directly above
// a subscription (indent 2) belong to it; blank lines between them are kept with them. Section banners (column 0) are dropped.
func splitSubscriptions(section string) (names, texts []string) {
	var cur, pending []string
	flush := func() {
		if len(names) > 0 {
			texts = append(texts, strings.TrimRight(strings.Join(cur, "\n"), "\n"))
		}
	}
	for _, line := range strings.Split(section, "\n") {
		switch {
		case subHeader.MatchString(line):
			flush()
			names = append(names, subHeader.FindStringSubmatch(line)[1])
			for len(pending) > 0 && pending[len(pending)-1] == "" {
				pending = pending[:len(pending)-1]
			}
			cur = append(pending, line)
			pending = nil
		case strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "  #"), line == "" && len(pending) > 0:
			pending = append(pending, line)
		default:
			cur = append(cur, pending...)
			pending = nil
			cur = append(cur, line)
		}
	}
	flush()
	return names, texts
}
