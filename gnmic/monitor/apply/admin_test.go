package apply

import (
	"bytes"
	"context"
	"crypto/x509"
	"log"
	"strings"
	"testing"

	"gnmic-monitor/catalog"
	"gnmic-monitor/kube"
)

// captureLog runs f with the standard logger writing to a buffer and returns what was logged.
func captureLog(t *testing.T, f func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	f()
	return buf.String()
}

func TestEnsureAdminFirstStartLogsOnce(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeCluster()
	f.secrets["mdt-admin"] = &kube.Secret{Data: map[string][]byte{"token": []byte("tok")}}
	m := New(f, cat)

	out := captureLog(t, func() {
		if err := m.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	const prefix = "mdt manager: first admin password: "
	i := strings.Index(out, prefix)
	if i < 0 {
		t.Fatalf("no first password line in log:\n%s", out)
	}
	pw := strings.SplitN(out[i+len(prefix):], " ", 2)[0]
	if len(pw) < 20 {
		t.Errorf("generated password has %d characters, want 20+", len(pw))
	}
	if string(f.secrets["mdt-admin"].Data["token"]) != "tok" {
		t.Error("token key was lost when the password was stored")
	}
	if ok, err := m.CheckPassword(context.Background(), pw); !ok || err != nil {
		t.Errorf("logged password does not check: %v %v", ok, err)
	}
	if must, _ := m.MustChange(context.Background()); !must {
		t.Error("first password does not set must-change")
	}

	out = captureLog(t, func() { m.Init(context.Background()) })
	if strings.Contains(out, "first admin password") {
		t.Errorf("second start logged a password again:\n%s", out)
	}
	if ok, _ := m.CheckPassword(context.Background(), pw); !ok {
		t.Error("second start changed the password")
	}
}

func TestSetPasswordClearsMustChange(t *testing.T) {
	m, f := newTestManager(t)
	ctx := context.Background()
	if err := m.SetPassword(ctx, "a new long password"); err != nil {
		t.Fatal(err)
	}
	if must, _ := m.MustChange(ctx); must {
		t.Error("must-change still set after SetPassword")
	}
	if ok, _ := m.CheckPassword(ctx, "a new long password"); !ok {
		t.Error("new password does not check")
	}
	if _, ok := f.secrets["mdt-admin"]; !ok {
		t.Error("mdt-admin was not created")
	}
}

func TestCheckPasswordWithoutSecret(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := New(newFakeCluster(), cat) // no Init: nothing creates the password
	if _, err := m.CheckPassword(context.Background(), "x"); err != ErrNoPassword {
		t.Errorf("CheckPassword without password: %v, want ErrNoPassword", err)
	}
}

func TestEnsureTLSGeneratesAndReuses(t *testing.T) {
	m, f := newTestManager(t)
	ctx := context.Background()
	cert, err := m.EnsureTLS(ctx, "mdt")
	if err != nil {
		t.Fatal(err)
	}
	stored := f.secrets["mdt-tls"]
	if stored == nil || stored.Type != "kubernetes.io/tls" || len(stored.Data["tls.key"]) == 0 {
		t.Fatalf("mdt-tls not stored as kubernetes.io/tls: %+v", stored)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"monitor", "monitor.mdt", "monitor.mdt.svc", "localhost"} {
		if err := leaf.VerifyHostname(name); err != nil {
			t.Errorf("certificate does not cover %s: %v", name, err)
		}
	}
	if leaf.Subject.CommonName != "mdt-manager" {
		t.Errorf("CN %q", leaf.Subject.CommonName)
	}
	if d := leaf.NotAfter.Sub(leaf.NotBefore).Hours(); d < 5*365*24 {
		t.Errorf("validity %.0f hours, want 5 years", d)
	}

	// A present Secret is used as it is.
	again, err := m.EnsureTLS(ctx, "mdt")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Certificate[0], cert.Certificate[0]) {
		t.Error("second start generated a new certificate")
	}
	if !bytes.Equal(f.secrets["mdt-tls"].Data["tls.crt"], stored.Data["tls.crt"]) {
		t.Error("stored certificate changed")
	}
}

func TestEnsureTLSPublishesCA(t *testing.T) {
	m, f := newTestManager(t)
	ctx := context.Background()
	if _, err := m.EnsureTLS(ctx, "mdt"); err != nil {
		t.Fatal(err)
	}
	cm := f.cms[caMap]
	if cm == nil || cm.Metadata.Annotations[managedAnno] != "true" {
		t.Fatalf("mdt-tls-ca not written as managed: %+v", cm)
	}
	if cm.Data["ca.crt"] != string(f.secrets[tlsSecret].Data["tls.crt"]) || cm.Data["ca.crt"] == "" {
		t.Error("ca.crt is not the certificate in use")
	}

	// A managed ConfigMap with an old certificate is updated to the one in use.
	cm.Data["ca.crt"] = "old"
	if _, err := m.EnsureTLS(ctx, "mdt"); err != nil {
		t.Fatal(err)
	}
	if f.cms[caMap].Data["ca.crt"] != string(f.secrets[tlsSecret].Data["tls.crt"]) {
		t.Error("managed mdt-tls-ca was not updated")
	}

	// A ConfigMap the user made (no annotation) is left alone.
	f.cms[caMap] = &kube.ConfigMap{Metadata: kube.ObjectMeta{Name: caMap}, Data: map[string]string{"ca.crt": "mine"}}
	if _, err := m.EnsureTLS(ctx, "mdt"); err != nil {
		t.Fatal(err)
	}
	if f.cms[caMap].Data["ca.crt"] != "mine" {
		t.Error("user-made mdt-tls-ca was overwritten")
	}
}
