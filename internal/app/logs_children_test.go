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
			m.discoveredResources["test-ctx"] = append(m.discoveredResources["test-ctx"], workloadRTs...)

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

// podArg sets $p to the last kubectl argument, the pod name.
const podArg = "for p; do :; done\n"

// childKubectl installs a fake kubectl that records each call and pid in dir
// and prints one prefixed line per pod before following forever.
func childKubectl(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	fakeKubectl(t, podArg+`
echo "$*" >> `+dir+`/calls
echo $$ > `+dir+`/pid-$p
echo "[pod/$p/c] hello from $p"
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
	deadline := time.After(5 * time.Second)
	t.Cleanup(func() {
		if m.logView.cancel != nil {
			m.logView.cancel()
		}
	})
	for !done(m) {
		require.NotNil(t, cmd, "log stream ended early")
		result := make(chan tea.Msg, 1)
		go func() { result <- cmd() }()
		var msg tea.Msg
		select {
		case msg = <-result:
		case <-deadline:
			t.Fatalf("timed out, title %q, status %q, lines %q", m.logView.title, m.statusMessage, m.logView.lines)
		}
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
	assert.True(t, slices.ContainsFunc(calls, func(c string) bool {
		return strings.Contains(c, "-n_other_") && strings.HasSuffix(c, "_--_pod-there")
	}), calls)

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
	fakeKubectl(t, podArg+`
echo $$ > `+dir+`/pid-$p
echo "[pod/$p/c] hello from $p"
sleep 0.3
echo "[pod/$p/c] later from $p"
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
	assert.False(t, m.tabs[1].logChildLogs, "a new tab must not inherit the child logs flag")
	assert.Nil(t, m.tabs[1].logChildPoll)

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

	ret, _ := m.Update(logLineMsg{ch: m.logView.ch, line: mark(childMarkTitle, "Logs: Task default/t (waiting for pods)")})
	m = ret.(Model)
	assert.Equal(t, "Logs: Task default/t (waiting for pods)", m.logView.title)

	ret, _ = m.Update(logLineMsg{ch: m.logView.ch, line: mark(childMarkError, "Listing child pods failed: forbidden")})
	m = ret.(Model)
	assert.Equal(t, "Listing child pods failed: forbidden", m.statusMessage)
	assert.True(t, m.statusMessageErr)
	assert.Empty(t, m.logView.lines)
}

// childLogsViewer opens a child logs viewer by hand. actionCtx names a Pod, as
// it does when another tab ran a Pod action, since tabs share actionCtx.
func childLogsViewer(t *testing.T) (m Model, argv string, cancelled *bool) {
	t.Helper()
	argv = fakeKubectl(t, "")
	m = basePush80Model()
	m.openMultiLogViewer("Logs: Task default/t", nil)
	m.logView.childLogs = true
	m.logView.ch = make(chan string)
	cancelled = new(bool)
	m.logView.cancel = func() { *cancelled = true }
	m.actionCtx.kind = "Pod"
	m.actionCtx.name = "other-tab-pod"
	m.actionCtx.namespace = "default"
	return m, argv, cancelled
}

func assertChildLogsKept(t *testing.T, before, after Model, argv string, cancelled *bool) {
	t.Helper()
	assert.False(t, *cancelled, "the supervisor keeps running")
	assert.Equal(t, before.logView.ch, after.logView.ch, "no other stream replaces it")
	assert.True(t, after.logView.childLogs)
	assert.Equal(t, modeLogs, after.mode)
	assert.Equal(t, overlayNone, after.overlay)
	assert.False(t, after.loading)
	noKubectlCalled(t, argv)
}

func TestChildLogsKeysThatWouldRestartShowStatus(t *testing.T) {
	for _, key := range []string{"c", "\\"} {
		t.Run(key, func(t *testing.T) {
			m, argv, cancelled := childLogsViewer(t)

			ret, _ := m.Update(keyMsg(key))
			got := ret.(Model)

			assertChildLogsKept(t, m, got, argv, cancelled)
			assert.Contains(t, got.statusMessage, "not available for child pods")
			assert.True(t, got.statusMessageErr)
		})
	}
	m, _, _ := childLogsViewer(t)
	assert.False(t, wkLogFilterContainersAvailable(newWKLogCtx(&m)), "which-key does not offer the filter")
}

func TestChildLogsDisplayTogglesKeepStream(t *testing.T) {
	for _, key := range []string{ui.ActiveKeybindings.ToggleTimestamps, ui.ActiveKeybindings.TogglePrefixes, ui.ActiveKeybindings.ToggleFollow} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			m, argv, cancelled := childLogsViewer(t)

			ret, _ := m.Update(keyMsg(key))

			assertChildLogsKept(t, m, ret.(Model), argv, cancelled)
		})
	}
}

func TestChildLogsDropStaleSelectorResults(t *testing.T) {
	cases := map[string]tea.Msg{
		"one container":  logContainersLoadedMsg{containers: []string{"app"}},
		"two containers": logContainersLoadedMsg{containers: []string{"app", "sidecar"}},
		"one pod":        podLogSelectMsg{items: []model.Item{{Name: "p1", Namespace: "default", Kind: "Pod"}}},
		"two pods":       podLogSelectMsg{items: []model.Item{{Name: "p1", Kind: "Pod"}, {Name: "p2", Kind: "Pod"}}},
		"pod error":      podLogSelectMsg{err: assert.AnError},
	}
	for name, msg := range cases {
		t.Run(name, func(t *testing.T) {
			m, argv, cancelled := childLogsViewer(t)
			m.loading = true
			m.logView.savedPodName = "other-tab-pod"

			ret, _ := m.Update(msg)

			assertChildLogsKept(t, m, ret.(Model), argv, cancelled)
		})
	}
}

func TestChildLogsDropStaleSelectorResultsInLogTop(t *testing.T) {
	cases := map[string]tea.Msg{
		"one container": logContainersLoadedMsg{containers: []string{"app"}},
		"one pod":       podLogSelectMsg{items: []model.Item{{Name: "p1", Namespace: "default", Kind: "Pod"}}},
	}
	for name, msg := range cases {
		t.Run(name, func(t *testing.T) {
			m, argv, cancelled := childLogsViewer(t)
			m.mode = modeLogTop

			ret, _ := m.Update(msg)

			got := ret.(Model)
			assert.False(t, *cancelled, "the supervisor keeps running")
			assert.Equal(t, m.logView.ch, got.logView.ch, "no other stream replaces it")
			noKubectlCalled(t, argv)
		})
	}
}

func TestChildLogsNeverAutoReconnect(t *testing.T) {
	m, argv, cancelled := childLogsViewer(t)
	require.False(t, m.shouldAutoReconnectLogs())

	ret, _ := m.Update(logStreamRestartMsg{ch: m.logView.ch})

	assertChildLogsKept(t, m, ret.(Model), argv, cancelled)
}

func TestWatchTickPollsChildLogsOfEveryTab(t *testing.T) {
	fg, bg := make(chan time.Time, 1), make(chan time.Time, 1)
	m := Model{watchMode: true, watchTickGen: 1, watchInterval: time.Second}
	m.logView.childPoll = fg
	m.tabs = []TabState{{}, {logChildPoll: bg, watchMode: true}}

	for range 2 {
		ret, _ := m.updateWatchTick(watchTickMsg{gen: 1})
		m = ret.(Model)
	}

	require.Len(t, fg, 1, "the tab on screen polls")
	assert.Len(t, bg, 1, "a background tab polls, and a full channel does not block the tick")

	<-fg
	m.watchMode = false
	m.updateWatchTick(watchTickMsg{gen: 1})
	assert.Empty(t, fg, "watch off stops polling")
}

func TestWatchTickPollsOnlyWatchingTabs(t *testing.T) {
	fg, watching, idle := make(chan time.Time, 1), make(chan time.Time, 1), make(chan time.Time, 1)
	m := Model{watchTickGen: 1, watchInterval: time.Second}
	m.logView.childPoll = fg
	m.tabs = []TabState{{logChildPoll: fg}, {logChildPoll: watching, watchMode: true}, {logChildPoll: idle}}

	m.updateWatchTick(watchTickMsg{gen: 1})

	assert.Empty(t, fg, "the tab on screen has watch off")
	assert.Len(t, watching, 1, "a background tab with watch on polls")
	assert.Empty(t, idle, "a background tab with watch off does not poll")
}

func TestChildLogsBackgroundNoticeSkipsStatusBar(t *testing.T) {
	m := basePush80Model()
	ch := make(chan string)
	m.tabs = append(m.tabs, TabState{logCh: ch})
	bg := len(m.tabs) - 1
	m.setStatusMessage("foreground", false)

	ret, _ := m.Update(logLineMsg{ch: ch, line: mark(childMarkError, "Listing child pods failed: forbidden")})
	m = ret.(Model)
	assert.Equal(t, "foreground", m.statusMessage, "a background tab does not take over the status bar")

	ret, _ = m.Update(logLineMsg{ch: ch, line: mark(childMarkTitle, "Logs: Task default/t (2 pods)")})
	m = ret.(Model)
	assert.Equal(t, "Logs: Task default/t (2 pods)", m.tabs[bg].logTitle)
	assert.Empty(t, m.tabs[bg].logLines)
}

func TestChildLogsSurviveTabSwitch(t *testing.T) {
	childKubectl(t)
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT, runningPod("pod-here", "default"))

	ret, cmd := m.Update(keyMsg(ui.ActiveKeybindings.Logs))
	m = pumpLogs(t, ret.(Model), cmd, func(m Model) bool { return m.logView.ch != nil })
	t.Cleanup(m.cancelAllTabLogStreams)

	poll := m.logView.childPoll
	require.NotNil(t, poll)
	m.saveCurrentTab()
	m.logView.childLogs = false
	m.logView.childPoll = nil
	m.loadTab(m.activeTab)
	assert.True(t, m.logView.childLogs)
	assert.Equal(t, poll, m.logView.childPoll)
}

func TestChildLogsQuitClearsChildState(t *testing.T) {
	m := Model{}
	m.logView.childLogs = true
	m.logView.childPoll = make(chan time.Time, 1)
	m = m.handleLogKeyQ()
	assert.False(t, m.logView.childLogs)
	assert.Nil(t, m.logView.childPoll)
}
