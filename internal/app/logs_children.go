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

// childLogKindGroups maps each child kind whose Pods have logs to its API group.
var childLogKindGroups = map[string]string{
	"Pod": "", "ReplicaSet": "apps", "Deployment": "apps", "StatefulSet": "apps",
	"DaemonSet": "apps", "Job": "batch", "CronJob": "batch",
}

const childLogsPoll = 5 * time.Second

func kindHasNativeLogs(kind string) bool {
	return slices.ContainsFunc(model.ActionsForKind(kind), func(a model.ActionMenuItem) bool {
		return a.Label == "Logs"
	})
}

// childLogsKind reports whether a children rule of kind lists Pods or a workload.
func childLogsKind(kind string) bool {
	return slices.ContainsFunc(ui.ChildRulesFor(kind), func(r ui.ChildRule) bool {
		for k := range childLogKindGroups {
			if strings.EqualFold(r.Kind, k) {
				return true
			}
		}
		return false
	})
}

// isChildLogRT checks the group too, so a custom resource named Job is skipped.
func isChildLogRT(rt model.ResourceTypeEntry) bool {
	group, ok := childLogKindGroups[rt.Kind]
	return ok && group == rt.APIGroup
}

func withChildLogsAction(actions []model.ActionMenuItem, kind string) []model.ActionMenuItem {
	if !childLogsKind(kind) || slices.ContainsFunc(actions, func(a model.ActionMenuItem) bool { return a.Label == "Logs" }) {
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
	kubectlPath, err := k8s.KubectlPath()
	if err != nil {
		m.setStatusMessage("kubectl not found: "+err.Error(), true)
		return m, scheduleStatusClear()
	}
	plan := m.planLabelChildren(a.context, a.kind, a.name, a.namespace, uidFrom(a.raw), m.effectiveNamespace())
	qs := slices.DeleteFunc(plan.queries, func(q k8s.LabelChildQuery) bool { return !isChildLogRT(q.RT) })
	if len(qs) == 0 {
		msg := "No logs for " + a.kind
		if plan.err != nil {
			msg = fmt.Sprintf("%s: %v", msg, plan.err)
		}
		m.setStatusMessage(msg, true)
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
	ticker := time.NewTicker(childLogsPoll)
	sup := newChildLogSupervisor(list, ticker.C, kubectlPath, m.client.KubeconfigPathForContext(a.context), m.kubectlContext(a.context), title)
	ctx, cancel := context.WithCancel(context.Background())
	m.logView.cancel = cancel
	m.logView.ch = sup.out
	go func() {
		defer ticker.Stop()
		sup.run(ctx)
	}()

	cmds := []tea.Cmd{m.waitForLogLine()}
	if plan.err != nil {
		m.setErrorFromErr("Some children rules were skipped: ", plan.err)
		cmds = append(cmds, scheduleStatusClear())
	}
	return m, tea.Batch(cmds...)
}

// applyChildLogsSentinel turns a supervisor marker into a title or status
// update, false for an ordinary line. clear is set only for a status update,
// so a title change does not cut another status message short.
func (m *Model) applyChildLogsSentinel(line string, title *string) (handled bool, clear tea.Cmd) {
	if t, ok := strings.CutPrefix(line, childLogsTitleSentinel); ok {
		*title = t
		return true, nil
	}
	if msg, ok := strings.CutPrefix(line, childLogsInfoSentinel); ok {
		m.setStatusMessage(msg, false)
		return true, scheduleStatusClear()
	}
	if msg, ok := strings.CutPrefix(line, childLogsErrSentinel); ok {
		m.setStatusMessage(msg, true)
		return true, scheduleStatusClear()
	}
	return false, nil
}
