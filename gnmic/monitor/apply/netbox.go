package apply

import (
	"context"
	"encoding/json"
	"fmt"

	"gnmic-monitor/netbox"
)

// The NetBox import lives in the mdt-netbox-targets ConfigMap (the last import, see netbox.Result). The API token is
// write-only in the mdt-netbox Secret; gnmic-env (the setup before the manager) is the fallback. Neither change is
// pending: the manager reads them itself, so no consumer restarts.
const (
	netboxMap       = "mdt-netbox-targets"
	netboxResultKey = "result.json"
	netboxSecret    = "mdt-netbox"
	netboxTokenKey  = "NETBOX_TOKEN"
)

// NetBoxResult returns the last import: empty before the first one.
func (m *Manager) NetBoxResult(ctx context.Context) (netbox.Result, error) {
	var r netbox.Result
	data, err := m.readData(ctx, netboxMap)
	if err != nil {
		return r, err
	}
	if v := data[netboxResultKey]; v != "" {
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return r, fmt.Errorf("%s: %w", netboxMap, err)
		}
	}
	return r, nil
}

// SaveNetBoxResult stores an import.
func (m *Manager) SaveNetBoxResult(ctx context.Context, r netbox.Result) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return m.upsert(ctx, netboxMap, map[string]string{netboxResultKey: string(b)})
}

// SetNetBoxToken stores the NetBox API token.
func (m *Manager) SetNetBoxToken(ctx context.Context, token string) error {
	if err := checkValue("token", token, maxSecretLen); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := m.secretData(ctx, netboxSecret)
	if err != nil {
		return err
	}
	data[netboxTokenKey] = []byte(token)
	return m.writeSecret(ctx, netboxSecret, data)
}

// NetBoxToken returns the NetBox API token: the mdt-netbox Secret's, else gnmic-env's. Empty when neither has one.
func (m *Manager) NetBoxToken(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, secret := range []string{netboxSecret, gnmicEnvSecret} {
		data, err := m.secretData(ctx, secret)
		if err != nil {
			return "", err
		}
		if v := string(data[netboxTokenKey]); v != "" {
			return v, nil
		}
	}
	return "", nil
}
