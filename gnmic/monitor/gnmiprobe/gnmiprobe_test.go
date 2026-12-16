package gnmiprobe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// fakeDevice answers Capabilities with two models; it wants one username and password.
type fakeDevice struct {
	gnmi.UnimplementedGNMIServer
	user, pass string
}

func (d fakeDevice) Capabilities(ctx context.Context, _ *gnmi.CapabilityRequest) (*gnmi.CapabilityResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if first(md, "username") != d.user || first(md, "password") != d.pass {
		return nil, status.Error(codes.Unauthenticated, "bad credentials")
	}
	return &gnmi.CapabilityResponse{GNMIVersion: "0.7.0",
		SupportedModels: []*gnmi.ModelData{{Name: "a"}, {Name: "b"}}}, nil
}

func first(md metadata.MD, key string) string {
	if v := md.Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

// serve starts a TLS gNMI server with a self-signed certificate on a free local port.
func serve(t *testing.T, d fakeDevice) int {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "device"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
	gnmi.RegisterGNMIServer(srv, d)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return lis.Addr().(*net.TCPAddr).Port
}

func TestCapabilitiesWithCredentials(t *testing.T) {
	port := serve(t, fakeDevice{user: "u", pass: "p"})
	r := Capabilities(context.Background(), "127.0.0.1", port, "u", "p")
	if !r.OK || r.GNMIVersion != "0.7.0" || r.Models != 2 || r.Error != "" {
		t.Errorf("probe: %+v", r)
	}
}

func TestCapabilitiesWrongCredentials(t *testing.T) {
	port := serve(t, fakeDevice{user: "u", pass: "p"})
	r := Capabilities(context.Background(), "127.0.0.1", port, "u", "wrong")
	if r.OK || r.Error == "" {
		t.Errorf("wrong password accepted: %+v", r)
	}
	if r.Code != "Unauthenticated" {
		t.Errorf("code %q, want Unauthenticated", r.Code)
	}
}

func TestCapabilitiesUnreachable(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	lis.Close() // nothing listens on this port now
	r := Capabilities(context.Background(), "127.0.0.1", port, "u", "p")
	if r.OK || r.Error == "" || r.Code == "" {
		t.Errorf("unreachable device: %+v", r)
	}
}
