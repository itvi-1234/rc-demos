package generate

import (
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// writeCatalog writes the extensions of every case in outputCases to dir. folder gives the folder
// of an extension below dir.
func writeCatalog(t *testing.T, dir string, folder func(Extension) string) []Extension {
	t.Helper()
	var all []Extension
	for _, c := range outputCases {
		for _, extension := range generateOnce(t, c).Extensions {
			for name, data := range extension.Files() {
				target := filepath.Join(dir, filepath.FromSlash(folder(extension)), path.Base(name))
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			all = append(all, extension)
		}
	}
	return all
}

// TestDefinitionsWithRC has rc check every generated extension definition: rc checks each
// extension that a profile lists, even when the profile has no conditions. The catalog also holds
// the adapter.yaml and kubernetes-schema.yaml files, which rc must skip. It runs only when rc is
// on PATH.
func TestDefinitionsWithRC(t *testing.T) {
	rc, err := exec.LookPath("rc")
	if err != nil {
		t.Skip("rc is not on PATH")
	}
	catalog := t.TempDir()
	// The same folders as extension-generator writes.
	extensions := writeCatalog(t, catalog, func(extension Extension) string { return path.Dir(extension.Path) })
	for _, extension := range extensions {
		t.Run(extension.Path, func(t *testing.T) {
			profile := filepath.Join(t.TempDir(), "profile.yaml")
			data := "apiVersion: runtimeconditions.io/v1alpha1\nkind: RuntimeConditionsProfile\nmetadata: {name: check}\n" +
				"workload: {uri: https://example.com/workloads/check}\nextensions: [" + extension.ID + "]\nconditions: []\n"
			if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.Command(rc, "profile", "validate", profile, "--catalog", catalog).CombinedOutput(); err != nil {
				t.Errorf("rc rejected %s: %v\n%s", extension.ID, err, output)
			}
		})
	}
}

// checkExtensionScript runs check_extension of the extensions repository on each folder that it
// reads as a JSON list from stdin, and prints the problems of each folder as JSON. Every release
// counts as changed, as in a pull request that adds them, so each one is checked.
const checkExtensionScript = `
import json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from check_extension_pr import check_extension
result = {}
for folder in json.load(sys.stdin):
    releases = set(Path(folder).glob("releases/*/runtimeconditions.extension.yaml"))
    result[folder] = check_extension(Path(folder), releases)
print(json.dumps(result))
`

// TestCheckExtension runs the catalog rules of the extensions repository
// (tooling/common/check_extension_pr.py) on every generated extension. Set RC_EXTENSIONS_DIR to a
// checkout of that repository to run it. It needs Python with the packages of
// tooling/common/requirements.txt; set RC_PYTHON to use another Python than python3. A relative
// path in either variable is read from the extension-generator folder.
func TestCheckExtension(t *testing.T) {
	root := os.Getenv("RC_EXTENSIONS_DIR")
	if root == "" {
		t.Skip("set RC_EXTENSIONS_DIR to a checkout of the extensions repository to run this test")
	}
	if !filepath.IsAbs(root) {
		// go test runs in the package folder, so read a relative path from the extension-generator folder.
		root = filepath.Join(moduleRoot, root)
	}
	tooling := filepath.Join(root, "tooling", "common")
	if _, err := os.Stat(filepath.Join(tooling, "check_extension_pr.py")); err != nil {
		t.Fatalf("RC_EXTENSIONS_DIR must be a checkout of the extensions repository: %v", err)
	}
	python := os.Getenv("RC_PYTHON")
	switch {
	case python == "":
		python = "python3"
	case strings.ContainsRune(python, os.PathSeparator) && !filepath.IsAbs(python):
		// A name such as python3 is looked up on PATH; a relative path is read from the
		// extension-generator folder, as RC_EXTENSIONS_DIR is.
		python = filepath.Join(moduleRoot, python)
	}

	// The catalog keeps each extension in catalog/<owner>/<name>, with each release in
	// releases/<version>. Here the API group is the owner and the kind is the name.
	catalog := filepath.Join(t.TempDir(), "catalog")
	extensions := writeCatalog(t, catalog, func(extension Extension) string {
		folder := path.Dir(extension.Path) // <group>/<kind>/<version>
		return path.Join(path.Dir(folder), "releases", path.Base(folder))
	})
	var folders []string
	seen := map[string]bool{}
	for _, extension := range extensions {
		folder := filepath.Join(catalog, filepath.FromSlash(path.Dir(path.Dir(extension.Path))))
		if !seen[folder] {
			seen[folder] = true
			folders = append(folders, folder)
		}
	}
	input, err := json.Marshal(folders)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(python, "-I", "-c", checkExtensionScript, tooling)
	command.Stdin = strings.NewReader(string(input))
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("%s could not run check_extension: %v\n%s\nMake a Python virtual environment, install %s in it with pip, and set RC_PYTHON to its python.",
			python, err, stderr.String(), filepath.Join(tooling, "requirements.txt"))
	}
	var problems map[string][]string
	if err := json.Unmarshal(output, &problems); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	for _, folder := range folders {
		readme := filepath.Join(folder, "README.md")
		for _, problem := range problems[folder] {
			// The rule that README.md has usage and output examples is not checked: the
			// generator writes no README.md, and the platform team writes one when it
			// publishes the extension to the catalog.
			if strings.HasPrefix(problem, readme+":") {
				continue
			}
			t.Error(problem)
		}
	}
	if !t.Failed() {
		t.Logf("check_extension found no problem in %d extension folders, apart from the README.md rule", len(folders))
	}
}
