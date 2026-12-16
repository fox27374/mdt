package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gnmic-monitor/kube"
)

func TestPodCollectors(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if r.URL.Query().Get("labelSelector") != "app=gnmic" {
			t.Errorf("selector = %q", r.URL.Query().Get("labelSelector"))
		}
		w.Write([]byte(`{"items":[
			{"metadata":{"name":"gnmic-a"},"status":{"phase":"Running","podIP":"10.0.0.7"}},
			{"metadata":{"name":"gnmic-b"},"status":{"phase":"Pending","podIP":""}},
			{"metadata":{"name":"gnmic-c"},"status":{"phase":"Running","podIP":"fd00::1"}}]}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tok, []byte("t"), 0o600)
	cols := podCollectors(kube.NewClient(srv.URL, "mdt", tok, srv.Client()), "app=gnmic")

	got := cols()
	want := []Collector{{Name: "gnmic-a", URL: "http://10.0.0.7:8800"}, {Name: "gnmic-c", URL: "http://[fd00::1]:8800"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("collectors = %+v, want %+v", got, want)
	}
	// The second list fails: the last good list is kept.
	if again := cols(); len(again) != 2 {
		t.Errorf("after a failed list: %+v, want the last list", again)
	}
}
