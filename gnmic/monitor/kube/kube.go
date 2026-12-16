// Package kube is the small part of the Kubernetes API the manager uses: ConfigMaps, one Secret, pods and the
// restart of a Deployment. It is plain REST with the pod's ServiceAccount token, so there is no client-go.
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// ErrNotFound is returned for a 404: the object does not exist.
var ErrNotFound = errors.New("not found")

// Client talks to one namespace of the API server.
type Client struct {
	base      string // https://host:port, no trailing slash
	namespace string
	tokenFile string // read on every request: the kubelet rotates the projected token
	hc        *http.Client
}

// NewClient returns a client for base (e.g. http://127.0.0.1:1234 in tests) and namespace, with the bearer token
// read from tokenFile and the transport hc.
func NewClient(base, namespace, tokenFile string, hc *http.Client) *Client {
	return &Client{base: base, namespace: namespace, tokenFile: tokenFile, hc: hc}
}

// InCluster returns a client for the API server and namespace of this pod.
func InCluster() (*Client, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("KUBERNETES_SERVICE_HOST/PORT not set: not running in a cluster")
	}
	ns, err := os.ReadFile(filepath.Join(saDir, "namespace"))
	if err != nil {
		return nil, err
	}
	ca, err := os.ReadFile(filepath.Join(saDir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("ca.crt: no certificate found")
	}
	hc := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
	base := "https://" + net.JoinHostPort(host, port)
	return NewClient(base, strings.TrimSpace(string(ns)), filepath.Join(saDir, "token"), hc), nil
}

// ObjectMeta is the part of metadata the manager reads and writes.
type ObjectMeta struct {
	Name        string            `json:"name"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// ConfigMap is a ConfigMap; Data is the text value per key.
type ConfigMap struct {
	Metadata ObjectMeta        `json:"metadata"`
	Data     map[string]string `json:"data,omitempty"`
}

// Secret is a Secret; Data is decoded from base64 by encoding/json. Type is kept on update (it cannot change).
type Secret struct {
	Metadata ObjectMeta        `json:"metadata"`
	Type     string            `json:"type,omitempty"`
	Data     map[string][]byte `json:"data"`
}

// Pod is the part of a pod the manager reads.
type Pod struct {
	Metadata ObjectMeta `json:"metadata"`
	Status   struct {
		Phase string `json:"phase"`
		PodIP string `json:"podIP"`
	} `json:"status"`
}

// GetConfigMap returns the ConfigMap name, or ErrNotFound.
func (c *Client) GetConfigMap(ctx context.Context, name string) (*ConfigMap, error) {
	cm := &ConfigMap{}
	if err := c.do(ctx, http.MethodGet, c.nsPath()+"/configmaps/"+name, "", nil, cm); err != nil {
		return nil, err
	}
	return cm, nil
}

// CreateConfigMap creates cm in the namespace.
func (c *Client) CreateConfigMap(ctx context.Context, cm *ConfigMap) error {
	return c.do(ctx, http.MethodPost, c.nsPath()+"/configmaps", "", cm, nil)
}

// UpdateConfigMap replaces the data of the ConfigMap cm.Metadata.Name.
func (c *Client) UpdateConfigMap(ctx context.Context, cm *ConfigMap) error {
	return c.do(ctx, http.MethodPut, c.nsPath()+"/configmaps/"+cm.Metadata.Name, "", cm, nil)
}

// GetSecret returns the Secret name, or ErrNotFound.
func (c *Client) GetSecret(ctx context.Context, name string) (*Secret, error) {
	s := &Secret{}
	if err := c.do(ctx, http.MethodGet, c.nsPath()+"/secrets/"+name, "", nil, s); err != nil {
		return nil, err
	}
	return s, nil
}

// CreateSecret creates s in the namespace. Creating needs the create verb on secrets, which RBAC cannot limit by name.
func (c *Client) CreateSecret(ctx context.Context, s *Secret) error {
	return c.do(ctx, http.MethodPost, c.nsPath()+"/secrets", "", s, nil)
}

// UpdateSecret replaces the Secret s.Metadata.Name (no resourceVersion: the last write wins).
func (c *Client) UpdateSecret(ctx context.Context, s *Secret) error {
	return c.do(ctx, http.MethodPut, c.nsPath()+"/secrets/"+s.Metadata.Name, "", s, nil)
}

// Namespace is the namespace the client works in.
func (c *Client) Namespace() string {
	return c.namespace
}

// ListPods returns the pods that match a label selector, e.g. "app=gnmic".
func (c *Client) ListPods(ctx context.Context, selector string) ([]Pod, error) {
	var list struct {
		Items []Pod `json:"items"`
	}
	path := c.nsPath() + "/pods?" + url.Values{"labelSelector": {selector}}.Encode()
	if err := c.do(ctx, http.MethodGet, path, "", nil, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// Deployment is the part of a Deployment the manager reads: the pod template annotations.
type Deployment struct {
	Spec struct {
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"template"`
	} `json:"spec"`
}

// GetDeployment returns the Deployment name (apps/v1), or ErrNotFound.
func (c *Client) GetDeployment(ctx context.Context, name string) (*Deployment, error) {
	d := &Deployment{}
	if err := c.do(ctx, http.MethodGet, c.appsPath()+"/deployments/"+name, "", nil, d); err != nil {
		return nil, err
	}
	return d, nil
}

// PatchDeployment merges annotations into the pod template of the Deployment name. A changed pod template annotation
// makes the Deployment roll its pods.
func (c *Client) PatchDeployment(ctx context.Context, name string, annotations map[string]string) error {
	patch := map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": annotations,
	}}}}
	return c.do(ctx, http.MethodPatch, c.appsPath()+"/deployments/"+name,
		"application/strategic-merge-patch+json", patch, nil)
}

func (c *Client) appsPath() string {
	return "/apis/apps/v1/namespaces/" + c.namespace
}

func (c *Client) nsPath() string {
	return "/api/v1/namespaces/" + c.namespace
}

// do sends one request. The body is JSON when given; out (when not nil) receives the JSON response. Error messages
// carry the method, path and the start of the API's answer, which names the object but holds no Secret data.
func (c *Client) do(ctx context.Context, method, path, contentType string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	tok, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return fmt.Errorf("service account token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
