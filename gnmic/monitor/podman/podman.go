// Package podman is the manager's store on podman: it implements apply.Cluster over a state directory that the monitor
// container bind-mounts from the compose project (gnmic/state). A ConfigMap is a directory with one file per key, a
// Secret is a directory of files (mode 0600). The two Secrets compose reads as env_file also get an env file
// (credentials.env, otel.env). A Deployment keeps its config-hash annotation in a file; when the hash changes, the
// compose services of that Deployment are written to the restart marker (state/restart). The host runs them: see
// scripts/mdt-apply.
package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"gnmic-monitor/kube"
)

const (
	restartFile     = "restart"
	annotationsFile = ".annotations.json" // ConfigMap annotations (the mdt-tls-ca managed flag)
	deploymentsDir  = "deployments"
	secretsDir      = "secrets"
)

// envFiles are the Secrets that compose reads as env_file, and the env file each one is written to.
var envFiles = map[string]string{"mdt-credentials": "credentials.env", "mdt-otel": "otel.env"}

// services are the compose services a Deployment restarts (the gnmic Deployment is two services). Names are the
// compose service names, which are also the container names in compose.yaml.
var services = map[string][]string{
	"gnmic":          {"gnmic-1", "gnmic-2"},
	"gnmic-output":   {"gnmic-output"},
	"otel-collector": {"otel-collector"},
}

// Backend is apply.Cluster over the state directory dir. Writes are serialized by mu.
type Backend struct {
	dir string
	mu  sync.Mutex
}

// New returns the backend over dir, created when missing. The directory is 0700: it holds the secrets.
func New(dir string) (*Backend, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Backend{dir: dir}, nil
}

// GetConfigMap returns the ConfigMap name (its directory), or kube.ErrNotFound.
func (b *Backend) GetConfigMap(_ context.Context, name string) (*kube.ConfigMap, error) {
	dir := filepath.Join(b.dir, name)
	data, err := readFiles(dir)
	if err != nil {
		return nil, err
	}
	raw, annErr := os.ReadFile(filepath.Join(dir, annotationsFile))
	if len(data) == 0 && annErr != nil {
		// An empty directory is not a ConfigMap: podman creates the bind-mount source before the monitor writes it.
		return nil, kube.ErrNotFound
	}
	cm := &kube.ConfigMap{Metadata: kube.ObjectMeta{Name: name}, Data: data}
	if annErr == nil {
		if err := json.Unmarshal(raw, &cm.Metadata.Annotations); err != nil {
			return nil, fmt.Errorf("%s annotations: %w", name, err)
		}
	}
	return cm, nil
}

// CreateConfigMap writes cm. A ConfigMap is replaced as a whole, like the Kubernetes update.
func (b *Backend) CreateConfigMap(_ context.Context, cm *kube.ConfigMap) error {
	return b.putConfigMap(cm)
}

// UpdateConfigMap replaces the ConfigMap cm.Metadata.Name.
func (b *Backend) UpdateConfigMap(_ context.Context, cm *kube.ConfigMap) error {
	return b.putConfigMap(cm)
}

func (b *Backend) putConfigMap(cm *kube.ConfigMap) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	dir := filepath.Join(b.dir, cm.Metadata.Name)
	if err := writeFiles(dir, cm.Data, 0o644); err != nil {
		return err
	}
	if len(cm.Metadata.Annotations) == 0 {
		return removeFile(filepath.Join(dir, annotationsFile))
	}
	raw, err := json.Marshal(cm.Metadata.Annotations)
	if err != nil {
		return err
	}
	return writeAtomic(dir, annotationsFile, raw, 0o644)
}

// GetSecret returns the Secret name (its directory of files), or kube.ErrNotFound.
func (b *Backend) GetSecret(_ context.Context, name string) (*kube.Secret, error) {
	data, err := readFiles(filepath.Join(b.dir, secretsDir, name))
	if err != nil {
		return nil, err
	}
	s := &kube.Secret{Metadata: kube.ObjectMeta{Name: name}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s, nil
}

// CreateSecret writes s: its files, and its env file when compose reads it. Nothing is written when a value cannot
// go into an env file (a newline).
func (b *Backend) CreateSecret(_ context.Context, s *kube.Secret) error {
	return b.putSecret(s)
}

// UpdateSecret replaces the Secret s.Metadata.Name.
func (b *Backend) UpdateSecret(_ context.Context, s *kube.Secret) error {
	return b.putSecret(s)
}

func (b *Backend) putSecret(s *kube.Secret) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	name := s.Metadata.Name
	data := map[string]string{}
	for k, v := range s.Data {
		data[k] = string(v)
	}
	envFile, isEnv := envFiles[name]
	var env string
	if isEnv {
		var err error
		if env, err = envText(data); err != nil {
			return fmt.Errorf("secret %s: %w", name, err)
		}
	}
	if err := writeFiles(filepath.Join(b.dir, secretsDir, name), data, 0o600); err != nil {
		return err
	}
	if isEnv {
		return writeAtomic(b.dir, envFile, []byte(env), 0o600)
	}
	return nil
}

// envText renders KEY=value lines, sorted. compose keeps quotes literally, so values are written as they are; a
// newline cannot be written in an env file and is refused.
func envText(data map[string]string) (string, error) {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		if strings.ContainsAny(data[k], "\r\n") {
			return "", fmt.Errorf("%s holds a line break, which an env file cannot hold", k)
		}
		sb.WriteString(k + "=" + data[k] + "\n")
	}
	return sb.String(), nil
}

// deploymentState is the file of a Deployment: its pod template annotations.
type deploymentState struct {
	Annotations map[string]string `yaml:"annotations"`
}

// GetDeployment returns the Deployment name with the annotations it was last patched with. A Deployment never
// patched has none.
func (b *Backend) GetDeployment(_ context.Context, name string) (*kube.Deployment, error) {
	st, err := b.readDeployment(name)
	if err != nil {
		return nil, err
	}
	d := &kube.Deployment{}
	d.Spec.Template.Metadata.Annotations = st.Annotations
	return d, nil
}

// PatchDeployment merges annotations into the Deployment name. A changed annotation that had a value before adds the
// Deployment's compose services to the restart marker, and so does the first patch of a Deployment: compose starts
// the services before the monitor renders their config, so they must restart once after a fresh start. The marker is
// written before the annotations: a failure in between repeats the restart on the next reconcile.
func (b *Backend) PatchDeployment(_ context.Context, name string, annotations map[string]string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	svcs, ok := services[name]
	if !ok {
		return fmt.Errorf("deployment %s: no compose service mapped", name)
	}
	st, err := b.readDeployment(name)
	if err != nil {
		return err
	}
	if st.Annotations == nil {
		st.Annotations = map[string]string{}
	}
	changed := len(st.Annotations) == 0 && len(annotations) > 0 // never patched
	for k, v := range annotations {
		if prev := st.Annotations[k]; prev != "" && prev != v {
			changed = true
		}
		st.Annotations[k] = v
	}
	if changed {
		if err := b.addRestart(svcs); err != nil {
			return err
		}
	}
	raw, err := yaml.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(b.dir, deploymentsDir), name+".yaml", raw, 0o644)
}

func (b *Backend) readDeployment(name string) (deploymentState, error) {
	var st deploymentState
	raw, err := os.ReadFile(filepath.Join(b.dir, deploymentsDir, name+".yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := yaml.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("deployment %s: %w", name, err)
	}
	return st, nil
}

// addRestart adds services to the restart marker, one per line. The file keeps its mtime when nothing is new, so it
// is the time since the restart is pending.
func (b *Backend) addRestart(svcs []string) error {
	path := filepath.Join(b.dir, restartFile)
	have := map[string]bool{}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if l != "" {
			have[l] = true
		}
	}
	added := false
	for _, s := range svcs {
		if !have[s] {
			have[s] = true
			added = true
		}
	}
	if !added {
		return nil
	}
	lines := make([]string, 0, len(have))
	for s := range have {
		lines = append(lines, s)
	}
	sort.Strings(lines)
	return writeAtomic(b.dir, restartFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// RestartPending returns when the restart marker was written, and whether it exists.
func (b *Backend) RestartPending() (time.Time, bool) {
	fi, err := os.Stat(filepath.Join(b.dir, restartFile))
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// readFiles returns the files of dir by name (dot files are skipped: temporary and metadata files). A missing
// directory is kube.ErrNotFound.
func readFiles(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, kube.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out[e.Name()] = string(raw)
	}
	return out, nil
}

// writeFiles makes dir hold exactly the files of data, each written atomically with mode.
func writeFiles(dir string, data map[string]string, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for k, v := range data {
		if !validKey(k) {
			return fmt.Errorf("key %q is not a file name", k)
		}
		if err := writeAtomic(dir, k, []byte(v), mode); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, ok := data[e.Name()]; !ok && !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeAtomic writes data to dir/name through a temporary file and a rename, so a reader sees the old or the new file.
func writeAtomic(dir, name string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after the rename this is a no-op
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func validKey(k string) bool {
	return k != "" && !strings.ContainsAny(k, "/\\") && !strings.HasPrefix(k, ".")
}
