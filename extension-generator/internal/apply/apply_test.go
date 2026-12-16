package apply_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/adapt"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply/fakecluster"
	"github.com/runtimeconditions/rc-demos/extension-generator/internal/generate"
)

const namespace = "shop"

var (
	redis = fakecluster.Kind{GVK: schema.GroupVersionKind{Group: "platform.example.com", Version: "v1alpha1", Kind: "Redis"}, Plural: "redis", Namespaced: true}
	cache = fakecluster.Kind{GVK: schema.GroupVersionKind{Group: "crossplane.example.com", Version: "v1alpha1", Kind: "RedisCache"}, Plural: "rediscaches", Namespaced: true}
	queue = fakecluster.Kind{GVK: schema.GroupVersionKind{Group: "messaging.example.com", Version: "v1", Kind: "Queue"}, Plural: "queues", Namespaced: false}
)

// written is a resource as adapt.Adapt makes it.
func written(kind fakecluster.Kind, source, condition, name string, optional bool) adapt.Written {
	ns := ""
	if kind.Namespaced {
		ns = namespace
	}
	metadata := map[string]any{"name": name}
	if ns != "" {
		metadata["namespace"] = ns
	}
	label := condition
	if label == "" {
		label = "conditions[0]"
	}
	return adapt.Written{
		Condition: label, ConditionName: condition, APIVersion: kind.GVK.GroupVersion().String(), Kind: kind.GVK.Kind,
		Name: name, Extension: "https://platform.example.com/extensions/" + strings.ToLower(kind.GVK.Kind) + "/0.1.0/runtimeconditions.extension.yaml",
		Optional: optional, Source: source, Scope: map[bool]string{true: "Namespaced", false: "Cluster"}[kind.Namespaced], Namespace: ns,
		Object: map[string]any{
			"apiVersion": kind.GVK.GroupVersion().String(), "kind": kind.GVK.Kind, "metadata": metadata,
			"spec": map[string]any{"size": "small", "replicas": int64(2)},
		},
	}
}

func options(wait time.Duration) (apply.Options, *bytes.Buffer) {
	var progress bytes.Buffer
	return apply.Options{Namespace: namespace, Environment: "dev", Wait: wait, Interval: time.Millisecond, Progress: &progress}, &progress
}

func fulfillments(t *testing.T, cluster *fakecluster.Cluster) map[string]unstructured.Unstructured {
	t.Helper()
	found := map[string]unstructured.Unstructured{}
	for _, object := range cluster.Objects(fakecluster.Fulfillment, namespace) {
		found[object.GetName()] = object
	}
	return found
}

func TestKratixReadyWritesFulfillment(t *testing.T) {
	cluster := fakecluster.New([]fakecluster.Kind{redis, fakecluster.Fulfillment})
	cluster.Statuses["shop-cache"] = []map[string]any{
		{"message": "Pending"},
		fakecluster.WithConditions(
			fakecluster.Condition("ConfigureWorkflowCompleted", "False", "PipelinesInProgress", "Pipelines are still in progress"),
		),
		fakecluster.WithConditions(
			fakecluster.Condition("ConfigureWorkflowCompleted", "True", "PipelinesExecutedSuccessfully", "Pipelines completed"),
			fakecluster.Condition("WorksSucceeded", "True", "WorksSucceeded", "All works associated with this resource are ready"),
			fakecluster.Condition("Reconciled", "True", "Reconciled", "Reconciled"),
		),
	}
	cluster.Labels["shop-cache"] = map[string]string{"kratix.io/promise-name": "redis"}
	result := adapt.Result{Profile: "shop", Resources: []adapt.Written{written(redis, generate.AdapterSourcePromise, "cache", "shop-cache", true)}}
	opts, progress := options(time.Minute)
	report, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !report.FulfillmentCRD || len(report.Warnings) > 0 {
		t.Errorf("FulfillmentCRD %v, warnings %v", report.FulfillmentCRD, report.Warnings)
	}
	outcome := report.Outcomes[0]
	if outcome.Status.State != apply.Ready || outcome.Status.Reason != "Reconciled: Reconciled" || outcome.Fulfillment != "shop-cache-dev-extension-adapter" {
		t.Errorf("outcome %+v", outcome)
	}
	for _, want := range []string{
		"applied platform.example.com/v1alpha1 Redis shop/shop-cache from condition cache",
		"waiting up to 1m0s for the resources to be ready",
		"Redis shop/shop-cache is ready (Reconciled: Reconciled): Reconciled",
		"wrote RuntimeConditionsFulfillment shop/shop-cache-dev-extension-adapter for condition cache",
	} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("progress has no line %q:\n%s", want, progress.String())
		}
	}

	resources := cluster.Objects(redis, namespace)
	if len(resources) != 1 {
		t.Fatalf("got %d Redis resources", len(resources))
	}
	if replicas, _, _ := unstructured.NestedInt64(resources[0].Object, "spec", "replicas"); replicas != 2 {
		t.Errorf("spec.replicas is %d", replicas)
	}

	found := fulfillments(t, cluster)
	fulfillment, ok := found["shop-cache-dev-extension-adapter"]
	if !ok || len(found) != 1 {
		t.Fatalf("Fulfillments: %v", found)
	}
	spec, _, _ := unstructured.NestedMap(fulfillment.Object, "spec")
	want := map[string]any{
		"profileName": "shop",
		"condition":   "cache",
		"environment": "dev",
		"resources": []any{map[string]any{
			"kind": "Redis", "provider": "kubernetes", "reference": "shop/shop-cache",
			"automation": map[string]any{"tool": "kratix", "reference": "redis"},
		}},
	}
	if !equalJSON(spec, want) {
		t.Errorf("spec\n%v\nwant\n%v", spec, want)
	}
	owners := fulfillment.GetOwnerReferences()
	if len(owners) != 1 || owners[0].Kind != "Redis" || owners[0].Name != "shop-cache" || owners[0].UID != resources[0].GetUID() || owners[0].APIVersion != "platform.example.com/v1alpha1" {
		t.Errorf("ownerReferences %+v", owners)
	}
	if fulfillment.GetLabels()[apply.LabelManagedBy] != "extension-adapter" {
		t.Errorf("labels %v", fulfillment.GetLabels())
	}
	annotations := fulfillment.GetAnnotations()
	if annotations[adapt.AnnotationOptional] != "true" || annotations[adapt.AnnotationExtension] == "" {
		t.Errorf("annotations %v", annotations)
	}
}

func TestCrossplaneStates(t *testing.T) {
	ready := fakecluster.WithConditions(
		fakecluster.Condition("Synced", "True", "ReconcileSuccess", ""),
		fakecluster.Condition("Ready", "True", "Available", ""),
	)
	creating := fakecluster.WithConditions(
		fakecluster.Condition("Synced", "True", "ReconcileSuccess", ""),
		fakecluster.Condition("Ready", "False", "Creating", "Unready resources: redis"),
	)
	broken := fakecluster.WithConditions(
		fakecluster.Condition("Synced", "False", "ReconcileError", "cannot compose resources: function failed"),
		fakecluster.Condition("Ready", "False", "Creating", "Unready resources: redis"),
	)
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apply.FulfillmentKind.GroupVersion().String(), "kind": apply.FulfillmentKind.Kind,
		"metadata": map[string]any{"name": "shop-other-dev-extension-adapter", "namespace": namespace},
		"spec":     map[string]any{"profileName": "shop"},
	}}
	own := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apply.FulfillmentKind.GroupVersion().String(), "kind": apply.FulfillmentKind.Kind,
		"metadata": map[string]any{"name": "shop-broken-dev-extension-adapter", "namespace": namespace, "labels": map[string]any{apply.LabelManagedBy: "extension-adapter"}},
		"spec":     map[string]any{"profileName": "shop"},
	}}
	cluster := fakecluster.New([]fakecluster.Kind{cache, fakecluster.Fulfillment}, other, own)
	cluster.Statuses["shop-ready"] = []map[string]any{creating, ready}
	cluster.Statuses["shop-slow"] = []map[string]any{creating}
	cluster.Statuses["shop-broken"] = []map[string]any{broken}
	cluster.Statuses["shop-other"] = []map[string]any{broken}
	result := adapt.Result{Profile: "shop", ProfileNamespace: "profiles", Resources: []adapt.Written{
		written(cache, generate.AdapterSourceXRD, "ready", "shop-ready", false),
		written(cache, generate.AdapterSourceXRD, "slow", "shop-slow", false),
		written(cache, generate.AdapterSourceXRD, "broken", "shop-broken", false),
		written(cache, generate.AdapterSourceXRD, "other", "shop-other", false),
	}}
	result.Resources[0].Object["spec"].(map[string]any)["crossplane"] = map[string]any{"compositionRef": map[string]any{"name": "redis-cache"}}
	opts, progress := options(30 * time.Millisecond)
	report, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]apply.State{}
	for _, outcome := range report.Outcomes {
		states[outcome.Resource.ConditionName] = outcome.Status.State
	}
	if states["ready"] != apply.Ready || states["slow"] != apply.Pending || states["broken"] != apply.Failed || states["other"] != apply.Failed {
		t.Errorf("states %v", states)
	}
	if got := report.Outcomes[2].Status.String(); got != "failed (Synced: ReconcileError): cannot compose resources: function failed" {
		t.Errorf("broken status %q", got)
	}
	found := fulfillments(t, cluster)
	if _, ok := found["shop-broken-dev-extension-adapter"]; ok {
		t.Error("the tool's own Fulfillment of a failed resource was not deleted")
	}
	if _, ok := found["shop-other-dev-extension-adapter"]; !ok {
		t.Error("a Fulfillment that another tool wrote was deleted")
	}
	if _, ok := found["shop-slow-dev-extension-adapter"]; ok {
		t.Error("a Fulfillment was written for a resource that is not ready")
	}
	fulfillment, ok := found["shop-ready-dev-extension-adapter"]
	if !ok {
		t.Fatalf("no Fulfillment for the ready resource: %v", found)
	}
	if ns, _, _ := unstructured.NestedString(fulfillment.Object, "spec", "profileNamespace"); ns != "profiles" {
		t.Errorf("profileNamespace %q", ns)
	}
	resources, _, _ := unstructured.NestedSlice(fulfillment.Object, "spec", "resources")
	if !equalJSON(resources[0].(map[string]any)["automation"], map[string]any{"tool": "crossplane", "reference": "Composition/redis-cache"}) {
		t.Errorf("automation %v", resources[0])
	}
	if _, ok := fulfillment.GetAnnotations()[adapt.AnnotationOptional]; ok {
		t.Error("a required Condition got the optional annotation")
	}
	for _, want := range []string{
		"RedisCache shop/shop-slow is pending (Ready: Creating): Unready resources: redis",
		"deleted RuntimeConditionsFulfillment shop/shop-broken-dev-extension-adapter, because the resource of condition broken failed",
	} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("progress has no line %q:\n%s", want, progress.String())
		}
	}
}

func TestNoWaitReadsOnce(t *testing.T) {
	cluster := fakecluster.New([]fakecluster.Kind{redis, fakecluster.Fulfillment})
	ready := fakecluster.WithConditions(fakecluster.Condition("Reconciled", "True", "Reconciled", "Reconciled"))
	cluster.Statuses["shop-cache"] = []map[string]any{{"message": "Pending"}, ready}
	result := adapt.Result{Profile: "shop", Resources: []adapt.Written{written(redis, generate.AdapterSourcePromise, "cache", "shop-cache", false)}}
	opts, progress := options(0)
	report, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Outcomes[0].Status; got.State != apply.Pending || got.Message != "Pending" {
		t.Errorf("status %+v", got)
	}
	if strings.Contains(progress.String(), "waiting") || len(fulfillments(t, cluster)) != 0 {
		t.Errorf("progress %q, Fulfillments %v", progress.String(), fulfillments(t, cluster))
	}
}

func TestWithoutFulfillmentCRD(t *testing.T) {
	cluster := fakecluster.New([]fakecluster.Kind{queue})
	cluster.Statuses["shop-queue"] = []map[string]any{fakecluster.WithConditions(fakecluster.Condition("Ready", "True", "", ""))}
	result := adapt.Result{Profile: "shop", Resources: []adapt.Written{written(queue, generate.AdapterSourceCRD, "queue", "shop-queue", false)}}
	opts, _ := options(0)
	report, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.FulfillmentCRD || len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "does not serve RuntimeConditionsFulfillment") {
		t.Errorf("FulfillmentCRD %v, warnings %v", report.FulfillmentCRD, report.Warnings)
	}
	if report.Outcomes[0].Status.State != apply.Ready {
		t.Errorf("status %+v", report.Outcomes[0].Status)
	}
	if len(cluster.Objects(queue, "")) != 1 {
		t.Error("the Cluster resource was not applied")
	}
}

// A resource of a plain CRD has no status right after the apply. The tool waits for its
// controller to set Ready, and does not stop at the first read.
func TestCRDWaitsForReady(t *testing.T) {
	database := fakecluster.Kind{GVK: schema.GroupVersionKind{Group: "data.example.com", Version: "v1", Kind: "Database"}, Plural: "databases", Namespaced: true}
	cluster := fakecluster.New([]fakecluster.Kind{database, fakecluster.Fulfillment})
	cluster.Statuses["shop-db"] = []map[string]any{{}, {}, fakecluster.WithConditions(fakecluster.Condition("Ready", "True", "Available", "ok"))}
	result := adapt.Result{Profile: "shop", Resources: []adapt.Written{written(database, generate.AdapterSourceCRD, "db", "shop-db", false)}}
	opts, progress := options(time.Minute)
	report, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	if outcome := report.Outcomes[0]; outcome.Status.State != apply.Ready || outcome.Fulfillment != "shop-db-dev-extension-adapter" {
		t.Errorf("outcome %+v, progress %q", outcome, progress.String())
	}
	if strings.Contains(progress.String(), "unknown") {
		t.Errorf("progress %q", progress.String())
	}

	// Without a Ready condition, the state stays unknown until the time is over.
	cluster = fakecluster.New([]fakecluster.Kind{database, fakecluster.Fulfillment})
	cluster.Statuses["shop-db"] = []map[string]any{{}}
	opts, _ = options(20 * time.Millisecond)
	start := time.Now()
	report, err = apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Outcomes[0].Status.State != apply.Unknown || time.Since(start) < 20*time.Millisecond || len(fulfillments(t, cluster)) != 0 {
		t.Errorf("outcome %+v after %s", report.Outcomes[0], time.Since(start))
	}
}

func TestClusterResourceOwnsFulfillment(t *testing.T) {
	cluster := fakecluster.New([]fakecluster.Kind{queue, fakecluster.Fulfillment})
	cluster.Statuses["shop-queue"] = []map[string]any{fakecluster.WithConditions(fakecluster.Condition("Ready", "True", "", ""))}
	cluster.Statuses["shop-queue-2"] = []map[string]any{fakecluster.WithConditions(fakecluster.Condition("Ready", "True", "", ""))}
	unnamed := written(queue, generate.AdapterSourceCRD, "", "shop-queue-2", false)
	result := adapt.Result{Profile: "shop", Resources: []adapt.Written{written(queue, generate.AdapterSourceCRD, "queue", "shop-queue", false), unnamed}}
	opts, _ := options(0)
	report, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
	if err != nil {
		t.Fatal(err)
	}
	found := fulfillments(t, cluster)
	fulfillment, ok := found["shop-queue-dev-extension-adapter"]
	if !ok || len(found) != 1 {
		t.Fatalf("Fulfillments %v", found)
	}
	resources, _, _ := unstructured.NestedSlice(fulfillment.Object, "spec", "resources")
	if !equalJSON(resources, []any{map[string]any{"kind": "Queue", "provider": "kubernetes", "reference": "shop-queue"}}) {
		t.Errorf("resources %v", resources)
	}
	if owners := fulfillment.GetOwnerReferences(); len(owners) != 1 || owners[0].Kind != "Queue" {
		t.Errorf("ownerReferences %v", owners)
	}
	if !strings.Contains(report.Outcomes[1].NoFulfillment, "no name") {
		t.Errorf("unnamed Condition: %+v", report.Outcomes[1])
	}
}

func TestErrorsApplyNothing(t *testing.T) {
	result := adapt.Result{Profile: "shop", Resources: []adapt.Written{
		written(redis, generate.AdapterSourcePromise, "cache", "shop-cache", false),
		written(cache, generate.AdapterSourceXRD, "other", "shop-other", false),
	}}
	cases := []struct {
		name   string
		kinds  []fakecluster.Kind
		reject string
		want   string
	}{
		{"kind not served", []fakecluster.Kind{redis, fakecluster.Fulfillment}, "", "condition other: the cluster does not serve crossplane.example.com/v1alpha1 RedisCache; install the Promise, XRD or CRD first"},
		{"dry run rejected", []fakecluster.Kind{redis, cache, fakecluster.Fulfillment}, "shop-other", "condition other: the API server rejects RedisCache shop/shop-other in a dry run, so nothing was applied"},
		{"Fulfillment dry run rejected", []fakecluster.Kind{redis, cache, fakecluster.Fulfillment}, "shop-other-dev-extension-adapter", "condition other: the API server rejects the RuntimeConditionsFulfillment shop/shop-other-dev-extension-adapter in a dry run, so nothing was applied"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cluster := fakecluster.New(c.kinds)
			cluster.RejectDryRun = c.reject
			opts, _ := options(0)
			_, err := apply.Run(context.Background(), cluster.Cluster, result, opts)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
			if len(cluster.Objects(redis, namespace)) != 0 {
				t.Error("a resource was applied")
			}
		})
	}
	cluster := fakecluster.New([]fakecluster.Kind{redis, cache, fakecluster.Fulfillment})
	opts, _ := options(0)
	opts.Environment = "Prod"
	if _, err := apply.Run(context.Background(), cluster.Cluster, result, opts); err == nil || !strings.Contains(err.Error(), `--environment "Prod"`) {
		t.Errorf("bad environment: %v", err)
	}

	// The CRD takes only a namespace name in spec.profileNamespace.
	badNamespace := result
	badNamespace.ProfileNamespace = "Team_A"
	opts, _ = options(0)
	if _, err := apply.Run(context.Background(), cluster.Cluster, badNamespace, opts); err == nil || !strings.Contains(err.Error(), `the Profile has metadata.namespace "Team_A", which is not a valid namespace name`) {
		t.Errorf("bad Profile namespace: %v", err)
	}
	if len(cluster.Objects(redis, namespace)) != 0 {
		t.Error("a resource was applied")
	}
}

func TestReadStatus(t *testing.T) {
	cases := []struct {
		name, source string
		status       map[string]any
		generation   int64
		want         apply.State
		reason       string
	}{
		{"kratix new request", generate.AdapterSourcePromise, nil, 1, apply.Pending, ""},
		{"kratix pipeline failed", generate.AdapterSourcePromise, fakecluster.WithConditions(
			fakecluster.Condition("ConfigureWorkflowCompleted", "False", "ConfigureWorkflowFailed", "A Configure Pipeline has failed: instance-configure"),
		), 1, apply.Failed, "ConfigureWorkflowCompleted: ConfigureWorkflowFailed"},
		{"kratix works failing", generate.AdapterSourcePromise, fakecluster.WithConditions(
			fakecluster.Condition("ConfigureWorkflowCompleted", "True", "PipelinesExecutedSuccessfully", ""),
			fakecluster.Condition("WorksSucceeded", "False", "WorksFailing", "Some works failed"),
		), 1, apply.Failed, "WorksSucceeded: WorksFailing"},
		{"kratix works pending", generate.AdapterSourcePromise, fakecluster.WithConditions(
			fakecluster.Condition("ConfigureWorkflowCompleted", "True", "PipelinesExecutedSuccessfully", ""),
			fakecluster.Condition("WorksSucceeded", "Unknown", "WorksPending", ""),
			fakecluster.Condition("Reconciled", "Unknown", "WorksPending", ""),
		), 1, apply.Pending, "Reconciled: WorksPending"},
		{"kratix with Ready and Stalled", generate.AdapterSourcePromise, fakecluster.WithConditions(
			fakecluster.Condition("Ready", "False", "WorksRejected", ""),
			fakecluster.Condition("Stalled", "True", "WorksRejected", "no destination"),
		), 1, apply.Failed, "Stalled: WorksRejected"},
		{"kratix with Ready", generate.AdapterSourcePromise, fakecluster.WithConditions(
			fakecluster.Condition("Ready", "True", "ReconciliationSucceeded", ""),
			fakecluster.Condition("Reconciled", "True", "Reconciled", ""),
		), 1, apply.Ready, "Ready: ReconciliationSucceeded"},
		{"kratix old generation", generate.AdapterSourcePromise, map[string]any{
			"observedGeneration": int64(1),
			"conditions":         []any{fakecluster.Condition("Reconciled", "True", "Reconciled", "")},
		}, 2, apply.Pending, ""},
		{"crossplane paused", generate.AdapterSourceXRD, fakecluster.WithConditions(
			fakecluster.Condition("Synced", "False", "ReconcilePaused", ""),
			fakecluster.Condition("Ready", "True", "Available", ""),
		), 1, apply.Pending, "Synced: ReconcilePaused"},
		{"crossplane new", generate.AdapterSourceXRD, nil, 1, apply.Pending, ""},
		{"crd ready", generate.AdapterSourceCRD, fakecluster.WithConditions(fakecluster.Condition("Ready", "True", "Done", "")), 1, apply.Ready, "Ready: Done"},
		{"crd stalled", generate.AdapterSourceCRD, fakecluster.WithConditions(fakecluster.Condition("Stalled", "True", "Broken", "")), 1, apply.Failed, "Stalled: Broken"},
		{"crd without Ready", generate.AdapterSourceCRD, fakecluster.WithConditions(fakecluster.Condition("Synced", "True", "", "")), 1, apply.Unknown, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			object := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "x", "generation": c.generation}}}
			if c.status != nil {
				object.Object["status"] = c.status
			}
			got := apply.ReadStatus(c.source, object)
			if got.State != c.want || got.Reason != c.reason {
				t.Errorf("got %+v, want %s with reason %q", got, c.want, c.reason)
			}
		})
	}
}

// equalJSON compares JSON values. json.Marshal sorts map keys, so equal values give equal text.
func equalJSON(a, b any) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	return err == nil && bytes.Equal(left, right)
}
