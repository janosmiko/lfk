package app

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/janosmiko/lfk/internal/model"
)

func TestSelectedPodForLogPreviewWorkloads(t *testing.T) {
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "Service"} {
		t.Run(kind, func(t *testing.T) {
			m := withSelectedResource(t, baseModelWithFakeClient(), kind, "ns", "web")
			ref, ok := m.selectedPodForLogPreview()
			assert.True(t, ok)
			assert.Equal(t, kind, ref.kind)
			assert.Equal(t, "web", ref.name)
			assert.Equal(t, "ns", ref.namespace)
		})
	}
	t.Run("kind without logs does not resolve", func(t *testing.T) {
		m := withSelectedResource(t, baseModelWithFakeClient(), "ConfigMap", "ns", "cm")
		_, ok := m.selectedPodForLogPreview()
		assert.False(t, ok)
	})
	t.Run("resource type sidebar row does not resolve", func(t *testing.T) {
		m := baseModelWithFakeClient()
		m.nav.Level = model.LevelResourceTypes
		m.middleItems = []model.Item{{Name: "Deployments", Kind: "Deployment"}}
		m.setCursor(0)
		_, ok := m.selectedPodForLogPreview()
		assert.False(t, ok)
	})
	t.Run("row without Kind falls back to the listed type", func(t *testing.T) {
		m := withSelectedResource(t, baseModelWithFakeClient(), "Deployment", "ns", "web")
		m.middleItems[0].Kind = ""
		ref, ok := m.selectedPodForLogPreview()
		assert.True(t, ok)
		assert.Equal(t, "Deployment", ref.kind)
	})
}

func TestPodRefKeyDistinguishesWorkloadFromPod(t *testing.T) {
	pod := podRef{context: "ctx", namespace: "ns", name: "web"}
	deploy := podRef{context: "ctx", namespace: "ns", name: "web", kind: "Deployment"}
	sts := podRef{context: "ctx", namespace: "ns", name: "web", kind: "StatefulSet"}
	assert.NotEqual(t, pod.key(), deploy.key())
	assert.NotEqual(t, deploy.key(), sts.key())
}

func TestPreviewLogPodLabelForWorkload(t *testing.T) {
	m := withSelectedResource(t, baseModelWithFakeClient(), "Deployment", "prod", "web")
	assert.Equal(t, "prod/deployment/web", m.previewLogPodLabel())
}

// A workload stream interleaves several pods, so the pod-based history merge
// cannot find its overlap. Lazy history stays off for workloads.
func TestStartPreviewLogStreamWorkloadDisablesHistory(t *testing.T) {
	m := baseModelWithFakeClient()
	m, _ = m.startPreviewLogStream(podRef{context: "ctx", namespace: "ns", name: "web", kind: "Deployment"}, false)
	defer m.cancelPreviewLogStream()
	assert.False(t, m.previewLog.hasMoreHistory)
}

// A Deployment scaled to 0 prints "No resources found" and exits. That line
// must not reset the retry counter, or the preview reconnects forever.
func TestWorkloadPreviewOnlyRealLogLinesResetReconnect(t *testing.T) {
	ch := make(chan string)
	m := baseModelWithFakeClient()
	m.previewLog.ch = ch
	m.previewLog.workload = true
	m.previewLog.autoReconnectAttempt = 2

	mm, _ := m.updatePreviewLogLine(previewLogLineMsg{line: "No resources found in ns namespace.", ch: ch})
	m = mm.(Model)
	assert.Equal(t, 2, m.previewLog.autoReconnectAttempt, "a kubectl notice is not a healthy stream")

	mm, _ = m.updatePreviewLogLine(previewLogLineMsg{line: "[pod/web-1/app] 2026-12-15T05:00:00Z ready", ch: ch})
	m = mm.(Model)
	assert.Equal(t, 0, m.previewLog.autoReconnectAttempt, "a real pod line resets the counter")
}

// A failed selector lookup ends the first attempt before kubectl starts. The
// retry must still fetch the backlog, or the preview opens empty.
func TestWorkloadPreviewRetryKeepsInitialTailUntilFirstPodLine(t *testing.T) {
	ch := make(chan string)
	m := baseModelWithFakeClient()
	m.previewLog.ch = ch
	m.previewLog.workload = true
	initial := m.previewLogViewportHeight()
	assert.Positive(t, initial)

	assert.Equal(t, initial, m.previewLogTail(true), "no pod line yet: retry keeps the initial tail")

	mm, _ := m.updatePreviewLogLine(previewLogLineMsg{line: "[error] could not determine the pod selector", ch: ch})
	m = mm.(Model)
	assert.Equal(t, initial, m.previewLogTail(true), "an error line is not a started stream")

	mm, _ = m.updatePreviewLogLine(previewLogLineMsg{line: "[pod/web-1/app] 2026-12-15T05:00:00Z ready", ch: ch})
	m = mm.(Model)
	assert.Equal(t, 0, m.previewLogTail(true), "after a pod line, reconnects fetch only new lines")
	assert.Equal(t, initial, m.previewLogTail(false), "a fresh start always fetches the backlog")
}

// The cache restores a workload's buffer, so it must also restore whether
// that buffer already holds the backlog, or the resume fetches it twice.
func TestPreviewLogCacheRestoresStarted(t *testing.T) {
	for _, started := range []bool{true, false} {
		m := baseModelWithFakeClient()
		m.previewLog.podKey = "ctx/ns/deployment/a"
		m.previewLog.workload = true
		m.previewLog.lines = []string{"[pod/a-1/app] line"}
		m.previewLog.started = started
		m.cachePreviewLog()

		m.previewLog.started = !started
		assert.True(t, m.restorePreviewLogFromCache("ctx/ns/deployment/a"))
		assert.Equal(t, started, m.previewLog.started)
	}
}

func TestPodPreviewReconnectFetchesOnlyNewLines(t *testing.T) {
	m := baseModelWithFakeClient()
	assert.Equal(t, 0, m.previewLogTail(true))
}

func TestWorkloadLogBaseArgs(t *testing.T) {
	t.Run("selector follows every pod", func(t *testing.T) {
		got := workloadLogBaseArgs("Deployment", "web", "app=web", "ns", "kctx", 20)
		assert.Equal(t, []string{
			"logs", "-l", "app=web", "--all-containers=true", "--prefix",
			"--max-log-requests=20", "--ignore-errors", "-n", "ns", "--context", "kctx",
		}, got)
	})
	t.Run("no selector falls back to kind/name", func(t *testing.T) {
		got := workloadLogBaseArgs("StatefulSet", "db", "", "ns", "kctx", 20)
		assert.Equal(t, "statefulset/db", got[1])
	})
}

func TestWkTogglePreviewLogsAvailableForWorkloads(t *testing.T) {
	m := baseModelWithFakeClient()
	for _, kind := range []string{"Deployment", "CronJob", "Service"} {
		c := &wkCtx{m: &m, level: model.LevelResources, kind: kind}
		assert.True(t, wkTogglePreviewLogsAvailable(c), kind)
	}
	c := &wkCtx{m: &m, level: model.LevelResources, kind: "ConfigMap"}
	assert.False(t, wkTogglePreviewLogsAvailable(c))
}
