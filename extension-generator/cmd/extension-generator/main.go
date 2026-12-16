// Command extension-generator reads Kratix Promises, Crossplane v2 XRDs and CustomResourceDefinitions
// and writes one Runtime Conditions extension definition for each of them to a local directory.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type fileList []string

func (f *fileList) String() string     { return strings.Join(*f, ",") }
func (f *fileList) Set(v string) error { *f = append(*f, v); return nil }

const usage = `Usage: extension-generator --from <file> [--from <file>...] --out <dir> --id-prefix <https url> [--kind <name>] [--version <semver>] [--rename <field>=<new name>...]

Reads Kratix Promises, Crossplane v2 XRDs and CustomResourceDefinitions and writes one
Runtime Conditions extension definition for each to
<dir>/<group>/<kind>/<version>/runtimeconditions.extension.yaml.
Its id is <https url>/<group>/<kind>/<version>/runtimeconditions.extension.yaml.
Next to it, adapter.yaml tells extension-adapter which resource a Condition becomes,
and kubernetes-schema.yaml holds the Kubernetes schema that extension-adapter checks it with.

Flags:
`

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("extension-generator", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var from fileList
	var options generate.Options
	var out string
	flags.Var(&from, "from", "a YAML file with one or more Kratix Promises, Crossplane v2 XRDs or CustomResourceDefinitions (repeatable)")
	flags.StringVar(&out, "out", "", "directory to write the extension definitions to (required)")
	flags.StringVar(&options.IDPrefix, "id-prefix", "", "https URL under which the platform publishes its extensions (required)")
	flags.StringVar(&options.Kind, "kind", "", "kind name to use instead of <group>.<kind>; only with one Promise, XRD or CRD")
	flags.StringVar(&options.Version, "version", "", "extension version; default: the Promise label kratix.io/promise-version without its leading v")
	flags.Func("rename", "give a field directly under spec another name in a Condition, such as type=networkType (repeatable)", func(value string) error {
		rename, err := generate.ParseRename(value)
		if err != nil {
			return err
		}
		options.Renames = append(options.Renames, rename)
		return nil
	})
	flags.Usage = func() {
		fmt.Fprint(stderr, usage)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	switch {
	case flags.NArg() > 0:
		fmt.Fprintf(stderr, "error: unexpected argument %q\n", flags.Arg(0))
		return 2
	case len(from) == 0:
		fmt.Fprintln(stderr, "error: --from is required")
		return 2
	case out == "":
		fmt.Fprintln(stderr, "error: --out is required")
		return 2
	case options.IDPrefix == "":
		fmt.Fprintln(stderr, "error: --id-prefix is required: the https URL under which the platform publishes its extensions")
		return 2
	}

	var inputs []generate.Input
	for _, name := range from {
		data, err := os.ReadFile(name)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		inputs = append(inputs, generate.Input{Name: name, Data: data})
	}
	result, err := generate.Generate(inputs, options)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", warning)
	}
	for _, extension := range result.Extensions {
		for file := range extension.Files() {
			if !filepath.IsLocal(filepath.FromSlash(file)) {
				fmt.Fprintf(stderr, "error: %s would be written outside %s\n", file, out)
				return 1
			}
		}
	}
	for _, extension := range result.Extensions {
		target := filepath.Join(out, filepath.FromSlash(extension.Path))
		adapter := filepath.Join(out, filepath.FromSlash(extension.AdapterPath))
		for _, name := range []string{extension.Path, extension.AdapterPath, extension.SchemaPath} {
			file, data := filepath.Join(out, filepath.FromSlash(name)), extension.Files()[name]
			if existing, err := os.ReadFile(file); err == nil && !bytes.Equal(existing, data) {
				fmt.Fprintf(stderr, "warning: %s changed; if it was already published, use a new --version\n", file)
			}
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
			if err := os.WriteFile(file, data, 0o644); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
		}
		fmt.Fprintf(stdout, "wrote %s\n  kind:    %s\n  id:      %s\n  adapter: %s\n", target, extension.Kind, extension.ID, adapter)
	}
	return 0
}
