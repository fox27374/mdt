package apply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"gnmic-monitor/kube"
	"gnmic-monitor/settings"
)

// Write-only values live in two manager Secrets, apart from the user's gnmic-env and otel-env (later envFrom entries
// win on duplicate keys, see the manager patches). A write goes to the Secret at once; the rollout waits for the next
// Apply. Until then the change is pending: the diff names it, Apply records it in the history and restarts the
// consumer. The consumer's config hash includes a version counter of the Secret, not a hash of its data, so the
// annotation reveals nothing and a changed Secret changes the hash.
const (
	credentialsSecret = "mdt-credentials" // gnmic: <PREFIX>_USERNAME and <PREFIX>_PASSWORD per credential set
	otelSecret        = "mdt-otel"        // otel-collector: SPLUNK_HEC_TOKEN
	otelTokenKey      = "SPLUNK_HEC_TOKEN"
	gnmicEnvSecret    = "gnmic-env"         // the user's env Secret: the fallback for a test connection (read only)
	stateMap          = "mdt-secrets-state" // pending changes and secret versions: never values
	pendingKey        = "pending"           // JSON object: change key -> text for the diff and the history
	maxUserLen        = 256
	maxSecretLen      = 1024
)

var (
	// ErrInvalid wraps the input errors of the secret writes (400).
	ErrInvalid = errors.New("invalid input")
	// ErrUnknownSet is returned for a credential set that is in neither the draft nor the applied settings (404).
	ErrUnknownSet = errors.New("no such credential set in the draft or the applied settings")
	// ErrNoCredentials is returned by TestCredentials when neither Secret holds the set's username and password (409).
	ErrNoCredentials = errors.New("credential set has no username and password stored: write them first")
	// ErrSetInUse is returned when a profile still uses the credential set (409).
	ErrSetInUse = errors.New("credential set is used by a platform default or a target: give them another set in the draft first")
)

var prefixRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// CredentialStatus says whether a credential set has its username and password stored. The values are never read out.
type CredentialStatus struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// SetCredentials stores the username and password of credential set name. The set must be in the draft (or the
// applied settings when there is no draft).
func (m *Manager) SetCredentials(ctx context.Context, name, username, password, who string) error {
	if err := checkValue("username", username, maxUserLen); err != nil {
		return err
	}
	if err := checkValue("password", password, maxSecretLen); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix, err := m.prefixLocked(ctx, name)
	if err != nil {
		return err
	}
	data, err := m.secretData(ctx, credentialsSecret)
	if err != nil {
		return err
	}
	data[prefix+"_USERNAME"] = []byte(username)
	data[prefix+"_PASSWORD"] = []byte(password)
	if err := m.writeSecret(ctx, credentialsSecret, data); err != nil {
		return err
	}
	return m.markChanged(ctx, "credentials", "credentials:"+name,
		fmt.Sprintf("credentials changed: %s by %s", name, who))
}

// DeleteCredentials removes the stored values of credential set name. A set that a profile uses is refused.
func (m *Manager) DeleteCredentials(ctx context.Context, name, who string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.settingsLocked(ctx)
	if err != nil {
		return err
	}
	if _, ok := s.CredentialSets[name]; !ok {
		return ErrUnknownSet
	}
	for _, d := range s.PlatformDefaults {
		if d.Credentials == name {
			return ErrSetInUse
		}
	}
	for _, t := range s.Targets {
		if t.Credentials == name {
			return ErrSetInUse
		}
	}
	prefix := s.CredentialSets[name]
	data, err := m.secretData(ctx, credentialsSecret)
	if err != nil {
		return err
	}
	delete(data, prefix+"_USERNAME")
	delete(data, prefix+"_PASSWORD")
	if err := m.writeSecret(ctx, credentialsSecret, data); err != nil {
		return err
	}
	return m.markChanged(ctx, "credentials", "credentials:"+name,
		fmt.Sprintf("credentials removed: %s by %s", name, who))
}

// SetOtelToken stores the Splunk HEC token of the bundled collector.
func (m *Manager) SetOtelToken(ctx context.Context, token, who string) error {
	if err := checkValue("token", token, maxSecretLen); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := m.secretData(ctx, otelSecret)
	if err != nil {
		return err
	}
	data[otelTokenKey] = []byte(token)
	if err := m.writeSecret(ctx, otelSecret, data); err != nil {
		return err
	}
	return m.markChanged(ctx, "otel", "otel", "otel: HEC token changed by "+who)
}

// TestCredentials returns the username and password of credential set name for a test connection: the values in
// mdt-credentials, else the ones in gnmic-env (the Secret of the setup before the manager), under the set's prefix.
func (m *Manager) TestCredentials(ctx context.Context, name string) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix, err := m.prefixLocked(ctx, name)
	if err != nil {
		return "", "", err
	}
	for _, secret := range []string{credentialsSecret, gnmicEnvSecret} {
		data, err := m.secretData(ctx, secret)
		if err != nil {
			return "", "", err
		}
		user, pass := string(data[prefix+"_USERNAME"]), string(data[prefix+"_PASSWORD"])
		if user != "" && pass != "" {
			return user, pass, nil
		}
	}
	return "", "", ErrNoCredentials
}

// CredentialStatuses lists the credential sets of the draft (or the applied settings) and whether each has both values.
func (m *Manager) CredentialStatuses(ctx context.Context) ([]CredentialStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.settingsLocked(ctx)
	if err != nil {
		return nil, err
	}
	data, err := m.secretData(ctx, credentialsSecret)
	if err != nil {
		return nil, err
	}
	out := []CredentialStatus{}
	for _, name := range sortedKeys(s.CredentialSets) {
		prefix := s.CredentialSets[name]
		set := len(data[prefix+"_USERNAME"]) > 0 && len(data[prefix+"_PASSWORD"]) > 0
		out = append(out, CredentialStatus{Name: name, Set: set})
	}
	return out, nil
}

// OtelTokenSet reports whether the HEC token is stored.
func (m *Manager) OtelTokenSet(ctx context.Context) (bool, error) {
	data, err := m.secretData(ctx, otelSecret)
	if err != nil {
		return false, err
	}
	return len(data[otelTokenKey]) > 0, nil
}

// pending returns the changes waiting for an Apply, by change key.
func (m *Manager) pending(ctx context.Context) (map[string]string, error) {
	state, err := m.readData(ctx, stateMap)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if v := state[pendingKey]; v != "" {
		if err := json.Unmarshal([]byte(v), &out); err != nil {
			return nil, fmt.Errorf("%s: %w", stateMap, err)
		}
	}
	return out, nil
}

// markChanged records a pending change and moves the version of the secret (secret is the name the Deployment's
// deployed entry uses: "credentials" or "otel").
func (m *Manager) markChanged(ctx context.Context, secret, key, text string) error {
	state, err := m.readData(ctx, stateMap)
	if err != nil {
		return err
	}
	pending, err := m.pending(ctx)
	if err != nil {
		return err
	}
	pending[key] = text
	b, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(state["version."+secret])
	next := map[string]string{}
	for k, v := range state {
		next[k] = v
	}
	next[pendingKey] = string(b)
	next["version."+secret] = strconv.Itoa(n + 1)
	return m.upsert(ctx, stateMap, next)
}

// clearPending drops the pending changes after a successful rollout. The versions stay: they are the hash input.
func (m *Manager) clearPending(ctx context.Context) error {
	state, err := m.readData(ctx, stateMap)
	if err != nil {
		return err
	}
	next := map[string]string{}
	for k, v := range state {
		if k != pendingKey {
			next[k] = v
		}
	}
	return m.upsert(ctx, stateMap, next)
}

// secretHashInput is what the config hash adds to a Deployment's file: the version of the Secret it reads. It is empty
// until that Secret was first written, so an upgrade does not restart the pods.
func secretHashInput(state map[string]string, secret string) string {
	if secret == "" || state["version."+secret] == "" {
		return ""
	}
	return "\n" + secret + "=" + state["version."+secret]
}

// settingsLocked returns the draft, or the applied settings without one. The caller holds mu.
func (m *Manager) settingsLocked(ctx context.Context) (settings.Settings, error) {
	if m.draft != nil {
		return *m.draft, nil
	}
	return m.Current(ctx)
}

// prefixLocked returns the env prefix of credential set name. The caller holds mu.
func (m *Manager) prefixLocked(ctx context.Context, name string) (string, error) {
	s, err := m.settingsLocked(ctx)
	if err != nil {
		return "", err
	}
	prefix, ok := s.CredentialSets[name]
	if !ok {
		return "", ErrUnknownSet
	}
	if !prefixRe.MatchString(prefix) {
		return "", fmt.Errorf("%w: prefix %q of %s is not upper case letters, digits or _", ErrInvalid, prefix, name)
	}
	return prefix, nil
}

// secretData returns the data of a manager Secret, empty when it is missing. The map is the caller's to change.
func (m *Manager) secretData(ctx context.Context, name string) (map[string][]byte, error) {
	s, err := m.cluster.GetSecret(ctx, name)
	if errors.Is(err, kube.ErrNotFound) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, err
	}
	if s.Data == nil {
		return map[string][]byte{}, nil
	}
	return s.Data, nil
}

// writeSecret replaces the data of a manager Secret, creating it when it is missing.
func (m *Manager) writeSecret(ctx context.Context, name string, data map[string][]byte) error {
	s := &kube.Secret{Metadata: kube.ObjectMeta{Name: name}, Type: "Opaque", Data: data}
	if _, err := m.cluster.GetSecret(ctx, name); errors.Is(err, kube.ErrNotFound) {
		return m.cluster.CreateSecret(ctx, s)
	} else if err != nil {
		return err
	}
	return m.cluster.UpdateSecret(ctx, s)
}

func checkValue(field, v string, max int) error {
	if v == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalid, field)
	}
	if len(v) > max {
		return fmt.Errorf("%w: %s is longer than %d bytes", ErrInvalid, field, max)
	}
	return nil
}
