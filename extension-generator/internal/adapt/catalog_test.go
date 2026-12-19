package adapt

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
)

// memoryCatalog runs the generator for catalogRuns and keeps its files in memory, by their paths
// below the output directory.
func memoryCatalog(t *testing.T) fstest.MapFS {
	t.Helper()
	files := fstest.MapFS{}
	for _, run := range catalogRuns {
		var inputs []generate.Input
		for _, name := range run.inputs {
			data, err := os.ReadFile(filepath.Join(moduleRoot, name))
			if err != nil {
				t.Fatal(err)
			}
			inputs = append(inputs, generate.Input{Name: name, Data: data})
		}
		result, err := generate.Generate(inputs, generate.Options{IDPrefix: testPrefix, Version: run.version, Renames: run.renames})
		if err != nil {
			t.Fatal(err)
		}
		for _, extension := range result.Extensions {
			for name, data := range extension.Files() {
				files[name] = &fstest.MapFile{Data: data, Mode: 0o644}
			}
		}
	}
	return files
}

// TestLoadCatalogFS checks that a catalog read from memory gives the same resources as the same
// files read from disk.
func TestLoadCatalogFS(t *testing.T) {
	files := memoryCatalog(t)
	fromMemory, err := LoadCatalogFS(files)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, file := range files {
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, file.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fromDisk, err := LoadCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(fromMemory.adapters) != len(fromDisk.adapters) || len(fromMemory.adapters) == 0 {
		t.Fatalf("%d adapters from memory, %d from disk", len(fromMemory.adapters), len(fromDisk.adapters))
	}
	for _, c := range profileCases {
		path := filepath.Join(moduleRoot, "testdata/profiles", c.name+"-valid.yaml")
		memory := adaptFile(t, fromMemory, path, Options{})
		disk := adaptFile(t, fromDisk, path, Options{})
		if !bytes.Equal(memory.Data, disk.Data) || len(memory.Data) == 0 {
			t.Errorf("%s: from memory:\n%s\nfrom disk:\n%s", c.name, memory.Data, disk.Data)
		}
	}

	// A catalog from memory has no directory, so messages call it the catalog.
	result, err := Adapt("profile.yaml", profile("demo", "", "  - name: queue\n    kind: cache\n    interface: {type: v1}\n"), fromMemory, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Skipped) != 1 || result.Skipped[0] != "condition queue: kind cache has no adapter in the catalog" {
		t.Errorf("skipped %q", result.Skipped)
	}
	_, err = Adapt("profile.yaml", profile("demo", "", redisCondition), fromMemory, Options{})
	if err == nil || !strings.Contains(err.Error(), "that is in the catalog; the catalog has") {
		t.Errorf("got %v", err)
	}
}

// TestLoadCatalogFSErrors checks that messages name a file by its path in the file system, and
// that LoadCatalog names it by its path on disk.
func TestLoadCatalogFSErrors(t *testing.T) {
	files := memoryCatalog(t)
	const folder = "platform.demoteam.io/redis/0.1.0/"
	only := func(names ...string) fstest.MapFS {
		kept := fstest.MapFS{}
		for _, name := range names {
			kept[folder+name] = files[folder+name]
		}
		return kept
	}
	for _, c := range []struct {
		name  string
		files fstest.MapFS
		want  string
	}{
		{"empty", fstest.MapFS{}, "no adapter.yaml found in the catalog; write the catalog with extension-generator first"},
		{"no definition", only(generate.AdapterFile, generate.KubernetesSchemaFile),
			folder + "adapter.yaml needs the extension definition next to it: open " + folder + "runtimeconditions.extension.yaml: file does not exist"},
		{"no schema", only(generate.AdapterFile, generate.DefinitionFile),
			folder + "adapter.yaml needs kubernetes-schema.yaml next to it"},
		{"empty adapter", fstest.MapFS{folder + generate.AdapterFile: &fstest.MapFile{}},
			folder + "adapter.yaml: the file is empty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := LoadCatalogFS(c.files); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}

	dir := t.TempDir()
	adapter := filepath.Join(dir, filepath.FromSlash(folder), generate.AdapterFile)
	if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, files[folder+generate.AdapterFile].Data, 0o644); err != nil {
		t.Fatal(err)
	}
	want := adapter + " needs the extension definition next to it: open " + filepath.Join(filepath.Dir(adapter), generate.DefinitionFile) + ": "
	if _, err := LoadCatalog(dir); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want %q", err, want)
	}
	missing := filepath.Join(dir, "missing")
	if _, err := LoadCatalog(missing); err == nil || !strings.Contains(err.Error(), "lstat "+missing+": ") {
		t.Errorf("missing directory: got %v", err)
	}
	if _, err := LoadCatalog(adapter); err == nil || err.Error() != "no "+generate.AdapterFile+" found in "+adapter+"; write the catalog with extension-generator first" {
		t.Errorf("a file instead of a directory: got %v", err)
	}
	if _, err := LoadCatalog(dir + "/platform.demoteam.io/"); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "platform.demoteam.io", "redis")) {
		t.Errorf("directory with a trailing slash: got %v", err)
	}
}
