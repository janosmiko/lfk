package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"

	"github.com/janosmiko/lfk/internal/model"
)

// genericChildKinds is the fixed set of kinds scanned for ownerReferences
// pointing at a custom resource. Ownership is checked on metadata first, so
// Secret data only loads for a Secret that is actually owned.
var genericChildKinds = []DependentKind{
	{GVR: podsGVR, Kind: "Pod"},
	{GVR: jobsGVR, Kind: "Job"},
	{GVR: schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}, Kind: "CronJob"},
	{GVR: replicaSetsGVR, Kind: "ReplicaSet"},
	{GVR: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, Kind: "Deployment"},
	{GVR: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}, Kind: "StatefulSet"},
	{GVR: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}, Kind: "DaemonSet"},
	{GVR: schema.GroupVersionResource{Version: "v1", Resource: "services"}, Kind: "Service"},
	{GVR: schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, Kind: "ConfigMap"},
	{GVR: persistentVolClaimGVR, Kind: "PersistentVolumeClaim"},
	{GVR: secretGVR, Kind: "Secret"},
}

// GetOwnedResourcesByRef lists objects in the namespace whose ownerReferences
// point at the given owner. It matches on UID, or on Kind and name when the
// UID is empty. A kind the user cannot list, or that fails to list, is
// skipped. The call fails only when every kind failed.
func (c *Client) GetOwnedResourcesByRef(ctx context.Context, contextName, namespace, ownerKind, ownerName, ownerUID string) ([]model.Item, error) {
	dynClient, err := c.dynamicForContext(contextName)
	if err != nil {
		return nil, err
	}
	// Without a metadata client (demo mode), kinds fall back to a full list.
	mc, _ := c.metadataForContext(contextName)
	mode, infs := c.informerSnapshot()
	owned := func(refs []metav1.OwnerReference) bool {
		return slices.ContainsFunc(refs, func(r metav1.OwnerReference) bool {
			if ownerUID != "" {
				return string(r.UID) == ownerUID
			}
			return r.Kind == ownerKind && r.Name == ownerName
		})
	}

	results := make([][]model.Item, len(genericChildKinds))
	var failed []error
	var failedMu sync.Mutex
	var g errgroup.Group
	g.SetLimit(4)
	for i, dk := range genericChildKinds {
		g.Go(func() error {
			if infs != nil && cacheEnabled(mode, infs) && infs.informerRunning(contextName, dk.GVR) && shouldUseCache(mode, infs, contextName, dk.GVR) {
				if items, err := c.ownedFromInformer(ctx, infs, contextName, namespace, dk, owned); err == nil {
					results[i] = items
					return nil
				}
			}
			items, err := ownedFromAPI(ctx, dynClient, mc, namespace, dk, owned)
			if apierrors.IsForbidden(err) || apierrors.IsNotFound(err) {
				return nil
			}
			if err != nil {
				failedMu.Lock()
				failed = append(failed, err)
				failedMu.Unlock()
				return nil
			}
			results[i] = items
			return nil
		})
	}
	_ = g.Wait()

	if len(failed) == len(genericChildKinds) {
		return nil, fmt.Errorf("listing owned resources of %s %s: %w", ownerKind, ownerName, errors.Join(failed...))
	}

	var items []model.Item
	for _, r := range results {
		for _, it := range r {
			// A fresh slice: informer rows share Columns with the memoized item.
			it.Columns = append([]model.KeyValue{{Key: "KIND", Value: it.Kind}}, it.Columns...)
			items = append(items, it)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].Name < items[j].Name
	})
	return items, nil
}

// ownedFromInformer reads an already running informer. It builds rows the way
// GetResources does, because the per-object row memo is shared with it.
func (c *Client) ownedFromInformer(ctx context.Context, infs *informerCache, contextName, namespace string, dk DependentKind, owned func([]metav1.OwnerReference) bool) ([]model.Item, error) {
	rt := model.ResourceTypeEntry{Kind: dk.Kind, APIGroup: dk.GVR.Group, APIVersion: dk.GVR.Version, Resource: dk.GVR.Resource, Namespaced: true}
	all, _, err := infs.listItems(ctx, contextName, dk.GVR, namespace, func(obj *unstructured.Unstructured) model.Item {
		return c.buildResourceItem(obj, &rt)
	})
	if err != nil {
		return nil, err
	}
	var items []model.Item
	for _, it := range all {
		u := unstructured.Unstructured{Object: it.Raw}
		if owned(u.GetOwnerReferences()) {
			it.Extra = u.GetAPIVersion()
			items = append(items, it)
		}
	}
	return items, nil
}

// maxOwnedGets is the most owned objects of one kind that are fetched one by
// one. Past it, a single full list is cheaper than that many round trips.
const maxOwnedGets = 5

// ownedFromAPI lists metadata only, then fetches the full object for each
// owned match. Kinds with no match cost no full list. Without a metadata
// client, or with many matches, it falls back to one full list.
func ownedFromAPI(ctx context.Context, dyn dynamic.Interface, mc metadata.Interface, namespace string, dk DependentKind, owned func([]metav1.OwnerReference) bool) ([]model.Item, error) {
	var objs []unstructured.Unstructured
	var err error
	if mc == nil {
		objs, err = listOwnedFull(ctx, dyn, namespace, dk, owned)
	} else {
		var names []string
		list, lerr := mc.Resource(dk.GVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
		if lerr != nil {
			return nil, fmt.Errorf("listing %s metadata: %w", dk.GVR.Resource, lerr)
		}
		for _, m := range list.Items {
			if owned(m.GetOwnerReferences()) {
				names = append(names, m.GetName())
			}
		}
		if len(names) > maxOwnedGets {
			objs, err = listOwnedFull(ctx, dyn, namespace, dk, owned)
		} else {
			objs, err = getOwned(ctx, dyn, namespace, dk, names, owned)
		}
	}
	if err != nil && len(objs) == 0 {
		return nil, err
	}

	var items []model.Item
	for i := range objs {
		obj := &objs[i]
		ti := model.Item{
			Name:      obj.GetName(),
			Namespace: obj.GetNamespace(),
			Kind:      dk.Kind,
			Status:    extractStatus(obj.Object),
			Extra:     obj.GetAPIVersion(),
		}
		if ts := obj.GetCreationTimestamp(); !ts.IsZero() {
			ti.CreatedAt = ts.Time
			ti.Age = formatAge(time.Since(ts.Time))
		}
		populateResourceDetails(&ti, obj.Object, dk.Kind)
		items = append(items, ti)
	}
	return items, nil
}

func listOwnedFull(ctx context.Context, dyn dynamic.Interface, namespace string, dk DependentKind, owned func([]metav1.OwnerReference) bool) ([]unstructured.Unstructured, error) {
	list, err := dyn.Resource(dk.GVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dk.GVR.Resource, err)
	}
	var objs []unstructured.Unstructured
	for _, o := range list.Items {
		if owned(o.GetOwnerReferences()) {
			objs = append(objs, o)
		}
	}
	return objs, nil
}

// getOwned fetches each named object. A failed Get skips that object and
// keeps the rest. The first error comes back alongside whatever was fetched.
// Ownership is checked again because the object can change owner, or be
// recreated under another owner, after the metadata list.
func getOwned(ctx context.Context, dyn dynamic.Interface, namespace string, dk DependentKind, names []string, owned func([]metav1.OwnerReference) bool) ([]unstructured.Unstructured, error) {
	var objs []unstructured.Unstructured
	var firstErr error
	for _, name := range names {
		o, err := dyn.Resource(dk.GVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("getting %s %s: %w", dk.GVR.Resource, name, err)
			}
			continue
		}
		if !owned(o.GetOwnerReferences()) {
			continue
		}
		objs = append(objs, *o)
	}
	return objs, firstErr
}
