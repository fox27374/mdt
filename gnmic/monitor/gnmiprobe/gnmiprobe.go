// Package gnmiprobe tests a device the way the manager adds it: one gNMI Capabilities call over TLS (the certificate
// is not verified, as gnmic does for these devices) with the credential set's username and password.
package gnmiprobe

import (
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Timeout bounds a whole probe: dial, TLS and the Capabilities call.
const Timeout = 10 * time.Second

// Result is the answer of a probe. Error and Code (the gRPC status code name, e.g. DeadlineExceeded) are set when OK
// is false.
type Result struct {
	OK          bool   `json:"ok"`
	GNMIVersion string `json:"gnmiVersion,omitempty"`
	Models      int    `json:"models"`
	Error       string `json:"error,omitempty"`
	Code        string `json:"code,omitempty"`
}

// Capabilities runs gNMI Capabilities against addr:port. Failures are in the result, not an error.
func Capabilities(ctx context.Context, addr string, port int, username, password string) Result {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	conn, err := grpc.NewClient(net.JoinHostPort(addr, strconv.Itoa(port)),
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{InsecureSkipVerify: true}))) //nolint:gosec // devices use self-signed certificates, as gnmic has them
	if err != nil {
		return Result{Error: err.Error()}
	}
	defer conn.Close()
	ctx = metadata.AppendToOutgoingContext(ctx, "username", username, "password", password)
	resp, err := gnmi.NewGNMIClient(conn).Capabilities(ctx, &gnmi.CapabilityRequest{})
	if err != nil {
		return Result{Error: err.Error(), Code: status.Code(err).String()}
	}
	return Result{OK: true, GNMIVersion: resp.GetGNMIVersion(), Models: len(resp.GetSupportedModels())}
}
