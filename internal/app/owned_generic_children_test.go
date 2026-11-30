package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	clientfake "k8s.io/client-go/kubernetes/fake"

	"github.com/janosmiko/lfk/internal/app/scheduler"
	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/model"
)

func genericOwnedObj(apiVersion, kind, name, uid, ownerKind, ownerName, ownerUID string) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "namespace": "default", "uid": uid}
	if ownerKind != "" {
		meta["ownerReferences"] = []any{map[string]any{
			"apiVersion": "x/v1", "kind": ownerKind, "name": ownerName, "uid": ownerUID,
		}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind, "metadata": meta,
	}}
}

var taskRT = model.ResourceTypeEntry{
	Kind: "Task", APIGroup: "example.com", APIVersion: "v1", Resource: "tasks", Namespaced: true,
}

func taskModel(t *testing.T) Model {
	t.Helper()
	gvrs := map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "pods"}:                        "PodList",
		{Version: "v1", Resource: "events"}:                      "EventList",
		{Version: "v1", Resource: "secrets"}:                     "SecretList",
		{Version: "v1", Resource: "configmaps"}:                  "ConfigMapList",
		{Version: "v1", Resource: "services"}:                    "ServiceList",
		{Version: "v1", Resource: "persistentvolumeclaims"}:      "PersistentVolumeClaimList",
		{Group: "apps", Version: "v1", Resource: "deployments"}:  "DeploymentList",
		{Group: "apps", Version: "v1", Resource: "replicasets"}:  "ReplicaSetList",
		{Group: "apps", Version: "v1", Resource: "statefulsets"}: "StatefulSetList",
		{Group: "apps", Version: "v1", Resource: "daemonsets"}:   "DaemonSetList",
		{Group: "batch", Version: "v1", Resource: "jobs"}:        "JobList",
		{Group: "batch", Version: "v1", Resource: "cronjobs"}:    "CronJobList",
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvrs,
		genericOwnedObj("batch/v1", "Job", "job-1", "job-uid", "Task", "task-1", "task-uid"),
		genericOwnedObj("v1", "Pod", "pod-of-job", "pod-uid", "Job", "job-1", "job-uid"),
		genericOwnedObj("v1", "Pod", "stray-pod", "stray-uid", "Job", "other", "other-uid"),
	)
	m := basePush80Model()
	m.client = k8s.NewTestClient(clientfake.NewClientset(), dyn)
	m.nav.ResourceType = taskRT
	m.middleItems = []model.Item{{
		Name: "task-1", Namespace: "default", Kind: "Task",
		Raw: map[string]any{"metadata": map[string]any{"uid": "task-uid"}},
	}}
	m.setCursor(0)
	m.scheduler = scheduler.New(0)
	m.scheduler.StartWorkers()
	t.Cleanup(m.scheduler.StopWorkers)
	return m
}

func drill(t *testing.T, m Model) Model {
	t.Helper()
	rm, cmd := m.navigateChild()
	m = rm.(Model)
	require.NotNil(t, cmd)
	msg := cmd()
	require.NotNil(t, msg)
	require.IsType(t, ownedLoadedMsg{}, msg)
	rm, _ = m.Update(msg)
	return rm.(Model)
}

func TestCustomResourceDrillsToOwnedJobsThenPods(t *testing.T) {
	m := taskModel(t)

	m = drill(t, m)
	require.Equal(t, model.LevelOwned, m.nav.Level)
	view := stripANSI(m.View().Content)
	assert.Contains(t, view, "job-1")
	assert.Contains(t, view, "RESOURCE")

	m = drill(t, m)
	view = stripANSI(m.View().Content)
	assert.Contains(t, view, "pod-of-job")
	assert.NotContains(t, view, "stray-pod")
	assert.Contains(t, view, "POD")

	rm, _ := m.navigateParent()
	m = rm.(Model)
	assert.Equal(t, "Task", m.nav.ResourceType.Kind)
	assert.Equal(t, "task-uid", m.nav.ResourceUID)
	assert.Contains(t, stripANSI(m.View().Content), "job-1")

	rm, _ = m.navigateParent()
	m = rm.(Model)
	assert.Equal(t, model.LevelResources, m.nav.Level)
	assert.Contains(t, stripANSI(m.View().Content), "task-1")
}

func TestCustomResourceOwnedListShowsKindColumn(t *testing.T) {
	m := drill(t, taskModel(t))
	view := stripANSI(m.View().Content)
	assert.Contains(t, view, "KIND")
	assert.Contains(t, view, "Job")
}

func TestConfigMapRightArrowStaysNoOp(t *testing.T) {
	m := basePush80Model()
	m.nav.ResourceType = model.ResourceTypeEntry{Kind: "ConfigMap", APIVersion: "v1", Resource: "configmaps", Namespaced: true}
	m.middleItems = []model.Item{{Name: "cm-1", Namespace: "default", Kind: "ConfigMap"}}
	m.setCursor(0)

	rm, cmd := m.navigateChild()
	assert.Equal(t, model.LevelResources, rm.(Model).nav.Level)
	assert.Nil(t, cmd)
}

func TestCustomResourceHoverPreviewQueuesOwnedLoad(t *testing.T) {
	m := taskModel(t)
	cmd := m.loadOwned(true)
	require.NotNil(t, cmd)
	msg, ok := cmd().(ownedLoadedMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Len(t, msg.items, 1)
	assert.Equal(t, "job-1", msg.items[0].Name)
}

func TestOwnedKindLabelsForCustomResource(t *testing.T) {
	label := func(rt model.ResourceTypeEntry) Model {
		return Model{nav: model.NavigationState{ResourceType: rt}}
	}
	jobUnderTask := model.ResourceTypeEntry{Kind: "Job", APIGroup: "example.com", Namespaced: true}
	clusterScoped := model.ResourceTypeEntry{Kind: "Task", APIGroup: "example.com"}

	assert.Equal(t, "Resource", label(taskRT).ownedItemKindLabel())
	assert.Equal(t, "Resource", label(taskRT).ownedChildKindLabel())
	assert.Equal(t, "Pod", label(jobUnderTask).ownedItemKindLabel(), "nested Job keeps the parent group but lists Pods")
	assert.NotEqual(t, "Resource", label(jobUnderTask).ownedChildKindLabel())
	assert.Equal(t, "Pod", label(clusterScoped).ownedItemKindLabel())
}

func TestCustomResourceOwnedLevelHoverDoesNotReloadOwned(t *testing.T) {
	m := drill(t, taskModel(t))
	require.Equal(t, model.LevelOwned, m.nav.Level)
	m.setCursor(0)
	require.Equal(t, "Job", m.selectedMiddleItem().Kind)
	// loadOwned(true) is only reached from the LevelResources preview, so a
	// hover on a child never keys the generic branch off the parent CRD type.
	assert.Nil(t, m.loadPreview())
}

func TestCustomResourceEmptyUIDFallsBackToKindAndName(t *testing.T) {
	m := taskModel(t)
	m.nav.ResourceName = "task-1"
	m.nav.ResourceUID = ""
	m.nav.Level = model.LevelOwned
	m.nav.Namespace = "default"
	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Len(t, msg.items, 1)
	assert.Equal(t, "job-1", msg.items[0].Name)
}
