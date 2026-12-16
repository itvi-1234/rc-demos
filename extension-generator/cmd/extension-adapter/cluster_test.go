package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TestUnreachableClusterLogsNothing checks that client-go prints no log line of its own when the
// cluster cannot be reached. The tool prints the error itself.
func TestUnreachableClusterLogsNothing(t *testing.T) {
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	data := `apiVersion: v1
kind: Config
clusters:
  - name: closed
    cluster: {server: "https://127.0.0.1:1"}
users:
  - name: someone
    user: {token: not-a-secret}
contexts:
  - name: closed
    context: {cluster: closed, user: someone, namespace: shop}
current-context: closed
`
	if err := os.WriteFile(kubeconfig, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = writer
	cluster, namespace, err := connectKubeconfig(kubeconfig, "")
	var mappingErr error
	if err == nil {
		_, mappingErr = cluster.Mapper.RESTMapping(schema.GroupKind{Group: "platform.example.com", Kind: "Redis"}, "v1alpha1")
	}
	os.Stderr = stderr
	writer.Close()
	logged, _ := io.ReadAll(reader)

	if err != nil || namespace != "shop" {
		t.Fatalf("namespace %q, error %v", namespace, err)
	}
	if mappingErr == nil {
		t.Error("expected an error from a cluster that cannot be reached")
	}
	if len(logged) > 0 {
		t.Errorf("client-go wrote to stderr:\n%s", logged)
	}
}
