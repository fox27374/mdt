// Package consulsync keeps the manager's targets registered in consul. Each applied target is a service: name = its
// gnmic loader service (settings.ServiceName), id = the target name, meta site and managed-by=mdt. Services with
// managed-by=mdt that the settings no longer have are deregistered. Services without that meta (gnmic/config/consul
// targets.hcl) are never touched. Writes go through the agent HTTP API; nothing restarts, gnmic reads the consul
// catalog on its own.
package consulsync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"gnmic-monitor/settings"
)

const managedBy = "mdt"

// Syncer registers the targets of the applied settings. Settings is read at each sync; Report gets the result of
// each sync as the "targets" status component.
type Syncer struct {
	Addr     string // consul agent, e.g. http://consul:8500
	Settings func(ctx context.Context) (settings.Settings, error)
	Report   func(ok bool, detail string)
	Client   *http.Client
	kick     chan struct{}
}

// service is the agent's view of a registration (and the body of a register call).
type service struct {
	ID      string            `json:"ID"`
	Name    string            `json:"Name,omitempty"`
	Service string            `json:"Service,omitempty"`
	Address string            `json:"Address"`
	Port    int               `json:"Port"`
	Meta    map[string]string `json:"Meta"`
}

// New returns a syncer. client may be nil (a 10 s timeout is used).
func New(addr string, settingsFn func(context.Context) (settings.Settings, error), report func(bool, string)) *Syncer {
	return &Syncer{Addr: addr, Settings: settingsFn, Report: report,
		Client: &http.Client{Timeout: 10 * time.Second}, kick: make(chan struct{}, 1)}
}

// Kick asks for a sync soon (after an apply or a rollback). It never blocks.
func (y *Syncer) Kick() {
	select {
	case y.kick <- struct{}{}:
	default:
	}
}

// Run syncs now, then every interval and on each Kick, until ctx is done.
func (y *Syncer) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		y.Report(y.Sync(ctx))
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-y.kick:
		}
	}
}

// Sync makes consul match the applied settings. It returns the status (ok when there were no errors) and the detail.
func (y *Syncer) Sync(ctx context.Context) (bool, string) {
	s, err := y.Settings(ctx)
	if err != nil {
		return false, "settings: " + err.Error()
	}
	want := map[string]service{}
	for _, t := range s.Targets {
		meta := map[string]string{"managed-by": managedBy}
		if t.Site != "" {
			meta["site"] = t.Site
		}
		want[t.Name] = service{ID: t.Name, Name: s.ServiceName(t.Profile, t.Credentials), Address: t.Address,
			Port: t.Port, Meta: meta}
	}
	have, err := y.list(ctx)
	if err != nil {
		return false, "consul: " + err.Error()
	}
	var errs []error
	registered := 0
	for _, id := range sortedKeys(want) {
		w := want[id]
		if cur, ok := have[id]; ok {
			if cur.Meta["managed-by"] != managedBy {
				errs = append(errs, fmt.Errorf("%s: id is used by a service not managed by mdt", id))
				continue
			}
			if sameService(cur, w) {
				registered++
				continue
			}
		}
		if err := y.put(ctx, "/v1/agent/service/register", w); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		registered++
	}
	for _, id := range sortedKeys(have) {
		cur := have[id]
		if cur.Meta["managed-by"] != managedBy {
			continue
		}
		if _, ok := want[id]; ok {
			continue
		}
		if err := y.call(ctx, http.MethodPut, "/v1/agent/service/deregister/"+url.PathEscape(id), nil, nil); err != nil {
			errs = append(errs, fmt.Errorf("deregister %s: %w", id, err))
		}
	}
	detail := fmt.Sprintf("%d registered, %d errors", registered, len(errs))
	if len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		return false, detail + ": " + strings.Join(msgs, "; ")
	}
	return true, detail
}

func sameService(cur, want service) bool {
	return cur.Service == want.Name && cur.Address == want.Address && cur.Port == want.Port && reflect.DeepEqual(cur.Meta, want.Meta)
}

// list returns the agent's services by id.
func (y *Syncer) list(ctx context.Context) (map[string]service, error) {
	var out map[string]service
	err := y.call(ctx, http.MethodGet, "/v1/agent/services", nil, &out)
	return out, err
}

func (y *Syncer) put(ctx context.Context, path string, body service) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return y.call(ctx, http.MethodPut, path, bytes.NewReader(b), nil)
}

// call makes one request to the agent. A non-nil out is decoded from the answer.
func (y *Syncer) call(ctx context.Context, method, path string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, y.Addr+path, body)
	if err != nil {
		return err
	}
	resp, err := y.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(msg))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
