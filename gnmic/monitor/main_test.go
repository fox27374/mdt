package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStatusHandler(t *testing.T) {
	// Build a store with one target and one component
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	st := NewStore(now)

	// Add a target
	st.SetConfig("gnmic-1", []TargetConfig{
		{
			Name:    "test-target",
			Address: "10.0.0.1:57400",
			Owner:   "gnmic-1",
			Subs: []SubConfig{
				{Name: "sub1", Interval: 30 * time.Second},
			},
		},
	})

	// Add a component
	st.SetComponent(Component{
		Name:   "collector gnmic-1",
		OK:     true,
		Detail: "1 target",
	})

	// Create request and response recorder
	req := httptest.NewRequest("GET", "/api/status", nil)
	rec := httptest.NewRecorder()

	// Call handler
	handler := statusHandler(st)
	handler(rec, req)

	// Check response status
	if rec.Code != http.StatusOK {
		t.Errorf("status code = %d, want 200", rec.Code)
	}

	// Check content type
	ct := rec.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("content type = %q, want %q", ct, "application/json")
	}

	// Decode JSON
	var snap Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}

	// Verify snapshot contains expected fields
	if len(snap.Targets) < 1 {
		t.Errorf("targets array length = %d, want >= 1", len(snap.Targets))
	}

	// Verify target name
	found := false
	for _, tgt := range snap.Targets {
		if tgt.Name == "test-target" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("target name %q not found in snapshot", "test-target")
	}

	// Verify components
	if len(snap.Components) < 1 {
		t.Errorf("components array length = %d, want >= 1", len(snap.Components))
	}
}

func TestEnv(t *testing.T) {
	// Test unset variable returns default
	t.Setenv("UNSET_VAR", "")
	val := env("UNSET_VAR", "default-value")
	if val != "default-value" {
		t.Errorf("env(%q, %q) = %q, want %q", "UNSET_VAR", "default-value", val, "default-value")
	}

	// Test set variable returns value
	t.Setenv("SET_VAR", "actual-value")
	val = env("SET_VAR", "default-value")
	if val != "actual-value" {
		t.Errorf("env(%q, %q) = %q, want %q", "SET_VAR", "default-value", val, "actual-value")
	}
}

func TestEmptyStore(t *testing.T) {
	// Empty store should give empty targets, components, and hosts arrays
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	st := NewStore(now)

	// Create request and response recorder
	req := httptest.NewRequest("GET", "/api/status", nil)
	rec := httptest.NewRecorder()

	// Call handler
	handler := statusHandler(st)
	handler(rec, req)

	// Check response status
	if rec.Code != http.StatusOK {
		t.Errorf("status code = %d, want 200", rec.Code)
	}

	// Decode JSON
	var snap Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}

	// Check targets is empty array, not null
	if snap.Targets == nil {
		t.Errorf("targets is nil, want empty array")
	}
	if len(snap.Targets) != 0 {
		t.Errorf("targets length = %d, want 0", len(snap.Targets))
	}

	// Check components is empty array, not null
	if snap.Components == nil {
		t.Errorf("components is nil, want empty array")
	}
	if len(snap.Components) != 0 {
		t.Errorf("components length = %d, want 0", len(snap.Components))
	}

	// Check hosts is empty array, not null
	if snap.Hosts == nil {
		t.Errorf("hosts is nil, want empty array")
	}
	if len(snap.Hosts) != 0 {
		t.Errorf("hosts length = %d, want 0", len(snap.Hosts))
	}

	// Verify JSON contains "hosts":[]
	jsonStr := rec.Body.String()
	if !strings.Contains(jsonStr, `"hosts":[]`) {
		t.Errorf("JSON does not contain \"hosts\":[], got: %s", jsonStr)
	}
}

func TestHostsInSnapshot(t *testing.T) {
	// SetHost was called and the JSON contains the host name and its level
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	st := NewStore(now)

	// Add a host
	st.SetHost(HostState{
		Name:  "test-host",
		Level: LevelWarn,
		CPU:   MetricState{Name: "cpu", Level: LevelOK, Value: 50},
	})

	// Create request and response recorder
	req := httptest.NewRequest("GET", "/api/status", nil)
	rec := httptest.NewRecorder()

	// Call handler
	handler := statusHandler(st)
	handler(rec, req)

	// Check response status
	if rec.Code != http.StatusOK {
		t.Errorf("status code = %d, want 200", rec.Code)
	}

	// Decode JSON
	var snap Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}

	// Check hosts contains the host
	if len(snap.Hosts) != 1 {
		t.Fatalf("hosts length = %d, want 1", len(snap.Hosts))
	}

	// Check host name and level
	host := snap.Hosts[0]
	if host.Name != "test-host" {
		t.Errorf("host name = %q, want test-host", host.Name)
	}
	if host.Level != LevelWarn {
		t.Errorf("host level = %v, want %v", host.Level, LevelWarn)
	}

	// Verify JSON contains the host name and level
	jsonStr := rec.Body.String()
	if !strings.Contains(jsonStr, `"name":"test-host"`) {
		t.Errorf("JSON does not contain host name, got: %s", jsonStr)
	}
	if !strings.Contains(jsonStr, `"level":"WARN"`) {
		t.Errorf("JSON does not contain correct level, got: %s", jsonStr)
	}
}

func TestDefaultHostSpecs(t *testing.T) {
	mk := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	tests := []struct {
		name           string
		env            map[string]string
		wantHosts      string
		wantContainers string
	}{
		{"nothing set (k8s)", nil, "", ""},
		{"k8s: explicit hosts without local name", map[string]string{"HOSTS": "n1=http://n1:9100"}, "n1=http://n1:9100", ""},
		{"local name", map[string]string{"LOCAL_HOST_NAME": "myhost"}, "myhost=http://host.containers.internal:9100", ""},
		{"compose container default", map[string]string{"LOCAL_HOST_NAME": "myhost", "LOCAL_CONTAINER_EXPORTER": "1"}, "myhost=http://host.containers.internal:9100", "myhost=http://host.containers.internal:9882"},
		{"explicit values win", map[string]string{"LOCAL_HOST_NAME": "myhost", "LOCAL_CONTAINER_EXPORTER": "1", "HOSTS": "x=http://x:9100", "CONTAINER_EXPORTERS": "x=http://x:9882"}, "x=http://x:9100", "x=http://x:9882"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, c := defaultHostSpecs(mk(tt.env))
			if h != tt.wantHosts || c != tt.wantContainers {
				t.Errorf("got (%q, %q), want (%q, %q)", h, c, tt.wantHosts, tt.wantContainers)
			}
		})
	}
}

func TestCollectorSpecs(t *testing.T) {
	mk := func(kv map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := kv[k]; return v, ok }
	}
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unset takes compose default", nil, "gnmic-1=http://gnmic-1:8800,gnmic-2=http://gnmic-2:8800"},
		{"explicit value", map[string]string{"COLLECTORS": "a=http://a:8800"}, "a=http://a:8800"},
		{"set empty turns gnmic checks off (k8s)", map[string]string{"COLLECTORS": ""}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := collectorSpecs(mk(tt.env)); got != tt.want {
				t.Errorf("collectorSpecs() = %q, want %q", got, tt.want)
			}
		})
	}
}
