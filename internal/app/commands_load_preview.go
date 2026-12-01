package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/janosmiko/lfk/internal/app/scheduler"
	"github.com/janosmiko/lfk/internal/k8s"
	"github.com/janosmiko/lfk/internal/logger"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// loadPreview loads the right column based on the current level and selection.
func (m Model) loadPreview() tea.Cmd {
	sel := m.selectedMiddleItem()
	if sel == nil {
		return nil
	}

	switch m.nav.Level {
	case model.LevelClusters:
		return m.loadPreviewClusters(sel)
	case model.LevelResourceTypes:
		return m.loadPreviewResourceTypes(sel)
	case model.LevelResources:
		return m.loadPreviewResources()
	case model.LevelOwned:
		return m.loadPreviewOwned(sel)
	case model.LevelContainers:
		return nil
	}
	return nil
}

// loadPreviewClusters handles preview loading at the cluster list.
//
// The right pane shows the resource types for the *hovered* context, not the
// currently-active context (m.nav.Context is empty here after back-nav from
// LevelResourceTypes). Behavior:
//
//   - Cached (discovery already completed for hoveredCtx): emit the real
//     resource-type list so the right pane updates on cursor move.
//   - Uncached: emit an empty list to clear any stale items from a
//     previously-hovered context, and kick off discovery (unless one is
//     already in flight). renderRightClusters will render the loader
//     because rightItems is empty and m.discoveringContexts[hoveredCtx]
//     is true. Once apiResourceDiscoveryMsg arrives,
//     updateAPIResourceDiscovery replaces rightItems with the discovered
//     list.
func (m Model) loadPreviewClusters(sel *model.Item) tea.Cmd {
	if isUnionSetItem(sel) {
		set, ok := m.findUnionSetConfig(sel.Extra)
		if !ok {
			return func() tea.Msg {
				return resourceTypesMsg{items: nil}
			}
		}
		items := unionSetPreviewItems(set)
		return func() tea.Msg {
			return resourceTypesMsg{items: items}
		}
	}

	hoveredCtx := sel.Name
	if hoveredCtx == "" {
		return m.loadResourceTypes()
	}
	if discovered := m.discoveredResources[hoveredCtx]; len(discovered) > 0 {
		items := model.BuildSidebarItems(discovered)
		// If the discovered slice came from the disk cache (prefilled at
		// startup) and discovery hasn't run live yet this session, we
		// still want to kick one off behind the cached view — the user
		// gets instant paint plus an asynchronous refresh.
		var cmds []tea.Cmd
		cmds = append(cmds, func() tea.Msg {
			return resourceTypesMsg{items: items}
		})
		if m.shouldFireDiscoveryFor(hoveredCtx) {
			m.markDiscoveryStarted(hoveredCtx)
			cmds = append(cmds, m.discoverAPIResources(hoveredCtx))
		}
		return tea.Batch(cmds...)
	}
	// Clear rightItems so renderRightClusters falls into its loader branch.
	cmds := []tea.Cmd{func() tea.Msg {
		return resourceTypesMsg{items: nil}
	}}
	if m.shouldFireDiscoveryFor(hoveredCtx) {
		m.markDiscoveryStarted(hoveredCtx)
		cmds = append(cmds, m.discoverAPIResources(hoveredCtx))
	}
	return tea.Batch(cmds...)
}

// loadPreviewResourceTypes handles preview loading at the resource types level.
func (m Model) loadPreviewResourceTypes(sel *model.Item) tea.Cmd {
	if sel.Extra == "__overview__" {
		if m.isUnionSentinel() {
			items := unionDashboardMemberItems(m.unionContexts, m.unionContextColors, unionDashboardCluster, m.namespace)
			gen := m.requestGen
			return func() tea.Msg {
				return resourcesLoadedMsg{items: items, forPreview: true, gen: gen}
			}
		}
		if ui.ConfigDashboard {
			return m.loadDashboard()
		}
		return nil
	}
	if sel.Extra == "__monitoring__" {
		if m.isUnionSentinel() {
			items := unionDashboardMemberItems(m.unionContexts, m.unionContextColors, unionDashboardMonitoring, m.namespace)
			gen := m.requestGen
			return func() tea.Msg {
				return resourcesLoadedMsg{items: items, forPreview: true, gen: gen}
			}
		}
		return m.loadMonitoringDashboard()
	}
	if sel.Kind == "__collapsed_group__" {
		return nil
	}
	if sel.Kind == "__port_forwards__" {
		items := m.portForwardItems()
		gen := m.requestGen
		return func() tea.Msg {
			return resourcesLoadedMsg{items: items, forPreview: true, gen: gen}
		}
	}
	if sel.Kind == "__captures__" {
		items := capturesPseudoItems(m.captureMgr)
		gen := m.requestGen
		return func() tea.Msg {
			return resourcesLoadedMsg{items: items, forPreview: true, gen: gen}
		}
	}
	return m.loadResources(true)
}

// loadPreviewResources handles preview loading at the resources level.
func (m Model) loadPreviewResources() tea.Cmd {
	if isUnionDashboardResourceKind(m.nav.ResourceType.Kind) {
		return m.loadPreviewUnionDashboardMember()
	}
	if m.nav.ResourceType.Kind == "__port_forwards__" || m.nav.ResourceType.Kind == "__captures__" {
		return nil
	}
	if m.nav.ResourceType.APIGroup == model.SecurityVirtualAPIGroup {
		if cmd := m.loadSecurityAffectedResources(true); cmd != nil {
			return cmd
		}
		return nil
	}
	sel := m.selectedMiddleItem()
	// Containers and YAML are 1:1 projections of the object, so an
	// unchanged resourceVersion means unchanged output on a watch tick.
	unchanged := m.suppressBgtasks && m.previewContentUnchanged(sel)

	var cmds []tea.Cmd
	switch {
	case m.mapView && m.resourceTypeHasChildren():
		cmds = append(cmds, m.loadResourceTree())
	case m.resourceTypeHasChildren():
		cmds = append(cmds, m.loadOwned(true))
	case m.nav.ResourceType.Kind == "Pod" && !unchanged:
		cmds = append(cmds, m.loadContainers(true))
	}
	if m.fullYAMLPreview && !unchanged {
		cmds = append(cmds, m.loadPreviewYAML())
	}
	m.recordPreviewContentFingerprint(sel)
	kind := m.nav.ResourceType.Kind
	if kind == "Pod" || kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" {
		if metricsCmd := m.loadMetrics(); metricsCmd != nil {
			cmds = append(cmds, metricsCmd)
		}
	}
	if eventsCmd := m.loadPreviewEvents(); eventsCmd != nil {
		cmds = append(cmds, eventsCmd)
	}
	// loadPreviewSecretData is itself gated on kind and the lazy-loading
	// config flag. Call it unconditionally and let it no-op when not
	// applicable. Keeping the gate centralised there makes the contract
	// testable without reaching into tea.Batch internals here.
	if secretCmd := m.loadPreviewSecretData(); secretCmd != nil {
		cmds = append(cmds, secretCmd)
	}
	// Same pattern for the per-Service endpoint rollup — gated on Service
	// kind + headless/ExternalName skip inside the helper.
	if epCmd := m.loadPreviewServiceEndpoints(); epCmd != nil {
		cmds = append(cmds, epCmd)
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// loadPreviewOwned handles preview loading at the owned level.
func (m Model) loadPreviewOwned(sel *model.Item) tea.Cmd {
	// Synthetic security items (e.g., __security_affected_resource__) are
	// not real Kubernetes resources — there is no YAML to fetch and the
	// right-pane renderer (renderRightOwned) handles them via
	// ui.RenderAffectedResourceDetails directly from the item's Columns.
	// Without this guard the lookup falls through to resolveOwnedResourceType
	// which fails and surfaces "Warning: unknown resource type:
	// __security_affected_resource__" to the user.
	if strings.HasPrefix(sel.Kind, "__security_") {
		return nil
	}
	if sel.Kind == "Pod" {
		var cmds []tea.Cmd
		cmds = append(cmds, m.loadContainers(true))
		if m.fullYAMLPreview {
			cmds = append(cmds, m.loadPreviewYAML())
		}
		if metricsCmd := m.loadMetrics(); metricsCmd != nil {
			cmds = append(cmds, metricsCmd)
		}
		if eventsCmd := m.loadPreviewEvents(); eventsCmd != nil {
			cmds = append(cmds, eventsCmd)
		}
		return tea.Batch(cmds...)
	}
	// PVC is listed in kindHasOwnedChildren so the right-pane preview at
	// LevelResources can lazily show which pods use it, but at LevelOwned
	// the existing UX is to show the PVC's YAML (e.g., user is drilled
	// into a Helm release's children and hovers a PVC). Preserve that by
	// letting PVC fall through to the YAML path here even though it
	// reports "has children".
	if (kindHasOwnedChildren(sel.Kind) || (ui.HasChildRules(sel.Kind) && !m.fullYAMLPreview)) && sel.Kind != "PersistentVolumeClaim" {
		return nil
	}
	if m.fullYAMLPreview {
		return m.loadPreviewYAML()
	}
	name := sel.Name
	kctx := m.nav.Context
	// Fall back to nav.Namespace (set when drilling into a helm release or
	// argocd application) so children without a metadata.namespace — common
	// for helm manifests that rely on --namespace rather than templating
	// .Release.Namespace — are fetched from the parent's namespace instead
	// of the ambient namespace filter.
	ns := m.resolveNamespace()
	if sel.Namespace != "" {
		ns = sel.Namespace
	}
	rt, ok := m.resolveOwnedResourceType(sel)
	if !ok {
		return func() tea.Msg {
			return buildYAMLLoadedMsg("", fmt.Errorf("unknown resource type: %s", sel.Kind))
		}
	}
	return m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindYAMLFetch,
		"YAML: "+name,
		bgtaskTarget(kctx, ns),
		func(ctx context.Context) tea.Msg {
			content, err := m.client.GetResourceYAML(ctx, kctx, ns, rt, name)
			return buildYAMLLoadedMsg(content, err)
		},
	)
}

// loadPreviewYAML loads the YAML for the currently selected middle item into previewYAML.
func (m Model) loadPreviewYAML() tea.Cmd {
	sel := m.selectedMiddleItem()
	if sel == nil {
		return nil
	}

	kctx := m.effectiveContext()
	ns := m.resolveNamespace()
	gen := m.requestGen

	switch m.nav.Level {
	case model.LevelResources:
		rt := m.nav.ResourceType
		name := sel.Name
		itemNs := ns
		if sel.Namespace != "" {
			itemNs = sel.Namespace
		}
		client := m.client
		return m.scheduleK8sCall(
			scheduler.PriorityHigh,
			scheduler.KindYAMLFetch,
			"Preview YAML: "+name,
			bgtaskTarget(kctx, itemNs),
			func(ctx context.Context) tea.Msg {
				content, err := client.GetResourceYAML(ctx, kctx, itemNs, rt, name)
				return buildPreviewYAMLLoadedMsg(content, err, gen)
			},
		)
	case model.LevelOwned:
		// Synthetic security items have no YAML — same guard as in
		// loadPreviewOwned. Reached when fullYAMLPreview is toggled on while
		// hovering an affected-resource row.
		if strings.HasPrefix(sel.Kind, "__security_") {
			return nil
		}
		name := sel.Name
		itemNs := ns
		if sel.Namespace != "" {
			itemNs = sel.Namespace
		}
		taskTarget := bgtaskTarget(kctx, itemNs)
		client := m.client
		if sel.Kind == "Pod" {
			return m.scheduleK8sCall(
				scheduler.PriorityHigh,
				scheduler.KindYAMLFetch,
				"Preview YAML: "+name,
				taskTarget,
				func(ctx context.Context) tea.Msg {
					content, err := client.GetPodYAML(ctx, kctx, itemNs, name)
					return buildPreviewYAMLLoadedMsg(content, err, gen)
				},
			)
		}
		rt, ok := m.resolveOwnedResourceType(sel)
		if !ok {
			return func() tea.Msg {
				return buildPreviewYAMLLoadedMsg("", fmt.Errorf("unknown resource type: %s", sel.Kind), gen)
			}
		}
		return m.scheduleK8sCall(
			scheduler.PriorityHigh,
			scheduler.KindYAMLFetch,
			"Preview YAML: "+name,
			taskTarget,
			func(ctx context.Context) tea.Msg {
				content, err := client.GetResourceYAML(ctx, kctx, itemNs, rt, name)
				return buildPreviewYAMLLoadedMsg(content, err, gen)
			},
		)
	}
	return nil
}

// loadEventTimeline fetches events correlated with the current action target resource.
func (m Model) loadEventTimeline() tea.Cmd {
	client := m.client
	ctx := m.actionCtx.context
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	kind := m.actionCtx.kind
	return m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindResourceList,
		"Event timeline: "+kind+"/"+name,
		bgtaskTarget(ctx, ns),
		func(sctx context.Context) tea.Msg {
			events, err := client.GetResourceEvents(sctx, ctx, ns, name, kind)
			return eventTimelineMsg{events: events, err: err}
		},
	)
}

func (m Model) loadPodStartup() tea.Cmd {
	client := m.client
	ctx := m.actionCtx.context
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	return m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindResourceList,
		"Pod startup analysis: "+name,
		bgtaskTarget(ctx, ns),
		func(sctx context.Context) tea.Msg {
			info, err := client.GetPodStartupAnalysis(sctx, ctx, ns, name)
			return podStartupMsg{info: info, err: err}
		},
	)
}

func (m Model) loadAlerts() tea.Cmd {
	kubeCtx := m.actionCtx.context
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	kind := m.actionCtx.kind
	return m.scheduleK8sCall(scheduler.PriorityLow, scheduler.KindDashboard, "Alerts: "+kind+"/"+name, bgtaskTarget(kubeCtx, ns), func(ctx context.Context) tea.Msg {
		alerts, err := m.client.GetActiveAlerts(ctx, kubeCtx, ns, name, kind)
		return alertsLoadedMsg{alerts: alerts, err: err}
	})
}

// loadNetworkPolicy fetches and parses a network policy for visualization.
// Cilium policies may carry multiple specs. A multi-spec policy opens the
// stacked multi-policy view instead of the single view.
func (m Model) loadNetworkPolicy() tea.Cmd {
	client := m.client
	kctx := m.actionCtx.context
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	kind := m.actionCtx.kind
	cilium := kind == "CiliumNetworkPolicy" || kind == "CiliumClusterwideNetworkPolicy"
	return m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindResourceList,
		kind+": "+name,
		bgtaskTarget(kctx, ns),
		func(ctx context.Context) tea.Msg {
			if !cilium {
				info, err := client.GetNetworkPolicyInfo(ctx, kctx, ns, name)
				return netpolLoadedMsg{info: info, err: err}
			}
			infos, err := client.GetCiliumNetworkPolicyInfo(ctx, kctx, ns, name, kind)
			if err != nil {
				return netpolLoadedMsg{err: err}
			}
			if len(infos) == 0 {
				return netpolLoadedMsg{err: fmt.Errorf("policy %s has no parseable spec", name)}
			}
			if len(infos) == 1 {
				return netpolLoadedMsg{info: &infos[0]}
			}
			res := &k8s.NetpolsForResource{Kind: kind, Name: name, Namespace: ns}
			for _, info := range infos {
				res.Policies = append(res.Policies, k8s.NetpolForResource{NetworkPolicyInfo: info})
			}
			return netpolsForResourceLoadedMsg{info: res}
		},
	)
}

// loadNetworkPoliciesForResource fetches the network policies that select the
// pod or service in the action context, for the "Network Policies" action.
func (m Model) loadNetworkPoliciesForResource() tea.Cmd {
	client := m.client
	kctx := m.actionCtx.context
	ns := m.actionCtx.namespace
	name := m.actionCtx.name
	kind := m.actionCtx.kind
	return m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindResourceList,
		"Network Policies: "+kind+"/"+name,
		bgtaskTarget(kctx, ns),
		func(ctx context.Context) tea.Msg {
			var info *k8s.NetpolsForResource
			var err error
			if kind == "Service" {
				info, err = client.GetNetworkPoliciesForService(ctx, kctx, ns, name)
			} else {
				info, err = client.GetNetworkPoliciesForPod(ctx, kctx, ns, name)
			}
			return netpolsForResourceLoadedMsg{info: info, err: err}
		},
	)
}

// loadHelmValues runs `helm get values` and returns the output as a message.
// If allValues is true, the --all flag is included to show computed defaults too.
func (m Model) loadHelmValues(allValues bool) tea.Cmd {
	helmPath, err := resolveHelmPath()
	if err != nil {
		return func() tea.Msg {
			return helmValuesLoadedMsg{err: fmt.Errorf("helm not found: %w", err)}
		}
	}

	ns := m.actionNamespace()
	name := m.actionCtx.name
	ctx := m.actionCtx.context
	kubeconfigPaths := m.client.KubeconfigPathForContext(ctx)

	args := []string{"get", "values", name, "-n", ns, "--kube-context", m.kubectlContext(ctx), "-o", "yaml"}
	titleSuffix := "User Values"
	if allValues {
		args = append(args, "--all")
		titleSuffix = "All Values"
	}

	title := fmt.Sprintf("Helm %s: %s", titleSuffix, name)

	return m.trackBgTask(scheduler.KindSubprocess, title, bgtaskTarget(ctx, ns), func() tea.Msg {
		cmd := exec.Command(helmPath, args...)
		cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfigPaths)
		logExecCmd("Running helm command", cmd)
		output, cmdErr := cmd.CombinedOutput()
		if cmdErr != nil {
			// Helm chart values commonly embed secrets/passwords. Redact
			// the captured output before persisting it to lfk.log.
			logger.Error("helm get values failed", "cmd", cmd.String(), "error", cmdErr, "output", logger.Redact(string(output)))
			return helmValuesLoadedMsg{
				title: title,
				err:   logger.RedactErr(cmdErr, output),
			}
		}
		content := strings.TrimSpace(string(output))
		if content == "" || content == "null" {
			content = "# No user-supplied values"
		}
		return helmValuesLoadedMsg{
			content: content,
			title:   title,
		}
	})
}

// loadContainerPorts loads the available ports for the action context resource.
func (m Model) loadContainerPorts() tea.Cmd {
	client := m.client
	kctx := m.actionCtx.context
	ns := m.actionNamespace()
	name := m.actionCtx.name
	kind := m.actionCtx.kind

	return m.scheduleK8sCall(scheduler.PriorityHigh, scheduler.KindContainers, "List ports: "+kind+"/"+name, bgtaskTarget(kctx, ns), func(ctx context.Context) tea.Msg {
		var ports []k8s.ContainerPort
		var err error
		switch kind {
		case "Pod":
			ports, err = client.GetContainerPorts(ctx, kctx, ns, name)
		case "Service":
			ports, err = client.GetServicePorts(ctx, kctx, ns, name)
		case "Deployment":
			ports, err = client.GetDeploymentPorts(ctx, kctx, ns, name)
		case "StatefulSet":
			ports, err = client.GetStatefulSetPorts(ctx, kctx, ns, name)
		case "DaemonSet":
			ports, err = client.GetDaemonSetPorts(ctx, kctx, ns, name)
		default:
			err = fmt.Errorf("unsupported kind for port discovery: %s", kind)
		}
		return containerPortsLoadedMsg{ports: ports, err: err}
	})
}

// secretPreviewCacheKey returns the cache key for secret preview data.
// Format: "ctx/namespace/name".
func secretPreviewCacheKey(ctx, ns, name string) string {
	return ctx + "/" + ns + "/" + name
}

// serviceEndpointsCacheKey returns the cache key for the per-Service
// endpoint rollup. Same shape as secretPreviewCacheKey.
func serviceEndpointsCacheKey(ctx, ns, name string) string {
	return ctx + "/" + ns + "/" + name
}

// loadPreviewServiceEndpoints fetches the EndpointSlice rollup for the
// currently hovered Service at LevelResources, with a stale-while-
// revalidate cache: on cache hit we emit the cached value immediately
// (so the watch-tick rebuild doesn't blank the rollup row before the
// network call returns) AND fire a fresh background fetch (so pod
// churn — restart, rolling update, HPA scale — is always reflected
// within one watch tick). Pure cache-only would show stale ready
// state after pod restart. Pure fetch-only would flash a blank row
// every watch tick. Both run in parallel. The fresh response normally
// arrives last and overwrites the cache emit.
//
// Returns nil when:
//   - the current resource type is not Service,
//   - no middle item is selected,
//   - the selected Service is Headless or ExternalName (no backing
//     EndpointSlices to roll up — skipping here saves an empty fetch
//     and a meaningless "0 ready" preview row).
func (m Model) loadPreviewServiceEndpoints() tea.Cmd {
	if m.nav.ResourceType.Kind != "Service" {
		return nil
	}
	sel := m.selectedMiddleItem()
	if sel == nil || isServiceWithoutEndpoints(sel) {
		return nil
	}

	kctx := m.effectiveContext()
	ns := m.resolveNamespace()
	if sel.Namespace != "" {
		ns = sel.Namespace
	}
	name := sel.Name
	gen := m.requestGen
	client := m.client

	fetch := m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindResourceList,
		"Service endpoints: "+name,
		bgtaskTarget(kctx, ns),
		func(ctx context.Context) tea.Msg {
			data, err := client.GetServiceEndpoints(ctx, kctx, ns, name)
			return previewServiceEndpointsLoadedMsg{
				gen:  gen,
				ctx:  kctx,
				ns:   ns,
				name: name,
				data: data,
				err:  err,
			}
		},
	)

	key := serviceEndpointsCacheKey(kctx, ns, name)
	cached := m.serviceEndpointsCache[key]
	if cached == nil {
		return fetch
	}
	// Cache hit: emit immediately AND fire fresh fetch in parallel so
	// the rollup paints without a flash while the latest data lands.
	// fromCache=true tells the handler this is the stale-while-
	// revalidate path: don't write the cache (the value is already
	// there) and skip injection if a fresher fetch beat us to the
	// runtime.
	emit := func() tea.Msg {
		return previewServiceEndpointsLoadedMsg{
			gen:       gen,
			ctx:       kctx,
			ns:        ns,
			name:      name,
			data:      cached,
			fromCache: true,
		}
	}
	return tea.Batch(emit, fetch)
}

// isServiceWithoutEndpoints reports whether the selected Service has
// no backing EndpointSlices to roll up — Headless services
// (clusterIP=None) and ExternalName services. Both surface their type
// in the populated "Type" column already. Reading it back avoids a
// round-trip to fetch the spec just for the gating check.
func isServiceWithoutEndpoints(sel *model.Item) bool {
	for _, kv := range sel.Columns {
		if kv.Key != "Type" {
			continue
		}
		switch kv.Value {
		case "ExternalName":
			return true
		}
	}
	for _, kv := range sel.Columns {
		// Headless is encoded as Cluster IP == "None" rather than a
		// distinct Type value.
		if kv.Key == "Cluster IP" && kv.Value == "None" {
			return true
		}
	}
	return false
}

// secretDataCachedFor reports whether the lazily-fetched data for the given
// item is already in the preview cache. Used by the right-pane renderer to
// distinguish "fetch still in flight" (show spinner) from "fetch completed,
// just no data rows to show" (render the metadata summary anyway) — needed
// because Secret items come from the metadata-only list path and have empty
// Columns until/unless the hover fetch injects data.
func (m Model) secretDataCachedFor(sel *model.Item) bool {
	if sel == nil || m.nav.ResourceType.Kind != "Secret" {
		return false
	}
	ns := m.resolveNamespace()
	if sel.Namespace != "" {
		ns = sel.Namespace
	}
	_, ok := m.secretPreviewCache[secretPreviewCacheKey(m.effectiveContext(), ns, sel.Name)]
	return ok
}

// loadPreviewSecretData lazily fetches decoded secret data for the currently
// hovered secret at LevelResources. On cache hit it synthesizes an immediate
// message so the update handler can inject columns into freshly-rebuilt items
// after a list refresh. On cache miss it dispatches a background task.
//
// Returns nil when:
//   - the current resource type is not Secret,
//   - secret_lazy_loading is off in config (the list path already eagerly
//     decoded values into the item, so a hover GET would be redundant), or
//   - no middle item is selected.
func (m Model) loadPreviewSecretData() tea.Cmd {
	if m.nav.ResourceType.Kind != "Secret" || !ui.ConfigSecretLazyLoading {
		return nil
	}
	sel := m.selectedMiddleItem()
	if sel == nil {
		return nil
	}

	kctx := m.effectiveContext()
	ns := m.resolveNamespace()
	if sel.Namespace != "" {
		ns = sel.Namespace
	}
	name := sel.Name
	gen := m.requestGen

	key := secretPreviewCacheKey(kctx, ns, name)
	if cached := m.secretPreviewCache[key]; cached != nil {
		// Cache hit: emit immediately so the handler can inject columns into
		// items rebuilt after a list refresh, without touching the network.
		return func() tea.Msg {
			return previewSecretDataLoadedMsg{
				gen:  gen,
				ctx:  kctx,
				ns:   ns,
				name: name,
				data: cached,
			}
		}
	}

	// Cache miss: fetch in the background.
	client := m.client
	return m.scheduleK8sCall(
		scheduler.PriorityHigh,
		scheduler.KindResourceList,
		"Secret data: "+name,
		bgtaskTarget(kctx, ns),
		func(ctx context.Context) tea.Msg {
			data, err := client.GetSecretData(ctx, kctx, ns, name)
			return previewSecretDataLoadedMsg{
				gen:  gen,
				ctx:  kctx,
				ns:   ns,
				name: name,
				data: data,
				err:  err,
			}
		},
	)
}

// waitForStderr listens for captured stderr output and returns it as a message.
func (m Model) waitForStderr() tea.Cmd {
	if m.stderrChan == nil {
		return nil
	}
	ch := m.stderrChan
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		return stderrCapturedMsg{message: msg}
	}
}
