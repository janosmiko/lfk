package k8s

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/janosmiko/lfk/internal/model"
)

const taskLabel = "example.com/task-uid"

func labeledObj(apiVersion, kind, name, ns, uid string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{
			"name": name, "namespace": ns, "uid": name + "-uid",
			"labels": map[string]any{taskLabel: uid},
		},
	}}
}

var (
	lcPodRT = model.ResourceTypeEntry{Kind: "Pod", APIVersion: "v1", Resource: "pods", Namespaced: true}
	lcJobRT = model.ResourceTypeEntry{Kind: "Job", APIGroup: "batch", APIVersion: "v1", Resource: "jobs", Namespaced: true}
)

func TestGetLabelChildren_ReadsRunningInformer(t *testing.T) {
	dc := newFakeDynClient(
		labeledObj("v1", "Pod", "p1", "ns", "u1"),
		labeledObj("v1", "Pod", "p2", "ns", "u2"),
		labeledObj("v1", "Pod", "p3", "other", "u1"),
	)
	c := NewTestClient(nil, dc)
	c.SetInformerCacheMode(InformerCacheAlways)
	t.Cleanup(c.Shutdown)
	for range 2 {
		_, err := c.GetResources(t.Context(), "", "ns", podRT, true)
		require.NoError(t, err)
	}
	require.True(t, c.informers.informerRunning("", podGVR()))

	var lists atomic.Int32
	dc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		lists.Add(1)
		return true, nil, apierrors.NewInternalError(assert.AnError)
	})
	sel := taskLabel + "=u1"

	items, err := c.GetLabelChildren(t.Context(), "", []LabelChildQuery{{RT: lcPodRT, Namespace: "ns", Selector: sel}})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "p1", items[0].Name)
	assert.Equal(t, "v1", items[0].Extra)

	items, err = c.GetLabelChildren(t.Context(), "", []LabelChildQuery{{RT: lcPodRT, Selector: sel}})
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Zero(t, lists.Load(), "no List call while the informer runs")
}

func TestGetLabelChildren(t *testing.T) {
	ctx := t.Context()
	sel := taskLabel + "=u1"

	t.Run("matches in the given namespace only", func(t *testing.T) {
		dc := newFakeDynClient(
			labeledObj("v1", "Pod", "p-here", "ns", "u1"),
			labeledObj("v1", "Pod", "p-else", "other", "u1"),
			labeledObj("v1", "Pod", "p-nolabel-match", "ns", "u2"),
		)
		items, err := newFakeClient(nil, dc).GetLabelChildren(ctx, "", []LabelChildQuery{{RT: lcPodRT, Namespace: "ns", Selector: sel}})
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "p-here", items[0].Name)
		assert.Equal(t, "Pod", items[0].Kind)
		assert.Equal(t, "ns", items[0].Namespace)
		assert.Equal(t, "v1", items[0].Extra)
		assert.NotNil(t, items[0].Raw)
	})

	t.Run("empty namespace lists every namespace", func(t *testing.T) {
		dc := newFakeDynClient(
			labeledObj("v1", "Pod", "p-here", "ns", "u1"),
			labeledObj("v1", "Pod", "p-else", "other", "u1"),
		)
		items, err := newFakeClient(nil, dc).GetLabelChildren(ctx, "", []LabelChildQuery{{RT: lcPodRT, Selector: sel}})
		require.NoError(t, err)
		require.Len(t, items, 2)
		assert.Equal(t, "p-else", items[0].Name, "sorted by name within a kind")
		assert.Equal(t, "other", items[0].Namespace)
	})

	t.Run("two rules merge sorted by kind then name", func(t *testing.T) {
		dc := newFakeDynClient(
			labeledObj("v1", "Pod", "p1", "ns", "u1"),
			labeledObj("batch/v1", "Job", "j1", "ns", "u1"),
		)
		items, err := newFakeClient(nil, dc).GetLabelChildren(ctx, "", []LabelChildQuery{
			{RT: lcPodRT, Namespace: "ns", Selector: sel},
			{RT: lcJobRT, Namespace: "ns", Selector: sel},
		})
		require.NoError(t, err)
		require.Len(t, items, 2)
		assert.Equal(t, "Job", items[0].Kind)
		assert.Equal(t, "Pod", items[1].Kind)
	})

	t.Run("one forbidden query keeps the others and reports the error", func(t *testing.T) {
		dc := newFakeDynClient(labeledObj("batch/v1", "Job", "j1", "ns", "u1"))
		dc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", nil)
		})
		items, err := newFakeClient(nil, dc).GetLabelChildren(ctx, "", []LabelChildQuery{
			{RT: lcPodRT, Selector: sel},
			{RT: lcJobRT, Namespace: "ns", Selector: sel},
		})
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
		require.Error(t, err)
		assert.True(t, apierrors.IsForbidden(err), "forbidden stays detectable")
	})

	t.Run("every query failing returns an error and no items", func(t *testing.T) {
		dc := newFakeDynClient()
		dc.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "x"}, "", nil)
		})
		items, err := newFakeClient(nil, dc).GetLabelChildren(ctx, "", []LabelChildQuery{
			{RT: lcPodRT, Selector: sel}, {RT: lcJobRT, Selector: sel},
		})
		require.Error(t, err)
		assert.Empty(t, items)
	})

	t.Run("no match is not an error", func(t *testing.T) {
		dc := newFakeDynClient(labeledObj("v1", "Pod", "p1", "ns", "u2"))
		items, err := newFakeClient(nil, dc).GetLabelChildren(ctx, "", []LabelChildQuery{{RT: lcPodRT, Selector: sel}})
		require.NoError(t, err)
		assert.Empty(t, items)
	})

	t.Run("no queries returns nothing", func(t *testing.T) {
		items, err := newFakeClient(nil, newFakeDynClient()).GetLabelChildren(ctx, "", nil)
		require.NoError(t, err)
		assert.Empty(t, items)
	})
}
