package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// kindHasNestedChildren is kindHasOwnedChildren plus kinds with config child rules.
func kindHasNestedChildren(kind string) bool {
	return kindHasOwnedChildren(kind) || ui.HasChildRules(kind)
}

// labelChildPlan holds the label-selector lists for one parent object.
type labelChildPlan struct {
	active  bool
	queries []k8s.LabelChildQuery
	err     error
}

func (m Model) planLabelChildren(kctx, kind, name, ns, uid, ambientNS string) labelChildPlan {
	rules := ui.ChildRulesFor(kind)
	if len(rules) == 0 {
		return labelChildPlan{}
	}
	discovered := m.discoveredResources[kctx]
	metaNS := ns
	// ns falls back to the ambient namespace, which a cluster-scoped parent does not have.
	rt := m.nav.ResourceType
	if rt.Kind != kind {
		rt, _ = model.FindResourceTypeByKind(kind, discovered)
		rt.Namespaced = rt.Kind == "" || rt.Namespaced
	}
	if !rt.Namespaced {
		metaNS = ""
	}
	qs, err := labelChildQueries(rules, discovered, name, metaNS, ns, uid, ambientNS)
	return labelChildPlan{active: true, queries: qs, err: err}
}

// labelChildQueries renders each rule for one parent. A rule that fails to
// render or names an undiscovered kind is skipped and reported in the error.
// metaNS is the parent's own namespace for templates, empty for a cluster-scoped
// parent. ns is the default list scope.
func labelChildQueries(rules []ui.ChildRule, discovered []model.ResourceTypeEntry, name, metaNS, ns, uid, ambientNS string) ([]k8s.LabelChildQuery, error) {
	vars := map[string]string{"name": name, "namespace": metaNS, "uid": uid}
	var qs []k8s.LabelChildQuery
	var errs []error
	for _, r := range rules {
		sel, err := ui.RenderChildSelector(r.Selector, vars)
		if err != nil {
			errs = append(errs, fmt.Errorf("children rule %s: %w", r.Kind, err))
			continue
		}
		rt, ok := model.FindResourceTypeByKind(r.Kind, discovered)
		if !ok {
			errs = append(errs, fmt.Errorf("children rule %s: kind not found in discovery", r.Kind))
			continue
		}
		qns := ""
		if rt.Namespaced && !r.AllNamespaces {
			qns = cmp.Or(ns, ambientNS)
			if qns == "" {
				errs = append(errs, fmt.Errorf("children rule %s: no namespace, set all_namespaces", r.Kind))
				continue
			}
		}
		qs = append(qs, k8s.LabelChildQuery{RT: rt, Namespace: qns, Selector: sel})
	}
	return qs, errors.Join(errs...)
}

// mergeLabelChildren unions base and extra rows. The base row wins a duplicate
// namespace/kind/name. Every row gets a KIND column in a fresh Columns slice.
func mergeLabelChildren(base, extra []model.Item) []model.Item {
	type key struct{ ns, kind, name string }
	seen := make(map[key]bool, len(base)+len(extra))
	out := make([]model.Item, 0, len(base)+len(extra))
	for _, group := range [][]model.Item{base, extra} {
		for _, it := range group {
			k := key{it.Namespace, it.Kind, it.Name}
			if seen[k] {
				continue
			}
			seen[k] = true
			if !slices.ContainsFunc(it.Columns, func(c model.KeyValue) bool { return c.Key == "KIND" }) {
				it.Columns = append([]model.KeyValue{{Key: "KIND", Value: it.Kind}}, it.Columns...)
			}
			out = append(out, it)
		}
	}
	return out
}

// ownedResult is the outcome of loading owned and labelled children. warn
// carries partial failures when rows came back. err is set only when nothing came back.
type ownedResult struct {
	items []model.Item
	warn  error
	err   error
}

func fetchOwnedMerged(ctx context.Context, c *k8s.Client, plan labelChildPlan, byRef bool, kctx, ns, kind, name, uid string) ownedResult {
	if !plan.active {
		items, err := fetchOwned(ctx, c, byRef, kctx, ns, kind, name, uid)
		return ownedResult{items: items, err: err}
	}
	var base []model.Item
	var baseErr error
	if byRef || kindHasOwnedChildren(kind) {
		base, baseErr = fetchOwned(ctx, c, byRef, kctx, ns, kind, name, uid)
	}
	extra, labelErr := c.GetLabelChildren(ctx, kctx, plan.queries)
	merged := mergeLabelChildren(base, extra)
	problems := errors.Join(baseErr, labelErr, plan.err)
	if len(merged) == 0 {
		return ownedResult{err: problems}
	}
	return ownedResult{items: merged, warn: problems}
}
