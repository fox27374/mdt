package consulsync

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"gnmic-monitor/catalog"
	"gnmic-monitor/netbox"
	"gnmic-monitor/settings"
)

// fakeConsul is the agent API subset the syncer uses. Writes are counted, so a test can see that nothing was sent.
type fakeConsul struct {
	mu       sync.Mutex
	services map[string]service
	writes   int
}

func newFake(t *testing.T, seed ...service) (*fakeConsul, *httptest.Server) {
	f := &fakeConsul{services: map[string]service{}}
	for _, s := range seed {
		f.services[s.ID] = s
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agent/services":
			json.NewEncoder(w).Encode(f.services)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/agent/service/register":
			var s service
			if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.Service, s.Name = s.Name, ""
			f.services[s.ID] = s
			f.writes++
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/agent/service/deregister/"):
			delete(f.services, strings.TrimPrefix(r.URL.Path, "/v1/agent/service/deregister/"))
			f.writes++
		default:
			io.Copy(io.Discard, r.Body)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

// settingsWith returns the default settings with the given targets.
func settingsWith(targets ...settings.Target) settings.Settings {
	s := settings.Default()
	s.Sites = map[string]settings.Site{"branch1": {}}
	s.Targets = targets
	return s
}

func syncer(srv *httptest.Server, s *settings.Settings) *Syncer {
	return New(srv.URL, func(context.Context) (settings.Settings, error) { return *s, nil }, func(bool, string) {})
}

func TestSyncRegistersTargetsWithMeta(t *testing.T) {
	f, srv := newFake(t)
	s := settingsWith(
		settings.Target{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH", Site: "branch1"},
		settings.Target{Name: "fw1", Address: "10.0.0.2", Port: 9339, Platform: "panos", Profile: "panos-default", Credentials: "FW"},
	)
	y := syncer(srv, &s)
	ok, d := y.Sync(context.Background())
	if !ok || d != "2 registered, 0 errors" {
		t.Fatalf("sync: ok=%v detail=%q", ok, d)
	}
	want := map[string]service{
		"sw1": {ID: "sw1", Service: "gnmi-iosxe", Address: "10.0.0.1", Port: 57400, Meta: map[string]string{"managed-by": "mdt", "site": "branch1"}},
		"fw1": {ID: "fw1", Service: "gnmi-panos", Address: "10.0.0.2", Port: 9339, Meta: map[string]string{"managed-by": "mdt"}},
	}
	if !reflect.DeepEqual(f.services, want) {
		t.Errorf("consul services:\n got %+v\nwant %+v", f.services, want)
	}
}

func TestSyncSkipsIdenticalAndRetags(t *testing.T) {
	f, srv := newFake(t)
	s := settingsWith(settings.Target{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"})
	y := syncer(srv, &s)
	y.Sync(context.Background())
	f.writes = 0
	if ok, d := y.Sync(context.Background()); !ok || d != "1 registered, 0 errors" || f.writes != 0 {
		t.Fatalf("second sync: %v %q, writes %d; want no writes", ok, d, f.writes)
	}
	// Retag to a credential set that is in use: a new name, one write.
	s.Targets[0].Credentials = "FW"
	s.Targets[0].Profile = "iosxe-default"
	if ok, _ := y.Sync(context.Background()); !ok || f.writes != 1 {
		t.Fatalf("retag: ok=%v writes=%d", ok, f.writes)
	}
	if f.services["sw1"].Service != "gnmi-iosxe-default--fw" {
		t.Errorf("retagged service name %q", f.services["sw1"].Service)
	}
}

func TestSyncDeregistersOnlyManagedServices(t *testing.T) {
	unmanaged := service{ID: "legacy1", Service: "gnmi-iosxe", Address: "10.1.1.1", Port: 57400}
	f, srv := newFake(t, unmanaged, service{ID: "old1", Service: "gnmi-iosxe", Address: "10.1.1.2", Port: 57400,
		Meta: map[string]string{"managed-by": "mdt"}})
	s := settingsWith()
	y := syncer(srv, &s)
	if ok, d := y.Sync(context.Background()); !ok || d != "0 registered, 0 errors" {
		t.Fatalf("sync: %v %q", ok, d)
	}
	if _, ok := f.services["old1"]; ok {
		t.Error("managed service no longer in the settings is still registered")
	}
	if _, ok := f.services["legacy1"]; !ok {
		t.Error("service without managed-by was deregistered")
	}
}

func TestSyncDoesNotOverwriteUnmanagedID(t *testing.T) {
	f, srv := newFake(t, service{ID: "sw1", Service: "gnmi-iosxe", Address: "10.1.1.1", Port: 57400})
	s := settingsWith(settings.Target{Name: "sw1", Address: "10.0.0.1", Port: 57400, Platform: "iosxe", Profile: "iosxe-default", Credentials: "SWITCH"})
	y := syncer(srv, &s)
	ok, d := y.Sync(context.Background())
	if ok || !strings.Contains(d, "sw1: id is used by a service not managed by mdt") {
		t.Errorf("conflict: ok=%v detail %q", ok, d)
	}
	if f.services["sw1"].Address != "10.1.1.1" {
		t.Error("unmanaged registration was overwritten")
	}
}

func TestSyncReportsConsulDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no leader", http.StatusInternalServerError)
	}))
	defer srv.Close()
	s := settingsWith()
	y := syncer(srv, &s)
	ok, d := y.Sync(context.Background())
	if ok || !strings.HasPrefix(d, "consul:") {
		t.Errorf("consul down: ok=%v detail %q", ok, d)
	}
}

func TestSettingsErrorIsReported(t *testing.T) {
	y := New("http://127.0.0.1:1", func(context.Context) (settings.Settings, error) {
		return settings.Settings{}, errors.New("not initialized")
	}, func(bool, string) {})
	if ok, d := y.Sync(context.Background()); ok || d != "settings: not initialized" {
		t.Errorf("got %v %q", ok, d)
	}
}

// The NetBox targets go through netbox.Effective, as the monitor feeds them: registered with the NetBox site and the
// platform default while NetBox is on, deregistered when it is off.
func TestSyncRegistersNetBoxTargetsOnlyWhileOn(t *testing.T) {
	c, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f, srv := newFake(t)
	s := settingsWith()
	s.TargetSource.NetBox.Enabled = true
	r := netbox.Result{Targets: []netbox.Device{{Name: "site1-sw01", Address: "192.0.2.10", Platform: "iosxe", Site: "site1"}}}
	eff, _ := netbox.Effective(s, r, c)
	if ok, d := syncer(srv, &eff).Sync(context.Background()); !ok || d != "1 registered, 0 errors" {
		t.Fatalf("sync on: ok=%v detail=%q", ok, d)
	}
	want := service{ID: "site1-sw01", Service: "gnmi-iosxe", Address: "192.0.2.10", Port: 57400,
		Meta: map[string]string{"managed-by": "mdt", "site": "site1"}}
	if !reflect.DeepEqual(f.services["site1-sw01"], want) {
		t.Errorf("registration:\n got %+v\nwant %+v", f.services["site1-sw01"], want)
	}

	s.TargetSource.NetBox.Enabled = false
	eff, _ = netbox.Effective(s, r, c)
	if ok, d := syncer(srv, &eff).Sync(context.Background()); !ok || d != "0 registered, 0 errors" {
		t.Fatalf("sync off: ok=%v detail=%q", ok, d)
	}
	if _, ok := f.services["site1-sw01"]; ok {
		t.Error("NetBox off: the NetBox registration stayed")
	}
}
