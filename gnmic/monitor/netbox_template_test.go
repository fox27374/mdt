package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"text/template"
)

// renderNetBoxTemplate renders the gnmic loader template on a NetBox device list, with the gnmic template
// functions the template uses (split, toLower, fromJSON) as gnmic implements them; gnmic's fromJSON marshals (its toJSON parses).
func renderNetBoxTemplate(t *testing.T, fixture string) string {
	t.Helper()
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	var input interface{}
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatalf("fixture is not JSON: %v", err)
	}
	tmpl, err := template.New("netbox-targets.tmpl").Funcs(template.FuncMap{
		"split":    strings.Split,
		"toLower":  strings.ToLower,
		"fromJSON": func(v interface{}) string { b, _ := json.Marshal(v); return string(b) },
	}).ParseFiles("../config/netbox-targets.tmpl")
	if err != nil {
		t.Fatalf("parse template: %v", err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, input); err != nil {
		t.Fatalf("execute template: %v", err)
	}
	return out.String()
}

func TestNetBoxTemplateTargets(t *testing.T) {
	out := renderNetBoxTemplate(t, "testdata/netbox_devices.json")

	var targets map[string]map[string]interface{}
	if err := json.Unmarshal([]byte(out), &targets); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}

	// Skipped: site1-spare01 (no primary_ip4), site1-noprofile01 (no telemetry_profile).
	if len(targets) != 9 {
		t.Fatalf("expected 9 targets, got %d: %v", len(targets), targets)
	}
	for _, skipped := range []string{"site1-spare01", "site1-noprofile01"} {
		if _, ok := targets[skipped]; ok {
			t.Errorf("%s must be skipped", skipped)
		}
	}

	// Target name lowercased (Site1-FW01, C9800-CL-161). Site: the name up to its first dash, telemetry_site overrides,
	// no dash and no telemetry_site: no site tag. The address and subscription count depend on the profile.
	cases := []struct {
		name, address, site string
		subs                int
	}{
		{"site1-sw98", "192.0.2.10:57400", "site1", 10},
		{"site1-border01", "192.0.2.31:57400", "site1", 10},
		{"site1-edge01", "192.0.2.40:57400", "site1", 10},
		{"site1-nxsw01", "192.0.2.95:57400", "site1", 10},
		{"site1-ewlc01", "192.0.2.147:57400", "site1", 7},
		{"site1-fw01", "192.0.2.156:9339", "site1", 9},
		{"site2-ewlc01", "192.0.2.161:57400", "site2", 7},
		{"c9800-cl-161", "192.0.2.162:57400", "site2", 7},
		{"core01", "192.0.2.99:57400", "", 10},
	}
	for _, c := range cases {
		tgt, ok := targets[c.name]
		if !ok {
			t.Errorf("%s missing", c.name)
			continue
		}
		if tgt["name"] != c.name {
			t.Errorf("%s: name %v", c.name, tgt["name"])
		}
		if tgt["address"] != c.address {
			t.Errorf("%s: address %v, want %s", c.name, tgt["address"], c.address)
		}
		tags := tgt["event-tags"].(map[string]interface{})
		if c.site == "" {
			if len(tags) != 0 {
				t.Errorf("%s: event-tags %v, want none (no site)", c.name, tags)
			}
		} else if len(tags) != 1 || tags["site"] != c.site {
			t.Errorf("%s: event-tags %v, want only site %s", c.name, tags, c.site)
		}
		if subs := tgt["subscriptions"].([]interface{}); len(subs) != c.subs {
			t.Errorf("%s: %d subscriptions, want %d", c.name, len(subs), c.subs)
		}
	}

	// Per-profile extra fields.
	pa := targets["site1-fw01"]
	if pa["username"] != "${FW_USERNAME}" || pa["password"] != "${FW_PASSWORD}" {
		t.Errorf("panos credentials: %v / %v", pa["username"], pa["password"])
	}
	nx := targets["site1-nxsw01"]
	if _, ok := nx["tls-ca"]; ok || nx["skip-verify"] != true {
		t.Errorf("nxos tls fields: tls-ca %v / skip-verify %v, want none / true", nx["tls-ca"], nx["skip-verify"])
	}

	// Switches carry the SWITCH credential set (the profile default), as ${SWITCH_*} for gnmic to expand.
	if sw := targets["site1-sw98"]; sw["username"] != "${SWITCH_USERNAME}" || sw["password"] != "${SWITCH_PASSWORD}" {
		t.Errorf("switch credentials: %v / %v", sw["username"], sw["password"])
	}
}

func TestNetBoxTemplateNoTargetsIsInvalidJSON(t *testing.T) {
	out := renderNetBoxTemplate(t, "testdata/netbox_devices_empty.json")
	if strings.TrimSpace(out) != "netbox returned no monitoring targets" {
		t.Fatalf("expected the deliberate invalid output, got %q", out)
	}
	var v interface{}
	if err := json.Unmarshal([]byte(out), &v); err == nil {
		t.Fatalf("empty NetBox answer must not render as valid JSON")
	}
}
