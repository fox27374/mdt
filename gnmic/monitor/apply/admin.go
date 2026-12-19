package apply

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"time"

	"golang.org/x/crypto/bcrypt"

	"gnmic-monitor/kube"
)

const (
	passwordKey   = "password"         // mdt-admin: bcrypt hash of the admin password
	mustChangeKey = "must-change"      // mdt-admin: "true" until the admin changes the first password
	initialKey    = "initial-password" // mdt-admin: the first plain password, until the admin changes it
	tlsSecret     = "mdt-tls"          // kubernetes.io/tls Secret: the manager's certificate
	caMap         = "mdt-tls-ca"       // ConfigMap ca.crt: the certificate in use, for a Gateway BackendTLSPolicy
	managedAnno   = "mdt/managed"      // mdt-tls-ca annotation: "true" when the manager wrote it (it may then update it)
)

// ErrNoPassword is returned when the mdt-admin Secret has no password (the manager has not started yet).
var ErrNoPassword = errors.New("admin password is not set up yet")

// EnsureAdmin makes sure the mdt-admin Secret has a password hash. When it is missing, it generates a random
// password and stores the hash with must-change=true and the plain password under initial-password (read with kubectl).
// The log line names where it is; it does not contain the password. SetPassword deletes initial-password.
func (m *Manager) EnsureAdmin(ctx context.Context) error {
	data, err := m.readSecretData(ctx, adminSecret)
	if err != nil {
		return err
	}
	if len(data[passwordKey]) > 0 {
		return nil
	}
	pw, err := randomSecret(18) // 24 characters
	if err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := m.setSecretKeys(ctx, adminSecret, "", map[string][]byte{passwordKey: hash, mustChangeKey: []byte("true"), initialKey: []byte(pw)}); err != nil {
		return err
	}
	log.Printf("mdt manager: first admin password created; k8s: kubectl -n <ns> get secret mdt-admin -o jsonpath='{.data.initial-password}' | base64 -d; podman: cat <state>/secrets/mdt-admin/initial-password")
	return nil
}

// CheckPassword reports whether pw is the admin password. ErrNoPassword when none is set.
func (m *Manager) CheckPassword(ctx context.Context, pw string) (bool, error) {
	hash, err := m.adminHash(ctx)
	if err != nil {
		return false, err
	}
	return bcrypt.CompareHashAndPassword(hash, []byte(pw)) == nil, nil
}

// SetPassword stores pw as the admin password, clears must-change and deletes initial-password.
func (m *Manager) SetPassword(ctx context.Context, pw string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return m.setSecretKeys(ctx, adminSecret, "", map[string][]byte{passwordKey: hash, mustChangeKey: []byte("false"), initialKey: nil})
}

// MustChange reports whether the admin has to change the password (the first password from EnsureAdmin).
func (m *Manager) MustChange(ctx context.Context) (bool, error) {
	data, err := m.readSecretData(ctx, adminSecret)
	if err != nil {
		return false, err
	}
	return string(data[mustChangeKey]) == "true", nil
}

func (m *Manager) adminHash(ctx context.Context) ([]byte, error) {
	data, err := m.readSecretData(ctx, adminSecret)
	if err != nil {
		return nil, err
	}
	if len(data[passwordKey]) == 0 {
		return nil, ErrNoPassword
	}
	return data[passwordKey], nil
}

// EnsureTLS returns the manager's certificate from the mdt-tls Secret. When the Secret or its keys are missing, it
// generates a self-signed certificate for the monitor Service in namespace and stores it. The Secret is read once
// per start: a replaced certificate is used after a restart.
func (m *Manager) EnsureTLS(ctx context.Context, namespace string) (tls.Certificate, error) {
	data, err := m.readSecretData(ctx, tlsSecret)
	if err != nil {
		return tls.Certificate{}, err
	}
	if len(data["tls.crt"]) == 0 || len(data["tls.key"]) == 0 {
		certPEM, keyPEM, err := newCertPEM(namespace)
		if err != nil {
			return tls.Certificate{}, err
		}
		if err := m.setSecretKeys(ctx, tlsSecret, "kubernetes.io/tls", map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM}); err != nil {
			return tls.Certificate{}, err
		}
		data = map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM}
	}
	if err := m.publishCA(ctx, data["tls.crt"]); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(data["tls.crt"], data["tls.key"])
}

// publishCA writes certPEM to the ConfigMap mdt-tls-ca (key ca.crt). The self-signed certificate is its own CA. A
// CA-issued mdt-tls holds the leaf here: replace the ConfigMap with your CA, or point the BackendTLSPolicy at it. A
// ConfigMap without mdt/managed=true is not touched.
func (m *Manager) publishCA(ctx context.Context, certPEM []byte) error {
	cm, err := m.cluster.GetConfigMap(ctx, caMap)
	if errors.Is(err, kube.ErrNotFound) {
		return m.cluster.CreateConfigMap(ctx, &kube.ConfigMap{
			Metadata: kube.ObjectMeta{Name: caMap, Annotations: map[string]string{managedAnno: "true"}},
			Data:     map[string]string{"ca.crt": string(certPEM)},
		})
	}
	if err != nil {
		return err
	}
	if cm.Metadata.Annotations[managedAnno] != "true" || cm.Data["ca.crt"] == string(certPEM) {
		return nil
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data["ca.crt"] = string(certPEM)
	return m.cluster.UpdateConfigMap(ctx, cm)
}

// readSecretData returns the data of a Secret, empty when it is missing.
func (m *Manager) readSecretData(ctx context.Context, name string) (map[string][]byte, error) {
	s, err := m.cluster.GetSecret(ctx, name)
	if errors.Is(err, kube.ErrNotFound) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, err
	}
	return s.Data, nil
}

// setSecretKeys sets keys in the Secret name, keeping its other keys. A nil value deletes the key. A missing Secret is
// created with typ.
func (m *Manager) setSecretKeys(ctx context.Context, name, typ string, keys map[string][]byte) error {
	s, err := m.cluster.GetSecret(ctx, name)
	if errors.Is(err, kube.ErrNotFound) {
		data := map[string][]byte{}
		for k, v := range keys {
			if v != nil {
				data[k] = v
			}
		}
		return m.cluster.CreateSecret(ctx, &kube.Secret{Metadata: kube.ObjectMeta{Name: name}, Type: typ, Data: data})
	}
	if err != nil {
		return err
	}
	if s.Data == nil {
		s.Data = map[string][]byte{}
	}
	for k, v := range keys {
		if v == nil {
			delete(s.Data, k)
		} else {
			s.Data[k] = v
		}
	}
	s.Metadata.Name = name
	return m.cluster.UpdateSecret(ctx, s)
}

// randomSecret returns n random bytes, base64 encoded (no padding).
func randomSecret(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// newCertPEM returns a self-signed ECDSA P-256 certificate (5 years) for the monitor Service (namespace "" on podman),
// and its key.
func newCertPEM(namespace string) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}
	names := []string{"monitor", "localhost"}
	if namespace != "" { // Kubernetes: the Service names; podman has no namespace
		svc := fmt.Sprintf("monitor.%s", namespace)
		names = append(names, svc, svc+".svc")
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "mdt-manager"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(5, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}
