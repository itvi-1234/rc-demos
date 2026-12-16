package main

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	repoRoot   = "../../.."
	moduleRoot = "../.."
	prefix     = "https://platform.example.com/extensions"
)

func runTool(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestUsageErrors(t *testing.T) {
	out := t.TempDir()
	cases := []struct {
		args []string
		want string
	}{
		{nil, "--from is required"},
		{[]string{"--from", "x.yaml"}, "--out is required"},
		{[]string{"--out", out}, "--from is required"},
		{[]string{"--from", "x.yaml", "--out", out}, "--id-prefix is required"},
		{[]string{"--from", "x.yaml", "--out", out, "extra"}, `unexpected argument "extra"`},
		{[]string{"--unknown"}, "flag provided but not defined: -unknown"},
		{[]string{"--rename", "type"}, `--rename "type" must be <field>=<new name>`},
	}
	for _, c := range cases {
		code, _, stderr := runTool(t, c.args...)
		if code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: exit code %d, stderr %q; want exit code 2 and %q", c.args, code, stderr, c.want)
		}
	}
}

func TestErrorWritesNothing(t *testing.T) {
	out := t.TempDir()
	code, stdout, stderr := runTool(t,
		"--from", filepath.Join(repoRoot, "kratix/manifests/promises/redis.yaml"),
		"--from", filepath.Join(moduleRoot, "testdata/errors/legacy-cluster-xrd.yaml"),
		"--out", out, "--id-prefix", prefix)
	if code != 1 || !strings.Contains(stderr, "LegacyCluster") || stdout != "" {
		t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	entries, err := os.ReadDir(out)
	if err != nil || len(entries) != 0 {
		t.Fatalf("output directory is not empty: %v %v", entries, err)
	}
}

func TestWritesFilesAndWarnings(t *testing.T) {
	out := t.TempDir()
	code, stdout, stderr := runTool(t,
		"--from", filepath.Join(moduleRoot, "testdata/inputs/nested-xrd.yaml"),
		"--out", out, "--id-prefix", prefix, "--version", "0.1.0")
	if code != 0 {
		t.Fatalf("exit code %d: %s", code, stderr)
	}
	target := filepath.Join(out, "apps.example.com/webservice/0.1.0/runtimeconditions.extension.yaml")
	for _, file := range []string{target, filepath.Join(out, "apps.example.com/webservice/0.1.0/adapter.yaml"), filepath.Join(out, "apps.example.com/webservice/0.1.0/kubernetes-schema.yaml")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(stdout, "kind:    apps.example.com.webservice") || !strings.Contains(stderr, "warning: ") {
		t.Errorf("stdout %q, stderr %q", stdout, stderr)
	}
	// A second run with other content for the same release says so.
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, stderr = runTool(t,
		"--from", filepath.Join(moduleRoot, "testdata/inputs/nested-xrd.yaml"),
		"--out", out, "--id-prefix", prefix, "--version", "0.1.0")
	if !strings.Contains(stderr, "changed; if it was already published, use a new --version") {
		t.Errorf("no warning about a changed release: %s", stderr)
	}
}

// TestRename checks that --rename reaches the generator and that adapter.yaml records it.
func TestRename(t *testing.T) {
	out := t.TempDir()
	args := []string{"--from", filepath.Join(moduleRoot, "testdata/inputs/spec-type-xrd.yaml"), "--out", out, "--id-prefix", prefix, "--version", "0.1.0"}
	if code, _, stderr := runTool(t, args...); code != 1 || !strings.Contains(stderr, "--rename type=<new name>") {
		t.Errorf("without --rename: exit code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := runTool(t, append(args, "--rename", "type=networkType")...); code != 0 {
		t.Fatalf("exit code %d: %s", code, stderr)
	}
	adapter, err := os.ReadFile(filepath.Join(out, "net.example.com/network/0.1.0/adapter.yaml"))
	if err != nil || !strings.Contains(string(adapter), "interfaceField: networkType\n    specField: type\n") {
		t.Errorf("adapter.yaml: %v\n%s", err, adapter)
	}
}

// TestEndToEndWithRC generates extensions from the four Kratix and Crossplane inputs of this
// repository and six fixtures, then checks profiles that use them with
// "rc profile validate --catalog". It runs only when rc is on PATH.
func TestEndToEndWithRC(t *testing.T) {
	rc, err := exec.LookPath("rc")
	if err != nil {
		t.Skip("rc is not on PATH")
	}
	out := t.TempDir()
	runs := [][]string{
		{
			"--from", filepath.Join(repoRoot, "kratix/manifests/promises/redis.yaml"),
			"--from", filepath.Join(repoRoot, "kratix/manifests/promises/application-release.yaml"),
			"--from", filepath.Join(moduleRoot, "testdata/inputs/postgresql-promise.yaml"),
			"--from", filepath.Join(moduleRoot, "testdata/inputs/free-form-promise.yaml"),
		},
		{
			"--from", filepath.Join(repoRoot, "crossplane/manifests/platform/xrd-redis-cache.yaml"),
			"--from", filepath.Join(repoRoot, "crossplane/manifests/platform/xrd-application-release.yaml"),
			"--from", filepath.Join(moduleRoot, "testdata/inputs/edge-cases-xrd.yaml"),
			"--from", filepath.Join(moduleRoot, "testdata/inputs/yaml11-xrd.yaml"),
			"--version", "0.1.0",
		},
		{"--from", filepath.Join(moduleRoot, "testdata/inputs/plain-crd.yaml"), "--version", "0.3.0"},
		{"--from", filepath.Join(moduleRoot, "testdata/inputs/spec-type-xrd.yaml"), "--version", "0.1.0", "--rename", "type=networkType"},
	}
	for _, args := range runs {
		if code, _, stderr := runTool(t, append(args, "--out", out, "--id-prefix", prefix)...); code != 0 {
			t.Fatalf("extension-generator failed: %s", stderr)
		}
	}

	// rc reads every YAML file in the catalog, so the adapter.yaml and kubernetes-schema.yaml
	// files must not disturb it.
	for _, name := range []string{"adapter.yaml", "kubernetes-schema.yaml"} {
		if files, err := filepath.Glob(filepath.Join(out, "*/*/*", name)); err != nil || len(files) != 10 {
			t.Fatalf("want 10 %s files in the catalog, found %d: %v", name, len(files), err)
		}
	}

	profiles, err := filepath.Glob(filepath.Join(moduleRoot, "testdata/profiles/*.yaml"))
	if err != nil || len(profiles) == 0 {
		t.Fatalf("no profiles: %v", err)
	}
	for _, profile := range profiles {
		name := filepath.Base(profile)
		t.Run(name, func(t *testing.T) {
			output, err := exec.Command(rc, "profile", "validate", profile, "--catalog", out).CombinedOutput()
			switch {
			case strings.HasSuffix(name, "-valid.yaml"):
				if err != nil {
					t.Errorf("rc rejected a valid profile: %v\n%s", err, output)
				}
			case strings.HasSuffix(name, "-invalid.yaml"):
				if err == nil {
					t.Errorf("rc accepted an invalid profile:\n%s", output)
				} else if expect := expected(t, profile); !strings.Contains(string(output), expect) {
					t.Errorf("rc output does not mention %q:\n%s", expect, output)
				}
			default:
				t.Fatalf("profile names end in -valid.yaml or -invalid.yaml")
			}
		})
	}
}

// TestGoldenDefinitionsWithRC has rc check every golden extension definition: rc checks each
// extension that a profile lists, even when the profile has no conditions. The golden folders also
// hold adapter.yaml and kubernetes-schema.yaml files, which rc must skip. It runs only when rc is on PATH.
func TestGoldenDefinitionsWithRC(t *testing.T) {
	rc, err := exec.LookPath("rc")
	if err != nil {
		t.Skip("rc is not on PATH")
	}
	golden := filepath.Join(moduleRoot, "testdata/golden")
	definitions, err := filepath.Glob(filepath.Join(golden, "*/*/*/*/runtimeconditions.extension.yaml"))
	if err != nil || len(definitions) == 0 {
		t.Fatalf("no golden definitions: %v", err)
	}
	for _, definition := range definitions {
		relative, _ := filepath.Rel(golden, definition)
		id := prefix + "/" + filepath.ToSlash(relative[strings.Index(relative, string(filepath.Separator))+1:])
		t.Run(relative, func(t *testing.T) {
			profile := filepath.Join(t.TempDir(), "profile.yaml")
			data := "apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata: {name: check}\n" +
				"workload: {uri: https://example.com/workloads/check}\nextensions: [" + id + "]\nconditions: []\n"
			if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.Command(rc, "profile", "validate", profile, "--catalog", golden).CombinedOutput(); err != nil {
				t.Errorf("rc rejected %s: %v\n%s", id, err, output)
			}
		})
	}
}

// expected reads the "# expect: <text>" line of an invalid profile.
func expected(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if text, ok := strings.CutPrefix(scanner.Text(), "# expect: "); ok {
			return text
		}
	}
	t.Fatalf("%s has no # expect: line", path)
	return ""
}
