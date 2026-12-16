// Package fakecluster is a fake Kubernetes cluster for the tests of extension-adapter --apply. It
// uses the fake dynamic client of client-go, and adds what that client lacks: server-side apply
// that creates an object, dry runs, and a status that changes from one read to the next.
package fakecluster

import (
	"fmt"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/runtimeconditions/rc-demos/extension-generator/internal/apply"
)

// Kind is one kind that the fake cluster serves.
type Kind struct {
	GVK        schema.GroupVersionKind
	Plural     string
	Namespaced bool
}

// Fulfillment is the RuntimeConditionsFulfillment kind of the runtime-conditions-crd chart.
var Fulfillment = Kind{GVK: apply.FulfillmentKind, Plural: "runtimeconditionsfulfillments", Namespaced: true}

// Cluster is a fake cluster.
type Cluster struct {
	apply.Cluster
	Client *dynamicfake.FakeDynamicClient

	mu sync.Mutex
	// Statuses holds, for each resource name, the status of each read in turn. The last one
	// stays. A resource without an entry has no status.
	Statuses map[string][]map[string]any
	// Labels holds labels that the platform puts on a resource, by resource name.
	Labels map[string]map[string]string
	// RejectDryRun makes the dry run of the resource with this name fail.
	RejectDryRun string
	reads        map[string]int
	uids         int
}

// New makes a fake cluster that serves the kinds, with the objects in it.
func New(kinds []Kind, objects ...runtime.Object) *Cluster {
	var versions []schema.GroupVersion
	for _, kind := range kinds {
		versions = append(versions, kind.GVK.GroupVersion())
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	lists := map[schema.GroupVersionResource]string{}
	for _, kind := range kinds {
		scope := meta.RESTScopeRoot
		if kind.Namespaced {
			scope = meta.RESTScopeNamespace
		}
		gvr := kind.GVK.GroupVersion().WithResource(kind.Plural)
		mapper.AddSpecific(kind.GVK, gvr, kind.GVK.GroupVersion().WithResource(kind.Plural), scope)
		lists[gvr] = kind.GVK.Kind + "List"
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objects...)
	cluster := &Cluster{
		Cluster:  apply.Cluster{Dynamic: client, Mapper: mapper},
		Client:   client,
		Statuses: map[string][]map[string]any{},
		Labels:   map[string]map[string]string{},
		reads:    map[string]int{},
	}
	client.PrependReactor("patch", "*", cluster.apply)
	client.PrependReactor("get", "*", cluster.get)
	return cluster
}

// apply creates or replaces an object for a server-side apply, as the API server would.
func (c *Cluster) apply(action clienttesting.Action) (bool, runtime.Object, error) {
	patch, ok := action.(clienttesting.PatchActionImpl)
	if !ok || patch.GetPatchType() != types.ApplyPatchType {
		return false, nil, nil
	}
	object := &unstructured.Unstructured{}
	if err := utiljson.Unmarshal(patch.GetPatch(), &object.Object); err != nil {
		return true, nil, err
	}
	object.SetName(patch.GetName())
	if patch.GetNamespace() != "" {
		object.SetNamespace(patch.GetNamespace())
	}
	if len(patch.PatchOptions.DryRun) > 0 {
		if object.GetName() == c.RejectDryRun {
			return true, nil, apierrors.NewForbidden(patch.GetResource().GroupResource(), object.GetName(), fmt.Errorf("denied by a test admission rule"))
		}
		return true, object, nil
	}
	tracker := c.Client.Tracker()
	gvr := patch.GetResource()
	existing, err := tracker.Get(gvr, patch.GetNamespace(), object.GetName())
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case apierrors.IsNotFound(err):
		c.uids++
		object.SetUID(types.UID(fmt.Sprintf("uid-%d", c.uids)))
		object.SetGeneration(1)
		err = tracker.Create(gvr, object, patch.GetNamespace())
	case err != nil:
		return true, nil, err
	default:
		old := existing.(*unstructured.Unstructured)
		object.SetUID(old.GetUID())
		object.SetGeneration(old.GetGeneration())
		err = tracker.Update(gvr, object, patch.GetNamespace())
	}
	if err != nil {
		return true, nil, err
	}
	return true, object.DeepCopy(), nil
}

// get returns the next status of a resource that has statuses.
func (c *Cluster) get(action clienttesting.Action) (bool, runtime.Object, error) {
	get, ok := action.(clienttesting.GetActionImpl)
	if !ok {
		return false, nil, nil
	}
	c.mu.Lock()
	statuses, hasStatus := c.Statuses[get.GetName()]
	labels := c.Labels[get.GetName()]
	read := c.reads[get.GetName()]
	if hasStatus || labels != nil {
		c.reads[get.GetName()]++
	}
	c.mu.Unlock()
	if !hasStatus && labels == nil {
		return false, nil, nil
	}
	found, err := c.Client.Tracker().Get(get.GetResource(), get.GetNamespace(), get.GetName(), metav1.GetOptions{})
	if err != nil {
		return true, nil, err
	}
	object := found.(*unstructured.Unstructured).DeepCopy()
	if len(statuses) > 0 {
		object.Object["status"] = runtime.DeepCopyJSONValue(statuses[min(read, len(statuses)-1)])
	}
	if labels != nil {
		merged := object.GetLabels()
		if merged == nil {
			merged = map[string]string{}
		}
		for key, value := range labels {
			merged[key] = value
		}
		object.SetLabels(merged)
	}
	return true, object, nil
}

// Objects returns every object of a kind in a namespace.
func (c *Cluster) Objects(kind Kind, namespace string) []unstructured.Unstructured {
	gvr := kind.GVK.GroupVersion().WithResource(kind.Plural)
	list, err := c.Client.Tracker().List(gvr, kind.GVK, namespace)
	if err != nil {
		return nil
	}
	items, err := meta.ExtractList(list)
	if err != nil {
		return nil
	}
	var objects []unstructured.Unstructured
	for _, item := range items {
		objects = append(objects, *item.(*unstructured.Unstructured))
	}
	return objects
}

// Condition is a status condition for Statuses.
func Condition(conditionType, status, reason, message string) map[string]any {
	return map[string]any{"type": conditionType, "status": status, "reason": reason, "message": message}
}

// WithConditions is a status with the conditions.
func WithConditions(conditions ...map[string]any) map[string]any {
	list := make([]any, len(conditions))
	for i, condition := range conditions {
		list[i] = condition
	}
	return map[string]any{"conditions": list}
}
