package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/logger"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// childLogsSentinel starts a marker the supervisor sends in the line stream,
// and the byte after it names the marker kind. updateLogLine turns markers
// into a title or status update, so they never reach a log buffer.
const childLogsSentinel = "\x00lfk:children\x00"

const (
	childMarkTitle = 't'
	childMarkInfo  = 'i'
	childMarkError = 'e'
)

const (
	maxChildLogStreams     = 20
	maxChildStreamFailures = 3
	// A watch interval below this would list the children faster than any
	// Pod comes and goes.
	minChildLogsPoll = 5 * time.Second
)

type childPod struct {
	ns, name, uid, phase string
	restarts             int
	created              time.Time
}

func (p childPod) key() string { return p.ns + "/" + p.name + "/" + p.uid }

var (
	podsRT        = model.ResourceTypeEntry{Kind: "Pod", APIVersion: "v1", Resource: "pods", Namespaced: true}
	replicaSetsRT = model.ResourceTypeEntry{Kind: "ReplicaSet", APIGroup: "apps", APIVersion: "v1", Resource: "replicasets", Namespaced: true}
	jobsRT        = model.ResourceTypeEntry{Kind: "Job", APIGroup: "batch", APIVersion: "v1", Resource: "jobs", Namespaced: true}
)

// listChildPods matches workload Pods by owner UID against one list per kind
// and namespace, so a poll costs the same for 1 or 100 workloads. A failed
// lookup is joined into the error and the Pods found are still returned.
func listChildPods(ctx context.Context, c *k8s.Client, kctx string, qs []k8s.LabelChildQuery) ([]childPod, error) {
	items, err := c.GetLabelChildren(ctx, kctx, qs)
	errs := []error{err}
	byKey := map[string]childPod{}
	addPod := func(it model.Item) {
		p := podFromItem(it)
		byKey[p.key()] = p
	}
	owners := map[string]bool{}
	// Deployments and CronJobs own their Pods through a ReplicaSet or a Job.
	grandOwners := map[string]bool{}
	var expand []k8s.LabelChildQuery
	queue := func(rt model.ResourceTypeEntry, ns string) {
		if !slices.ContainsFunc(expand, func(q k8s.LabelChildQuery) bool { return q.RT.Resource == rt.Resource && q.Namespace == ns }) {
			expand = append(expand, k8s.LabelChildQuery{RT: rt, Namespace: ns})
		}
	}
	for _, it := range items {
		switch it.Kind {
		case "Pod":
			addPod(it)
			continue
		case "Deployment":
			grandOwners[uidFrom(it.Raw)] = true
			queue(replicaSetsRT, it.Namespace)
		case "CronJob":
			grandOwners[uidFrom(it.Raw)] = true
			queue(jobsRT, it.Namespace)
		default:
			owners[uidFrom(it.Raw)] = true
		}
		queue(podsRT, it.Namespace)
	}
	if len(expand) > 0 {
		listed, err := c.GetLabelChildren(ctx, kctx, expand)
		errs = append(errs, err)
		for _, it := range listed {
			if it.Kind != "Pod" && ownedByAny(it, grandOwners) {
				owners[uidFrom(it.Raw)] = true
			}
		}
		for _, it := range listed {
			if it.Kind == "Pod" && ownedByAny(it, owners) {
				addPod(it)
			}
		}
	}
	pods := slices.Collect(maps.Values(byKey))
	slices.SortFunc(pods, func(a, b childPod) int {
		return cmp.Or(strings.Compare(a.ns, b.ns), strings.Compare(a.name, b.name), strings.Compare(a.uid, b.uid))
	})
	return pods, errors.Join(errs...)
}

func ownedByAny(it model.Item, uids map[string]bool) bool {
	u := unstructured.Unstructured{Object: it.Raw}
	return slices.ContainsFunc(u.GetOwnerReferences(), func(r metav1.OwnerReference) bool { return uids[string(r.UID)] })
}

func podFromItem(it model.Item) childPod {
	phase := it.Status
	if status, ok := it.Raw["status"].(map[string]any); ok {
		if ph, ok := status["phase"].(string); ok {
			phase = ph
		}
	}
	restarts := 0
	statuses, _, _ := unstructured.NestedSlice(it.Raw, "status", "containerStatuses")
	for _, cs := range statuses {
		if c, ok := cs.(map[string]any); ok {
			n, _, _ := unstructured.NestedInt64(c, "restartCount")
			restarts += int(n)
		}
	}
	return childPod{ns: it.Namespace, name: it.Name, uid: uidFrom(it.Raw), phase: phase, restarts: restarts, created: it.CreatedAt}
}

// state is what a restart or a phase change alters, so a Pod that was given
// up on can be tried again.
func (p childPod) state() string { return p.phase + "/" + strconv.Itoa(p.restarts) }

// A Pending Pod has no logs yet. It starts on a later poll.
func streamablePhase(phase string) bool {
	return phase == "Running" || phase == "Succeeded" || phase == "Failed"
}

type childStreamPlan struct {
	start  []childPod
	stop   []string
	capped int // Pods that want a stream, set only when the limit cut some off
}

// planChildStreams decides which streams to start and stop. A failed list
// stops nothing, so a flaky API server does not drop streams.
func planChildStreams(listed []childPod, active map[string]*childStream, done map[string]bool, listFailed bool, limit int) childStreamPlan {
	var p childStreamPlan
	if !listFailed {
		inList := make(map[string]bool, len(listed))
		for _, c := range listed {
			inList[c.key()] = true
		}
		for k := range active {
			if !inList[k] {
				p.stop = append(p.stop, k)
			}
		}
		slices.Sort(p.stop)
	}
	running := len(active) - len(p.stop)
	var want []childPod
	for _, c := range listed {
		if _, ok := active[c.key()]; !ok && !done[c.key()] && streamablePhase(c.phase) {
			want = append(want, c)
		}
	}
	slots := max(limit-running, 0)
	if len(want) > slots {
		p.capped = running + len(want)
		want = want[:slots]
	}
	p.start = want
	return p
}

type childStream struct {
	pod    childPod
	cancel context.CancelFunc
}

type childStreamExit struct {
	stream *childStream
	err    error
	// lastPod is the last prefixed Pod line the stream delivered, if any.
	lastPod string
}

// childLogSupervisor keeps one kubectl logs stream per child Pod and
// re-lists the children on every tick. It owns out and closes it after every
// stream has exited.
type childLogSupervisor struct {
	list       func(context.Context) ([]childPod, error)
	ticks      <-chan time.Time
	out        chan string
	kubectl    string
	kubeconfig string
	kctx       string
	title      string
	tail       int
	limit      int
	minPoll    time.Duration
	openedAt   time.Time

	active      map[string]*childStream
	done        map[string]bool
	doneState   map[string]string
	since       map[string]time.Time
	fails       map[string]int
	exits       chan childStreamExit
	lastTitle   string
	lastListErr string
	lastCapped  string
	lastPoll    time.Time
}

func newChildLogSupervisor(list func(context.Context) ([]childPod, error), ticks <-chan time.Time, kubectl, kubeconfig, kctx, title string) *childLogSupervisor {
	return &childLogSupervisor{
		list: list, ticks: ticks, out: make(chan string, 256),
		kubectl: kubectl, kubeconfig: kubeconfig, kctx: kctx, title: title,
		tail: ui.ConfigLogTailLines, limit: maxChildLogStreams, minPoll: minChildLogsPoll, openedAt: time.Now(),
		active: map[string]*childStream{}, done: map[string]bool{}, doneState: map[string]string{},
		since: map[string]time.Time{}, fails: map[string]int{},
		exits: make(chan childStreamExit),
	}
}

func (s *childLogSupervisor) run(ctx context.Context) {
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		close(s.out)
	}()
	s.reconcile(ctx, &wg)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ticks:
			if time.Since(s.lastPoll) >= s.minPoll {
				s.reconcile(ctx, &wg)
			}
		case e := <-s.exits:
			s.onExit(ctx, e)
		}
	}
}

func (s *childLogSupervisor) reconcile(ctx context.Context, wg *sync.WaitGroup) {
	s.lastPoll = time.Now()
	pods, err := s.list(ctx)
	if ctx.Err() != nil {
		return
	}
	for _, p := range pods {
		if k := p.key(); s.done[k] && s.doneState[k] != p.state() {
			delete(s.done, k)
			delete(s.fails, k)
		}
	}
	plan := planChildStreams(pods, s.active, s.done, err != nil, s.limit)
	for _, k := range plan.stop {
		s.active[k].cancel()
		delete(s.active, k)
	}
	for _, p := range plan.start {
		s.startStream(ctx, wg, p)
	}
	if err == nil {
		s.forgetGone(pods)
	}

	listErr, capped := "", ""
	if err != nil {
		listErr = "Listing child pods failed: " + err.Error()
	}
	if plan.capped > 0 {
		capped = fmt.Sprintf("Streaming %d of %d pods, the limit is %d", s.limit, plan.capped, s.limit)
	}
	s.notifyOnChange(ctx, &s.lastListErr, childMarkError, listErr)
	s.notifyOnChange(ctx, &s.lastCapped, childMarkInfo, capped)
	suffix := fmt.Sprintf(" (%d pods)", len(s.active))
	switch {
	case len(s.active) == 1:
		suffix = " (1 pod)"
	case len(s.active) == 0 && len(pods) == 0 && err == nil:
		suffix = " (waiting for pods)"
	}
	if t := s.title + suffix; t != s.lastTitle {
		s.lastTitle = t
		s.mark(ctx, childMarkTitle, t)
	}
}

func (s *childLogSupervisor) startStream(ctx context.Context, wg *sync.WaitGroup, p childPod) {
	args := []string{
		"logs", "-n", p.ns, "--context", s.kctx, "--all-containers=true", "--prefix",
		"--ignore-errors", "-f", "--timestamps", "--max-log-requests=20",
	}
	// A restart resumes where the last stream ended. A Pod created after the
	// viewer opened streams in full, so its first lines are not cut off.
	if since, ok := s.since[p.key()]; ok {
		args = append(args, "--since-time="+since.UTC().Format(time.RFC3339))
	} else if s.tail > 0 && !p.created.After(s.openedAt) {
		args = append(args, fmt.Sprintf("--tail=%d", s.tail))
	}
	args = append(args, "--", p.name)
	podCtx, cancel := context.WithCancel(ctx)
	cmd, stdout, err := startKubectl(podCtx, s.kubectl, s.kubeconfig, args)
	if err != nil {
		cancel()
		logger.Error("Failed to start kubectl logs (child pod)", "error", err, "pod", p.name, "namespace", logger.Redact(p.ns))
		s.fail(ctx, p, err)
		return
	}
	st := &childStream{pod: p, cancel: cancel}
	s.active[p.key()] = st
	wg.Go(func() {
		lastPod := pumpLines(podCtx, stdout, s.out)
		err := cmd.Wait()
		select {
		case s.exits <- childStreamExit{stream: st, err: err, lastPod: lastPod}:
		case <-ctx.Done():
		}
	})
}

func (s *childLogSupervisor) onExit(ctx context.Context, e childStreamExit) {
	k := e.stream.pod.key()
	if s.active[k] != e.stream {
		return
	}
	delete(s.active, k)
	e.stream.cancel()
	// Without a readable delivered timestamp the next attempt repeats the
	// previous request: a duplicate line beats a skipped one.
	if ts, ok := lineTimestamp(e.lastPod); ok {
		s.since[k] = ts
	}
	// Only failures in a row count toward giving up.
	if e.err == nil || e.lastPod != "" {
		delete(s.fails, k)
	}
	if e.err != nil {
		s.fail(ctx, e.stream.pod, e.err)
		return
	}
	if e.stream.pod.phase != "Running" {
		s.giveUp(e.stream.pod)
	}
}

// lineTimestamp reads the --timestamps value after the "[pod/name/c] " prefix.
func lineTimestamp(line string) (time.Time, bool) {
	_, rest, ok := strings.Cut(line, "] ")
	if !ok {
		return time.Time{}, false
	}
	ts, _, _ := strings.Cut(rest, " ")
	t, err := time.Parse(time.RFC3339Nano, ts)
	return t, err == nil
}

func (s *childLogSupervisor) giveUp(p childPod) {
	s.done[p.key()] = true
	s.doneState[p.key()] = p.state()
}

func (s *childLogSupervisor) fail(ctx context.Context, p childPod, err error) {
	k := p.key()
	s.fails[k]++
	if s.fails[k] >= maxChildStreamFailures {
		s.giveUp(p)
		s.mark(ctx, childMarkError, fmt.Sprintf("Stopped streaming pod %s/%s: %v", p.ns, p.name, err))
	}
}

// forgetGone drops the state of Pods that no longer exist, so a viewer left
// open on a busy parent does not grow without bound.
func (s *childLogSupervisor) forgetGone(listed []childPod) {
	seen := make(map[string]bool, len(listed))
	for _, p := range listed {
		seen[p.key()] = true
	}
	maps.DeleteFunc(s.done, func(k string, _ bool) bool { return !seen[k] })
	maps.DeleteFunc(s.doneState, func(k string, _ string) bool { return !seen[k] })
	maps.DeleteFunc(s.since, func(k string, _ time.Time) bool { return !seen[k] })
	maps.DeleteFunc(s.fails, func(k string, _ int) bool { return !seen[k] })
}

// notifyOnChange sends msg only when it differs from *last. An empty msg
// clears *last, so the notice fires again if the condition comes back.
func (s *childLogSupervisor) notifyOnChange(ctx context.Context, last *string, kind byte, msg string) {
	if msg == *last {
		return
	}
	*last = msg
	if msg != "" {
		s.mark(ctx, kind, msg)
	}
}

func (s *childLogSupervisor) mark(ctx context.Context, kind byte, msg string) {
	s.send(ctx, childLogsSentinel+string(kind)+msg)
}

func (s *childLogSupervisor) send(ctx context.Context, line string) {
	select {
	case s.out <- line:
	case <-ctx.Done():
	}
}
