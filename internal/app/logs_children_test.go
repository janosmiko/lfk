package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// noKubectlCalled fails the test if any kubectl process ran.
func noKubectlCalled(t *testing.T, argvPath string) {
	t.Helper()
	_, err := os.Stat(argvPath)
	assert.True(t, os.IsNotExist(err), "kubectl must not run")
}

func TestLogsOnKindWithoutLogsShowsStatus(t *testing.T) {
	argv := fakeKubectl(t, "")
	m, _ := labelChildModel(t, taskRT)

	ret, _ := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	got := ret.(Model)

	assert.NotEqual(t, modeLogs, got.mode)
	assert.Equal(t, "No logs for Task", got.statusMessage)
	assert.True(t, got.statusMessageErr)
	assert.Empty(t, got.scheduler.QueueSnapshot())
	noKubectlCalled(t, argv)
}

func TestLogsOnReplicaSetIsBlocked(t *testing.T) {
	argv := fakeKubectl(t, "")
	m, _ := labelChildModel(t, model.ResourceTypeEntry{Kind: "ReplicaSet", APIGroup: "apps", APIVersion: "v1", Resource: "replicasets", Namespaced: true})

	ret, _ := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	got := ret.(Model)

	assert.Equal(t, "No logs for ReplicaSet", got.statusMessage)
	noKubectlCalled(t, argv)
}

func TestKindHasNativeLogs(t *testing.T) {
	for _, k := range []string{"Pod", "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "Service"} {
		assert.True(t, kindHasNativeLogs(k), k)
	}
	for _, k := range []string{"ConfigMap", "ReplicaSet", "Task", "Secret"} {
		assert.False(t, kindHasNativeLogs(k), k)
	}
}

func TestBulkLogsOnKindWithoutLogsShowsStatus(t *testing.T) {
	argv := fakeKubectl(t, "")
	m, _ := labelChildModel(t, taskRT)
	m.middleItems = append(m.middleItems, model.Item{Name: "task-2", Namespace: "default", Kind: "Task"})
	m.selectedItems = map[string]bool{m.middleItems[0].SelectionKey(): true, m.middleItems[1].SelectionKey(): true}

	ret, _ := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	got := ret.(Model)

	assert.NotEqual(t, modeLogs, got.mode)
	assert.Equal(t, "No logs for Task", got.statusMessage)
	noKubectlCalled(t, argv)
}

func actionLabels(m Model) []string {
	labels := make([]string, 0, len(m.overlayItems))
	for _, it := range m.overlayItems {
		labels = append(labels, it.Name+"="+it.Status)
	}
	return labels
}

func TestActionMenuOffersChildLogs(t *testing.T) {
	cases := []struct {
		rule string
		want bool
	}{
		{"Pod", true},
		{"Job", true},
		{"Deployment", true},
		{"StatefulSet", true},
		{"DaemonSet", true},
		{"ReplicaSet", true},
		{"CronJob", true},
		{"ConfigMap", false},
	}
	for _, tc := range cases {
		t.Run(tc.rule, func(t *testing.T) {
			setLabelChildren(t, "Task", ui.ChildRule{Kind: tc.rule, Selector: labelChildSelector})
			m, _ := labelChildModel(t, taskRT)

			labels := actionLabels(m.openResourceActionMenu())

			assert.Equal(t, tc.want, slices.Contains(labels, "Logs=L"), labels)
			assert.False(t, slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(l, "Tail Logs") }))
		})
	}
}

func TestActionMenuKeepsNativeLogsOnce(t *testing.T) {
	setLabelChildren(t, "Deployment", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, model.ResourceTypeEntry{Kind: "Deployment", APIGroup: "apps", APIVersion: "v1", Resource: "deployments", Namespaced: true})

	labels := actionLabels(m.openResourceActionMenu())

	n := 0
	for _, l := range labels {
		if strings.HasPrefix(l, "Logs=") {
			n++
		}
	}
	assert.Equal(t, 1, n)
}

// childKubectl installs a fake kubectl that records each call and pid in dir
// and prints one prefixed line per pod before following forever.
func childKubectl(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	fakeKubectl(t, `
echo "$*" >> `+dir+`/calls
echo $$ > `+dir+`/pid-$2
echo "[pod/$2/c] hello from $2"
exec sleep 30
`)
	return dir
}

func readCalls(dir string) []string {
	b, _ := os.ReadFile(filepath.Join(dir, "calls"))
	return strings.Fields(strings.ReplaceAll(string(b), " ", "_"))
}

func runningPod(name, ns string) *unstructured.Unstructured {
	p := labeledChild("v1", "Pod", name, ns, "task-uid", "")
	p.Object["status"] = map[string]any{"phase": "Running"}
	return p
}

// pumpLogs feeds log channel messages through Update until done reports true.
func pumpLogs(t *testing.T, m Model, cmd tea.Cmd, done func(Model) bool) Model {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done(m) {
		require.NotNil(t, cmd, "log stream ended early")
		require.True(t, time.Now().Before(deadline), "timed out, title %q, status %q, lines %q", m.logView.title, m.statusMessage, m.logView.lines)
		msg := cmd()
		lm, ok := msg.(logLineMsg)
		require.True(t, ok, "want a log line, got %T", msg)
		var next tea.Model
		next, cmd = m.Update(lm)
		m = next.(Model)
	}
	return m
}

func TestChildLogsStreamAllNamespacesPods(t *testing.T) {
	dir := childKubectl(t)
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector, AllNamespaces: true})
	m, _ := labelChildModel(t, taskRT, runningPod("pod-here", "default"), runningPod("pod-there", "other"))

	ret, cmd := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	m = ret.(Model)
	require.Equal(t, modeLogs, m.mode)
	require.True(t, m.logView.childLogs)

	m = pumpLogs(t, m, cmd, func(m Model) bool {
		v := stripANSI(m.View().Content)
		return strings.Contains(v, "hello from pod-here") && strings.Contains(v, "hello from pod-there") &&
			strings.Contains(m.logView.title, "(2 pods)")
	})
	assert.Contains(t, m.logView.title, "Logs: Task default/task-1")

	calls := readCalls(dir)
	require.Len(t, calls, 2)
	assert.True(t, slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "pod-there_-n_other") }), calls)

	ret, _ = m.Update(keyMsg("q"))
	m = ret.(Model)
	assert.NotEqual(t, modeLogs, m.mode)
	for _, pod := range []string{"pod-here", "pod-there"} {
		assertProcessGone(t, filepath.Join(dir, "pid-"+pod))
	}
}

func TestChildLogsPreviousAndSaveAll(t *testing.T) {
	childKubectl(t)
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT, runningPod("pod-here", "default"))

	ret, cmd := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	m = pumpLogs(t, ret.(Model), cmd, func(m Model) bool {
		return strings.Contains(stripANSI(m.View().Content), "hello from pod-here")
	})
	t.Cleanup(m.cancelAllTabLogStreams)

	ret, _ = m.Update(keyMsg("c"))
	got := ret.(Model)
	assert.False(t, got.logView.previous)
	assert.Contains(t, got.statusMessage, "not available")
	assert.Contains(t, stripANSI(got.View().Content), "hello from pod-here", "lines stay")

	t.Setenv("TMPDIR", t.TempDir())
	ret, _ = m.Update(keyMsg("ctrl+s"))
	got = ret.(Model)
	assert.Contains(t, got.statusMessage, "Loaded logs saved to")
}

func TestChildLogsBackgroundTabAndQuit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	fakeKubectl(t, `
echo $$ > `+dir+`/pid-$2
echo "[pod/$2/c] hello from $2"
sleep 0.3
echo "[pod/$2/c] later from $2"
exec sleep 30
`)
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT, runningPod("pod-here", "default"))

	ret, cmd := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	m = pumpLogs(t, ret.(Model), cmd, func(m Model) bool {
		return strings.Contains(stripANSI(m.View().Content), "hello from pod-here")
	})

	ret, _ = m.Update(keyMsg(ui.ActiveKeybindings.NewTab))
	m = ret.(Model)
	require.Equal(t, 1, m.activeTab)
	require.Equal(t, modeExplorer, m.mode)

	m = pumpLogs(t, m, m.readLogChannel(m.tabs[0].logCh), func(m Model) bool {
		return slices.ContainsFunc(m.tabs[0].logLines, func(l string) bool { return strings.Contains(l, "later from pod-here") })
	})
	assert.Contains(t, m.tabs[0].logTitle, "(1 pod)")
	assert.False(t, slices.ContainsFunc(m.tabs[0].logLines, func(l string) bool { return strings.Contains(l, "\x00") }),
		"supervisor markers stay out of the buffer")

	ret, _ = m.beginShutdown()
	m = ret.(Model)
	assertProcessGone(t, filepath.Join(dir, "pid-pod-here"))
	eventually(t, func() bool {
		select {
		case _, ok := <-m.tabs[0].logCh:
			return !ok
		default:
			return false
		}
	}, "log channel closes on quit")
}

func TestChildLogsNoticesReachStatusBar(t *testing.T) {
	m := basePush80Model()
	m.mode = modeLogs
	m.logView.ch = make(chan string)
	m.logView.title = "Logs: Task default/t"

	ret, _ := m.Update(logLineMsg{ch: m.logView.ch, line: childLogsTitleSentinel + "Logs: Task default/t (waiting for pods)"})
	m = ret.(Model)
	assert.Equal(t, "Logs: Task default/t (waiting for pods)", m.logView.title)

	ret, _ = m.Update(logLineMsg{ch: m.logView.ch, line: childLogsErrSentinel + "Listing child pods failed: forbidden"})
	m = ret.(Model)
	assert.Equal(t, "Listing child pods failed: forbidden", m.statusMessage)
	assert.True(t, m.statusMessageErr)
	assert.Empty(t, m.logView.lines)
}

func TestChildLogsSurviveTabSwitch(t *testing.T) {
	childKubectl(t)
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT, runningPod("pod-here", "default"))

	ret, cmd := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	m = pumpLogs(t, ret.(Model), cmd, func(m Model) bool { return m.logView.ch != nil })
	t.Cleanup(m.cancelAllTabLogStreams)

	m.saveCurrentTab()
	m.logView.childLogs = false
	m.loadTab(m.activeTab)
	assert.True(t, m.logView.childLogs)
}
