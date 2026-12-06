package app

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/janosmiko/lfk/internal/ui"
)

// executeActionHelmHistory handles the read-only "History" action for HelmRelease.
// It opens the history overlay in a loading state and issues a command to
// fetch revisions. The overlay shows a loading placeholder until the fetch
// completes so the user never sees a misleading empty-state message.
func (m Model) executeActionHelmHistory() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	m.addLogEntry("DBG", fmt.Sprintf("$ helm history %s -n %s --kube-context %s -o json", name, ns, ctx))
	m.overlay = overlayHelmHistory
	m.helmHistoryCursor = 0
	m.helmHistoryRevisions = nil
	m.helmRevisionsLoading = true
	return m, m.loadHelmHistory()
}

// executeActionLogs handles the "Logs" action.
func (m Model) executeActionLogs() (tea.Model, tea.Cmd) {
	return m.executeActionLogsWithTail("Logs", ui.ConfigLogTailLines)
}

// executeActionTailLogs handles the "Tail Logs" action, loading only the short
// tail count (ConfigLogTailLinesShort) for a lightweight quick peek.
func (m Model) executeActionTailLogs() (tea.Model, tea.Cmd) {
	return m.executeActionLogsWithTail("Tail Logs", ui.ConfigLogTailLinesShort)
}

// executeActionLogsWithTail is the shared implementation for both Logs and Tail
// Logs. tailLines controls the --tail value; pendingLabel is stored in
// m.pendingAction so the pod/container-selection overlays can continue with the
// correct action label.
func (m Model) executeActionLogsWithTail(pendingLabel string, tailLines int) (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	kind := m.actionCtx.kind
	if m.actionCtx.containerName == "" && !kindHasNativeLogs(kind) {
		if pendingLabel == "Logs" && childLogsKind(kind) {
			return m.startChildLogs()
		}
		m.setStatusMessage("No logs for "+kind, true)
		return m, scheduleStatusClear()
	}
	isGroupResource := kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" ||
		kind == "Job" || kind == "CronJob" || kind == "Service"

	if isGroupResource && m.actionCtx.containerName == "" {
		// Save parent resource context for pod/container re-selection from the log viewer.
		m.logView.parentKind = m.actionCtx.kind
		m.logView.parentName = m.actionCtx.name
		// Stream all pods at once using label selector (no pod selection step).
		// The user can still filter pods/containers from the log viewer overlay.
	}

	if kind != "Pod" && !isGroupResource && m.actionCtx.containerName == "" {
		m.pendingAction = pendingLabel
		return m, m.loadContainersForAction()
	}

	// Direct log streaming for pods or when container is already selected.
	// Reset parent context only for non-group resources so stale values
	// from a previous session don't leak. Group resources keep their
	// parent context for the pod/container re-selection overlay.
	if !isGroupResource {
		m.logView.parentKind = ""
		m.logView.parentName = ""
	}

	kubectlCtx := m.kubectlContext(ctx)
	if m.actionCtx.containerName != "" {
		m.addLogEntry("DBG", fmt.Sprintf("$ kubectl logs -f %s -c %s -n %s --context %s", name, m.actionCtx.containerName, ns, kubectlCtx))
	} else {
		m.addLogEntry("DBG", fmt.Sprintf("$ kubectl logs -f %s --all-containers --prefix -n %s --context %s", name, ns, kubectlCtx))
	}
	// Initialize log viewer state.
	m.mode = modeLogs
	m.resetLogBuffer()
	m.logView.scroll = 0
	m.logView.follow = true
	m.logView.wrap = m.viewerPrefs[prefLogWrap]
	m.logView.lineNumbers = true
	m.logView.timestamps = m.viewerPrefs[prefLogShowTimestamps]
	m.logView.hidePrefixes = !m.viewerPrefs[prefLogShowPrefixes]
	m.logView.previewVisible = m.viewerPrefs[prefLogShowPreview]
	m.logView.previous = false
	m.logView.isMulti = false
	m.logView.childLogs = false
	m.logView.multiItems = nil
	m.logView.containers = nil
	// For single-container logs, pre-select that container so the
	// container selector overlay shows the correct active state.
	if m.actionCtx.containerName != "" {
		m.logView.selectedContainers = []string{m.actionCtx.containerName}
	} else {
		m.logView.selectedContainers = nil
	}
	m.logView.tailLines = tailLines
	m.logView.hasMoreHistory = true
	m.logView.loadingHistory = false
	m.logView.cursor = 0 // will track end as lines stream in with follow mode
	m.logView.visualMode = false
	m.logView.visualStart = 0
	verb := "Logs"
	if pendingLabel == "Tail Logs" {
		verb = "Logs (tail)"
	}
	label := resourceTitleLabel(m.actionCtx.kind, m.actionNamespace(), m.actionCtx.name)
	if m.actionCtx.containerName != "" {
		label += containerTitleSuffix(m.actionCtx.containerName)
	}
	m.logView.title = verb + ": " + label
	return m, m.startLogStream()
}

// executeActionExec handles the "Exec" action.
func (m Model) executeActionExec() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	kind := m.actionCtx.kind
	isParentExec := kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" ||
		kind == "Job" || kind == "CronJob" || kind == "Service"
	if isParentExec {
		m.pendingAction = "Exec"
		m.loading = true
		m.setStatusMessage("Loading pods...", false)
		return m, m.loadPodsForAction()
	}
	if m.actionCtx.containerName == "" {
		m.pendingAction = "Exec"
		m.loading = true
		m.setStatusMessage("Loading containers...", false)
		return m, m.loadContainersForAction()
	}
	cArg := ""
	if m.actionCtx.containerName != "" {
		cArg = " -c " + m.actionCtx.containerName
	}
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl exec -it %s%s -n %s --context %s -- <shell> (auto-selected by pod OS)", name, cArg, ns, ctx))
	// Resolve the pod OS first (off the event loop), then launch exec with the
	// matching shell — Linux pods get sh/bash, Windows pods get cmd/PowerShell.
	return m, m.detectExecPodOSCmd()
}

// executeActionAttach handles the "Attach" action.
func (m Model) executeActionAttach() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	kind := m.actionCtx.kind
	isParentAttach := kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" ||
		kind == "Job" || kind == "CronJob" || kind == "Service"
	if isParentAttach {
		m.pendingAction = "Attach"
		m.loading = true
		m.setStatusMessage("Loading pods...", false)
		return m, m.loadPodsForAction()
	}
	if m.actionCtx.containerName == "" {
		m.pendingAction = "Attach"
		m.loading = true
		m.setStatusMessage("Loading containers...", false)
		return m, m.loadContainersForAction()
	}
	cArg := ""
	if m.actionCtx.containerName != "" {
		cArg = " -c " + m.actionCtx.containerName
	}
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl attach -it %s%s -n %s --context %s", name, cArg, ns, ctx))
	return m, m.execKubectlAttach()
}

// executeActionDescribe handles the "Describe" action.
func (m Model) executeActionDescribe() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	rt := m.actionCtx.resourceType
	nsArg := ""
	if rt.Namespaced {
		nsArg = " -n " + ns
	}
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl describe %s %s%s --context %s", rt.Resource, name, nsArg, ctx))
	return m, m.execKubectlDescribe()
}

// executeActionEdit handles the "Edit" action.
func (m Model) executeActionEdit() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	rt := m.actionCtx.resourceType
	nsArg := ""
	if rt.Namespaced {
		nsArg = " -n " + ns
	}
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl edit %s %s%s --context %s", rt.Resource, name, nsArg, ctx))
	return m, m.execKubectlEdit()
}

// executeActionDelete handles the "Delete" action.
func (m Model) executeActionDelete() (tea.Model, tea.Cmd) {
	m.confirmAction = m.actionCtx.name
	// Clear any override left by a previous non-delete confirm so the simple
	// confirm overlay falls back to its "Delete X?" wording.
	m.confirmTitle = ""
	m.confirmQuestion = ""
	m.resetDeletePropagation()
	m.overlay = overlayConfirm
	m.pendingAction = "Delete"
	m.beginBlastRadius()
	m.beginDependents()
	return m, tea.Batch(m.loadBlastRadius(false), m.loadDependents())
}

// executeActionEvictReplicas handles the "Evict Replicas" action on a
// longhorn.io node. Eviction is data-safe (Longhorn rebuilds each replica on
// another node before removing it here), so a simple y/n confirm is enough.
func (m Model) executeActionEvictReplicas() (tea.Model, tea.Cmd) { //nolint:unparam // consistent action handler signature
	m.confirmAction = m.actionCtx.name
	m.confirmTitle = "Confirm Evict Replicas"
	m.confirmQuestion = fmt.Sprintf("Evict all replicas from %s?", m.actionCtx.name)
	m.overlay = overlayConfirm
	m.pendingAction = "Evict Replicas"
	return m, nil
}

// executeActionCancelEviction handles the "Cancel Eviction" action on a
// longhorn.io node (clears spec.evictionRequested).
func (m Model) executeActionCancelEviction() (tea.Model, tea.Cmd) { //nolint:unparam // consistent action handler signature
	m.confirmAction = m.actionCtx.name
	m.confirmTitle = "Confirm Cancel Eviction"
	m.confirmQuestion = fmt.Sprintf("Cancel replica eviction on %s?", m.actionCtx.name)
	m.overlay = overlayConfirm
	m.pendingAction = "Cancel Eviction"
	return m, nil
}

// executeActionResize handles the "Resize" action, shared by PersistentVolumeClaim
// (storage size) and Pod (in-place CPU/memory).
func (m Model) executeActionResize() (tea.Model, tea.Cmd) { //nolint:unparam // consistent action handler signature
	if m.actionCtx.kind == "Pod" {
		m.podResize = buildPodResizeState(m.actionCtx.raw)
		m.overlay = overlayPodResize
		return m, nil
	}

	// Extract current PVC size from columns for display in the overlay.
	m.pvcCurrentSize = ""
	for _, kv := range m.actionCtx.columns {
		if kv.Key == "Capacity" || kv.Key == "CAPACITY" {
			m.pvcCurrentSize = kv.Value
			break
		}
	}
	m.scaleInput.Clear()
	m.overlay = overlayPVCResize
	return m, nil
}

// executeActionRestart handles the "Restart" action.
func (m Model) executeActionRestart() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	// Restart a stopped/failed port forward entry.
	if m.actionCtx.kind == "__port_forward_entry__" || m.actionCtx.kind == "__port_forwards__" {
		pfID := m.getPortForwardID(m.actionCtx.columns)
		if pfID > 0 {
			m.setStatusMessage("Restarting port forward...", false)
			return m, m.restartPortForward(pfID)
		}
		return m, nil
	}
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl rollout restart %s %s -n %s --context %s", strings.ToLower(m.actionCtx.kind), name, ns, ctx))
	m.loading = true
	return m, m.restartResource()
}

// executeActionRollback handles the "Rollback" action. For HelmRelease it
// opens the rollback overlay optimistically in a loading state so the user
// gets immediate feedback while the helm history subprocess runs in the
// background. For other kinds the overlay is opened by the message handler
// when the deployment revisions arrive.
func (m Model) executeActionRollback() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	if m.actionCtx.kind == "HelmRelease" {
		m.addLogEntry("DBG", fmt.Sprintf("$ helm history %s -n %s --kube-context %s -o json", name, ns, ctx))
		m.overlay = overlayHelmRollback
		m.helmRollbackCursor = 0
		m.helmRollbackRevisions = nil
		m.helmRevisionsLoading = true
		return m, m.loadHelmRevisions()
	}
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl rollout undo deployment %s -n %s --context %s", name, ns, ctx))
	return m, m.loadRevisions()
}

// executeActionPortForward handles the "Port Forward" action.
func (m Model) executeActionPortForward() (tea.Model, tea.Cmd) {
	m.portForwardInput.Clear()
	m.pfAvailablePorts = nil
	m.pfPortCursor = -1
	m.loading = true
	m.setStatusMessage("Loading ports...", false)
	return m, m.loadContainerPorts()
}

// executeActionDebug handles the "Debug" action.
func (m Model) executeActionDebug() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl debug %s -it --image=busybox -n %s --context %s", name, ns, ctx))
	return m, m.execKubectlDebug()
}

// executeActionEvents handles the "Events" action.
func (m Model) executeActionEvents() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	m.loading = true
	m.setStatusMessage("Loading events...", false)
	m.addLogEntry("DBG", fmt.Sprintf("Loading event timeline for %s/%s in %s", m.actionCtx.kind, name, ns))
	return m, m.loadEventTimeline()
}

// executeActionArgo handles Argo-related actions (sync, refresh, workflows, etc.).
func (m Model) executeActionArgo(actionLabel string) (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	rt := m.actionCtx.resourceType

	switch actionLabel {
	case "Configure AutoSync":
		m.addLogEntry("DBG", fmt.Sprintf("Loading autosync config for %s/%s in %s", ns, name, ctx))
		return m, m.loadAutoSyncConfig()
	case "Sync":
		m.addLogEntry("DBG", fmt.Sprintf("Sync (hook strategy) %s/%s in %s", ns, name, ctx))
		m.loading = true
		return m, m.syncArgoApp(false)
	case "Sync (Apply Only)":
		m.addLogEntry("DBG", fmt.Sprintf("Sync (apply strategy) %s/%s in %s", ns, name, ctx))
		m.loading = true
		return m, m.syncArgoApp(true)
	case "Refresh":
		m.addLogEntry("DBG", fmt.Sprintf("Hard refresh %s (%s) %s/%s in %s", m.actionCtx.kind, rt.Resource, ns, name, ctx))
		m.loading = true
		if m.actionCtx.kind == "ApplicationSet" || rt.Resource == "applicationsets" {
			return m, m.refreshArgoAppSet()
		}
		return m, m.refreshArgoApp()
	case "Terminate Sync":
		m.addLogEntry("DBG", fmt.Sprintf("Terminate sync for %s/%s in %s", ns, name, ctx))
		m.loading = true
		return m, m.terminateArgoSync()
	case "Watch Workflow":
		m.addLogEntry("DBG", fmt.Sprintf("Watching workflow %s in %s", name, ns))
		m.loading = true
		m.describeView.autoRefresh = true
		m.describeView.refreshFunc = func() tea.Cmd { return m.watchArgoWorkflow() }
		return m, m.watchArgoWorkflow()
	case "Suspend Workflow":
		m.addLogEntry("DBG", fmt.Sprintf("Suspending workflow %s in %s", name, ns))
		m.loading = true
		return m, m.suspendArgoWorkflow()
	case "Resume Workflow":
		m.addLogEntry("DBG", fmt.Sprintf("Resuming workflow %s in %s", name, ns))
		m.loading = true
		return m, m.resumeArgoWorkflow()
	case "Stop Workflow":
		m.addLogEntry("DBG", fmt.Sprintf("Stopping workflow %s in %s", name, ns))
		m.loading = true
		return m, m.stopArgoWorkflow()
	case "Terminate Workflow":
		m.addLogEntry("DBG", fmt.Sprintf("Terminating workflow %s in %s", name, ns))
		m.loading = true
		return m, m.terminateArgoWorkflow()
	case "Resubmit Workflow":
		m.addLogEntry("DBG", fmt.Sprintf("Resubmitting workflow %s in %s", name, ns))
		m.loading = true
		return m, m.resubmitArgoWorkflow()
	case "Submit Workflow":
		clusterScope := m.actionCtx.kind == "ClusterWorkflowTemplate"
		m.addLogEntry("DBG", fmt.Sprintf("Submitting workflow from template %s in %s", name, ns))
		m.loading = true
		return m, m.submitWorkflowFromTemplate(clusterScope)
	}
	return m, nil
}

// executeActionSimpleLoading handles actions that log, set loading, and call a command.
func (m Model) executeActionSimpleLoading(verb string, cmdFn func() tea.Cmd) (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	m.addLogEntry("DBG", fmt.Sprintf("%s %s/%s in %s", verb, m.actionCtx.kind, name, ns))
	m.loading = true
	return m, cmdFn()
}

// executeActionForceDelete handles the "Force Delete" action from the action
// menu. Mirrors directActionForceDelete and the bulk Force Delete path: opens
// a typed-confirmation overlay (user must type DELETE + Enter) so a stray
// x->X cannot nuke a pod without explicit acknowledgement (#89).
func (m Model) executeActionForceDelete() (tea.Model, tea.Cmd) {
	m.confirmAction = m.actionCtx.name + " (FORCE)"
	m.confirmTitle = "Confirm Force Delete"
	m.confirmQuestion = fmt.Sprintf("Force delete %s?", m.actionCtx.name)
	m.confirmTypeInput.Clear()
	m.resetForceDeletePropagation()
	m.overlay = overlayConfirmType
	m.pendingAction = "Force Delete"
	m.beginDependents()
	return m, m.loadDependents()
}

// executeActionForceFinalize handles the "Force Finalize" action.
func (m Model) executeActionForceFinalize() (tea.Model, tea.Cmd) { //nolint:unparam // consistent action handler signature
	m.confirmAction = m.actionCtx.name
	m.confirmTitle = "Confirm Force Finalize"
	m.confirmQuestion = fmt.Sprintf("Remove all finalizers from %s?", m.actionCtx.name)
	m.confirmTypeInput.Clear()
	m.overlay = overlayConfirmType
	m.pendingAction = "Force Finalize"
	return m, nil
}

// executeActionDisruptNodeClaim handles the "Disrupt" action on a
// Karpenter NodeClaim row. Disrupting deletes the NodeClaim, and
// Karpenter then terminates the underlying cloud instance. Routed
// through the same type-to-confirm overlay (user types DELETE + Enter)
// as Force Delete / Force Finalize because the cluster loses capacity
// until Karpenter reprovisions. The deferred mutation runs in the
// overlay handler's "Disrupt" branch.
func (m Model) executeActionDisruptNodeClaim() (tea.Model, tea.Cmd) { //nolint:unparam // consistent action handler signature
	m.confirmAction = m.actionCtx.name + " (DISRUPT)"
	m.confirmTitle = "Confirm Disrupt NodeClaim"
	m.confirmQuestion = fmt.Sprintf("Disrupt NodeClaim %s? Karpenter will terminate the underlying node.", m.actionCtx.name)
	m.confirmTypeInput.Clear()
	m.overlay = overlayConfirmType
	m.pendingAction = "Disrupt"
	return m, nil
}

// executeActionToggleCordon handles the "Cordon/Uncordon" action by flipping
// the node's spec.unschedulable.
func (m Model) executeActionToggleCordon() (tea.Model, tea.Cmd) {
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	m.addLogEntry("DBG", fmt.Sprintf("Toggle cordon node/%s --context %s", name, ctx))
	m.loading = true
	return m, m.toggleNodeSchedulable()
}

// executeActionDrain handles the "Drain" action.
func (m Model) executeActionDrain() (tea.Model, tea.Cmd) {
	m.confirmTitle = "Confirm Drain"
	m.confirmQuestion = fmt.Sprintf(
		"Drain node %s? Pods will be evicted and the node cordoned (DaemonSet pods stay, emptyDir data is deleted).",
		m.actionCtx.name)
	m.pendingAction = "Drain"
	m.overlay = overlayConfirm
	m.beginBlastRadius()
	return m, m.loadBlastRadius(true)
}

// executeActionTrigger handles the "Trigger" action.
func (m Model) executeActionTrigger() (tea.Model, tea.Cmd) {
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	m.addLogEntry("DBG", fmt.Sprintf("$ kubectl create job --from=cronjob/%s manual-trigger -n %s --context %s", name, ns, ctx))
	m.loading = true
	return m, m.triggerCronJob()
}

// executeActionSuspendResume handles the shared "Suspend/Resume" action. The
// three kinds that expose it all toggle a spec.suspend-style flag, but through
// different clients, so route by kind. The default branch covers the FluxCD
// reconcilable kinds (Kustomization, GitRepository, …), the only other kinds
// whose menu offers this action.
func (m Model) executeActionSuspendResume() (tea.Model, tea.Cmd) {
	name := m.actionCtx.name
	m.loading = true
	switch m.actionCtx.kind {
	case "CronJob":
		m.addLogEntry("DBG", fmt.Sprintf("Toggle suspend cronjob/%s", name))
		return m, m.toggleCronJobSuspend()
	case "CronWorkflow":
		m.addLogEntry("DBG", fmt.Sprintf("Toggle suspend cronworkflow/%s", name))
		return m, m.toggleCronWorkflowSuspend()
	default:
		// Only FluxCD reconcilable kinds (Kustomization, GitRepository, …)
		// reach here. Guard on the API group so a kind that gains
		// "Suspend/Resume" in its menu without a matching dispatch case
		// surfaces a clear error instead of a confusing Flux patch failure.
		if !strings.HasSuffix(m.actionCtx.resourceType.APIGroup, "fluxcd.io") {
			m.loading = false
			kind := m.actionCtx.kind
			return m, func() tea.Msg {
				return actionResultMsg{err: fmt.Errorf("Suspend/Resume is not supported for %s", kind)}
			}
		}
		m.addLogEntry("DBG", fmt.Sprintf("Toggle suspend %s/%s", m.actionCtx.kind, name))
		return m, m.toggleFluxSuspend()
	}
}
