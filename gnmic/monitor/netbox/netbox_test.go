package netbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"gnmic-monitor/catalog"
	"gnmic-monitor/settings"
)

func cat(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// devices decodes NetBox device objects the way Fetch does.
func devices(t *testing.T, js string) []apiDevice {
	t.Helper()
	var out []apiDevice
	if err := json.Unmarshal([]byte(js), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

const sampleDevices = `[
 {"name":"Site1-SW01","primary_ip4":{"address":"192.0.2.10/24"},"custom_fields":{"telemetry_profile":{"value":"iosxe","label":"IOS-XE"},"telemetry_site":null}},
 {"name":"core01","primary_ip4":{"address":"192.0.2.99/32"},"custom_fields":{"telemetry_profile":{"value":"nxos","label":"NX-OS"},"telemetry_site":"site2"}},
 {"name":"site1-spare01","primary_ip4":null,"custom_fields":{"telemetry_profile":{"value":"iosxe","label":"IOS-XE"}}},
 {"name":"site1-noprofile01","primary_ip4":{"address":"192.0.2.50/24"},"custom_fields":{"telemetry_profile":null}},
 {"name":"site1-junos01","primary_ip4":{"address":"192.0.2.51/24"},"custom_fields":{"telemetry_profile":{"value":"junos","label":"Junos"}}},
 {"name":"SITE1-SW01","primary_ip4":{"address":"192.0.2.11/24"},"custom_fields":{"telemetry_profile":{"value":"iosxe","label":"IOS-XE"}}},
 {"name":"site1-fw01","primary_ip4":{"address":"192.0.2.156/24"},"custom_fields":{"telemetry_profile":{"value":"panos","label":"PAN-OS"}}}
]`

func TestBuildRules(t *testing.T) {
	got, skipped := Build(devices(t, sampleDevices), cat(t))
	want := []Device{
		{Name: "site1-sw01", Address: "192.0.2.10", Platform: "iosxe"},
		{Name: "core01", Address: "192.0.2.99", Platform: "nxos", Site: "site2"},
		{Name: "site1-fw01", Address: "192.0.2.156", Platform: "panos"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("devices:\n got %+v\nwant %+v", got, want)
	}
	// No primary IPv4, no profile, unknown profile, and the second SITE1-SW01 (same lower case name).
	if skipped != 4 {
		t.Errorf("skipped %d, want 4", skipped)
	}
}

// netboxServer answers the device list in two pages and checks the token and the filter on each call.
func netboxServer(t *testing.T, calls *int) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if r.URL.Path != "/api/dcim/devices/" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		q := r.URL.Query()
		if q.Get("tag") != "monitoring" || q.Get("status") != "active" || q.Get("limit") != "1000" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		if q.Get("offset") == "" {
			w.Write([]byte(`{"count":3,"results":[` + page1 + `],"next":"` + srv.URL +
				`/api/dcim/devices/?tag=monitoring&status=active&limit=1000&offset=2"}`))
			return
		}
		w.Write([]byte(`{"count":3,"results":[` + page2 + `],"next":null}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const (
	page1 = `{"name":"Site1-SW01","primary_ip4":{"address":"192.0.2.10/24"},"custom_fields":{"telemetry_profile":{"value":"iosxe"},"telemetry_site":null}},
{"name":"core01","primary_ip4":{"address":"192.0.2.99/32"},"custom_fields":{"telemetry_profile":{"value":"nxos"},"telemetry_site":"site2"}}`
	page2 = `{"name":"site1-fw01","primary_ip4":{"address":"192.0.2.156/24"},"custom_fields":{"telemetry_profile":{"value":"panos"}}}`
)

func TestFetchFollowsPagesWithToken(t *testing.T) {
	var calls int
	srv := netboxServer(t, &calls)
	devs, err := Fetch(context.Background(), Client(true), srv.URL, settings.DefaultNetBoxFilter, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(devs) != 3 {
		t.Fatalf("calls %d, devices %d; want 2 pages, 3 devices", calls, len(devs))
	}
	if _, err := Fetch(context.Background(), Client(true), srv.URL, settings.DefaultNetBoxFilter, "wrong"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("wrong token: %v, want a 403 error", err)
	}
}

func TestFetchRefusesNextPageOnOtherHost(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the token was sent to %s", r.URL)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"next":"` + other.URL + `/api/dcim/devices/?offset=1","results":[]}`))
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), Client(true), srv.URL, "", "tok"); err == nil {
		t.Fatal("next page on another host followed")
	}
}

func TestResolveManualWinsAssignmentsAndDefaults(t *testing.T) {
	c := cat(t)
	s := settings.Default()
	s.TargetSource.NetBox.Enabled = true
	s.Targets = []settings.Target{{Name: "core01", Address: "10.0.0.5", Port: 57400, Platform: "nxos", Profile: "nxos-default", Credentials: "SWITCH"}}
	s.SubscriptionProfiles["iosxe-lab"] = settings.SubscriptionProfile{Platform: "iosxe", Subscriptions: []string{"xe_cpu_stats"}}
	s.NetBoxAssignments = map[string]settings.NetBoxAssignment{
		"site1-sw01":  {Profile: "iosxe-lab", Credentials: "FW", Site: ""},             // Targets page choice: wins over telemetry_site
		"site1-fw01":  {Profile: "nxos-default", Credentials: "SWITCH", Site: "site1"}, // profile of another platform
		"gone-device": {Profile: "iosxe-lab", Credentials: "FW"},                       // not in the import: ignored
	}
	r := Result{Targets: []Device{
		{Name: "site1-sw01", Address: "192.0.2.10", Platform: "iosxe", Site: "site9"},
		{Name: "core01", Address: "192.0.2.99", Platform: "nxos", Site: "site2"},
		{Name: "site1-fw01", Address: "192.0.2.156", Platform: "panos"},
	}}
	got, warns := Resolve(s, r, c)
	want := []settings.Target{
		{Name: "site1-sw01", Address: "192.0.2.10", Port: 57400, Platform: "iosxe", Profile: "iosxe-lab", Credentials: "FW"},
		{Name: "site1-fw01", Address: "192.0.2.156", Port: 9339, Platform: "panos", Profile: "panos-default", Credentials: "FW"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("targets:\n got %+v\nwant %+v", got, want)
	}
	if len(warns) != 2 || !strings.Contains(warns[0], "core01") || !strings.Contains(warns[1], "nxos-default") {
		t.Errorf("warnings %q", warns)
	}

	eff, _ := Effective(s, r, c)
	if len(eff.Targets) != 3 || eff.Targets[0].Name != "core01" || len(s.Targets) != 1 {
		t.Errorf("effective targets %+v (settings must not change)", eff.Targets)
	}
}

func TestResolveNothingWhileNetBoxOff(t *testing.T) {
	s := settings.Default()
	r := Result{Targets: []Device{{Name: "site1-sw01", Address: "192.0.2.10", Platform: "iosxe"}}}
	if got, _ := Resolve(s, r, cat(t)); got != nil {
		t.Errorf("NetBox off: %+v", got)
	}
}

// fakeStore is the manager's side of the importer: the applied settings, the token and the stored import.
type fakeStore struct {
	s      settings.Settings
	token  string
	stored Result
	saves  int
	report []string
	ok     bool
}

func (f *fakeStore) importer(t *testing.T) *Importer {
	return New(cat(t),
		func(context.Context) (settings.Settings, error) { return f.s, nil },
		func(context.Context) (string, error) { return f.token, nil },
		func(context.Context) (Result, error) { return f.stored, nil },
		func(_ context.Context, r Result) error { f.stored = r; f.saves++; return nil },
		func(ok bool, detail string) { f.ok = ok; f.report = append(f.report, detail) })
}

func TestImporterKeepsLastGoodList(t *testing.T) {
	var calls int
	srv := netboxServer(t, &calls)
	f := &fakeStore{s: settings.Default(), token: "tok"}
	f.s.TargetSource.NetBox = settings.NetBox{Enabled: true, URL: srv.URL, SkipVerify: true, Filter: settings.DefaultNetBoxFilter}
	im := f.importer(t)

	if err := im.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.stored.Targets) != 3 || f.stored.Error != "" || f.stored.FetchedAt.IsZero() || !f.ok {
		t.Fatalf("first import: %+v ok=%v", f.stored, f.ok)
	}
	if !strings.Contains(f.report[0], "3 devices, 0 skipped") {
		t.Errorf("report %q", f.report[0])
	}

	// NetBox down: the devices stay, the error is recorded and reported.
	srv.Close()
	if err := im.Sync(context.Background()); err == nil {
		t.Fatal("NetBox down: no error")
	}
	if len(f.stored.Targets) != 3 || f.stored.Error == "" || f.ok {
		t.Fatalf("after failure: %+v ok=%v", f.stored, f.ok)
	}
	if !strings.Contains(f.report[len(f.report)-1], "keeping 3 devices") {
		t.Errorf("report %q", f.report[len(f.report)-1])
	}
}

func TestImporterOffAndTokenRules(t *testing.T) {
	var calls int
	srv := netboxServer(t, &calls)
	f := &fakeStore{s: settings.Default(), token: "tok"}
	f.s.TargetSource.NetBox = settings.NetBox{Enabled: false, URL: srv.URL, Filter: settings.DefaultNetBoxFilter}
	im := f.importer(t)
	if err := im.Sync(context.Background()); err != nil || calls != 0 || f.report[0] != "off" {
		t.Fatalf("off: err %v calls %d report %q", err, calls, f.report)
	}

	f.s.TargetSource.NetBox.Enabled = true
	f.token = ""
	if err := im.Sync(context.Background()); err == nil || calls != 0 || !strings.Contains(f.stored.Error, "no NetBox token") {
		t.Fatalf("no token: err %v calls %d stored %+v", err, calls, f.stored)
	}
	f.s.TargetSource.NetBox.Enabled = false
	if err := im.Sync(context.Background()); err != nil {
		t.Fatal(errors.New("off after an error must not fail"))
	}
}
