package k8s

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/janosmiko/lfk/internal/model"
)

func ownedObj(apiVersion, kind, name, ownerUID, ownerName string) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "namespace": "ns"}
	if ownerUID != "" || ownerName != "" {
		meta["ownerReferences"] = []any{map[string]any{
			"apiVersion": "example.com/v1", "kind": "Task", "name": ownerName, "uid": ownerUID,
		}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind, "metadata": meta,
	}}
}

func TestGetOwnedResourcesByRef(t *testing.T) {
	ctx := t.Context()

	t.Run("matches by UID and excludes same name with other UID", func(t *testing.T) {
		dc := newFakeDynClient(
			ownedObj("batch/v1", "Job", "j1", "uid-1", "t"),
			ownedObj("batch/v1", "Job", "j-other", "uid-2", "t"),
			ownedObj("v1", "ConfigMap", "unowned", "", ""),
		)
		items, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(ctx, "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
		assert.Equal(t, "Job", items[0].Kind)
		assert.Equal(t, "batch/v1", items[0].Extra)
		assert.NotNil(t, items[0].Raw)
	})

	t.Run("falls back to kind and name when UID is empty", func(t *testing.T) {
		dc := newFakeDynClient(
			ownedObj("batch/v1", "Job", "j1", "uid-1", "t"),
			ownedObj("batch/v1", "Job", "j2", "uid-2", "other"),
		)
		items, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(ctx, "", "ns", "Task", "t", "")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
	})

	t.Run("skips a forbidden kind", func(t *testing.T) {
		dc := newFakeDynClient(ownedObj("v1", "Pod", "p1", "uid-1", "t"))
		dc.PrependReactor("list", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "jobs"}, "", nil)
		})
		items, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(ctx, "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "p1", items[0].Name)
	})

	t.Run("a kind that errors is skipped while the others return", func(t *testing.T) {
		dc := newFakeDynClient(ownedObj("batch/v1", "Job", "j1", "uid-1", "t"))
		dc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewInternalError(assert.AnError)
		})
		items, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(ctx, "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
	})

	t.Run("returns an error when every kind fails", func(t *testing.T) {
		dc := newFakeDynClient()
		dc.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewInternalError(assert.AnError)
		})
		_, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(ctx, "", "ns", "Task", "t", "uid-1")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Task t")
	})

	t.Run("sorts by kind then name", func(t *testing.T) {
		dc := newFakeDynClient(
			ownedObj("v1", "Pod", "b", "u", "t"),
			ownedObj("v1", "Pod", "a", "u", "t"),
			ownedObj("batch/v1", "Job", "z", "u", "t"),
		)
		items, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(ctx, "", "ns", "Task", "t", "u")
		require.NoError(t, err)
		require.Len(t, items, 3)
		assert.Equal(t, []string{"z", "a", "b"}, []string{items[0].Name, items[1].Name, items[2].Name})
	})
}

func metaOf(o *unstructured.Unstructured) *metav1.PartialObjectMetadata {
	m := &metav1.PartialObjectMetadata{}
	m.APIVersion, m.Kind = o.GetAPIVersion(), o.GetKind()
	m.Name, m.Namespace, m.OwnerReferences = o.GetName(), o.GetNamespace(), o.GetOwnerReferences()
	return m
}

func TestGetOwnedResourcesByRef_MetadataFirst(t *testing.T) {
	job := ownedObj("batch/v1", "Job", "j1", "uid-1", "t")
	otherPod := ownedObj("v1", "Pod", "p-other", "uid-2", "t")
	secret := ownedObj("v1", "Secret", "s1", "uid-1", "t")
	objs := []*unstructured.Unstructured{job, otherPod, secret}

	setup := func() (*Client, *dynamicfake.FakeDynamicClient) {
		dc := newFakeDynClient(job, otherPod, secret)
		metas := make([]*metav1.PartialObjectMetadata, 0, len(objs))
		for _, o := range objs {
			metas = append(metas, metaOf(o))
		}
		return newClientWithMeta(newFakeMetaClient(metas...), dc), dc
	}

	t.Run("full objects are fetched only for metadata matches", func(t *testing.T) {
		c, dc := setup()
		items, err := c.GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 2)
		assert.Equal(t, "Job", items[0].Kind)
		assert.Equal(t, "Secret", items[1].Kind)
		assert.NotNil(t, items[1].Raw)

		for _, a := range dc.Actions() {
			assert.NotEqual(t, "list", a.GetVerb(), "no full list when metadata answers")
			if a.GetVerb() == "get" {
				assert.Contains(t, []string{"jobs", "secrets"}, a.GetResource().Resource,
					"no get for a kind with zero matches")
			}
		}
	})

	t.Run("kind and name fallback with empty UID", func(t *testing.T) {
		c, _ := setup()
		items, err := c.GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "")
		require.NoError(t, err)
		assert.Len(t, items, 3)
	})
}

func metaClientFor(dc *dynamicfake.FakeDynamicClient, objs ...*unstructured.Unstructured) *Client {
	metas := make([]*metav1.PartialObjectMetadata, 0, len(objs))
	for _, o := range objs {
		metas = append(metas, metaOf(o))
	}
	return newClientWithMeta(newFakeMetaClient(metas...), dc)
}

func countVerb(dc *dynamicfake.FakeDynamicClient, verb, resource string) int {
	n := 0
	for _, a := range dc.Actions() {
		if a.GetVerb() == verb && a.GetResource().Resource == resource {
			n++
		}
	}
	return n
}

func TestGetOwnedResourcesByRef_ManyMatchesUseOneList(t *testing.T) {
	pods := make([]*unstructured.Unstructured, 0, 6)
	runObjs := make([]runtime.Object, 0, 6)
	for i := range 6 {
		p := ownedObj("v1", "Pod", fmt.Sprintf("p%d", i), "uid-1", "t")
		pods = append(pods, p)
		runObjs = append(runObjs, p)
	}
	dc := newFakeDynClient(runObjs...)
	items, err := metaClientFor(dc, pods...).GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
	require.NoError(t, err)
	assert.Len(t, items, 6)
	assert.Equal(t, 1, countVerb(dc, "list", "pods"))
	assert.Equal(t, 0, countVerb(dc, "get", "pods"))
}

func TestGetOwnedResourcesByRef_GetFailures(t *testing.T) {
	j1 := ownedObj("batch/v1", "Job", "j1", "uid-1", "t")
	j2 := ownedObj("batch/v1", "Job", "j2", "uid-1", "t")
	ghost := ownedObj("batch/v1", "Job", "ghost", "uid-1", "t")

	t.Run("object gone between metadata and get is skipped", func(t *testing.T) {
		dc := newFakeDynClient(j1)
		items, err := metaClientFor(dc, j1, ghost).GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
	})

	t.Run("a failed get keeps the other matches", func(t *testing.T) {
		dc := newFakeDynClient(j1, j2)
		dc.PrependReactor("get", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.(k8stesting.GetAction).GetName() == "j2" {
				return true, nil, apierrors.NewInternalError(assert.AnError)
			}
			return false, nil, nil
		})
		items, err := metaClientFor(dc, j1, j2).GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
	})

	t.Run("object that changed owner before get is dropped", func(t *testing.T) {
		recreated := ownedObj("batch/v1", "Job", "j2", "uid-9", "t")
		dc := newFakeDynClient(j1, recreated)
		items, err := metaClientFor(dc, j1, j2).GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "j1", items[0].Name)
	})
}

func TestGetOwnedResourcesByRef_ReadsRunningInformer(t *testing.T) {
	pod := ownedObj("v1", "Pod", "p1", "uid-1", "t")
	dc := newFakeDynClient(pod)
	c := NewTestClient(nil, dc)
	c.SetInformerCacheMode(InformerCacheAlways)
	t.Cleanup(c.Shutdown)
	_, err := c.GetResources(t.Context(), "", "ns", podRT, true)
	require.NoError(t, err)
	_, err = c.GetResources(t.Context(), "", "ns", podRT, true)
	require.NoError(t, err)
	require.True(t, c.informers.informerRunning("", podGVR()))

	// A direct pod list now fails, so a returned pod proves the informer served it.
	dc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(assert.AnError)
	})
	items, err := c.GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "p1", items[0].Name)
	assert.Equal(t, "v1", items[0].Extra)
}

func kindColumn(it model.Item) (string, bool) {
	if len(it.Columns) == 0 || it.Columns[0].Key != "KIND" {
		return "", false
	}
	return it.Columns[0].Value, true
}

func TestGetOwnedResourcesByRef_KindColumnFirst(t *testing.T) {
	t.Run("API path", func(t *testing.T) {
		dc := newFakeDynClient(
			ownedObj("v1", "Service", "mariadb-cluster", "uid-1", "t"),
			ownedObj("apps/v1", "StatefulSet", "mariadb-cluster", "uid-1", "t"),
		)
		items, err := newFakeClient(nil, dc).GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 2)
		for _, it := range items {
			got, ok := kindColumn(it)
			require.True(t, ok, "KIND must be the first column of %s", it.Kind)
			assert.Equal(t, it.Kind, got)
		}
	})

	t.Run("informer path leaves the memoized row untouched", func(t *testing.T) {
		pod := ownedObj("v1", "Pod", "p1", "uid-1", "t")
		dc := newFakeDynClient(pod)
		c := NewTestClient(nil, dc)
		c.SetInformerCacheMode(InformerCacheAlways)
		t.Cleanup(c.Shutdown)
		_, err := c.GetResources(t.Context(), "", "ns", podRT, true)
		require.NoError(t, err)
		_, err = c.GetResources(t.Context(), "", "ns", podRT, true)
		require.NoError(t, err)
		require.True(t, c.informers.informerRunning("", podGVR()))
		dc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewInternalError(assert.AnError)
		})

		items, err := c.GetOwnedResourcesByRef(t.Context(), "", "ns", "Task", "t", "uid-1")
		require.NoError(t, err)
		require.Len(t, items, 1)
		got, ok := kindColumn(items[0])
		require.True(t, ok)
		assert.Equal(t, "Pod", got)

		normal, err := c.GetResources(t.Context(), "", "ns", podRT, true)
		require.NoError(t, err)
		require.Len(t, normal, 1)
		for _, kv := range normal[0].Columns {
			assert.NotEqual(t, "KIND", kv.Key)
		}
	})
}
