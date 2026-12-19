package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply/fakecluster"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
)

const (
	moduleRoot = "../.."
	prefix     = "https://platform.example.com/extensions"
)

func runTool(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// catalog writes the extension files of the Kratix Redis Promise, the Crossplane RedisCache XRD
// and the Queue XRD with CEL rules, as extension-generator does.
func catalog(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, run := range []struct{ input, version string }{
		{"../kratix/manifests/promises/redis.yaml", ""},
		{"../crossplane/manifests/platform/xrd-redis-cache.yaml", "0.1.0"},
		{"testdata/inputs/kubernetes-rules-xrd.yaml", "1.2.3"},
	} {
		data, err := os.ReadFile(filepath.Join(moduleRoot, run.input))
		if err != nil {
			t.Fatal(err)
		}
		result, err := generate.Generate([]generate.Input{{Name: run.input, Data: data}}, generate.Options{IDPrefix: prefix, Version: run.version})
		if err != nil {
			t.Fatal(err)
		}
		for _, extension := range result.Extensions {
			for name, content := range extension.Files() {
				target := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, content, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return dir
}

func TestUsageErrors(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, "--profile is required"},
		{[]string{"--catalog", "out"}, "--profile is required"},
		{[]string{"--profile", "p.yaml"}, "--catalog is required"},
		{[]string{"--profile", "p.yaml", "--catalog", "out", "extra"}, `unexpected argument "extra"`},
		{[]string{"--unknown"}, "flag provided but not defined: -unknown"},
	}
	for _, c := range cases {
		code, _, stderr := runTool(t, c.args...)
		if code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: exit code %d, stderr %q; want exit code 2 and %q", c.args, code, stderr, c.want)
		}
	}
	if code, _, stderr := runTool(t, "--help"); code != 0 || !strings.Contains(stderr, "Usage: extension-adapter") {
		t.Errorf("--help: exit code %d, stderr %q", code, stderr)
	}
}

func TestWritesToStdout(t *testing.T) {
	code, stdout, stderr := runTool(t,
		"--profile", filepath.Join(moduleRoot, "testdata/profiles/kratix-redis-valid.yaml"),
		"--catalog", catalog(t), "--namespace", "demo")
	if code != 0 || stderr != "" {
		t.Fatalf("exit code %d, stderr %q", code, stderr)
	}
	for _, want := range []string{"apiVersion: platform.demoteam.io/v1alpha1\nkind: Redis\n", "  namespace: demo\n", "spec:\n  size: small\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout has no %q:\n%s", want, stdout)
		}
	}
}

func TestWritesToFileAndSkips(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.yaml")
	data := `apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsProfile
metadata: {name: shop}
workload: {uri: https://example.com/workloads/shop}
extensions:
  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2
  - https://platform.example.com/extensions/crossplane.demoteam.io/rediscache:0.1.0
conditions:
  - name: session-store
    kind: cache
    interface: {type: redis}
  - name: cache
    kind: crossplane.demoteam.io.rediscache
    interface: {type: v1alpha1, size: large}
`
	if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "resources.yaml")
	code, stdout, stderr := runTool(t, "--profile", profile, "--catalog", catalog(t), "--out", out)
	if code != 0 {
		t.Fatalf("exit code %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stderr, "skipped condition session-store: kind cache has no adapter in") {
		t.Errorf("stderr %q", stderr)
	}
	if want := "wrote " + out + "\n  crossplane.demoteam.io/v1alpha1 RedisCache shop-cache from condition cache\n"; stdout != want {
		t.Errorf("stdout %q, want %q", stdout, want)
	}
	written, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(written), "kind: RedisCache\n") || !strings.Contains(string(written), "size: large\n") {
		t.Errorf("%s: %v\n%s", out, err, written)
	}
}

// TestNoConditionFromCatalog checks that a Profile with no kind from the catalog is not an error:
// the output is empty, and the skipped Conditions are listed on stderr.
func TestNoConditionFromCatalog(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.yaml")
	data := `apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsProfile
metadata: {name: shop}
workload: {uri: https://example.com/workloads/shop}
extensions:
  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2
conditions:
  - name: session-store
    kind: cache
    interface: {type: redis}
`
	if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	catalogDir := catalog(t)
	code, stdout, stderr := runTool(t, "--profile", profile, "--catalog", catalogDir)
	if code != 0 || stdout != "" || !strings.Contains(stderr, "skipped condition session-store: kind cache has no adapter in") {
		t.Errorf("stdout: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	out := filepath.Join(dir, "resources.yaml")
	code, stdout, _ = runTool(t, "--profile", profile, "--catalog", catalogDir, "--out", out)
	if want := "wrote " + out + " with no resources: no Condition has a kind from " + catalogDir + "\n"; code != 0 || stdout != want {
		t.Errorf("--out: exit code %d, stdout %q, want %q", code, stdout, want)
	}
	if written, err := os.ReadFile(out); err != nil || len(written) != 0 {
		t.Errorf("%s: %v, %q", out, err, written)
	}
}

func TestErrorWritesNothing(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources.yaml")
	code, stdout, stderr := runTool(t,
		"--profile", filepath.Join(moduleRoot, "testdata/profiles/crossplane-redis-cache-invalid.yaml"),
		"--catalog", catalog(t), "--out", out)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "error: ") || !strings.Contains(stderr, "condition cache: interface does not match") {
		t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("%s was written: %v", out, err)
	}
	code, _, stderr = runTool(t, "--profile", filepath.Join(moduleRoot, "testdata/profiles/kratix-redis-valid.yaml"), "--catalog", t.TempDir())
	if code != 1 || !strings.Contains(stderr, "no adapter.yaml found") {
		t.Errorf("empty catalog: exit code %d, stderr %q", code, stderr)
	}
}

// TestYAMLErrorLine checks that a YAML syntax error names the line of the problem, counted from 1,
// also when the parser of yaml.v3 finds it.
func TestYAMLErrorLine(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile.yaml")
	lines := []string{"apiVersion: runtimeconditions.io/v1alpha1", "kind: RuntimeConditionsProfile", "metadata:", "  name: shop", "conditions:", "  - name: queue", "    interface: [unclosed", "  - b: c", ""}
	if err := os.WriteFile(profile, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("yaml: line %d: did not find expected ',' or ']'", slices.Index(lines, "    interface: [unclosed")+1)
	code, stdout, stderr := runTool(t, "--profile", profile, "--catalog", catalog(t))
	if code != 1 || stdout != "" || !strings.Contains(stderr, want) {
		t.Errorf("exit code %d, stdout %q, stderr %q; want %q", code, stdout, stderr, want)
	}
}

// TestCELRulesAndNotes checks that a CEL rule stops the tool, and that a rule it cannot check is
// listed on stderr.
func TestCELRulesAndNotes(t *testing.T) {
	dir := t.TempDir()
	catalogDir := catalog(t)
	write := func(spec string) string {
		profile := filepath.Join(dir, "profile.yaml")
		data := "apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata: {name: shop}\n" +
			"workload: {uri: https://example.com/workloads/shop}\nextensions:\n  - " + prefix + "/messaging.example.com/queue:1.2.3\n" +
			"conditions:\n  - name: queue\n    kind: messaging.example.com.queue\n    interface: {type: v1beta1" + spec + "}\n"
		if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		return profile
	}
	code, stdout, stderr := runTool(t, "--profile", write(", minReplicas: 5, maxReplicas: 3"), "--catalog", catalogDir)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "error: ") || !strings.Contains(stderr, "the Kubernetes API server would reject the Queue resource: interface: Invalid value: minReplicas must not be more than maxReplicas.") {
		t.Errorf("CEL rule: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = runTool(t, "--profile", write(", region: eu"), "--catalog", catalogDir)
	if code != 0 || !strings.Contains(stdout, "kind: Queue\n") || !strings.Contains(stderr, `note: condition queue: did not check the rule "region cannot change" (self == oldSelf) on spec.region of Queue v1beta1`) {
		t.Errorf("transition rule: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestApplyFlagErrors(t *testing.T) {
	profile := filepath.Join(moduleRoot, "testdata/profiles/kratix-redis-valid.yaml")
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--context", "kind-x"}, "--context only works with --apply"},
		{[]string{"--wait", "1m"}, "--wait only works with --apply"},
		{[]string{"--environment", "prod"}, "--environment only works with --apply"},
		{[]string{"--kubeconfig", "k"}, "--kubeconfig only works with --apply"},
		{[]string{"--apply", "--wait", "-1s"}, "--wait must not be negative"},
		{[]string{"--apply", "--environment", "Prod"}, `--environment "Prod" must have only lower case letters`},
	}
	for _, c := range cases {
		args := append([]string{"--profile", profile, "--catalog", "out"}, c.args...)
		code, _, stderr := runTool(t, args...)
		if code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: exit code %d, stderr %q; want exit code 2 and %q", c.args, code, stderr, c.want)
		}
	}
}

var (
	kratixRedis = fakecluster.Kind{GVK: schema.GroupVersionKind{Group: "platform.demoteam.io", Version: "v1alpha1", Kind: "Redis"}, Plural: "redis", Namespaced: true}
	redisCache  = fakecluster.Kind{GVK: schema.GroupVersionKind{Group: "crossplane.demoteam.io", Version: "v1alpha1", Kind: "RedisCache"}, Plural: "rediscaches", Namespaced: true}
)

// fakeConnect makes the tool use the fake cluster, with contextNamespace as the namespace of the
// kubeconfig context.
func fakeConnect(t *testing.T, cluster *fakecluster.Cluster, contextNamespace string) {
	t.Helper()
	previous := connect
	connect = func(kubeconfig, contextName string) (apply.Cluster, string, error) {
		if contextName != "kind-test" {
			t.Errorf("context %q, want kind-test", contextName)
		}
		return cluster.Cluster, contextNamespace, nil
	}
	t.Cleanup(func() { connect = previous })
}

func applyProfile(t *testing.T, optional bool) string {
	t.Helper()
	profile := filepath.Join(t.TempDir(), "profile.yaml")
	data := fmt.Sprintf(`apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsProfile
metadata: {name: shop}
workload: {uri: https://example.com/workloads/shop}
extensions:
  - %[1]s/platform.demoteam.io/redis:0.1.0
  - %[1]s/crossplane.demoteam.io/rediscache:0.1.0
conditions:
  - name: cache
    kind: platform.demoteam.io.redis
    interface: {type: v1alpha1, size: small}
  - name: sessions
    kind: crossplane.demoteam.io.rediscache
    optional: %[2]v
    interface: {type: v1alpha1, size: medium}
`, prefix, optional)
	if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestApply(t *testing.T) {
	catalogDir := catalog(t)
	reconciled := fakecluster.WithConditions(fakecluster.Condition("Reconciled", "True", "Reconciled", "Reconciled"))
	broken := fakecluster.WithConditions(fakecluster.Condition("Synced", "False", "ReconcileError", "function failed"))
	creating := fakecluster.WithConditions(fakecluster.Condition("Ready", "False", "Creating", "Unready resources: redis"))

	t.Run("ready and failed optional", func(t *testing.T) {
		cluster := fakecluster.New([]fakecluster.Kind{kratixRedis, redisCache, fakecluster.Fulfillment})
		cluster.Statuses["shop-cache"] = []map[string]any{reconciled}
		cluster.Statuses["shop-sessions"] = []map[string]any{broken}
		fakeConnect(t, cluster, "from-context")
		code, stdout, stderr := runTool(t, "--profile", applyProfile(t, true), "--catalog", catalogDir, "--apply", "--context", "kind-test", "--wait", "1s")
		if code != 0 {
			t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		for _, want := range []string{
			"applied platform.demoteam.io/v1alpha1 Redis from-context/shop-cache from condition cache\n",
			"wrote RuntimeConditionsFulfillment from-context/shop-cache-dev-extension-adapter for condition cache\n",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("stdout has no %q:\n%s", want, stdout)
			}
		}
		if want := "warning: the resource of optional condition sessions failed; the workload can run without it: failed (Synced: ReconcileError): function failed\n"; stderr != want {
			t.Errorf("stderr %q, want %q", stderr, want)
		}
		if len(cluster.Objects(fakecluster.Fulfillment, "from-context")) != 1 {
			t.Error("want one Fulfillment, in the namespace of the context")
		}
	})

	t.Run("failed required", func(t *testing.T) {
		cluster := fakecluster.New([]fakecluster.Kind{kratixRedis, redisCache, fakecluster.Fulfillment})
		cluster.Statuses["shop-cache"] = []map[string]any{reconciled}
		cluster.Statuses["shop-sessions"] = []map[string]any{broken}
		fakeConnect(t, cluster, "")
		code, _, stderr := runTool(t, "--profile", applyProfile(t, false), "--catalog", catalogDir, "--apply", "--context", "kind-test", "--namespace", "shop")
		if code != 1 || !strings.Contains(stderr, "error: the resource of condition sessions failed: failed (Synced: ReconcileError): function failed") {
			t.Errorf("exit code %d, stderr %q", code, stderr)
		}
	})

	t.Run("not ready in time", func(t *testing.T) {
		cluster := fakecluster.New([]fakecluster.Kind{kratixRedis, redisCache, fakecluster.Fulfillment})
		cluster.Statuses["shop-cache"] = []map[string]any{reconciled}
		cluster.Statuses["shop-sessions"] = []map[string]any{creating}
		fakeConnect(t, cluster, "")
		code, _, stderr := runTool(t, "--profile", applyProfile(t, false), "--catalog", catalogDir, "--apply", "--context", "kind-test", "--namespace", "shop", "--wait", "10ms")
		if code != 1 || !strings.Contains(stderr, "error: the resource of condition sessions is not ready after 10ms: pending (Ready: Creating): Unready resources: redis") {
			t.Errorf("exit code %d, stderr %q", code, stderr)
		}
		// Without --wait, a resource that is not ready yet is not an error.
		code, stdout, stderr := runTool(t, "--profile", applyProfile(t, false), "--catalog", catalogDir, "--apply", "--context", "kind-test", "--namespace", "shop")
		if code != 0 || stderr != "" || !strings.Contains(stdout, "RedisCache shop/shop-sessions is pending (Ready: Creating): Unready resources: redis\n") {
			t.Errorf("no wait: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	t.Run("no Fulfillment CRD", func(t *testing.T) {
		cluster := fakecluster.New([]fakecluster.Kind{kratixRedis, redisCache})
		cluster.Statuses["shop-cache"] = []map[string]any{reconciled}
		cluster.Statuses["shop-sessions"] = []map[string]any{reconciled}
		fakeConnect(t, cluster, "")
		code, _, stderr := runTool(t, "--profile", applyProfile(t, false), "--catalog", catalogDir, "--apply", "--context", "kind-test", "--namespace", "shop")
		if code != 0 || !strings.Contains(stderr, "warning: the cluster does not serve RuntimeConditionsFulfillment (runtimeconditions.io/v1alpha1)") {
			t.Errorf("exit code %d, stderr %q", code, stderr)
		}
		if len(cluster.Objects(kratixRedis, "shop")) != 1 {
			t.Error("the resource was not applied")
		}
	})

	// With --apply, --out is written before the tool talks to the cluster, so it stays when the
	// apply fails.
	t.Run("out with a rejected dry run", func(t *testing.T) {
		cluster := fakecluster.New([]fakecluster.Kind{kratixRedis, redisCache, fakecluster.Fulfillment})
		cluster.RejectDryRun = "shop-sessions"
		fakeConnect(t, cluster, "")
		out := filepath.Join(t.TempDir(), "out.yaml")
		code, stdout, stderr := runTool(t, "--profile", applyProfile(t, false), "--catalog", catalogDir, "--apply", "--context", "kind-test", "--namespace", "shop", "--out", out)
		if code != 1 || !strings.Contains(stderr, "in a dry run, so nothing was applied") || stdout != "wrote "+out+"\n" {
			t.Errorf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if data, err := os.ReadFile(out); err != nil || !strings.Contains(string(data), "name: shop-sessions") {
			t.Errorf("--out file: %v\n%s", err, data)
		}
		if len(cluster.Objects(kratixRedis, "shop")) != 0 {
			t.Error("a resource was applied")
		}
	})

	t.Run("no namespace", func(t *testing.T) {
		cluster := fakecluster.New([]fakecluster.Kind{kratixRedis, redisCache, fakecluster.Fulfillment})
		fakeConnect(t, cluster, "")
		code, _, stderr := runTool(t, "--profile", applyProfile(t, false), "--catalog", catalogDir, "--apply", "--context", "kind-test")
		if code != 2 || !strings.Contains(stderr, "error: --apply needs --namespace, or a namespace in the kubeconfig context") {
			t.Errorf("exit code %d, stderr %q", code, stderr)
		}
	})
}

// TestUsageChecks checks that the usage text says what this build checks: the normal build runs
// the Kubernetes checks, the build with the tag slim lists the checks it skips.
func TestUsageChecks(t *testing.T) {
	if !strings.Contains(usage, checksLine) {
		t.Fatalf("usage has no %q", checksLine)
	}
	_, _, stderr := runTool(t, "--help")
	full := len(kube.SkippedChecks()) == 0
	if strings.Contains(stderr, checksLine) != full {
		t.Errorf("full build %v, usage:\n%s", full, stderr)
	}
	for _, check := range kube.SkippedChecks() {
		if !strings.Contains(stderr, string(check)) {
			t.Errorf("usage does not name the skipped check %s:\n%s", check, stderr)
		}
	}
}
