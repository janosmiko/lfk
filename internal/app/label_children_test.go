package app

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	clientfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/janosmiko/lfk/internal/app/scheduler"
	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

const labelChildSelector = "example.com/task-uid={{.uid}}"

var (
	labelPodRT = model.ResourceTypeEntry{Kind: "Pod", APIVersion: "v1", Resource: "pods", Namespaced: true}
	labelJobRT = model.ResourceTypeEntry{Kind: "Job", APIGroup: "batch", APIVersion: "v1", Resource: "jobs", Namespaced: true}
	labelCMRT  = model.ResourceTypeEntry{Kind: "ConfigMap", APIVersion: "v1", Resource: "configmaps", Namespaced: true}
)

var labelChildGVRs = map[schema.GroupVersionResource]string{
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

func labeledChild(apiVersion, kind, name, ns, taskUID, ownerJob string) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "namespace": ns, "uid": name + "-uid"}
	if taskUID != "" {
		meta["labels"] = map[string]any{"example.com/task-uid": taskUID}
	}
	if ownerJob != "" {
		meta["ownerReferences"] = []any{map[string]any{
			"apiVersion": "batch/v1", "kind": "Job", "name": ownerJob, "uid": ownerJob + "-uid",
		}}
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
}

func setLabelChildren(t *testing.T, parent string, rules ...ui.ChildRule) {
	t.Helper()
	orig := ui.ConfigChildren
	t.Cleanup(func() { ui.ConfigChildren = orig })
	ui.ConfigChildren = map[string][]ui.ChildRule{strings.ToLower(parent): rules}
}

func labelChildModel(t *testing.T, parentRT model.ResourceTypeEntry, objs ...runtime.Object) (Model, *dynfake.FakeDynamicClient) {
	t.Helper()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), labelChildGVRs, objs...)
	m := basePush80Model()
	m.client = k8s.NewTestClient(clientfake.NewClientset(), dyn)
	m.nav.ResourceType = parentRT
	m.discoveredResources["test-ctx"] = []model.ResourceTypeEntry{parentRT, labelPodRT, labelJobRT, labelCMRT}
	m.middleItems = []model.Item{{
		Name: "task-1", Namespace: "default", Kind: parentRT.Kind,
		Raw: map[string]any{"metadata": map[string]any{"uid": "task-uid"}},
	}}
	m.setCursor(0)
	m.scheduler = scheduler.New(0)
	m.scheduler.StartWorkers()
	t.Cleanup(m.scheduler.StopWorkers)
	return m, dyn
}

func TestLabelChildQueries(t *testing.T) {
	discovered := []model.ResourceTypeEntry{labelPodRT, labelJobRT, {Kind: "Node", APIVersion: "v1", Resource: "nodes"}}
	rules := []ui.ChildRule{
		{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true},
		{Kind: "Job", Selector: labelChildSelector},
		{Kind: "Node", Selector: labelChildSelector},
		{Kind: "Ghost", Selector: labelChildSelector},
		{Kind: "Pod", Selector: "bad in ({{.uid}}"},
	}
	qs, err := labelChildQueries(rules, discovered, "t1", "ns1", "ns1", "u1", "ambient")

	require.Len(t, qs, 3)
	assert.Equal(t, k8s.LabelChildQuery{RT: labelPodRT, Namespace: "", Selector: "example.com/task-uid=u1"}, qs[0])
	assert.Equal(t, "ns1", qs[1].Namespace, "without all_namespaces the parent namespace scopes the list")
	assert.Equal(t, "", qs[2].Namespace, "cluster-scoped kinds never take a namespace")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Ghost")
	assert.Contains(t, err.Error(), "bad in")
}

func TestLabelChildQueries_RenderTimeLimitSkipsRule(t *testing.T) {
	rules := []ui.ChildRule{{Kind: "Pod", Selector: labelChildSelector}}
	qs, err := labelChildQueries(rules, []model.ResourceTypeEntry{labelPodRT}, "t", "ns", "ns", strings.Repeat("u", 70), "")
	assert.Empty(t, qs)
	require.Error(t, err)
}

func TestLabelChildQueries_EmptyParentNamespace(t *testing.T) {
	disc := []model.ResourceTypeEntry{labelPodRT}
	rules := []ui.ChildRule{{Kind: "Pod", Selector: labelChildSelector}}

	qs, err := labelChildQueries(rules, disc, "t", "", "", "u", "ambient")
	require.NoError(t, err)
	require.Len(t, qs, 1)
	assert.Equal(t, "ambient", qs[0].Namespace, "falls back to the ambient namespace")

	qs, err = labelChildQueries(rules, disc, "t", "", "", "u", "")
	assert.Empty(t, qs, "never silently cluster-wide")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "children rule Pod: no namespace, set all_namespaces")

	rules[0].AllNamespaces = true
	qs, err = labelChildQueries(rules, disc, "t", "", "", "u", "")
	require.NoError(t, err)
	assert.Len(t, qs, 1)
}

func TestLabelChildQueries_TemplateNamespaceIsParentMetadata(t *testing.T) {
	disc := []model.ResourceTypeEntry{labelPodRT}
	rules := []ui.ChildRule{{Kind: "Pod", Selector: "a={{.namespace}}"}}

	qs, err := labelChildQueries(rules, disc, "t", "", "ambient", "u", "ambient")
	assert.Empty(t, qs, "a cluster-scoped parent has no namespace to render")
	require.Error(t, err)

	qs, err = labelChildQueries(rules, disc, "t", "meta", "meta", "u", "ambient")
	require.NoError(t, err)
	require.Len(t, qs, 1)
	assert.Equal(t, "a=meta", qs[0].Selector)
}

func TestClusterScopedParentDoesNotRenderAmbientNamespace(t *testing.T) {
	setLabelChildren(t, "Namespace", ui.ChildRule{Kind: "Pod", Selector: "a={{.namespace}}"})
	nsRT := model.ResourceTypeEntry{Kind: "Namespace", APIVersion: "v1", Resource: "namespaces"}
	m, _ := labelChildModel(t, nsRT)
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.ResourceUID, m.nav.Namespace = "demo", "demo-uid", "default"

	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)

	require.True(t, ok)
	require.Error(t, msg.err)
	assert.Empty(t, msg.items)
}

func TestNestedConfiguredKindAdoptsItsOwnResourceType(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	deployRT := model.ResourceTypeEntry{Kind: "Deployment", APIGroup: "apps", APIVersion: "v1", Resource: "deployments", Namespaced: true}
	m, _ := labelChildModel(t, deployRT)
	m.discoveredResources["test-ctx"] = append(m.discoveredResources["test-ctx"], taskRT)
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.Namespace = "d1", "default"

	rm, _ := m.navigateChildOwned(&model.Item{Name: "task-1", Namespace: "default", Kind: "Task"})
	got := rm.(Model)

	assert.Equal(t, "example.com", got.nav.ResourceType.APIGroup)
	assert.True(t, got.ownsByRef(), "a nested custom resource loads owned children like a direct one")

	rm, _ = got.navigateParent()
	assert.Equal(t, "Deployment", rm.(Model).nav.ResourceType.Kind, "back restores the parent type")
}

func TestNestedBuiltinKindTakesItsOwnScope(t *testing.T) {
	setLabelChildren(t, "Namespace", ui.ChildRule{Kind: "Deployment", Selector: labelChildSelector})
	nsRT := model.ResourceTypeEntry{Kind: "Namespace", APIVersion: "v1", Resource: "namespaces"}
	deployRT := model.ResourceTypeEntry{Kind: "Deployment", APIGroup: "apps", APIVersion: "v1", Resource: "deployments", Namespaced: true}
	m, _ := labelChildModel(t, nsRT)
	m.discoveredResources["test-ctx"] = append(m.discoveredResources["test-ctx"], deployRT)
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName = "team-a"

	rm, _ := m.navigateChildOwned(&model.Item{Name: "web", Namespace: "team-a", Kind: "Deployment"})

	assert.True(t, rm.(Model).nav.ResourceType.Namespaced, "a Deployment under a Namespace is namespaced")
}

func TestFullYAMLPreviewReachesConfiguredChildKinds(t *testing.T) {
	setLabelChildren(t, "ConfigMap", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT)
	m.nav.Level = model.LevelOwned
	m.middleItems = []model.Item{{Name: "cm-1", Namespace: "default", Kind: "ConfigMap"}}
	m.setCursor(0)

	assert.Nil(t, m.loadPreview(), "without full-YAML a drillable row has no preview")
	m.fullYAMLPreview = true
	assert.NotNil(t, m.loadPreview(), "full-YAML mode fetches the YAML")
}

func TestReturningFromCrossNamespacePodRestoresParentNamespace(t *testing.T) {
	setLabelChildren(t, "Task",
		ui.ChildRule{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true},
		ui.ChildRule{Kind: "Job", Selector: labelChildSelector},
	)
	m, _ := labelChildModel(t, taskRT,
		labeledChild("v1", "Pod", "pod-far", "other", "task-uid", ""),
		labeledChild("batch/v1", "Job", "job-here", "default", "task-uid", ""),
	)
	m = drill(t, m)
	require.Equal(t, "default", m.nav.Namespace)

	var pod *model.Item
	for i := range m.middleItems {
		if m.middleItems[i].Kind == "Pod" {
			pod = &m.middleItems[i]
		}
	}
	require.NotNil(t, pod)
	rm, _ := m.navigateChildOwned(pod)
	m = rm.(Model)
	require.Equal(t, "other", m.nav.Namespace)

	rm, _ = m.navigateParent()
	m = rm.(Model)
	require.Equal(t, model.LevelOwned, m.nav.Level)
	assert.Equal(t, "default", m.nav.Namespace)

	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)
	require.True(t, ok)
	names := make([]string, 0, len(msg.items))
	for _, it := range msg.items {
		names = append(names, it.Name)
	}
	assert.ElementsMatch(t, []string{"pod-far", "job-here"}, names)

	rm, _ = m.navigateParent()
	m = rm.(Model)
	assert.Equal(t, model.LevelResources, m.nav.Level)
	m = drill(t, m)
	assert.Equal(t, "default", m.nav.Namespace)
}

func TestReturningFromCrossNamespacePodRestoresEmptyParentNamespace(t *testing.T) {
	setLabelChildren(t, "Task",
		ui.ChildRule{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true},
	)
	m, _ := labelChildModel(t, taskRT,
		labeledChild("v1", "Pod", "pod-far", "other", "task-uid", ""),
	)
	m = drill(t, m)
	m.nav.Namespace = ""

	pod := m.middleItems[0]
	rm, _ := m.navigateChildOwned(&pod)
	m = rm.(Model)
	require.Equal(t, "other", m.nav.Namespace)

	rm, _ = m.navigateParent()
	m = rm.(Model)
	assert.Empty(t, m.nav.Namespace, "back must drop the Pod's namespace")
}

func TestMergeLabelChildren(t *testing.T) {
	base := []model.Item{
		{Name: "a", Namespace: "ns", Kind: "Job", Columns: []model.KeyValue{{Key: "KIND", Value: "Job"}, {Key: "x", Value: "base"}}},
		{Name: "d", Namespace: "ns", Kind: "Pod", Columns: []model.KeyValue{{Key: "Ready", Value: "1/1"}}},
	}
	extra := []model.Item{
		{Name: "a", Namespace: "ns", Kind: "Job", Columns: []model.KeyValue{{Key: "x", Value: "label"}}},
		{Name: "a", Namespace: "other", Kind: "Job"},
		{Name: "b", Namespace: "ns", Kind: "Pod", Columns: []model.KeyValue{{Key: "Status", Value: "Run"}}},
	}
	out := mergeLabelChildren(base, extra)

	require.Len(t, out, 4)
	assert.Equal(t, "base", out[0].ColumnValue("x"), "the base row wins a duplicate")
	for _, it := range out {
		require.NotEmpty(t, it.Columns, it.Name)
		assert.Equal(t, "KIND", it.Columns[0].Key, it.Name)
		assert.Equal(t, it.Kind, it.Columns[0].Value, it.Name)
	}
	assert.Len(t, out[0].Columns, 2, "an existing KIND column is not doubled")
	assert.Len(t, extra[2].Columns, 1, "inputs keep their own Columns slice")
	assert.Len(t, base[1].Columns, 1)
}

func TestKindHasNestedChildren(t *testing.T) {
	assert.False(t, kindHasNestedChildren("SomeCRD"))
	assert.True(t, kindHasNestedChildren("Deployment"))
	assert.False(t, ui.HasChildRules("Deployment"))

	setLabelChildren(t, "SomeCRD", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	assert.True(t, kindHasNestedChildren("SomeCRD"))
	assert.False(t, kindHasOwnedChildren("SomeCRD"), "builtin owned-children set is unchanged")
}

func TestLabelChildrenAC1_RightArrowListsMatchingPods(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT,
		labeledChild("v1", "Pod", "pod-match", "default", "task-uid", ""),
		labeledChild("v1", "Pod", "pod-other-task", "default", "someone-else", ""),
		labeledChild("v1", "Pod", "pod-unlabeled", "default", "", ""),
	)

	m = drill(t, m)

	require.Equal(t, model.LevelOwned, m.nav.Level)
	view := stripANSI(m.View().Content)
	assert.Contains(t, view, "pod-match")
	assert.NotContains(t, view, "pod-other-task")
	assert.NotContains(t, view, "pod-unlabeled")
	assert.Contains(t, view, "KIND")
}

func TestLabelChildrenAC2_AllNamespacesFindsOtherNamespaces(t *testing.T) {
	objs := []runtime.Object{
		labeledChild("v1", "Pod", "pod-here", "default", "task-uid", ""),
		labeledChild("v1", "Pod", "pod-there", "other", "task-uid", ""),
	}

	t.Run("without all_namespaces the parent namespace scopes it", func(t *testing.T) {
		setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
		m, _ := labelChildModel(t, taskRT, objs...)
		view := stripANSI(drill(t, m).View().Content)
		assert.Contains(t, view, "pod-here")
		assert.NotContains(t, view, "pod-there")
	})

	t.Run("with all_namespaces it spans namespaces", func(t *testing.T) {
		setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true})
		m, _ := labelChildModel(t, taskRT, objs...)
		view := stripANSI(drill(t, m).View().Content)
		assert.Contains(t, view, "pod-here")
		assert.Contains(t, view, "pod-there")
	})
}

func TestLabelChildrenAC3_DrillingIntoChildUsesChildNamespace(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Job", Selector: labelChildSelector, AllNamespaces: true})
	m, _ := labelChildModel(t, taskRT,
		labeledChild("batch/v1", "Job", "job-far", "other", "task-uid", ""),
		labeledChild("v1", "Pod", "pod-of-far-job", "other", "", "job-far"),
	)

	m = drill(t, m)
	require.Contains(t, stripANSI(m.View().Content), "job-far")

	m = drill(t, m)
	assert.Equal(t, "other", m.nav.Namespace)
	view := stripANSI(m.View().Content)
	assert.Contains(t, view, "pod-of-far-job")
}

func TestLabelChildrenAC4_ForbiddenRuleWarnsAndKeepsOthers(t *testing.T) {
	setLabelChildren(t, "Task",
		ui.ChildRule{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true},
		ui.ChildRule{Kind: "Job", Selector: labelChildSelector},
	)
	m, dyn := labelChildModel(t, taskRT, labeledChild("batch/v1", "Job", "job-ok", "default", "task-uid", ""))
	dyn.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", nil)
	})

	m = drill(t, m)

	assert.Contains(t, stripANSI(m.View().Content), "job-ok")
	assert.True(t, m.statusMessageErr)
	assert.Contains(t, strings.ToLower(m.statusMessage), "forbidden")
}

func TestLabelChildrenAC4_EveryRuleFailingIsAnError(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, dyn := labelChildModel(t, taskRT)
	dyn.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", nil)
	})
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.ResourceUID, m.nav.Namespace = "task-1", "task-uid", "default"

	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)

	require.True(t, ok)
	require.Error(t, msg.err)
	assert.Empty(t, msg.items)
}

func TestLabelChildrenUndiscoveredKindIsReportedNotFatal(t *testing.T) {
	setLabelChildren(t, "Task",
		ui.ChildRule{Kind: "Ghost", Selector: labelChildSelector},
		ui.ChildRule{Kind: "Pod", Selector: labelChildSelector},
	)
	m, _ := labelChildModel(t, taskRT, labeledChild("v1", "Pod", "pod-match", "default", "task-uid", ""))
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.ResourceUID, m.nav.Namespace = "task-1", "task-uid", "default"

	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)

	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Len(t, msg.items, 1)
	require.Error(t, msg.warn)
	assert.Contains(t, msg.warn.Error(), "Ghost")
}

func TestLabelChildrenMergeWithOwnerRefBase(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Job", Selector: labelChildSelector})
	owned := labeledChild("batch/v1", "Job", "job-owned", "default", "task-uid", "")
	owned.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
		"apiVersion": "example.com/v1", "kind": "Task", "name": "task-1", "uid": "task-uid",
	}}
	m, _ := labelChildModel(t, taskRT, owned, labeledChild("batch/v1", "Job", "job-label", "default", "task-uid", ""))

	m = drill(t, m)

	view := stripANSI(m.View().Content)
	assert.Contains(t, view, "job-owned")
	assert.Contains(t, view, "job-label")
	assert.Len(t, m.middleItems, 2)
}

func TestLabelChildrenGating(t *testing.T) {
	setLabelChildren(t, "ConfigMap", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})

	t.Run("right-arrow drills a builtin kind with rules", func(t *testing.T) {
		m, _ := labelChildModel(t, labelCMRT, labeledChild("v1", "Pod", "pod-1", "default", "task-uid", ""))
		assert.True(t, m.resourceTypeHasChildren())
		rm, cmd := m.navigateChild()
		assert.Equal(t, model.LevelOwned, rm.(Model).nav.Level)
		assert.NotNil(t, cmd)
	})

	t.Run("hover preview loads the labelled children", func(t *testing.T) {
		m, _ := labelChildModel(t, labelCMRT, labeledChild("v1", "Pod", "pod-1", "default", "task-uid", ""))
		pm, _ := labelChildModel(t, labelCMRT)
		require.NotNil(t, pm.loadPreview())
		om, ok := m.loadOwned(true)().(ownedLoadedMsg)
		require.True(t, ok)
		assert.True(t, om.forPreview)
		require.Len(t, om.items, 1)
		assert.Equal(t, "pod-1", om.items[0].Name)
	})

	t.Run("a child row of a ruled kind drills one level deeper", func(t *testing.T) {
		m, _ := labelChildModel(t, taskRT, labeledChild("v1", "Pod", "pod-1", "default", "task-uid", ""))
		m.nav.Level = model.LevelOwned
		m.nav.ResourceName, m.nav.Namespace = "task-1", "default"
		sel := &model.Item{Name: "cm-1", Namespace: "default", Kind: "ConfigMap"}
		rm, cmd := m.navigateChildOwned(sel)
		got := rm.(Model)
		assert.Equal(t, "ConfigMap", got.nav.ResourceType.Kind)
		assert.NotNil(t, cmd)
		require.Len(t, got.ownedParentStack, 1)
	})

	t.Run("hovering a ruled child row loads no preview", func(t *testing.T) {
		m, _ := labelChildModel(t, taskRT)
		m.nav.Level = model.LevelOwned
		m.middleItems = []model.Item{{Name: "cm-1", Namespace: "default", Kind: "ConfigMap"}}
		m.setCursor(0)
		assert.Nil(t, m.loadPreview())
	})
}

func TestLabelChildrenNoConfigLeavesBuiltinUntouched(t *testing.T) {
	m, _ := labelChildModel(t, model.ResourceTypeEntry{Kind: "Deployment", APIGroup: "apps", APIVersion: "v1", Resource: "deployments", Namespaced: true})
	assert.True(t, m.resourceTypeHasChildren())
	assert.False(t, ui.HasChildRules("Deployment"))
	assert.Equal(t, "Deployment", m.labelKind())
	assert.False(t, kindHasNestedChildren("SomeCRD"))

	cm, _ := labelChildModel(t, labelCMRT)
	assert.False(t, cm.resourceTypeHasChildren(), "ConfigMap still has no children without rules")
}

func TestLabelChildrenKeepCrossNamespaceRowsWithMultiNamespaceSelection(t *testing.T) {
	items := []model.Item{{Name: "pod-far", Namespace: "other", Kind: "Pod"}}
	selection := map[string]bool{"default": true, "x": true}

	t.Run("a ruled parent keeps them", func(t *testing.T) {
		setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true})
		m, _ := labelChildModel(t, taskRT)
		m.selectedNamespaces = selection
		m.nav.Level = model.LevelOwned
		rm, _ := m.updateOwnedLoaded(ownedLoadedMsg{items: items, gen: m.requestGen})
		assert.Len(t, rm.(Model).middleItems, 1)
	})

	t.Run("a parent without rules still filters", func(t *testing.T) {
		m, _ := labelChildModel(t, taskRT)
		m.selectedNamespaces = selection
		m.nav.Level = model.LevelOwned
		rm, _ := m.updateOwnedLoaded(ownedLoadedMsg{items: items, gen: m.requestGen})
		assert.Empty(t, rm.(Model).middleItems)
	})
}

func TestUpdateOwnedLoadedWarnKeepsItemsAndShowsStatus(t *testing.T) {
	m, _ := labelChildModel(t, taskRT)
	m.nav.Level = model.LevelOwned
	items := []model.Item{{Name: "job-1", Namespace: "default", Kind: "Job"}}

	rm, cmd := m.updateOwnedLoaded(ownedLoadedMsg{items: items, warn: apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", nil), gen: m.requestGen})
	got := rm.(Model)
	assert.Len(t, got.middleItems, 1)
	assert.True(t, got.statusMessageErr)
	assert.NotNil(t, cmd)

	rm, _ = m.updateOwnedLoaded(ownedLoadedMsg{items: items, warn: assert.AnError, forPreview: true, gen: m.requestGen})
	assert.Empty(t, rm.(Model).statusMessage, "a hover preview stays quiet")
}

func TestUpdateOwnedLoadedSilentWarnSetsItemsWithoutStatus(t *testing.T) {
	m, _ := labelChildModel(t, taskRT)
	m.nav.Level = model.LevelOwned
	items := []model.Item{{Name: "job-1", Namespace: "default", Kind: "Job"}}

	rm, _ := m.updateOwnedLoaded(ownedLoadedMsg{items: items, warn: assert.AnError, silent: true, gen: m.requestGen})

	got := rm.(Model)
	assert.Len(t, got.middleItems, 1)
	assert.Empty(t, got.statusMessage)
}

func TestLoadOwnedPrefersNavNamespace(t *testing.T) {
	m, _ := labelChildModel(t, model.ResourceTypeEntry{Kind: "Job", APIGroup: "batch", APIVersion: "v1", Resource: "jobs", Namespaced: true},
		labeledChild("v1", "Pod", "pod-far", "other", "", "job-far"),
	)
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.ResourceUID, m.nav.Namespace = "job-far", "job-far-uid", "other"
	m.namespace = "default"

	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)

	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Len(t, msg.items, 1)
	assert.Equal(t, "pod-far", msg.items[0].Name)
}

func TestLoadOwnedKeepsParentNamespaceAfterNamespaceSwitch(t *testing.T) {
	m, _ := labelChildModel(t, model.ResourceTypeEntry{Kind: "Job", APIGroup: "batch", APIVersion: "v1", Resource: "jobs", Namespaced: true},
		labeledChild("v1", "Pod", "pod-far", "other", "", "job-far"),
	)
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.ResourceUID, m.nav.Namespace = "job-far", "job-far-uid", "other"
	m.namespace = "switched"
	m.selectedNamespaces = map[string]bool{"switched": true}

	msg, ok := m.loadOwned(false)().(ownedLoadedMsg)

	require.True(t, ok)
	require.Len(t, msg.items, 1, "the parent lives in nav.Namespace, a scope switch does not move it")
	assert.Equal(t, "pod-far", msg.items[0].Name)
}

func TestBuiltinDrillLoadsEachParentsNamespace(t *testing.T) {
	deployRT := model.ResourceTypeEntry{Kind: "Deployment", APIGroup: "apps", APIVersion: "v1", Resource: "deployments", Namespaced: true}
	m, dyn := labelChildModel(t, deployRT)
	m.allNamespaces = true
	m.middleItems = []model.Item{
		{Name: "d1", Namespace: "default", Kind: "Deployment"},
		{Name: "d2", Namespace: "other", Kind: "Deployment"},
	}
	listedNamespaces := func() map[string]bool {
		seen := map[string]bool{}
		for _, a := range dyn.Actions() {
			if a.Matches("list", "replicasets") {
				seen[a.GetNamespace()] = true
			}
		}
		return seen
	}

	// Background hover previews list too, so each check clears the log and runs the load itself.
	m.setCursor(0)
	m = drill(t, m)
	require.Equal(t, "default", m.nav.Namespace)
	dyn.ClearActions()
	m.loadOwned(false)()
	assert.Equal(t, map[string]bool{"default": true}, listedNamespaces())

	rm, _ := m.navigateParent()
	m = rm.(Model)
	require.Equal(t, model.LevelResources, m.nav.Level)
	m.setCursor(1)
	m = drill(t, m)
	require.Equal(t, "other", m.nav.Namespace)
	dyn.ClearActions()
	m.loadOwned(false)()
	assert.Equal(t, map[string]bool{"other": true}, listedNamespaces())
}

func TestCrossNamespacePodDrillLoadsContainersFromPodNamespace(t *testing.T) {
	pod := &corev1.Pod{
		Name:      "p-work",
		Namespace: "work",
		Spec:      corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "img"}}},
	}
	m, _ := labelChildModel(t, taskRT)
	m.client = k8s.NewTestClient(clientfake.NewClientset(pod), dynfake.NewSimpleDynamicClient(runtime.NewScheme()))
	m.namespace = "demo"
	m.nav.Level = model.LevelOwned
	m.nav.ResourceName, m.nav.Namespace = "t1", "demo"

	rm, cmd := m.navigateChildOwned(&model.Item{Name: "p-work", Namespace: "work", Kind: "Pod"})
	m = rm.(Model)
	require.Equal(t, model.LevelContainers, m.nav.Level)
	require.NotNil(t, cmd)
	msg, ok := cmd().(containersLoadedMsg)

	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Len(t, msg.items, 1)
	assert.Equal(t, "app", msg.items[0].Name)

	rm, _ = m.navigateParent()
	assert.Equal(t, model.LevelOwned, rm.(Model).nav.Level)
}

func TestDrillOverwritesStaleNavNamespace(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT, labeledChild("v1", "Pod", "pod-here", "default", "task-uid", ""))
	m.nav.Namespace = "stale"

	m = drill(t, m)

	assert.Equal(t, "default", m.nav.Namespace)
	assert.Contains(t, stripANSI(m.View().Content), "pod-here")
}
