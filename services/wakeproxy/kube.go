package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// kube scales one Deployment through the Kubernetes API with the pod's service account. Only the standard library:
// three calls do not need client-go.
type kube struct {
	base   string // https://host:port/apis/apps/v1/namespaces/<ns>/deployments/<name>
	token  string
	client *http.Client
}

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

func inCluster(namespace, deployment string) (*kube, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, fmt.Errorf("not in a cluster (KUBERNETES_SERVICE_HOST is not set)")
	}
	token, err := os.ReadFile(saDir + "/token")
	if err != nil {
		return nil, err
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("no certificate in %s/ca.crt", saDir)
	}
	return &kube{
		base:  "https://" + net.JoinHostPort(host, port) + "/apis/apps/v1/namespaces/" + namespace + "/deployments/" + deployment,
		token: strings.TrimSpace(string(token)),
		client: &http.Client{Timeout: 15 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}},
	}, nil
}

func (k *kube) do(ctx context.Context, method, path, ctype string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, k.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+k.token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s: %.200s", method, path, resp.Status, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (k *kube) Replicas(ctx context.Context) (int, error) {
	var s struct {
		Spec struct {
			Replicas int `json:"replicas"`
		} `json:"spec"`
	}
	err := k.do(ctx, http.MethodGet, "/scale", "", nil, &s)
	return s.Spec.Replicas, err
}

func (k *kube) Scale(ctx context.Context, n int) error {
	body, _ := json.Marshal(map[string]any{"spec": map[string]int{"replicas": n}})
	return k.do(ctx, http.MethodPatch, "/scale", "application/merge-patch+json", body, nil)
}

// pausedAnnotation is set by gpuctl on a Deployment it stopped for a GPU consumer (services/gpuctl/k8s.go).
const pausedAnnotation = "gpu.kratos/paused-replicas"

func (k *kube) Paused(ctx context.Context) (bool, error) {
	var d struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := k.do(ctx, http.MethodGet, "", "", nil, &d); err != nil {
		return false, err
	}
	_, ok := d.Metadata.Annotations[pausedAnnotation]
	return ok, nil
}
