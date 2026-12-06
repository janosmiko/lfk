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
		p := planChildStreams([]childPod{a, b}, map[string]bool{a.key(): true}, map[string]bool{b.key(): true}, false, 20)
		assert.Empty(t, p.start)
	})

	t.Run("stops pods no longer listed", func(t *testing.T) {
		p := planChildStreams([]childPod{a}, map[string]bool{a.key(): true, "ns/gone/x": true}, nil, false, 20)
		assert.Equal(t, []string{"ns/gone/x"}, p.stop)
	})

	t.Run("a failed list stops nothing", func(t *testing.T) {
		p := planChildStreams(nil, map[string]bool{a.key(): true}, nil, true, 20)
		assert.Empty(t, p.stop)
	})

	t.Run("cap", func(t *testing.T) {
		d := pod("ns", "d", "Failed")
		p := planChildStreams([]childPod{a, b, d}, map[string]bool{a.key(): true}, nil, false, 2)
		assert.Equal(t, keys(b), keys(p.start...))
		assert.Equal(t, 3, p.capped)
	})
}

func withOwner(u *unstructured.Unstructured, kind, name string) *unstructured.Unstructured {
	u.Object["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
		"apiVersion": "v1", "kind": kind, "name": name, "uid": name + "-uid",
	}}
	return u
}

func TestListChildPods(t *testing.T) {
	cronRT := model.ResourceTypeEntry{Kind: "CronJob", APIGroup: "batch", APIVersion: "v1", Resource: "cronjobs", Namespaced: true}
	rsRT := model.ResourceTypeEntry{Kind: "ReplicaSet", APIGroup: "apps", APIVersion: "v1", Resource: "replicasets", Namespaced: true}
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
		{RT: cronRT, Selector: "example.com/task-uid=task-uid"},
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

func TestIsChildLogRT(t *testing.T) {
	assert.True(t, isChildLogRT(labelPodRT))
	assert.True(t, isChildLogRT(labelJobRT))
	assert.False(t, isChildLogRT(model.ResourceTypeEntry{Kind: "Job", APIGroup: "example.com"}))
	assert.False(t, isChildLogRT(labelCMRT))
}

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
		if strings.HasPrefix(c, "logs_"+pod+"_") {
			n++
		}
	}
	return n
}

func startHarness(t *testing.T, list *stubChildList, script string, tweak func(*childLogSupervisor)) *supHarness {
	t.Helper()
	dir := t.TempDir()
	fakeKubectl(t, `
echo "$*" >> `+dir+`/calls
echo $$ > `+dir+`/pid-$2
`+script)
	kubectl, err := k8s.KubectlPath()
	require.NoError(t, err)

	h := &supHarness{ticks: make(chan time.Time), sink: &lineSink{done: make(chan struct{})}, dir: dir}
	h.sup = newChildLogSupervisor(list.list, h.ticks, kubectl, "", "test-ctx", "Logs: Task default/t")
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

const followForever = `echo "[pod/$2/c] line from $2"
exec sleep 30`

func TestChildLogSupervisorTailOnlyForOldPods(t *testing.T) {
	list := &stubChildList{}
	old := pod("default", "old", "Running")
	old.created = time.Now().Add(-time.Hour)
	list.set([]childPod{old}, nil)
	h := startHarness(t, list, followForever, func(s *childLogSupervisor) { s.tail = 50 })

	eventually(t, func() bool { return len(h.calls()) == 1 }, "old pod starts")
	assert.Contains(t, h.calls()[0], "--tail=50")
	assert.Contains(t, h.calls()[0], "-f")
	assert.Contains(t, h.calls()[0], "--context_test-ctx")

	fresh := pod("other", "fresh", "Running")
	fresh.created = time.Now().Add(time.Hour)
	list.set([]childPod{old, fresh}, nil)
	h.tick()

	eventually(t, func() bool { return h.callsFor("fresh") == 1 }, "new pod starts")
	for _, c := range h.calls() {
		if strings.HasPrefix(c, "logs_fresh_") {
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
		return slices.Contains(h.sink.snapshot(), childLogsTitleSentinel+"Logs: Task default/t (1 pod)")
	}, "count drops")
	assert.Equal(t, 1, h.callsFor("a"), "a keeps its stream")
}

func TestChildLogSupervisorDoesNotRestartFinishedPod(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "done", "Succeeded")}, nil)
	h := startHarness(t, list, `echo "[pod/$2/c] bye"
[ "$2" = done ] && exit 0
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
		return h.sink.count(childLogsErrSentinel) == 1
	}, "gives up with one notice")
	assert.Equal(t, maxChildStreamFailures, h.callsFor("bad"))
	h.tick()
	h.tick()
	assert.Equal(t, maxChildStreamFailures, h.callsFor("bad"))
	// A retry resumes after the failure instead of tailing the shown lines again.
	assert.Contains(t, h.calls()[1], "--since-time=")
	assert.NotContains(t, h.calls()[1], "--tail")
}

func TestChildLogSupervisorWaitsForPods(t *testing.T) {
	list := &stubChildList{}
	h := startHarness(t, list, followForever, nil)
	waiting := childLogsTitleSentinel + "Logs: Task default/t (waiting for pods)"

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

	eventually(t, func() bool { return h.sink.count(childLogsErrSentinel) == 1 }, "error notice")
	h.tick()
	h.tick()
	assert.Equal(t, 1, h.sink.count(childLogsErrSentinel))
	assert.Contains(t, strings.Join(h.sink.snapshot(), "\n"), "pods is forbidden")
	assert.Zero(t, h.sink.count(childLogsTitleSentinel+"Logs: Task default/t (waiting"), "an error is not waiting")
}

func TestChildLogSupervisorCapsStreams(t *testing.T) {
	list := &stubChildList{}
	list.set([]childPod{pod("default", "a", "Running"), pod("default", "b", "Running"), pod("default", "c", "Running")}, nil)
	h := startHarness(t, list, followForever, func(s *childLogSupervisor) { s.limit = 2 })

	eventually(t, func() bool { return h.sink.count(childLogsInfoSentinel) == 1 && len(h.calls()) == 2 }, "cap notice")
	h.tick()
	h.tick()
	assert.Len(t, h.calls(), 2)
	assert.Equal(t, 1, h.sink.count(childLogsInfoSentinel))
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

func TestChildLogsQueriesKeepWorkloadKindsOnly(t *testing.T) {
	setLabelChildren(t, "Task",
		ui.ChildRule{Kind: "ConfigMap", Selector: labelChildSelector},
		ui.ChildRule{Kind: "Pod", Selector: labelChildSelector},
	)
	assert.True(t, childLogsKind("Task"))
	assert.True(t, childLogsKind("task"))
	setLabelChildren(t, "Task", ui.ChildRule{Kind: "ConfigMap", Selector: labelChildSelector})
	assert.False(t, childLogsKind("Task"))
}
