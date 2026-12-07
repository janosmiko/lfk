package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

func kindHasNativeLogs(kind string) bool {
	return slices.ContainsFunc(model.ActionsForKind(kind), func(a model.ActionMenuItem) bool {
		return a.Label == "Logs"
	})
}

// podLogsRT reports whether rt is a Pod or a built-in workload that owns Pods.
// It checks the group too, so a custom resource named Job is skipped.
func podLogsRT(rt model.ResourceTypeEntry) bool {
	switch rt.Kind {
	case "Pod":
		return rt.APIGroup == ""
	case "ReplicaSet", "Deployment", "StatefulSet", "DaemonSet":
		return rt.APIGroup == "apps"
	case "Job", "CronJob":
		return rt.APIGroup == "batch"
	}
	return false
}

// childLogsKind reports whether a children rule of kind resolves to Pods or a workload.
func (m Model) childLogsKind(kctx, kind string) bool {
	discovered := m.discoveredResources[kctx]
	return slices.ContainsFunc(ui.ChildRulesFor(kind), func(r ui.ChildRule) bool {
		rt, ok := model.FindResourceTypeByKind(r.Kind, discovered)
		return ok && podLogsRT(rt)
	})
}

func (m Model) withChildLogsAction(actions []model.ActionMenuItem, kind string) []model.ActionMenuItem {
	if !m.childLogsKind(m.actionCtx.context, kind) || slices.ContainsFunc(actions, func(a model.ActionMenuItem) bool { return a.Label == "Logs" }) {
		return actions
	}
	return append(actions, model.ActionMenuItem{Label: "Logs", Description: "Stream logs of child pods", Key: "L"})
}

// bulkNoLogsKind returns the first selected kind that has no logs. Rows of a
// single-kind list carry no Kind, so fallback stands in for them.
func bulkNoLogsKind(items []model.Item, fallback string) (string, bool) {
	for _, it := range items {
		kind := it.Kind
		if kind == "" {
			kind = fallback
		}
		if !kindHasNativeLogs(kind) {
			return kind, true
		}
	}
	return "", false
}

func (m Model) startChildLogs() (tea.Model, tea.Cmd) {
	a := m.actionCtx
	plan := m.planLabelChildren(a.context, a.kind, a.name, a.namespace, uidFrom(a.raw), m.effectiveNamespace())
	qs := slices.DeleteFunc(plan.queries, func(q k8s.LabelChildQuery) bool { return !podLogsRT(q.RT) })
	if len(qs) == 0 {
		msg := "No logs for " + a.kind
		if plan.err != nil {
			msg = fmt.Sprintf("%s: %v", msg, plan.err)
		}
		m.setStatusMessage(msg, true)
		return m, scheduleStatusClear()
	}
	kubectlPath, err := k8s.KubectlPath()
	if err != nil {
		m.setStatusMessage("kubectl not found: "+err.Error(), true)
		return m, scheduleStatusClear()
	}

	title := "Logs: " + resourceTitleLabel(a.kind, m.actionNamespace(), a.name)
	m.openMultiLogViewer(title, nil)
	m.logView.childLogs = true
	m.logView.parentKind = ""
	m.logView.parentName = ""
	m.addLogEntry("DBG", "Streaming logs of child pods of "+title)

	client := m.client
	list := func(ctx context.Context) ([]childPod, error) { return listChildPods(ctx, client, a.context, qs) }
	poll := make(chan time.Time, 1)
	sup := newChildLogSupervisor(list, poll, kubectlPath, m.client.KubeconfigPathForContext(a.context), m.kubectlContext(a.context), title)
	ctx, cancel := context.WithCancel(context.Background())
	m.logView.cancel = cancel
	m.logView.ch = sup.out
	m.logView.childPoll = poll
	go sup.run(ctx)

	cmds := []tea.Cmd{m.waitForLogLine()}
	if plan.err != nil {
		m.setErrorFromErr("Some children rules were skipped: ", plan.err)
		cmds = append(cmds, scheduleStatusClear())
	}
	return m, tea.Batch(cmds...)
}

// pollChildLogs wakes the child logs supervisor of every tab, so child Pods
// are listed at the watch interval with its focus and idle throttling.
func (m Model) pollChildLogs() {
	wake := func(ch chan time.Time) {
		select {
		case ch <- time.Now():
		default:
		}
	}
	if m.watchMode {
		wake(m.logView.childPoll)
	}
	for i, t := range m.tabs {
		if i != m.activeTab && t.watchMode {
			wake(t.logChildPoll)
		}
	}
}

// childLogsOnScreen guards the pod and container lookups of the log viewer.
// A child logs viewer never starts one, so a result that lands on it belongs
// to another viewer, and acting on it would replace the child pod streams.
func (m Model) childLogsOnScreen() bool {
	return m.logView.childLogs && (m.mode == modeLogs || m.mode == modeLogTop)
}

// applyChildLogsSentinel turns a supervisor marker into a title or status
// update, false for an ordinary line. clear is set only for a status update,
// so a title change does not cut another status message short. A background
// tab drops its notices, as the status bar belongs to the tab on screen.
func (m *Model) applyChildLogsSentinel(line string, title *string, foreground bool) (handled bool, clear tea.Cmd) {
	rest, ok := strings.CutPrefix(line, childLogsSentinel)
	if !ok || rest == "" {
		return false, nil
	}
	kind, msg := rest[0], rest[1:]
	if kind == childMarkTitle {
		*title = msg
		return true, nil
	}
	if !foreground {
		return true, nil
	}
	m.setStatusMessage(msg, kind == childMarkError)
	return true, scheduleStatusClear()
}
