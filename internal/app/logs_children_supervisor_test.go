package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

func pod(ns, name, phase string) childPod {
	return childPod{ns: ns, name: name, uid: name + "-uid", phase: phase}
}

func keys(ps ...childPod) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.key())
	}
	return out
}

func TestPlanChildStreams(t *testing.T) {
	a, b, c := pod("ns", "a", "Running"), pod("ns", "b", "Succeeded"), pod("ns", "c", "Pending")

	t.Run("starts streamable pods only", func(t *testing.T) {
		p := planChildStreams([]childPod{a, b, c}, nil, nil, false, 20)
		assert.Equal(t, keys(a, b), keys(p.start...))
		assert.Empty(t, p.stop)
		assert.Zero(t, p.capped)
	})

	t.Run("skips active and done pods", func(t *testing.T) {
		p := planChildStreams([]childPod{a, b}, map[string]*childStream{a.key(): {}}, map[string]bool{b.key(): true}, false, 20)
		assert.Empty(t, p.start)
	})

	t.Run("stops pods no longer listed", func(t *testing.T) {
		p := planChildStreams([]childPod{a}, map[string]*childStream{a.key(): {}, "ns/gone/x": {}}, nil, false, 20)
		assert.Equal(t, []string{"ns/gone/x"}, p.stop)
	})

	t.Run("a failed list stops nothing", func(t *testing.T) {
		p := planChildStreams(nil, map[string]*childStream{a.key(): {}}, nil, true, 20)
		assert.Empty(t, p.stop)
	})

	t.Run("cap", func(t *testing.T) {
		d := pod("ns", "d", "Failed")
		p := planChildStreams([]childPod{a, b, d}, map[string]*childStream{a.key(): {}}, nil, false, 2)
		assert.Equal(t, keys(b), keys(p.start...))
		assert.Equal(t, 3, p.capped)
	})
}

var (
	deployRT    = model.ResourceTypeEntry{Kind: "Deployment", APIGroup: "apps", APIVersion: "v1", Resource: "deployments", Namespaced: true}
	cronJobRT   = model.ResourceTypeEntry{Kind: "CronJob", APIGroup: "batch", APIVersion: "v1", Resource: "cronjobs", Namespaced: true}
	rsRT        = model.ResourceTypeEntry{Kind: "ReplicaSet", APIGroup: "apps", APIVersion: "v1", Resource: "replicasets", Namespaced: true}
	workloadRTs = []model.ResourceTypeEntry{
		deployRT, cronJobRT, rsRT,
		{Kind: "StatefulSet", APIGroup: "apps", APIVersion: "v1", Resource: "statefulsets", Namespaced: true},
		{Kind: "DaemonSet", APIGroup: "apps", APIVersion: "v1", Resource: "daemonsets", Namespaced: true},
	}
)

func withOwner(u *unstructured.Unstructured, kind, name string) *unstructured.Unstructured {
	u.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
		"apiVersion": "v1", "kind": kind, "name": name, "uid": name + "-uid",
	}}
	return u
}

func TestListChildPods(t *testing.T) {
	m, dyn := labelChildModel(t, taskRT,
		runningPod("p-direct", "default"),
		labeledChild("batch/v1", "Job", "j1", "default", "task-uid", ""),
		withOwner(runningPod("p-job", "default"), "Job", "j1"),
		labeledChild("batch/v1", "CronJob", "cj", "other", "task-uid", ""),
		withOwner(labeledChild("batch/v1", "Job", "cj-1", "other", "", ""), "CronJob", "cj"),
		withOwner(runningPod("p-cron", "other"), "Job", "cj-1"),
		labeledChild("apps/v1", "ReplicaSet", "rs1", "default", "task-uid", ""),
		withOwner(runningPod("p-rs", "default"), "ReplicaSet", "rs1"),
	)
	qs := []k8s.LabelChildQuery{
		{RT: labelPodRT, Selector: "example.com/task-uid=task-uid"},
		{RT: labelJobRT, Namespace: "default", Selector: "example.com/task-uid=task-uid"},
		{RT: cronJobRT, Selector: "example.com/task-uid=task-uid"},
		{RT: rsRT, Namespace: "default", Selector: "example.com/task-uid=task-uid"},
	}

	pods, err := listChildPods(t.Context(), m.client, "test-ctx", qs)
	require.NoError(t, err)
	names := make([]string, 0, len(pods))
	for _, p := range pods {
		names = append(names, p.ns+"/"+p.name+":"+p.phase)
	}
	assert.Equal(t, []string{"default/p-direct:Running", "default/p-job:Running", "default/p-rs:Running", "other/p-cron:Running"}, names)

	dyn.PrependReactor("list", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "jobs"}, "", nil)
	})
	pods, err = listChildPods(t.Context(), m.client, "test-ctx", qs[:2])
	require.Error(t, err, "a failed rule is reported")
	assert.NotEmpty(t, pods, "the rules that worked still count")
}

func TestListChildPodsListsEachKindOncePerNamespace(t *testing.T) {
	objs := make([]runtime.Object, 0, 16)
	objs = append(objs, runningPod("stray", "default"))
	for _, j := range []string{"j1", "j2", "j3"} {
		objs = append(objs, labeledChild("batch/v1", "Job", j, "default", "task-uid", ""),
			withOwner(runningPod("p-"+j, "default"), "Job", j))
	}
	for _, d := range []string{"d1", "d2"} {
		objs = append(objs, labeledChild("apps/v1", "Deployment", d, "default", "task-uid", ""),
			withOwner(labeledChild("apps/v1", "ReplicaSet", d+"-rs", "default", "", ""), "Deployment", d),
			withOwner(runningPod("p-"+d, "default"), "ReplicaSet", d+"-rs"))
	}
	objs = append(objs, labeledChild("batch/v1", "CronJob", "cj", "default", "task-uid", ""),
		withOwner(labeledChild("batch/v1", "Job", "cj-1", "default", "", ""), "CronJob", "cj"),
		withOwner(runningPod("p-cj", "default"), "Job", "cj-1"))
	m, dyn := labelChildModel(t, taskRT, objs...)
	sel := "example.com/task-uid=task-uid"
	qs := []k8s.LabelChildQuery{
		{RT: labelJobRT, Namespace: "default", Selector: sel},
		{RT: deployRT, Namespace: "default", Selector: sel},
		{RT: cronJobRT, Namespace: "default", Selector: sel},
	}
	dyn.ClearActions()

	pods, err := listChildPods(t.Context(), m.client, "test-ctx", qs)

	require.NoError(t, err)
	names := make([]string, 0, len(pods))
	for _, p := range pods {
		names = append(names, p.name)
	}
	assert.Equal(t, []string{"p-cj", "p-d1", "p-d2", "p-j1", "p-j2", "p-j3"}, names)
	expansions := map[string]int{}
	for _, a := range dyn.Actions() {
		if l, ok := a.(k8stesting.ListAction); ok && l.GetListRestrictions().Labels.Empty() {
			expansions[a.GetResource().Resource]++
		}
	}
	assert.Equal(t, map[string]int{"pods": 1, "replicasets": 1, "jobs": 1}, expansions)
	assert.Len(t, dyn.Actions(), len(qs)+3, "no lookups beyond the child lists and one list per expanded kind")
}

func TestPodLogsRT(t *testing.T) {
	assert.True(t, podLogsRT(labelPodRT))
	assert.True(t, podLogsRT(labelJobRT))
	assert.False(t, podLogsRT(model.ResourceTypeEntry{Kind: "Job", APIGroup: "example.com"}))
	assert.False(t, podLogsRT(labelCMRT))
}

func mark(kind byte, msg string) string { return childLogsSentinel + string(kind) + msg }

type stubChildList struct {
	mu   sync.Mutex
	pods []childPod
	err  error
}

func (s *stubChildList) set(pods []childPod, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pods, s.err = pods, err
}

func (s *stubChildList) list(context.Context) ([]childPod, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pods), s.err
}

type lineSink struct {
	mu    sync.Mutex
	lines []string
	done  chan struct{}
}

func (l *lineSink) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

func (l *lineSink) count(prefix string) int {
	n := 0
	for _, s := range l.snapshot() {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

type supHarness struct {
	sup    *childLogSupervisor
	ticks  chan time.Time
	cancel context.CancelFunc
	sink   *lineSink
	dir    string
}

func (h *supHarness) tick() { h.ticks <- time.Now() }

func (h *supHarness) calls() []string { return readCalls(h.dir) }

func (h *supHarness) callsFor(pod string) int {
	n := 0
	for _, c := range h.calls() {
		if strings.HasSuffix(c, "_--_"+pod) {
			n++
		}
	}
	return n
}

func startHarness(t *testing.T, list *stubChildList, script string, tweak func(*childLogSupervisor)) *supHarness {
	t.Helper()
	dir := t.TempDir()
	fakeKubectl(t, podArg+`
echo "$*" >> `+dir+`/calls
echo $$ > `+dir+`/pid-$p
`+script)
	kubectl, err := k8s.KubectlPath()
	require.NoError(t, err)

	h := &supHarness{ticks: make(chan time.Time), sink: &lineSink{done: make(chan struct{})}, dir: dir}
	h.sup = newChildLogSupervisor(list.list, h.ticks, kubectl, "", "test-ctx", "Logs: Task default/t")
	h.sup.minPoll = 0
	if tweak != nil {
		tweak(h.sup)
	}
	ctx, cancel := context.WithCancel(t.Context())
	h.cancel = cancel
	go h.sup.run(ctx)
	go func() {
		defer close(h.sink.done)
		for line := range h.sup.out {
			h.sink.mu.Lock()
			h.sink.lines = append(h.sink.lines, line)
			h.sink.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-h.sink.done
	})
	return h
}

func eventually(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	require.Eventually(t, cond, 5*time.Second, 10*time.Millisecond, msg)
}

func assertProcessGone(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	eventually(t, func() bool {
		p, err := os.FindProcess(pid)
		return err != nil || p.Signal(syscall.Signal(0)) != nil
	}, "kubectl process must be killed")
}

const followForever = `echo "[pod/$p/c] line from $p"
exec sleep 30`

func TestChildLogSupervisorTailOnlyForOldPods(t *testing.T) {
	list := &stubChildList{}
	old := pod("default", "old", "Running")
	old.created = time.Now().Add(-time.Hour)
	list.set([]childPod{old}, nil)
	h := startHarness(t, list, followForever, func(s *childLogSupervisor) { s.tail = 50 })

	eventually(t, func() bool { return len(h.calls()) == 1 }, "old pod starts")
	assert.True(t, strings.HasPrefix(h.calls()[0], "logs_-n_default_"), h.calls()[0])
	assert.True(t, strings.HasSuffix(h.calls()[0], "_--_old"), "the pod name follows -- so it can never parse as a flag")
	assert.Contains(t, h.calls()[0], "--tail=50")
	assert.Contains(t, h.calls()[0], "-f")
	assert.Contains(t, h.calls()[0], "--context_test-ctx")

	fresh := pod("other", "fresh", "Running")
	fresh.created = time.Now().Add(time.Hour)
	list.set([]childPod{old, fresh}, nil)
	h.tick()

	eventually(t, func() bool { return h.callsFor("fresh") == 1 }, "new pod starts")
	for _, c := range h.calls() {
		if strings.HasSuffix(c, "_--_fresh") {
			assert.NotContains(t, c, "--tail")
			assert.Contains(t, c, "-n_other")
		}
	}
	eventually(t, func() bool { return h.sink.count("[pod/fresh") == 1 }, "fresh pod lines stream")
}

func TestChildLogSupervisorStopsRemovedPod(t *testing.T) {
	list := &stubChildList{}
	a, b := pod("default", "a", "Running"), pod("default", "b", "Running")
	list.set([]childPod{a, b}, nil)
	h := startHarness(t, list, followForever, nil)
	eventually(t, func() bool { return len(h.calls()) == 2 && h.sink.count("[pod/") == 2 }, "both stream")

	list.set([]childPod{a}, nil)
	h.tick()

	assertProcessGone(t, filepath.Join(h.dir, "pid-b"))
	eventually(t, func() bool {
		return slices.Contains(h.sink.snapshot(), mark(childMarkTitle, "Logs: Task default/t (1 pod)"))
	}, "count drops")
	assert.Equal(t, 1, h.callsFor("a"), "a keeps its stream")
}

func TestChildLogSupervisorDoesNotRestartFinishedPod(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "done", "Succeeded")}, nil)
	h := startHarness(t, list, `echo "[pod/$p/c] bye"
[ "$p" = done ] && exit 0
exec sleep 30`, nil)
	eventually(t, func() bool { return h.sink.count("[pod/done") == 1 }, "finished pod prints")

	// The new pod proves the ticks ran.
	list.set([]childPod{pod("default", "done", "Succeeded"), pod("default", "next", "Running")}, nil)
	for range 3 {
		h.tick()
	}
	eventually(t, func() bool { return h.callsFor("next") == 1 }, "ticks processed")
	h.tick()
	assert.Equal(t, 1, h.callsFor("done"))
}

func TestChildLogSupervisorGivesUpAfterFailures(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "bad", "Running")}, nil)
	h := startHarness(t, list, `echo "error: boom"
exit 1`, nil)

	eventually(t, func() bool {
		select {
		case h.ticks <- time.Now():
		case <-time.After(10 * time.Millisecond):
		}
		return h.sink.count(mark(childMarkError, "")) == 1
	}, "gives up with one notice")
	assert.Equal(t, maxChildStreamFailures, h.callsFor("bad"))
	h.tick()
	h.tick()
	assert.Equal(t, maxChildStreamFailures, h.callsFor("bad"))
	// No pod line was delivered, so a retry repeats the original request.
	assert.NotContains(t, h.calls()[1], "--since-time=")
}

func TestChildLogSupervisorResumesFromLastDeliveredTimestamp(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "flaky", "Running")}, nil)
	h := startHarness(t, list, `echo "[pod/$p/c] 2024-05-01T10:00:00.123456789Z hi"
exit 1`, nil)

	eventually(t, func() bool {
		select {
		case h.ticks <- time.Now():
		case <-time.After(10 * time.Millisecond):
		}
		return h.callsFor("flaky") >= 2
	}, "stream restarts")
	assert.NotContains(t, h.calls()[0], "--since-time=")
	assert.Contains(t, h.calls()[1], "--since-time=2024-05-01T10:00:00Z")
}

func TestChildLogSupervisorKeepsCheckpointOnCutTimestamp(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "cut", "Running")}, nil)
	h := startHarness(t, list, `printf "[pod/$p/c] 2024-05-01T10:0"
exit 1`, nil)

	eventually(t, func() bool {
		select {
		case h.ticks <- time.Now():
		case <-time.After(10 * time.Millisecond):
		}
		return h.callsFor("cut") >= 2
	}, "stream restarts")
	assert.NotContains(t, h.calls()[1], "--since-time=", "a cut timestamp does not move the checkpoint")
}

func TestChildLogSupervisorRetriesPodThatRestarted(t *testing.T) {
	list := &stubChildList{}
	bad := pod("default", "bad", "Running")
	list.set([]childPod{bad}, nil)
	h := startHarness(t, list, `echo "error: boom"
exit 1`, nil)
	tickUntil := func(cond func() bool, msg string) {
		eventually(t, func() bool {
			select {
			case h.ticks <- time.Now():
			case <-time.After(10 * time.Millisecond):
			}
			return cond()
		}, msg)
	}
	tickUntil(func() bool { return h.sink.count(mark(childMarkError, "")) == 1 }, "gives up")
	require.Equal(t, maxChildStreamFailures, h.callsFor("bad"))

	bad.restarts++
	list.set([]childPod{bad}, nil)
	tickUntil(func() bool { return h.callsFor("bad") > maxChildStreamFailures }, "streams again after the pod restarted")
}

func TestChildLogSupervisorIgnoresTicksBelowFloor(t *testing.T) {
	list := &stubChildList{}
	h := startHarness(t, list, followForever, func(s *childLogSupervisor) { s.minPoll = time.Hour })
	eventually(t, func() bool { return h.sink.count(mark(childMarkTitle, "")) == 1 }, "first poll")

	list.set([]childPod{pod("default", "late", "Running")}, nil)
	for range 3 {
		h.tick()
	}
	h.cancel()
	<-h.sink.done

	assert.Zero(t, h.sink.count(mark(childMarkTitle, "Logs: Task default/t (1 pod)")), "ticks inside the floor do not list again")
}

func TestChildLogSupervisorKeepsRetryingPodThatLogs(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "flaky", "Running")}, nil)
	h := startHarness(t, list, `echo "[pod/$p/c] hi"
exit 1`, nil)

	eventually(t, func() bool {
		select {
		case h.ticks <- time.Now():
		case <-time.After(10 * time.Millisecond):
		}
		return h.callsFor("flaky") > maxChildStreamFailures+1
	}, "a stream that delivered log lines keeps restarting")
	assert.Zero(t, h.sink.count(mark(childMarkError, "")))
}

func TestChildLogSupervisorCleanExitResetsFailures(t *testing.T) {
	s := newChildLogSupervisor(nil, nil, "", "", "", "")
	st := &childStream{pod: pod("default", "a", "Running"), cancel: func() {}}
	k := st.pod.key()
	s.active[k] = st
	s.fails[k] = maxChildStreamFailures - 1

	s.onExit(t.Context(), childStreamExit{stream: st})

	assert.NotContains(t, s.fails, k)
	assert.False(t, s.done[k], "a running pod restarts")
}

func TestChildLogSupervisorWaitsForPods(t *testing.T) {
	list := &stubChildList{}
	h := startHarness(t, list, followForever, nil)
	waiting := mark(childMarkTitle, "Logs: Task default/t (waiting for pods)")

	eventually(t, func() bool { return h.sink.count(waiting) == 1 }, "waiting notice")
	h.tick()
	h.tick()
	assert.Equal(t, 1, h.sink.count(waiting), "sent only on change")

	list.set([]childPod{pod("default", "late", "Running")}, nil)
	h.tick()
	eventually(t, func() bool { return h.sink.count("[pod/late") == 1 }, "late pod streams")
}

func TestChildLogSupervisorReportsListErrorOnce(t *testing.T) {
	list := &stubChildList{}
	list.set(nil, errors.New("pods is forbidden"))
	h := startHarness(t, list, followForever, nil)

	eventually(t, func() bool { return h.sink.count(mark(childMarkError, "")) == 1 }, "error notice")
	h.tick()
	h.tick()
	assert.Equal(t, 1, h.sink.count(mark(childMarkError, "")))
	assert.Contains(t, strings.Join(h.sink.snapshot(), "\n"), "pods is forbidden")
	assert.Zero(t, h.sink.count(mark(childMarkTitle, "Logs: Task default/t (waiting")), "an error is not waiting")
}

func TestChildLogSupervisorDedupsEachNoticeKind(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "bad", "Running")}, errors.New("jobs is forbidden"))
	h := startHarness(t, list, `[ "$p" = bad ] && { echo "error: boom"; exit 1; }
`+followForever, nil)
	listErr := mark(childMarkError, "Listing child pods failed")

	eventually(t, func() bool {
		select {
		case h.ticks <- time.Now():
		case <-time.After(10 * time.Millisecond):
		}
		return h.sink.count(mark(childMarkError, "Stopped streaming")) == 1
	}, "pod failure notice")
	h.tick()
	// The probe line comes after every notice of the ticks before it.
	list.set([]childPod{pod("default", "bad", "Running"), pod("default", "probe", "Running")}, errors.New("jobs is forbidden"))
	h.tick()
	eventually(t, func() bool { return h.sink.count("[pod/probe") == 1 }, "probe streams")
	assert.Equal(t, 1, h.sink.count(listErr), "a failure notice in between does not re-send the list error")
}

func TestChildLogSupervisorCapsStreams(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "a", "Running"), pod("default", "b", "Running"), pod("default", "c", "Running")}, nil)
	h := startHarness(t, list, followForever, func(s *childLogSupervisor) { s.limit = 2 })

	eventually(t, func() bool { return h.sink.count(mark(childMarkInfo, "")) == 1 && len(h.calls()) == 2 }, "cap notice")
	h.tick()
	h.tick()
	assert.Len(t, h.calls(), 2)
	assert.Equal(t, 1, h.sink.count(mark(childMarkInfo, "")))
	assert.Contains(t, strings.Join(h.sink.snapshot(), "\n"), "2 of 3")
}

func TestChildLogSupervisorCloseKillsEverything(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "a", "Running"), pod("other", "b", "Running")}, nil)
	h := startHarness(t, list, followForever, nil)
	eventually(t, func() bool { return h.sink.count("[pod/") == 2 }, "both stream")

	h.cancel()
	select {
	case <-h.sink.done:
	case <-time.After(2 * time.Second):
		t.Fatal("out channel did not close")
	}
	for _, p := range []string{"a", "b"} {
		assertProcessGone(t, filepath.Join(h.dir, "pid-"+p))
	}
}

func TestWhichKeyChildLogsUsesRowClusterInUnionView(t *testing.T) {
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Pod", Selector: labelChildSelector})
	m, _ := labelChildModel(t, taskRT)
	m.unionMode = true
	m.nav.Context = UnionContextSentinel
	m.nav.Level = model.LevelResources
	m.middleItems[0].ClusterName = "test-ctx"

	var avail func(*wkCtx) bool
	for _, a := range whichKeyExplorerActionList {
		if a.Label == "Logs (fullscreen)" {
			avail = a.Avail
		}
	}
	require.NotNil(t, avail)
	assert.True(t, avail(newWKCtx(&m)))
}

func TestChildLogsQueriesKeepWorkloadKindsOnly(t *testing.T) {
	setLabelChildren(t, "Task",
		ui.ChildRule{Kind: "ConfigMap", Selector: labelChildSelector},
		ui.ChildRule{Kind: "Pod", Selector: labelChildSelector},
	)
	m, _ := labelChildModel(t, taskRT)
	assert.True(t, m.childLogsKind("test-ctx", "Task"))
	assert.True(t, m.childLogsKind("test-ctx", "task"))
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "ConfigMap", Selector: labelChildSelector})
	assert.False(t, m.childLogsKind("test-ctx", "Task"))

	setLabelChildren(t, "Task", ui.ChildRule{Kind: "Job", Selector: labelChildSelector})
	m.discoveredResources["test-ctx"] = []model.ResourceTypeEntry{taskRT, {Kind: "Job", APIGroup: "example.com", APIVersion: "v1", Resource: "jobs"}}
	assert.False(t, m.childLogsKind("test-ctx", "Task"), "a custom resource named Job has no pod logs")
}
