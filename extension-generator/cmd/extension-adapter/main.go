// Command extension-adapter reads a Runtime Conditions Profile and writes, for each Condition of a
// kind that extension-generator made, the Kratix resource request, the Crossplane composite
// resource or the custom resource that the Condition asks for. With --apply, it applies them, reads
// their status back and writes a RuntimeConditionsFulfillment for each fulfilled Condition.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/adapt"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/kube"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `Usage: extension-adapter --profile <file> --catalog <dir> [--namespace <ns>] [--out <file>]
       extension-adapter --profile <file> --catalog <dir> --apply [--namespace <ns>]
           [--context <name>] [--kubeconfig <file>] [--wait <duration>] [--environment <name>]

Reads a Runtime Conditions Profile and the adapter.yaml files that extension-generator
wrote to <dir>. For each Condition of a kind in <dir>, it writes the Kratix resource
request, the Crossplane composite resource or the custom resource as YAML to
stdout or to <file>. It checks each resource as the Kubernetes API server does,
with the CEL rules of the schema.
Conditions of other kinds are skipped. If no Condition has a kind in <dir>,
the output is empty and the exit code is 0.

With --apply, it applies the resources to the cluster instead of printing them,
reads their status back, and writes a RuntimeConditionsFulfillment for each
named Condition whose resource is ready.

Flags:
`

// checksLine is the part of usage that says what the adapter checks.
const checksLine = "It checks each resource as the Kubernetes API server does,\nwith the CEL rules of the schema.\n"

// usageText is usage, but a build without the Kubernetes API server code (the build tag slim)
// says which checks it does not run.
func usageText() string {
	skipped := kube.SkippedChecks()
	if len(skipped) == 0 {
		return usage
	}
	text := "It checks each Condition\nagainst the JSON Schema of its extension, and each resource as the Kubernetes API\nserver does, but this build does not run these checks:\n"
	for _, check := range skipped {
		text += "  - " + string(check) + "\n"
	}
	return strings.Replace(usage, checksLine, text, 1)
}

// applyFlags are the flags that only work with --apply.
var applyFlags = []string{"context", "kubeconfig", "wait", "environment"}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("extension-adapter", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var profile, catalogDir, out, kubeconfig, kubeContext string
	var doApply bool
	var options adapt.Options
	applyOptions := apply.Options{Progress: stdout}
	flags.StringVar(&profile, "profile", "", "the Runtime Conditions Profile to read (required)")
	flags.StringVar(&catalogDir, "catalog", "", "directory that extension-generator wrote to (required)")
	flags.StringVar(&options.Namespace, "namespace", "", "namespace for Namespaced resources; default: none, so kubectl apply -n decides; with --apply: the namespace of the kubeconfig context")
	flags.StringVar(&out, "out", "", "file to write the resources to; default: stdout, or no file with --apply")
	flags.BoolVar(&doApply, "apply", false, "apply the resources to the cluster with server-side apply, read their status and write RuntimeConditionsFulfillments")
	flags.StringVar(&kubeContext, "context", "", "with --apply: the kubeconfig context to use; default: the current context")
	flags.StringVar(&kubeconfig, "kubeconfig", "", "with --apply: the kubeconfig file; default: $KUBECONFIG or ~/.kube/config")
	flags.DurationVar(&applyOptions.Wait, "wait", 0, "with --apply: how long to wait for the resources to be ready, such as 5m; default: 0, read the status once")
	flags.StringVar(&applyOptions.Environment, "environment", "dev", "with --apply: spec.environment of each RuntimeConditionsFulfillment")
	flags.Usage = func() {
		fmt.Fprint(stderr, usageText())
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var withoutApply string
	flags.Visit(func(f *flag.Flag) {
		if !doApply && withoutApply == "" && slices.Contains(applyFlags, f.Name) {
			withoutApply = f.Name
		}
	})
	switch {
	case flags.NArg() > 0:
		fmt.Fprintf(stderr, "error: unexpected argument %q\n", flags.Arg(0))
		return 2
	case profile == "":
		fmt.Fprintln(stderr, "error: --profile is required")
		return 2
	case catalogDir == "":
		fmt.Fprintln(stderr, "error: --catalog is required: the directory that extension-generator wrote to")
		return 2
	case withoutApply != "":
		fmt.Fprintf(stderr, "error: --%s only works with --apply\n", withoutApply)
		return 2
	case applyOptions.Wait < 0:
		fmt.Fprintln(stderr, "error: --wait must not be negative")
		return 2
	}
	if doApply {
		if err := apply.CheckEnvironment(applyOptions.Environment); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
	}

	data, err := os.ReadFile(profile)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	catalog, err := adapt.LoadCatalog(catalogDir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	var cluster apply.Cluster
	if doApply {
		var contextNamespace string
		cluster, contextNamespace, err = connect(kubeconfig, kubeContext)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if options.Namespace == "" {
			options.Namespace = contextNamespace
		}
		if options.Namespace == "" {
			fmt.Fprintln(stderr, "error: --apply needs --namespace, or a namespace in the kubeconfig context: the resources and the RuntimeConditionsFulfillments go there")
			return 2
		}
		applyOptions.Namespace = options.Namespace
	}
	result, err := adapt.Adapt(profile, data, catalog, options)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	for _, skipped := range result.Skipped {
		fmt.Fprintf(stderr, "skipped %s\n", skipped)
	}
	for _, note := range result.Notes {
		fmt.Fprintf(stderr, "note: %s\n", note)
	}
	if doApply {
		if out != "" {
			if err := os.WriteFile(out, result.Data, 0o644); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "wrote %s\n", out)
		}
		return applyAndReport(cluster, result, applyOptions, catalogDir, stdout, stderr)
	}
	if out == "" {
		if _, err := stdout.Write(result.Data); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}
	if err := os.WriteFile(out, result.Data, 0o644); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if len(result.Resources) == 0 {
		fmt.Fprintf(stdout, "wrote %s with no resources: no Condition has a kind from %s\n", out, catalogDir)
		return 0
	}
	fmt.Fprintf(stdout, "wrote %s\n", out)
	for _, resource := range result.Resources {
		fmt.Fprintf(stdout, "  %s %s %s from condition %s\n", resource.APIVersion, resource.Kind, resource.Name, resource.Condition)
	}
	return 0
}

// applyAndReport applies the resources and returns the exit code: 1 when a resource of a
// required Condition failed, or is not ready when --wait is over.
func applyAndReport(cluster apply.Cluster, result adapt.Result, options apply.Options, catalogDir string, stdout, stderr io.Writer) int {
	if len(result.Resources) == 0 {
		fmt.Fprintf(stdout, "applied nothing: no Condition has a kind from %s\n", catalogDir)
		return 0
	}
	report, err := apply.Run(context.Background(), cluster, result, options)
	for _, warning := range report.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", warning)
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	code := 0
	for _, outcome := range report.Outcomes {
		resource := outcome.Resource
		if outcome.NoFulfillment != "" {
			fmt.Fprintf(stderr, "note: condition %s: no %s: %s\n", resource.Condition, apply.FulfillmentKind.Kind, outcome.NoFulfillment)
		}
		var problem string
		switch {
		case outcome.Status.State == apply.Failed:
			problem = "failed"
		case outcome.Status.State == apply.Unknown:
			problem = "has an unknown state"
		case outcome.Status.State == apply.Pending && options.Wait > 0:
			problem = fmt.Sprintf("is not ready after %s", options.Wait)
		}
		switch {
		case problem == "":
		case resource.Optional:
			fmt.Fprintf(stderr, "warning: the resource of optional condition %s %s; the workload can run without it: %s\n", resource.Condition, problem, outcome.Status)
		case outcome.Status.State == apply.Unknown:
			fmt.Fprintf(stderr, "warning: the resource of condition %s %s: %s\n", resource.Condition, problem, outcome.Status)
		default:
			fmt.Fprintf(stderr, "error: the resource of condition %s %s: %s\n", resource.Condition, problem, outcome.Status)
			code = 1
		}
	}
	return code
}
