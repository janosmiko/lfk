package ui

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/janosmiko/lfk/internal/model"
)

func kindHeader(t *testing.T, items []model.Item) string {
	t.Helper()
	prevScroll, prevOrder := ActiveMiddleScroll, ActiveColumnOrder
	t.Cleanup(func() { ActiveMiddleScroll, ActiveColumnOrder = prevScroll, prevOrder })
	ActiveMiddleScroll = -1
	out := stripANSI(RenderTable("RESOURCE", items, -1, 120, 10, false, "", ""))
	return strings.SplitN(out, "\n", 2)[0]
}

func TestRenderTable_KindColumnLeadsDefault(t *testing.T) {
	items := []model.Item{{
		Name: "web", Namespace: "prod", Status: "Running", Age: "1d",
		Columns: []model.KeyValue{{Key: "KIND", Value: "Deployment"}},
	}}
	ActiveColumnOrder = nil
	h := kindHeader(t, items)
	kind, ns := strings.Index(h, "KIND"), strings.Index(h, "NAMESPACE")
	assert.Positive(t, kind, h)
	assert.Less(t, kind, ns, "KIND precedes NAMESPACE: %q", h)
}

func TestRenderTable_ArgoKindColumnLeadsDefault(t *testing.T) {
	items := []model.Item{{
		Name: "web", Namespace: "prod", Status: "Healthy", Age: "1d",
		Columns: []model.KeyValue{
			{Key: "KIND", Value: "Deployment"},
			{Key: "APIVERSION", Value: "apps/v1"},
		},
	}}
	ActiveColumnOrder = nil
	h := kindHeader(t, items)
	kind, ns := strings.Index(h, "KIND"), strings.Index(h, "NAMESPACE")
	assert.Positive(t, kind, h)
	assert.Less(t, kind, ns, "KIND precedes NAMESPACE: %q", h)
}

func TestRenderTable_UserOrderBeatsKindDefault(t *testing.T) {
	items := []model.Item{{
		Name: "web", Namespace: "prod", Status: "Running", Age: "1d",
		Columns: []model.KeyValue{{Key: "KIND", Value: "Deployment"}},
	}}
	ActiveColumnOrder = []string{"Name", "Namespace", "KIND", "Status", "Age"}
	h := kindHeader(t, items)
	assert.Less(t, strings.Index(h, "NAMESPACE"), strings.Index(h, "KIND"),
		"saved order wins: %q", h)
}

func TestOrderedColumnKeys_KindAfterName(t *testing.T) {
	prevOrder := ActiveColumnOrder
	defer func() { ActiveColumnOrder = prevOrder }()
	ActiveColumnOrder = nil
	extras := []extraColumn{{key: "Changed"}, {key: "KIND"}}
	got := orderedColumnKeys(true, false, true, false, false, true, true, extras)
	assert.Equal(t, []string{"Name", "KIND", "Namespace", "Status", "Changed", "Age"}, got)
}
