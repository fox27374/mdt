// Package netbox imports the monitored devices from NetBox (ADR 0001, target model). The rules are those of
// gnmic/config/netbox-targets.tmpl: a device with a primary IPv4 address and a telemetry_profile (a catalog platform)
// is a target, named by its lower case name; its telemetry_site is its site, and without one it has no site (the
// hostname rule applies downstream). The NetBox site object is not used. The import is stored in the manager; Effective
// merges it with the manual targets of the settings.
package netbox

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"gnmic-monitor/catalog"
	"gnmic-monitor/settings"
)

// every is the interval of the import; a failed import is retried after retryAfter.
const (
	every      = 5 * time.Minute
	retryAfter = time.Minute
)

// Result is the last import as stored. A failed fetch keeps the devices of the last good one and sets Error.
type Result struct {
	FetchedAt time.Time `json:"fetchedAt"`       // last successful fetch
	Error     string    `json:"error,omitempty"` // the last fetch failure
	Skipped   int       `json:"skipped"`         // devices without a primary IPv4 address or a known profile
	Targets   []Device  `json:"targets"`
}

// Device is a NetBox device the import takes.
type Device struct {
	Name     string `json:"name"`           // lower case device name
	Address  string `json:"address"`        // primary IPv4 address, without the prefix length
	Platform string `json:"platform"`       // telemetry_profile: a catalog platform
	Site     string `json:"site,omitempty"` // telemetry_site
}

// apiDevice is the part of a NetBox device the import reads (GET /api/dcim/devices/).
type apiDevice struct {
	Name       string `json:"name"`
	PrimaryIP4 *struct {
		Address string `json:"address"`
	} `json:"primary_ip4"`
	CustomFields struct {
		TelemetryProfile *struct {
			Value string `json:"value"`
		} `json:"telemetry_profile"`
		TelemetrySite string `json:"telemetry_site"`
	} `json:"custom_fields"`
}

// Build turns the NetBox devices into the import. A device without a primary IPv4 address, without a telemetry_profile
// of a catalog platform, or whose name an earlier device already has, is skipped and counted.
func Build(devs []apiDevice, c *catalog.Catalog) ([]Device, int) {
	var out []Device
	seen := map[string]bool{}
	skipped := 0
	for _, d := range devs {
		name := strings.ToLower(d.Name)
		var ip, profile string
		if d.PrimaryIP4 != nil {
			ip, _, _ = strings.Cut(d.PrimaryIP4.Address, "/")
		}
		if d.CustomFields.TelemetryProfile != nil {
			profile = d.CustomFields.TelemetryProfile.Value
		}
		if _, ok := c.Profile(profile); !ok || ip == "" || name == "" || seen[name] {
			skipped++
			continue
		}
		seen[name] = true
		out = append(out, Device{Name: name, Address: ip, Platform: profile, Site: d.CustomFields.TelemetrySite})
	}
	return out, skipped
}

// Resolve returns the NetBox targets with their profile, credential set and site, and warnings. A device gets its
// Targets page assignment, else its platform default with its telemetry_site. A device whose name a manual target has is
// left out: the manual target wins. Nothing when NetBox is off in s.
func Resolve(s settings.Settings, r Result, c *catalog.Catalog) ([]settings.Target, []string) {
	if !s.TargetSource.NetBox.Enabled {
		return nil, nil
	}
	manual := map[string]bool{}
	for _, t := range s.Targets {
		manual[t.Name] = true
	}
	var out []settings.Target
	var warns []string
	for _, d := range r.Targets {
		if manual[d.Name] {
			warns = append(warns, d.Name+": also a manual target, the manual target is used")
			continue
		}
		p, ok := c.Profile(d.Platform)
		if !ok {
			warns = append(warns, d.Name+": platform "+d.Platform+" is not in the catalog")
			continue
		}
		t := settings.Target{Name: d.Name, Address: d.Address, Port: p.Port, Platform: d.Platform, Site: d.Site}
		if def, ok := s.PlatformDefaults[d.Platform]; ok {
			t.Profile, t.Credentials = def.Profile, def.Credentials
		}
		if a, ok := s.NetBoxAssignments[d.Name]; ok {
			if s.SubscriptionProfiles[a.Profile].Platform == d.Platform {
				t.Profile, t.Credentials, t.Site = a.Profile, a.Credentials, a.Site
			} else {
				warns = append(warns, fmt.Sprintf("%s: assigned profile %q is not a profile of %s, the platform default is used", d.Name, a.Profile, d.Platform))
			}
		}
		if t.Profile == "" || t.Credentials == "" {
			warns = append(warns, d.Name+": no platform default for "+d.Platform)
			continue
		}
		out = append(out, t)
	}
	return out, warns
}

// Effective returns s with the NetBox targets added to its targets, and the warnings of Resolve. consulsync
// registers the result.
func Effective(s settings.Settings, r Result, c *catalog.Catalog) (settings.Settings, []string) {
	nb, warns := Resolve(s, r, c)
	s.Targets = append(slices.Clone(s.Targets), nb...)
	return s, warns
}

// Client returns the HTTP client of the import: 30 s timeout, certificate check off when skipVerify is set.
func Client(skipVerify bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: skipVerify, MinVersion: tls.VersionTLS12} //nolint:gosec // skip-verify is the setting, on by default
	return &http.Client{Timeout: 30 * time.Second, Transport: tr}
}

// Fetch reads every page of the device list. base is the NetBox URL, filter the query of the settings and token the
// API token (sent as a Bearer token, as the gnmic template did). A next page on another host is refused, so the
// token never leaves the NetBox host.
func Fetch(ctx context.Context, client *http.Client, base, filter, token string) ([]apiDevice, error) {
	first, err := listURL(base, filter)
	if err != nil {
		return nil, err
	}
	var out []apiDevice
	for next := first; next != ""; {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		var page struct {
			Next    string      `json:"next"`
			Results []apiDevice `json:"results"`
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("NetBox answered %s", resp.Status)
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("NetBox answer: %w", err)
		}
		out = append(out, page.Results...)
		next = ""
		if page.Next != "" {
			if !sameHost(first, page.Next) {
				return nil, fmt.Errorf("NetBox next page is on another host: not followed")
			}
			next = page.Next
		}
	}
	return out, nil
}

func listURL(base, filter string) (string, error) {
	u, err := url.Parse(strings.TrimSuffix(base, "/") + "/api/dcim/devices/")
	if err != nil {
		return "", err
	}
	q, err := url.ParseQuery(filter)
	if err != nil {
		return "", fmt.Errorf("filter: %w", err)
	}
	q.Set("limit", "1000")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func sameHost(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && ua.Scheme == ub.Scheme && ua.Host == ub.Host
}

// Importer imports the devices at start, every five minutes, on Kick and on a failed run after retryAfter. Current
// (the applied settings), Token, Load and Save are the manager's; Report gets the "netbox" status component.
type Importer struct {
	Cat     *catalog.Catalog
	Current func(context.Context) (settings.Settings, error)
	Token   func(context.Context) (string, error)
	Load    func(context.Context) (Result, error)
	Save    func(context.Context, Result) error
	Report  func(ok bool, detail string)
	kick    chan struct{}
}

// New returns an importer.
func New(cat *catalog.Catalog, current func(context.Context) (settings.Settings, error),
	token func(context.Context) (string, error), load func(context.Context) (Result, error),
	save func(context.Context, Result) error, report func(bool, string)) *Importer {
	return &Importer{Cat: cat, Current: current, Token: token, Load: load, Save: save, Report: report,
		kick: make(chan struct{}, 1)}
}

// Kick asks for an import soon (after an apply, or Sync now). It never blocks.
func (im *Importer) Kick() {
	select {
	case im.kick <- struct{}{}:
	default:
	}
}

// Run imports now, then on each Kick and every five minutes (a failed import: after retryAfter), until ctx is done.
func (im *Importer) Run(ctx context.Context) {
	for {
		wait := every
		if err := im.Sync(ctx); err != nil {
			wait = retryAfter
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-im.kick:
			timer.Stop()
		}
	}
}

// Sync imports now with the applied settings. A failed fetch keeps the stored devices and records the error; the
// returned error is the fetch error. Nothing is fetched while NetBox is off.
func (im *Importer) Sync(ctx context.Context) error {
	s, err := im.Current(ctx)
	if err != nil {
		im.Report(false, "settings: "+err.Error())
		return err
	}
	if !s.TargetSource.NetBox.Enabled {
		im.Report(true, "off")
		return nil
	}
	r, err := im.Load(ctx)
	if err != nil {
		im.Report(false, "stored import: "+err.Error())
		return err
	}
	fetchErr := im.fetch(ctx, s, &r)
	if err := im.Save(ctx, r); err != nil {
		im.Report(false, "save: "+err.Error())
		return err
	}
	if fetchErr != nil {
		im.Report(false, fmt.Sprintf("%v; keeping %d devices (%s)", fetchErr, len(r.Targets), when(r.FetchedAt)))
		return fetchErr
	}
	im.Report(true, fmt.Sprintf("%d devices, %d skipped, last sync %s", len(r.Targets), r.Skipped, when(r.FetchedAt)))
	return nil
}

// fetch replaces the devices in r when the fetch works; otherwise it sets r.Error and keeps them.
func (im *Importer) fetch(ctx context.Context, s settings.Settings, r *Result) error {
	token, err := im.Token(ctx)
	if err == nil && token == "" {
		err = fmt.Errorf("no NetBox token: set it on the NetBox tab")
	}
	var devs []apiDevice
	if err == nil {
		n := s.TargetSource.NetBox
		devs, err = Fetch(ctx, Client(n.SkipVerify), n.URL, n.Filter, token)
	}
	if err != nil {
		r.Error = err.Error()
		return err
	}
	r.Targets, r.Skipped = Build(devs, im.Cat)
	r.FetchedAt = time.Now().UTC()
	r.Error = ""
	return nil
}

func when(t time.Time) string {
	if t.IsZero() {
		return "never imported"
	}
	return "last sync " + t.Local().Format("2006-01-02 15:04:05")
}
