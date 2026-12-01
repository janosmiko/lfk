package k8s

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/janosmiko/lfk/internal/model"
)

// LabelChildQuery is one label-selector list. An empty Namespace lists all namespaces.
type LabelChildQuery struct {
	RT        model.ResourceTypeEntry
	Namespace string
	Selector  string
}

// GetLabelChildren runs every query and merges the rows. A failed query does
// not drop the others, its error comes back joined with the items. The error
// is returned alone only when every query failed.
func (c *Client) GetLabelChildren(ctx context.Context, contextName string, qs []LabelChildQuery) ([]model.Item, error) {
	if len(qs) == 0 {
		return nil, nil
	}
	dynClient, err := c.dynamicForContext(contextName)
	if err != nil {
		return nil, err
	}

	mode, infs := c.informerSnapshot()
	results := make([][]model.Item, len(qs))
	errs := make([]error, len(qs))
	var g errgroup.Group
	g.SetLimit(4)
	for i, q := range qs {
		g.Go(func() error {
			gvr := schema.GroupVersionResource{Group: q.RT.APIGroup, Version: q.RT.APIVersion, Resource: q.RT.Resource}
			if infs != nil && cacheEnabled(mode, infs) && infs.informerRunning(contextName, gvr) && shouldUseCache(mode, infs, contextName, gvr) {
				if items, err := c.labelChildrenFromInformer(ctx, infs, contextName, gvr, q); err == nil {
					results[i] = items
					return nil
				}
			}
			list, err := dynClient.Resource(gvr).Namespace(q.Namespace).List(ctx, metav1.ListOptions{LabelSelector: q.Selector})
			if err != nil {
				errs[i] = fmt.Errorf("listing %s: %w", q.RT.Resource, err)
				return nil
			}
			for j := range list.Items {
				obj := &list.Items[j]
				results[i] = append(results[i], finishLabelChildRow(c.buildResourceItem(obj, &q.RT), obj.GetAPIVersion(), &q.RT))
			}
			return nil
		})
	}
	_ = g.Wait()

	var items []model.Item
	var failed []error
	for i := range qs {
		items = append(items, results[i]...)
		if errs[i] != nil {
			failed = append(failed, errs[i])
		}
	}
	if len(failed) == len(qs) {
		return nil, errors.Join(failed...)
	}
	slices.SortFunc(items, func(a, b model.Item) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name), strings.Compare(a.Namespace, b.Namespace))
	})
	return items, errors.Join(failed...)
}

// finishLabelChildRow fills the fields a row built for the shared informer
// memo does not carry.
func finishLabelChildRow(it model.Item, apiVersion string, rt *model.ResourceTypeEntry) model.Item {
	if it.Kind == "" {
		it.Kind = rt.Kind
	}
	it.Extra = apiVersion
	return it
}

// labelChildrenFromInformer filters a running informer's cache instead of listing.
func (c *Client) labelChildrenFromInformer(ctx context.Context, infs *informerCache, contextName string, gvr schema.GroupVersionResource, q LabelChildQuery) ([]model.Item, error) {
	sel, err := labels.Parse(q.Selector)
	if err != nil {
		return nil, err
	}
	all, _, err := infs.listItems(ctx, contextName, gvr, q.Namespace, func(obj *unstructured.Unstructured) model.Item {
		return c.buildResourceItem(obj, &q.RT)
	})
	if err != nil {
		return nil, err
	}
	var items []model.Item
	for _, it := range all {
		u := unstructured.Unstructured{Object: it.Raw}
		if sel.Matches(labels.Set(u.GetLabels())) {
			items = append(items, finishLabelChildRow(it, u.GetAPIVersion(), &q.RT))
		}
	}
	return items, nil
}
