package app

import (
	"context"

	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// labelKind is the kind that picks the column labels. A custom resource lists
// mixed kinds, so it borrows the Application label.
func (m Model) labelKind() string {
	if m.ownsByRef() || ui.HasChildRules(m.nav.ResourceType.Kind) {
		return "Application"
	}
	return m.nav.ResourceType.Kind
}

// fetchOwned loads the children of one object. Custom resources go through
// the ownerReference scan, built-in kinds through their own handler.
func fetchOwned(ctx context.Context, c *k8s.Client, byRef bool, kctx, ns, kind, name, uid string) ([]model.Item, error) {
	if byRef {
		return c.GetOwnedResourcesByRef(ctx, kctx, ns, kind, name, uid)
	}
	return c.GetOwnedResources(ctx, kctx, ns, kind, name)
}
