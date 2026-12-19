// Package apply is the manager's settings store on Kubernetes: the current settings and the rendered configs live in
// ConfigMaps, the last applied versions in a history ConfigMap. Apply writes the ConfigMaps and restarts the
// Deployments whose config changed; Rollback applies an old version again.
//
// The draft is stored in the settings ConfigMap next to the applied settings, so a monitor restart keeps it.
package apply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gnmic-monitor/catalog"
	"gnmic-monitor/kube"
	"gnmic-monitor/render"
	"gnmic-monitor/settings"

	"gopkg.in/yaml.v3"
)

const (
	settingsMap   = "mdt-settings"
	settingsKey   = "settings.yaml"
	draftKey      = "draft.yaml" // the pending settings, in the settings ConfigMap
	historyMap    = "mdt-settings-history"
	historyKeep   = 10
	gnmicMap      = "mdt-gnmic-config"
	otelMap       = "mdt-otel-config"
	adminSecret   = "mdt-admin"
	adminTokenKey = "token"
	hashKey       = "mdt/config-hash" // pod template annotation: hash of the file the Deployment mounts
)

// deployed says which ConfigMap a rendered file goes to, which Deployment restarts when the file changes, and which
// manager Secret (see secrets.go; "" for none) the Deployment reads. config.yaml is not written when the draft turns
// otel off: the otel-collector keeps its last config then.
// shortcut: otel off leaves the otel ConfigMap as it was, upgrade: remove the otel component so no collector reads it.
var deployed = []struct{ file, configMap, deployment, secret string }{
	{"mdt-consul.yaml", gnmicMap, "gnmic", "credentials"},
	{"output.yaml", gnmicMap, "gnmic-output", ""},
	{"config.yaml", otelMap, "otel-collector", "otel"},
}

var (
	// ErrNoDraft is returned by Apply without a draft.
	ErrNoDraft = errors.New("no draft: PUT /api/v1/draft first")
	// ErrNoVersion is returned by Rollback for an id that is not in the history.
	ErrNoVersion = errors.New("no such version in the history")
	// ErrNotInitialized is the status before the first Init.
	ErrNotInitialized = errors.New("manager not initialized yet")
	// ErrNoToken is returned by AdminToken when the mdt-admin Secret or its token key is missing or empty.
	ErrNoToken = errors.New("mdt-admin Secret with key token is missing or empty")
)

// Cluster is the part of the Kubernetes API the manager uses. *kube.Client implements it; tests use a fake.
type Cluster interface {
	GetConfigMap(ctx context.Context, name string) (*kube.ConfigMap, error)
	CreateConfigMap(ctx context.Context, cm *kube.ConfigMap) error
	UpdateConfigMap(ctx context.Context, cm *kube.ConfigMap) error
	GetSecret(ctx context.Context, name string) (*kube.Secret, error)
	CreateSecret(ctx context.Context, s *kube.Secret) error
	UpdateSecret(ctx context.Context, s *kube.Secret) error
	GetDeployment(ctx context.Context, name string) (*kube.Deployment, error)
	PatchDeployment(ctx context.Context, name string, annotations map[string]string) error
}

// Entry is one applied version in the history. Settings are the full settings file as applied.
type Entry struct {
	ID       int               `yaml:"id" json:"id"`
	Time     time.Time         `yaml:"time" json:"time"`
	Who      string            `yaml:"who" json:"who"`
	Summary  string            `yaml:"summary" json:"summary"`
	Settings settings.Settings `yaml:"settings" json:"-"`
}

// Manager holds the draft and does the reads and writes against the cluster. Methods take mu, so requests do not
// interleave an apply.
type Manager struct {
	cluster Cluster
	cat     *catalog.Catalog
	mu      sync.Mutex
	draft   *settings.Settings
	initErr error // result of the last Init; nil when the manager is usable
}

// New returns a manager over the cluster with the embedded catalog.
func New(cluster Cluster, cat *catalog.Catalog) *Manager {
	return &Manager{cluster: cluster, cat: cat, initErr: ErrNotInitialized}
}

// Status returns nil when the manager is usable (Init succeeded), else the reason.
func (m *Manager) Status() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.initErr
}

// Catalog returns the catalog the manager renders from.
func (m *Manager) Catalog() *catalog.Catalog {
	return m.cat
}

// Init creates what is missing at start: the settings (settings.Default when there are none) and, when the gnmic
// ConfigMap is missing, the configs rendered from the current settings. Then it reconciles the Deployments against
// the ConfigMaps, so a start after an interrupted apply heals the rollout.
func (m *Manager) Init(ctx context.Context) error {
	err := m.initialize(ctx)
	m.mu.Lock()
	m.initErr = err
	m.mu.Unlock()
	return err
}

func (m *Manager) initialize(ctx context.Context) error {
	if err := m.EnsureAdmin(ctx); err != nil {
		return err
	}
	s, err := m.Current(ctx)
	if errors.Is(err, kube.ErrNotFound) {
		s = settings.Default()
		if err := m.writeSettings(ctx, s); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := m.cluster.GetConfigMap(ctx, gnmicMap); errors.Is(err, kube.ErrNotFound) {
		files, err := render.Render(s, m.cat)
		if err != nil {
			return fmt.Errorf("render current settings: %w", err)
		}
		if err := m.writeConfigMaps(ctx, files); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := m.baseline(ctx, s); err != nil {
		return err
	}
	draft, err := m.storedDraft(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.draft = draft
	m.mu.Unlock()
	files, err := m.deployedFiles(ctx)
	if err != nil {
		return err
	}
	return m.reconcile(ctx, files)
}

// baseline records the settings Init starts with as history entry 1 when the history is empty, so the starting
// state can be rolled back to. Later Inits leave the history alone.
func (m *Manager) baseline(ctx context.Context, s settings.Settings) error {
	hist, err := m.history(ctx)
	if err != nil || len(hist) > 0 {
		return err
	}
	_, err = m.appendHistory(ctx, Entry{Time: time.Now().UTC(), Who: "mdt", Summary: "baseline", Settings: s})
	return err
}

// Current returns the applied settings.
func (m *Manager) Current(ctx context.Context) (settings.Settings, error) {
	cm, err := m.cluster.GetConfigMap(ctx, settingsMap)
	if err != nil {
		return settings.Settings{}, err
	}
	return settings.Parse([]byte(cm.Data[settingsKey]))
}

// Draft returns the draft, or the applied settings when there is none.
func (m *Manager) Draft(ctx context.Context) (settings.Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.draft != nil {
		return *m.draft, nil
	}
	return m.Current(ctx)
}

// SetDraft validates s against the catalog and keeps it as the draft, stored until Apply or DiscardDraft. Validation
// errors name the fields.
func (m *Manager) SetDraft(ctx context.Context, s settings.Settings) error {
	if err := s.Validate(m.cat); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := settingsYAML(s)
	if err != nil {
		return err
	}
	if err := m.setSettingsKeys(ctx, map[string]string{draftKey: string(b)}); err != nil {
		return err
	}
	m.draft = &s
	return nil
}

// DiscardDraft drops the draft. The pending secret changes stay: they are written already.
func (m *Manager) DiscardDraft(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.setSettingsKeys(ctx, map[string]string{draftKey: ""}); err != nil {
		return err
	}
	m.draft = nil
	return nil
}

// Section counts the changes of one settings section (or of the pending secrets) against the applied settings.
// Collections count entries by key (targets by name); other sections count as one change.
type Section struct {
	Section string `json:"section"`
	Added   int    `json:"added"`
	Changed int    `json:"changed"`
	Removed int    `json:"removed"`
}

// Changes is what Deploy would do: the diff text, the sections changed, and the total number of changes.
// RestartPending is set while a podman restart is waiting for the host (the time it was requested); Kubernetes has none.
type Changes struct {
	Diff           string     `json:"diff"`
	Summary        []Section  `json:"summary"`
	Total          int        `json:"total"`
	RestartPending *time.Time `json:"restartPending,omitempty"`
}

// restartStatus is implemented by a Cluster that restarts its containers outside the manager (podman).
type restartStatus interface {
	RestartPending() (time.Time, bool)
}

// settingsSections are the top-level settings sections in the order the summary shows them. The bool says whether
// a section is a collection (its entries are counted) or one object.
var settingsSections = []struct {
	name       string
	collection bool
}{
	{"site", false}, {"credential-sets", true}, {"platform-defaults", true}, {"subscription-profiles", true},
	{"sites", true}, {"targets", true}, {"target-source", false}, {"netbox-assignments", true}, {"otel", false},
}

// Diff returns the diff text of Changes.
func (m *Manager) Diff(ctx context.Context) (string, error) {
	c, err := m.Changes(ctx)
	return c.Diff, err
}

// Changes returns the pending secret changes (one line each, values never shown), then the unified diff of the
// deployed configs against the draft's rendered configs, one section per file, and the summary per section. The
// diff is "" when nothing is pending.
func (m *Manager) Changes(ctx context.Context) (Changes, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out strings.Builder
	c := Changes{Summary: []Section{}}
	if rs, ok := m.cluster.(restartStatus); ok {
		if since, pending := rs.RestartPending(); pending {
			c.RestartPending = &since
		}
	}
	if m.draft != nil {
		// The settings first: targets, sites and assignments change no rendered file.
		cur, err := m.readData(ctx, settingsMap)
		if err != nil {
			return c, err
		}
		sb, err := settingsYAML(*m.draft)
		if err != nil {
			return c, err
		}
		out.WriteString(strings.Replace(Unified("settings", cur[settingsKey], string(sb)), "--- deployed/settings\n", "--- settings\n", 1))
		if c.Summary, err = m.summarize(ctx, *m.draft); err != nil {
			return c, err
		}
	}
	pending, err := m.pending(ctx)
	if err != nil {
		return c, err
	}
	for _, k := range sortedKeys(pending) {
		out.WriteString(pending[k] + "\n")
	}
	if len(pending) > 0 {
		c.Summary = append(c.Summary, Section{Section: "secrets", Changed: len(pending)})
	}
	for _, sec := range c.Summary {
		c.Total += sec.Added + sec.Changed + sec.Removed
	}
	if m.draft == nil {
		c.Diff = out.String()
		return c, nil
	}
	files, err := render.Render(*m.draft, m.cat)
	if err != nil {
		return c, err
	}
	for _, d := range deployed {
		b, ok := files[d.file]
		if !ok {
			continue
		}
		old, err := m.readData(ctx, d.configMap)
		if err != nil {
			return c, err
		}
		out.WriteString(Unified(d.file, old[d.file], string(b)))
	}
	c.Diff = out.String()
	return c, nil
}

// summarize compares the draft with the applied settings section by section. The caller holds mu.
func (m *Manager) summarize(ctx context.Context, draft settings.Settings) ([]Section, error) {
	cur, err := m.Current(ctx)
	if err != nil {
		return nil, err
	}
	a, err := sectionValues(cur)
	if err != nil {
		return nil, err
	}
	b, err := sectionValues(draft)
	if err != nil {
		return nil, err
	}
	out := []Section{}
	for _, sec := range settingsSections {
		s := Section{Section: sec.name}
		if sec.collection {
			s.Added, s.Changed, s.Removed = countEntries(a[sec.name], b[sec.name])
		} else if !sameJSON(a[sec.name], b[sec.name]) {
			s.Changed = 1
		}
		if s.Added+s.Changed+s.Removed > 0 {
			out = append(out, s)
		}
	}
	return out, nil
}

// sectionValues returns the settings as their YAML sections: section name to decoded value.
func sectionValues(s settings.Settings) (map[string]any, error) {
	b, err := settingsYAML(s)
	if err != nil {
		return nil, err
	}
	var v map[string]any
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// countEntries compares two collections by key; a missing collection is empty.
func countEntries(a, b any) (added, changed, removed int) {
	ea, eb := entries(a), entries(b)
	for k, v := range eb {
		old, ok := ea[k]
		switch {
		case !ok:
			added++
		case !sameJSON(old, v):
			changed++
		}
	}
	for k := range ea {
		if _, ok := eb[k]; !ok {
			removed++
		}
	}
	return added, changed, removed
}

// entries keys a collection: its map keys, or the "name" of each list item (targets).
func entries(v any) map[string]any {
	out := map[string]any{}
	switch c := v.(type) {
	case map[string]any:
		maps.Copy(out, c)
	case []any:
		for i, item := range c {
			key := strconv.Itoa(i)
			if o, ok := item.(map[string]any); ok {
				if n, ok := o["name"].(string); ok {
					key = n
				}
			}
			out[key] = item
		}
	}
	return out
}

// sameJSON compares two decoded values by their JSON form.
func sameJSON(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// Apply deploys the draft under who and clears it. A failed apply keeps the draft, so it can be retried.
func (m *Manager) Apply(ctx context.Context, who string) (Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, what := m.draft, "draft"
	if s == nil {
		// Without a draft, Apply rolls out pending secret changes only.
		pending, err := m.pending(ctx)
		if err != nil {
			return Entry{}, err
		}
		if len(pending) == 0 {
			return Entry{}, ErrNoDraft
		}
		cur, err := m.Current(ctx)
		if err != nil {
			return Entry{}, err
		}
		s, what = &cur, "secrets"
	}
	e, err := m.apply(ctx, *s, who, what)
	if err != nil {
		return Entry{}, err
	}
	if m.draft != nil {
		if err := m.setSettingsKeys(ctx, map[string]string{draftKey: ""}); err != nil {
			return Entry{}, fmt.Errorf("deployed, but the stored draft was not cleared: %w", err)
		}
	}
	m.draft = nil
	return e, nil
}

// Rollback applies the settings of history version id again, as a new history entry. The draft is kept.
func (m *Manager) Rollback(ctx context.Context, id int, who string) (Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hist, err := m.history(ctx)
	if err != nil {
		return Entry{}, err
	}
	for _, e := range hist {
		if e.ID == id {
			return m.apply(ctx, e.Settings, who, fmt.Sprintf("rollback to %d", id))
		}
	}
	return Entry{}, ErrNoVersion
}

// History returns the applied versions, newest first. The settings are not included: Rollback applies them.
func (m *Manager) History(ctx context.Context) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hist, err := m.history(ctx)
	for i := range hist {
		hist[i].Settings = settings.Settings{}
	}
	return hist, err
}

// AdminToken returns the bearer token of the admin Secret, or ErrNoToken.
func (m *Manager) AdminToken(ctx context.Context) (string, error) {
	s, err := m.cluster.GetSecret(ctx, adminSecret)
	if errors.Is(err, kube.ErrNotFound) {
		return "", ErrNoToken
	}
	if err != nil {
		return "", err
	}
	tok := string(s.Data[adminTokenKey])
	if tok == "" {
		return "", ErrNoToken
	}
	return tok, nil
}

// apply renders s, writes the ConfigMaps and the settings, appends a history entry when a ConfigMap changed, and
// reconciles the Deployments' config hashes. what names the cause in the history summary. A reconcile error means
// the configs are written: applying again only retries the rollout.
func (m *Manager) apply(ctx context.Context, s settings.Settings, who, what string) (Entry, error) {
	files, err := render.Render(s, m.cat)
	if err != nil {
		return Entry{}, err
	}
	var changed []string
	for _, d := range deployed {
		b, ok := files[d.file]
		if !ok {
			continue
		}
		old, err := m.readData(ctx, d.configMap)
		if err != nil {
			return Entry{}, err
		}
		if old[d.file] != string(b) {
			changed = append(changed, d.file)
		}
	}
	sb, err := settingsYAML(s)
	if err != nil {
		return Entry{}, err
	}
	oldSettings, err := m.readData(ctx, settingsMap)
	if err != nil {
		return Entry{}, err
	}
	if oldSettings[settingsKey] != string(sb) {
		changed = append([]string{"settings"}, changed...)
	}
	pending, err := m.pending(ctx)
	if err != nil {
		return Entry{}, err
	}
	for _, k := range sortedKeys(pending) {
		changed = append(changed, pending[k])
	}
	if err := m.writeConfigMaps(ctx, files); err != nil {
		return Entry{}, err
	}
	if err := m.writeSettings(ctx, s); err != nil {
		return Entry{}, err
	}
	// History is the audit log: an entry for a settings change (phase 4 targets change no rendered file) or a
	// ConfigMap change. An apply that changes nothing adds no entry.
	e := Entry{Time: time.Now().UTC(), Who: who, Summary: what + ": no change", Settings: s}
	if len(changed) > 0 {
		e.Summary = what + ": changed " + strings.Join(changed, ", ")
		if e, err = m.appendHistory(ctx, e); err != nil {
			return Entry{}, err
		}
	}
	if err := m.reconcile(ctx, files); err != nil {
		return Entry{}, fmt.Errorf("configs are written, rollout did not start (apply again to retry): %w", err)
	}
	if len(pending) > 0 {
		if err := m.clearPending(ctx); err != nil {
			return Entry{}, err
		}
	}
	return e, nil
}

// reconcile sets the mdt/config-hash annotation of each Deployment to the hash of the file it mounts and patches
// the Deployments whose annotation differs: a changed pod template is a rolling restart. A failed patch is named in
// the error and the other Deployments are still reconciled. Patched Deployments are skipped on the next call.
func (m *Manager) reconcile(ctx context.Context, files map[string][]byte) error {
	state, err := m.readData(ctx, stateMap)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range deployed {
		b, ok := files[d.file]
		if !ok {
			continue
		}
		want := configHash(b, secretHashInput(state, d.secret))
		dep, err := m.cluster.GetDeployment(ctx, d.deployment)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.deployment, err))
			continue
		}
		if dep.Spec.Template.Metadata.Annotations[hashKey] == want {
			continue
		}
		if err := m.cluster.PatchDeployment(ctx, d.deployment, map[string]string{hashKey: want}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.deployment, err))
		}
	}
	return errors.Join(errs...)
}

// deployedFiles returns the rendered files as the ConfigMaps hold them: the content the pods mount.
func (m *Manager) deployedFiles(ctx context.Context) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, d := range deployed {
		data, err := m.readData(ctx, d.configMap)
		if err != nil {
			return nil, err
		}
		if v, ok := data[d.file]; ok {
			files[d.file] = []byte(v)
		}
	}
	return files, nil
}

// configHash is the value of the mdt/config-hash annotation: the file, then the secret input (see secretHashInput).
func configHash(b []byte, secretInput string) string {
	h := sha256.New()
	h.Write(b)
	h.Write([]byte(secretInput))
	return hex.EncodeToString(h.Sum(nil))
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// writeConfigMaps writes the rendered files into their ConfigMaps. A ConfigMap gets only the files it holds, so
// without config.yaml the otel ConfigMap is left as it is.
func (m *Manager) writeConfigMaps(ctx context.Context, files map[string][]byte) error {
	data := map[string]map[string]string{}
	for _, d := range deployed {
		if b, ok := files[d.file]; ok {
			if data[d.configMap] == nil {
				data[d.configMap] = map[string]string{}
			}
			data[d.configMap][d.file] = string(b)
		}
	}
	for name, d := range data {
		if err := m.upsert(ctx, name, d); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) writeSettings(ctx context.Context, s settings.Settings) error {
	b, err := settingsYAML(s)
	if err != nil {
		return err
	}
	return m.setSettingsKeys(ctx, map[string]string{settingsKey: string(b)})
}

// setSettingsKeys sets keys of the settings ConfigMap and keeps the others; an empty value deletes the key.
func (m *Manager) setSettingsKeys(ctx context.Context, kv map[string]string) error {
	data, err := m.readData(ctx, settingsMap)
	if err != nil {
		return err
	}
	next := map[string]string{}
	for k, v := range data {
		next[k] = v
	}
	for k, v := range kv {
		if v == "" {
			delete(next, k)
		} else {
			next[k] = v
		}
	}
	return m.upsert(ctx, settingsMap, next)
}

// storedDraft returns the draft from the settings ConfigMap, nil when there is none.
func (m *Manager) storedDraft(ctx context.Context) (*settings.Settings, error) {
	data, err := m.readData(ctx, settingsMap)
	if err != nil {
		return nil, err
	}
	if data[draftKey] == "" {
		return nil, nil
	}
	s, err := settings.Parse([]byte(data[draftKey]))
	if err != nil {
		return nil, fmt.Errorf("stored draft: %w", err)
	}
	return &s, nil
}

func settingsYAML(s settings.Settings) ([]byte, error) {
	return yaml.Marshal(s)
}

// appendHistory adds e under the next id and drops all but the newest historyKeep versions.
func (m *Manager) appendHistory(ctx context.Context, e Entry) (Entry, error) {
	cm, err := m.getOrEmpty(ctx, historyMap)
	if err != nil {
		return Entry{}, err
	}
	e.ID = 1
	for k := range cm.Data {
		if id, err := strconv.Atoi(strings.TrimSuffix(k, ".yaml")); err == nil && id >= e.ID {
			e.ID = id + 1
		}
	}
	b, err := yaml.Marshal(e)
	if err != nil {
		return Entry{}, err
	}
	data := map[string]string{}
	for k, v := range cm.Data {
		data[k] = v
	}
	data[historyKey(e.ID)] = string(b)
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys) // zero-padded keys sort by id
	for len(keys) > historyKeep {
		delete(data, keys[0])
		keys = keys[1:]
	}
	if err := m.upsert(ctx, historyMap, data); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// history returns the entries of the history ConfigMap, newest first.
func (m *Manager) history(ctx context.Context) ([]Entry, error) {
	cm, err := m.getOrEmpty(ctx, historyMap)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, v := range cm.Data {
		var e Entry
		if err := yaml.Unmarshal([]byte(v), &e); err != nil {
			return nil, fmt.Errorf("history: %w", err)
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// historyKey is zero-padded so that the keys sort by id.
func historyKey(id int) string {
	return fmt.Sprintf("%06d.yaml", id)
}

// upsert replaces the data of a ConfigMap, creating it when it is missing.
func (m *Manager) upsert(ctx context.Context, name string, data map[string]string) error {
	cm := &kube.ConfigMap{Metadata: kube.ObjectMeta{Name: name}, Data: data}
	if _, err := m.cluster.GetConfigMap(ctx, name); errors.Is(err, kube.ErrNotFound) {
		return m.cluster.CreateConfigMap(ctx, cm)
	} else if err != nil {
		return err
	}
	return m.cluster.UpdateConfigMap(ctx, cm)
}

// readData returns the data of a ConfigMap, empty when it is missing.
func (m *Manager) readData(ctx context.Context, name string) (map[string]string, error) {
	cm, err := m.getOrEmpty(ctx, name)
	if err != nil {
		return nil, err
	}
	return cm.Data, nil
}

// getOrEmpty returns the ConfigMap, or an empty one (no data) when it is missing.
func (m *Manager) getOrEmpty(ctx context.Context, name string) (*kube.ConfigMap, error) {
	cm, err := m.cluster.GetConfigMap(ctx, name)
	if errors.Is(err, kube.ErrNotFound) {
		return &kube.ConfigMap{Metadata: kube.ObjectMeta{Name: name}}, nil
	}
	return cm, err
}
