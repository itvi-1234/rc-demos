// Package apply sends the resources that extension-adapter made to a Kubernetes cluster, reads
// their status back, and reports each Condition that the platform fulfilled as a
// RuntimeConditionsFulfillment.
package apply

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/adapt"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
)

// FieldManager is the field manager of every server-side apply that the tool makes.
const FieldManager = "extension-adapter"

// The RuntimeConditionsFulfillment kind, from the runtime-conditions-crd chart.
var FulfillmentKind = schema.GroupVersionKind{Group: "runtimeconditions.io", Version: "v1alpha1", Kind: "RuntimeConditionsFulfillment"}

// Labels and values on each RuntimeConditionsFulfillment that the tool writes.
const (
	LabelManagedBy = "app.kubernetes.io/managed-by"
	// adapterName is the adapter part of each RuntimeConditionsFulfillment name, as the CRD
	// suggests: <profile>-<condition>-<environment>-<adapter>.
	adapterName = "extension-adapter"
)

// Cluster is the connection to a Kubernetes cluster.
type Cluster struct {
	Dynamic dynamic.Interface
	Mapper  meta.RESTMapper // finds the resource name of a kind, such as redis for Redis
}

// Options control Run.
type Options struct {
	// Namespace is where Namespaced resources and every RuntimeConditionsFulfillment go. It must
	// be the namespace that adapt.Adapt put into the resources.
	Namespace string
	// Environment goes into spec.environment of each RuntimeConditionsFulfillment.
	Environment string
	// Wait is how long to wait for the resources to be ready. 0 reads the status once.
	Wait time.Duration
	// Interval is how often to read the status while waiting. 0 means 2 seconds.
	Interval time.Duration
	// Progress gets one line for each step, such as each applied resource.
	Progress io.Writer
}

// Outcome is what happened to one resource.
type Outcome struct {
	Resource adapt.Written
	Status   Status
	// Fulfillment is the name of the RuntimeConditionsFulfillment that the tool wrote, or "".
	Fulfillment string
	// NoFulfillment says why the tool wrote no RuntimeConditionsFulfillment for a ready resource.
	NoFulfillment string
}

// Report is what Run did.
type Report struct {
	Outcomes []Outcome
	// FulfillmentCRD is false when the cluster does not serve RuntimeConditionsFulfillment.
	FulfillmentCRD bool
	Warnings       []string
}

var environmentName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// CheckEnvironment checks the --environment value. The CRD takes any text of 1 to 63
// characters; the tool also puts it into the RuntimeConditionsFulfillment name, so it must be a
// valid name part.
func CheckEnvironment(value string) error {
	if len(value) > 63 || !environmentName.MatchString(value) {
		return fmt.Errorf("--environment %q must have only lower case letters, digits and '-', at most 63 characters, because it is part of the RuntimeConditionsFulfillment name", value)
	}
	return nil
}

type target struct {
	written  adapt.Written
	resource dynamic.ResourceInterface
	object   *unstructured.Unstructured
	status   Status
}

// Run applies the resources of result with server-side apply, reads their status, and writes a
// RuntimeConditionsFulfillment for each named Condition whose resource is ready. It first sends
// every resource, and every RuntimeConditionsFulfillment that it may write, as a dry run, so an
// object that the API server rejects stops it before anything changes. An error from the real
// apply can leave the resources before it applied.
func Run(ctx context.Context, cluster Cluster, result adapt.Result, options Options) (Report, error) {
	if options.Namespace == "" {
		return Report{}, errors.New("a namespace is needed for the resources and the RuntimeConditionsFulfillments")
	}
	if err := CheckEnvironment(options.Environment); err != nil {
		return Report{}, err
	}
	// The CRD takes only a namespace name in spec.profileNamespace. rc does not allow
	// metadata.namespace in a Profile, so only a Profile that rc did not check can get here.
	if namespace := result.ProfileNamespace; namespace != "" && (len(namespace) > 63 || !environmentName.MatchString(namespace)) {
		return Report{}, fmt.Errorf("the Profile has metadata.namespace %q, which is not a valid namespace name, so it cannot go into spec.profileNamespace of a %s; nothing was applied", namespace, FulfillmentKind.Kind)
	}
	if options.Interval <= 0 {
		options.Interval = 2 * time.Second
	}
	progress := options.Progress
	if progress == nil {
		progress = io.Discard
	}
	var report Report

	fulfillments, err := fulfillmentClient(cluster, options.Namespace)
	switch {
	case meta.IsNoMatchError(err):
		report.Warnings = append(report.Warnings, fmt.Sprintf("the cluster does not serve %s (%s), so the tool writes no Fulfillment; install the CRDs of the runtime-conditions-crd chart to get them", FulfillmentKind.Kind, FulfillmentKind.GroupVersion()))
	case err != nil:
		return Report{}, err
	default:
		report.FulfillmentCRD = true
	}

	var targets []*target
	for _, written := range result.Resources {
		object := &unstructured.Unstructured{Object: written.Object}
		gvk := object.GroupVersionKind()
		mapping, err := cluster.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if meta.IsNoMatchError(err) {
			return Report{}, fmt.Errorf("condition %s: the cluster does not serve %s %s; install the Promise, XRD or CRD first", written.Condition, written.APIVersion, written.Kind)
		}
		if err != nil {
			return Report{}, fmt.Errorf("condition %s: %w", written.Condition, err)
		}
		var resource dynamic.ResourceInterface = cluster.Dynamic.Resource(mapping.Resource)
		namespaced := mapping.Scope.Name() == meta.RESTScopeNameNamespace
		switch {
		case namespaced && written.Namespace != options.Namespace:
			return Report{}, fmt.Errorf("condition %s: the resource is in namespace %q, not in %q", written.Condition, written.Namespace, options.Namespace)
		case !namespaced && written.Namespace != "":
			return Report{}, fmt.Errorf("condition %s: the cluster serves %s %s as a Cluster resource, but adapter.yaml says Namespaced; write the catalog again from the Promise, XRD or CRD on the cluster", written.Condition, written.APIVersion, written.Kind)
		case namespaced:
			resource = cluster.Dynamic.Resource(mapping.Resource).Namespace(options.Namespace)
		}
		targets = append(targets, &target{written: written, resource: resource, object: object})
	}

	for _, t := range targets {
		_, err := t.resource.Apply(ctx, t.written.Name, t.object, metav1.ApplyOptions{FieldManager: FieldManager, DryRun: []string{metav1.DryRunAll}})
		if err != nil {
			return Report{}, fmt.Errorf("condition %s: the API server rejects %s %s in a dry run, so nothing was applied: %w", t.written.Condition, t.written.Kind, reference(t.written), err)
		}
	}
	// Send each RuntimeConditionsFulfillment that the tool may write as a dry run too, so that a
	// problem with it also stops the tool before anything changes.
	for _, t := range targets {
		if !report.FulfillmentCRD || t.written.ConditionName == "" {
			continue
		}
		name, fulfillment := fulfillmentObject(t, result, options)
		if _, err := fulfillments.Apply(ctx, name, fulfillment, metav1.ApplyOptions{FieldManager: FieldManager, DryRun: []string{metav1.DryRunAll}}); err != nil {
			return Report{}, fmt.Errorf("condition %s: the API server rejects the %s %s/%s in a dry run, so nothing was applied: %w", t.written.Condition, FulfillmentKind.Kind, options.Namespace, name, err)
		}
	}
	for i, t := range targets {
		applied, err := t.resource.Apply(ctx, t.written.Name, t.object, metav1.ApplyOptions{FieldManager: FieldManager})
		if err != nil {
			return Report{}, fmt.Errorf("condition %s: applying %s %s failed after %d of %d resources were applied: %w", t.written.Condition, t.written.Kind, reference(t.written), i, len(targets), err)
		}
		t.object = applied
		fmt.Fprintf(progress, "applied %s %s %s from condition %s\n", t.written.APIVersion, t.written.Kind, reference(t.written), t.written.Condition)
	}

	if err := wait(ctx, targets, options, progress); err != nil {
		return Report{}, err
	}

	for _, t := range targets {
		outcome := Outcome{Resource: t.written, Status: t.status}
		switch {
		case !report.FulfillmentCRD:
		case t.status.State == Ready && t.written.ConditionName == "":
			outcome.NoFulfillment = "the Condition has no name, and a Fulfillment can only report a named Condition"
		case t.status.State == Ready:
			name, err := writeFulfillment(ctx, fulfillments, t, result, options)
			if err != nil {
				return Report{}, fmt.Errorf("condition %s: writing the %s failed: %w", t.written.Condition, FulfillmentKind.Kind, err)
			}
			outcome.Fulfillment = name
			fmt.Fprintf(progress, "wrote %s %s/%s for condition %s\n", FulfillmentKind.Kind, options.Namespace, name, t.written.Condition)
		case t.status.State == Failed && t.written.ConditionName != "":
			name := fulfillmentName(t.written.Name, options.Environment)
			deleted, err := deleteOwnFulfillment(ctx, fulfillments, name)
			if err != nil {
				return Report{}, fmt.Errorf("condition %s: %w", t.written.Condition, err)
			}
			if deleted {
				fmt.Fprintf(progress, "deleted %s %s/%s, because the resource of condition %s failed\n", FulfillmentKind.Kind, options.Namespace, name, t.written.Condition)
			}
		}
		report.Outcomes = append(report.Outcomes, outcome)
	}
	return report, nil
}

func fulfillmentClient(cluster Cluster, namespace string) (dynamic.ResourceInterface, error) {
	mapping, err := cluster.Mapper.RESTMapping(FulfillmentKind.GroupKind(), FulfillmentKind.Version)
	if err != nil {
		return nil, err
	}
	return cluster.Dynamic.Resource(mapping.Resource).Namespace(namespace), nil
}

// wait reads the status of each resource until all are done or options.Wait is over. With no
// wait, it reads each status once.
func wait(ctx context.Context, targets []*target, options Options, progress io.Writer) error {
	if options.Wait > 0 {
		fmt.Fprintf(progress, "waiting up to %s for the resources to be ready\n", options.Wait)
	}
	deadline := time.Now().Add(options.Wait)
	open := targets
	for {
		var still []*target
		for _, t := range open {
			current, err := t.resource.Get(ctx, t.written.Name, metav1.GetOptions{})
			if err != nil {
				return fmt.Errorf("condition %s: reading %s %s: %w", t.written.Condition, t.written.Kind, reference(t.written), err)
			}
			t.object = current
			t.status = ReadStatus(t.written.Source, current)
			if t.status.done() {
				fmt.Fprintf(progress, "%s %s is %s\n", t.written.Kind, reference(t.written), t.status)
				continue
			}
			still = append(still, t)
		}
		open = still
		remaining := time.Until(deadline)
		if len(open) == 0 || options.Wait <= 0 || remaining <= 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(options.Interval, remaining)):
		}
	}
	for _, t := range open {
		fmt.Fprintf(progress, "%s %s is %s\n", t.written.Kind, reference(t.written), t.status)
	}
	return nil
}

// fulfillmentName follows the name that the CRD suggests:
// <profile>-<condition>-<environment>-<adapter>. The resource name already is
// <profile>-<condition>, at most 63 characters, so the name stays far below 253.
func fulfillmentName(resourceName, environment string) string {
	return resourceName + "-" + environment + "-" + adapterName
}

func writeFulfillment(ctx context.Context, client dynamic.ResourceInterface, t *target, result adapt.Result, options Options) (string, error) {
	name, fulfillment := fulfillmentObject(t, result, options)
	_, err := client.Apply(ctx, name, fulfillment, metav1.ApplyOptions{FieldManager: FieldManager})
	return name, err
}

// fulfillmentObject makes the RuntimeConditionsFulfillment for the resource of a target. Before
// the resource is applied, it has no uid, so the object has no owner.
func fulfillmentObject(t *target, result adapt.Result, options Options) (string, *unstructured.Unstructured) {
	name := fulfillmentName(t.written.Name, options.Environment)
	item := map[string]any{
		"kind":      t.written.Kind,
		"provider":  "kubernetes",
		"reference": reference(t.written),
	}
	if automation := automation(t.written.Source, t.object); automation != nil {
		item["automation"] = automation
	}
	spec := map[string]any{
		"profileName": result.Profile,
		"condition":   t.written.ConditionName,
		"environment": options.Environment,
		"resources":   []any{item},
	}
	if result.ProfileNamespace != "" && result.ProfileNamespace != options.Namespace {
		spec["profileNamespace"] = result.ProfileNamespace
	}
	annotations := map[string]any{adapt.AnnotationExtension: t.written.Extension}
	if t.written.Optional {
		annotations[adapt.AnnotationOptional] = "true"
	}
	fulfillment := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": FulfillmentKind.GroupVersion().String(),
		"kind":       FulfillmentKind.Kind,
		"metadata": map[string]any{
			"name":        name,
			"namespace":   options.Namespace,
			"labels":      map[string]any{LabelManagedBy: adapterName},
			"annotations": annotations,
			// The CRD allows an owner in the same namespace or a cluster-scoped owner. The
			// resource is one of them, so Kubernetes deletes the report with the resource.
			"ownerReferences": []any{map[string]any{
				"apiVersion": t.object.GetAPIVersion(),
				"kind":       t.object.GetKind(),
				"name":       t.object.GetName(),
				"uid":        string(t.object.GetUID()),
			}},
		},
		"spec": spec,
	}}
	if t.object.GetUID() == types.UID("") {
		unstructured.RemoveNestedField(fulfillment.Object, "metadata", "ownerReferences")
	}
	return name, fulfillment
}

// deleteOwnFulfillment deletes a RuntimeConditionsFulfillment that the tool wrote before, when
// its resource has failed since. It leaves one that another tool wrote alone.
func deleteOwnFulfillment(ctx context.Context, client dynamic.ResourceInterface, name string) (bool, error) {
	existing, err := client.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if existing.GetLabels()[LabelManagedBy] != adapterName {
		return false, nil
	}
	err = client.Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// automation names the tool that did the work, as far as the resource shows it.
func automation(source string, object *unstructured.Unstructured) map[string]any {
	switch source {
	case generate.AdapterSourcePromise:
		found := map[string]any{"tool": "kratix"}
		if promise := object.GetLabels()["kratix.io/promise-name"]; promise != "" {
			found["reference"] = promise
		}
		return found
	case generate.AdapterSourceXRD:
		found := map[string]any{"tool": "crossplane"}
		if composition, _, _ := unstructured.NestedString(object.Object, "spec", "crossplane", "compositionRef", "name"); composition != "" {
			found["reference"] = "Composition/" + composition
		}
		return found
	}
	return nil
}

// reference is namespace/name for a Namespaced resource and name for a Cluster resource.
func reference(written adapt.Written) string {
	if written.Namespace == "" {
		return written.Name
	}
	return written.Namespace + "/" + written.Name
}
