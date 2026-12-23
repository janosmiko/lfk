package app

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

// handleExplorerActionKey handles key bindings for explorer-mode actions
// such as namespace toggling, scrolling/paging, tab management, editors,
// resource actions, and configurable direct-action keybindings.
// Returns (model, cmd, handled) where handled indicates whether the key
// was consumed. If not handled, the caller should fall through.
func (m Model) handleExplorerActionKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	// Security-view-scoped keys take precedence so they can shadow global
	// action keys that are meaningless on a security view (e.g. the
	// show-ignored toggle reuses LabelEditor's key on finding rows).
	if ret, cmd, handled := m.handleExplorerSecurityViewKeys(msg); handled {
		return ret, cmd, true
	}
	// Try navigation/scroll keybindings first.
	if ret, cmd, handled := m.handleExplorerNavKeys(msg); handled {
		return ret, cmd, true
	}
	// Try tool/editor keybindings.
	if ret, cmd, handled := m.handleExplorerToolKeys(msg); handled {
		return ret, cmd, true
	}
	// Try direct action keybindings.
	return m.handleExplorerDirectActionKeys(msg)
}

// handleExplorerNavKeys handles navigation and scroll keybindings.
func (m Model) handleExplorerNavKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	kb := ui.ActiveKeybindings
	switch msg.String() {
	case kb.AllNamespaces:
		return m.handleExplorerActionKeyAllNamespaces()
	case kb.QuotaDashboard:
		return m.handleExplorerActionKeyQuotaDashboard()
	case kb.PageDown, "shift+down":
		return m.handleExplorerActionKeyPageDown()
	case kb.PageUp, "shift+up":
		return m.handleExplorerActionKeyPageUp()
	case kb.PageForward, "pgdown":
		return m.handleExplorerActionKeyPageForward()
	case kb.PageBack, "pgup":
		return m.handleExplorerActionKeyPageBack()
	case kb.LevelCluster:
		return m.handleExplorerActionKeyLevelCluster()
	case kb.LevelTypes:
		return m.handleExplorerActionKeyLevelTypes()
	case kb.LevelResources:
		return m.handleExplorerActionKeyLevelResources()
	case kb.SaveResource:
		return m.handleExplorerActionKeySaveResource()
	case kb.PreviewDown:
		return m.handleExplorerActionKeyPreviewDown()
	case kb.PreviewUp:
		return m.handleExplorerActionKeyPreviewUp()
	case kb.JumpOwner:
		return m.handleExplorerActionKeyJumpOwner()
	case kb.JumpClaim:
		return m.handleExplorerActionKeyJumpClaim()
	case kb.SortNext:
		return m.handleExplorerActionKeySortNext()
	case kb.SortPrev:
		return m.handleExplorerActionKeySortPrev()
	case kb.SortFlip:
		return m.handleExplorerActionKeySortFlip()
	case kb.SortReset:
		return m.handleExplorerActionKeySortReset()
	case kb.Monitoring:
		return m.handleExplorerActionKeyMonitoring()
	case kb.TasksOverlay:
		return m.handleExplorerActionKeyTasksOverlay()
	}
	return m, nil, false
}

// handleExplorerToolKeys handles tool/editor keybindings.
func (m Model) handleExplorerToolKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	kb := ui.ActiveKeybindings
	switch msg.String() {
	case kb.OpenBrowser:
		return m.handleExplorerActionKeyOpenBrowser()
	case kb.CopyName:
		return m.handleExplorerActionKeyCopyName()
	case kb.CopyYAML:
		return m.handleExplorerActionKeyCopyYAML()
	case kb.CopyField:
		return m.handleExplorerActionKeyCopyField()
	case kb.PasteApply:
		if m.readOnly {
			m.setStatusMessage(readOnlyBlockedMessage("Paste & Apply"), true)
			return m, scheduleStatusClear(), true
		}
		if m.isUnionSentinel() {
			m.setStatusMessage("Paste & Apply requires a single cluster", true)
			return m, scheduleStatusClear(), true
		}
		return m, m.applyFromClipboard(), true
	case kb.NewTab:
		return m.handleExplorerActionKeyNewTab()
	case kb.NextTab:
		return m.handleExplorerActionKeyNextTab()
	case kb.PrevTab:
		return m.handleExplorerActionKeyPrevTab()
	case kb.MoveTabLeft:
		return m.handleExplorerActionKeyMoveTab(-1)
	case kb.MoveTabRight:
		return m.handleExplorerActionKeyMoveTab(+1)
	case kb.CreateTemplate:
		return m.handleExplorerActionKeyCreateTemplate()
	case kb.SecretEditor:
		return m.handleExplorerActionKeySecretEditor()
	case kb.APIExplorer:
		ret, cmd := m.openExplainBrowser()
		return ret, cmd, true
	case kb.RBACBrowser:
		ret, cmd := m.openCanIBrowser()
		return ret, cmd, true
	case kb.LabelEditor:
		return m.handleExplorerActionKeyLabelEditor()
	case kb.FilterPresets:
		return m.handleExplorerActionKeyFilterPresets()
	case kb.Diff:
		return m.handleExplorerActionKeyDiff()
	case kb.ErrorLog:
		return m.handleExplorerActionKeyErrorLog()
	case kb.TerminalToggle:
		return m.handleExplorerActionKeyTerminalToggle()
	case kb.ToggleRare:
		return m.handleExplorerActionKeyToggleRare()
	case kb.SecurityBadgeToggle:
		return m.handleExplorerActionKeySecurityBadgeToggle()
	}
	return m, nil, false
}

// handleExplorerActionKeyToggleRare toggles the global ShowRareResources
// flag. When enabled, the sidebar surfaces curated entries marked Rare
// (CSI internals, admission webhooks, etc.) plus uncategorized core
// Kubernetes resources under the synthetic "Advanced" category. It also
// reveals resource types the user hid (rendered dimmed) so they can be
// un-hidden via the action menu. The toggle is session state: it resets to
// the show_rare_types config default (ui.ConfigShowRareTypes) on each launch.
func (m Model) handleExplorerActionKeyToggleRare() (tea.Model, tea.Cmd, bool) {
	m.showRareResources = !m.showRareResources
	model.ShowRareResources = m.showRareResources

	// Rebuild the resource types list from the current discovery context's
	// set (falling back to the seed list when discovery hasn't completed).
	var merged []model.Item
	discoveryCtx := m.discoveryContext()
	if discovered, ok := m.discoveredResources[discoveryCtx]; ok && len(discovered) > 0 {
		merged = model.BuildSidebarItems(discovered)
	} else {
		merged = model.BuildSidebarItems(model.SeedResources())
	}
	// Refresh the resource-types cache so cached reads stay in sync.
	m.itemCache[m.nav.Context] = merged

	// Apply the rebuild to whichever column currently shows the resource
	// types list, depending on the user's navigation level.
	switch m.nav.Level {
	case model.LevelResourceTypes:
		// User is on resource types level: update middleItems and preserve
		// cursor identity so they don't lose their place when entries
		// appear or disappear.
		prevName, prevNs, prevExtra, prevKind := m.cursorItemKey()
		m.setMiddleItems(merged)
		m.restoreCursorToItem(prevName, prevNs, prevExtra, prevKind)
	default:
		// User is deeper (LevelResources / LevelOwned / LevelContainers):
		// the resource types list is in leftItems. Refresh it so the
		// parent column reflects the new visibility immediately and
		// keep the resource-types cursor memory pointing at the current
		// resource type.
		m.leftItems = merged
		if m.nav.ResourceType.Resource != "" {
			rtRef := m.nav.ResourceType.ResourceRef()
			for i, item := range merged {
				if item.Extra == rtRef {
					m.cursorMemory[m.nav.Context] = i
					break
				}
			}
		}
	}

	if m.showRareResources {
		m.setStatusMessage("Rarely used + hidden resource types: ON", false)
	} else {
		m.setStatusMessage("Rarely used + hidden resource types: OFF", false)
	}
	return m, scheduleStatusClear(), true
}

// handleExplorerDirectActionKeys handles configurable direct action keybindings.
func (m Model) handleExplorerDirectActionKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	kb := ui.ActiveKeybindings
	key := msg.String()
	switch key {
	case kb.Logs:
		ret, cmd := m.directActionLogs()
		return ret, cmd, true
	case kb.Refresh:
		delete(m.execAuth.tried, m.nav.Context)
		ret, cmd := m.directActionRefresh()
		return ret, cmd, true
	case kb.Edit:
		ret, cmd := m.directActionEdit()
		return ret, cmd, true
	case kb.Describe:
		ret, cmd := m.directActionDescribe()
		return ret, cmd, true
	case kb.Delete:
		if m.nav.Level == model.LevelResources && m.nav.ResourceType.Kind == "__port_forwards__" {
			ret, cmd := m.removeSelectedPortForward()
			return ret, cmd, true
		}
		ret, cmd := m.directActionDelete()
		return ret, cmd, true
	case kb.ForceDelete:
		ret, cmd := m.directActionForceDelete()
		return ret, cmd, true
	case kb.Scale:
		ret, cmd := m.directActionScale()
		return ret, cmd, true
	}
	return m, nil, false
}

func (m Model) handleExplorerActionKeyAllNamespaces() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level == model.LevelClusters {
		m.setStatusMessage("Namespace selection requires a selected context", true)
		return m, scheduleStatusClear(), true
	}
	if m.unionMode {
		m.setStatusMessage("Union mode supports exactly one namespace", true)
		return m, scheduleStatusClear(), true
	}
	beforeScope := m.captureNamespaceScope()
	m.allNamespaces = !m.allNamespaces
	if m.allNamespaces {
		// Stash the current selection so toggling back off restores it
		// instead of resetting to the default namespace.
		m.savedSelectedNamespaces = m.selectedNamespaces
		m.savedNsSelectionNegated = m.nsSelectionNegated
		m.selectedNamespaces = nil
		m.nsSelectionNegated = false
		m.setStatusMessage("All namespaces mode ON", false)
	} else {
		m.selectedNamespaces = m.savedSelectedNamespaces
		m.nsSelectionNegated = m.savedNsSelectionNegated
		m.savedSelectedNamespaces = nil
		m.savedNsSelectionNegated = false
		// With no concrete namespace to return to (started in all-namespaces
		// mode, or the namespace was cleared by a prior navigation) and no
		// restored single selection, fall back to the default namespace.
		// Otherwise effectiveNamespace returns "" and the fetch silently stays
		// on every namespace, so the toggle looks like a no-op.
		if m.namespace == "" && len(m.selectedNamespaces) == 0 {
			m.namespace = m.defaultNamespaceForContext()
		}
		// Report the effective scope: a restored single selection lives in
		// selectedNamespaces (not m.namespace), so building the hint from
		// m.namespace alone could still show "(ns: )".
		m.setStatusMessage("All namespaces mode OFF (ns: "+m.effectiveNamespace()+")", false)
	}
	m.recordPreviousNamespace(beforeScope)
	m.cancelAndReset()
	m.requestGen++
	return m, tea.Batch(m.refreshCurrentLevel(), scheduleStatusClear()), true
}

func (m Model) handleExplorerActionKeyQuotaDashboard() (tea.Model, tea.Cmd, bool) {
	m.loading = true
	m.setStatusMessage("Loading quota data...", false)
	return m, m.loadQuotas(), true
}

// handleExplorerActionKeyTasksOverlay opens the :tasks overlay fresh
// in running mode with scroll at the top. Mirrors the :tasks
// command-bar entry so users can pop the overlay from anywhere in the
// explorer with a single key.
func (m Model) handleExplorerActionKeyTasksOverlay() (tea.Model, tea.Cmd, bool) {
	m.overlay = overlayBackgroundTasks
	m.tasksOverlayShowCompleted = false
	m.tasksOverlayScroll = 0
	return m, nil, true
}

func (m Model) handleExplorerActionKeyPageDown() (tea.Model, tea.Cmd, bool) {
	if m.fullscreenDashboard {
		halfPage := (m.height - 4) / 2
		m.previewScroll += halfPage
		m.clampPreviewScroll()
		return m, nil, true
	}
	visible := m.visibleMiddleItems()
	halfPage := (m.height - 4) / 2
	c := m.cursor() + halfPage
	if c >= len(visible) {
		c = len(visible) - 1
	}
	if c < 0 {
		c = 0
	}
	m.setCursor(c)
	m.syncExpandedGroup()
	m.invalidatePreviewForCursorChange()
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeyPageUp() (tea.Model, tea.Cmd, bool) {
	if m.fullscreenDashboard {
		halfPage := (m.height - 4) / 2
		m.previewScroll -= halfPage
		if m.previewScroll < 0 {
			m.previewScroll = 0
		}
		return m, nil, true
	}
	visible := m.visibleMiddleItems()
	halfPage := (m.height - 4) / 2
	c := max(m.cursor()-halfPage, 0)
	if c >= len(visible) {
		c = len(visible) - 1
	}
	m.setCursor(c)
	m.syncExpandedGroup()
	m.invalidatePreviewForCursorChange()
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeyPageForward() (tea.Model, tea.Cmd, bool) {
	if m.fullscreenDashboard {
		fullPage := m.height - 4
		m.previewScroll += fullPage
		m.clampPreviewScroll()
		return m, nil, true
	}
	visible := m.visibleMiddleItems()
	fullPage := m.height - 4
	c := m.cursor() + fullPage
	if c >= len(visible) {
		c = len(visible) - 1
	}
	if c < 0 {
		c = 0
	}
	m.setCursor(c)
	m.syncExpandedGroup()
	m.invalidatePreviewForCursorChange()
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeyPageBack() (tea.Model, tea.Cmd, bool) {
	if m.fullscreenDashboard {
		fullPage := m.height - 4
		m.previewScroll -= fullPage
		if m.previewScroll < 0 {
			m.previewScroll = 0
		}
		return m, nil, true
	}
	visible := m.visibleMiddleItems()
	fullPage := m.height - 4
	c := max(m.cursor()-fullPage, 0)
	if c >= len(visible) {
		c = len(visible) - 1
	}
	m.setCursor(c)
	m.syncExpandedGroup()
	m.invalidatePreviewForCursorChange()
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeyLevelCluster() (tea.Model, tea.Cmd, bool) {
	for m.nav.Level > model.LevelClusters {
		before := m.nav.Level
		ret, _ := m.navigateParent()
		m = ret.(Model)
		if m.nav.Level == before {
			break
		}
	}
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeyLevelTypes() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level < model.LevelResourceTypes {
		if cmd, ok := m.restoreLevel(model.LevelResourceTypes); ok {
			return m, cmd, true
		}
		return m, nil, true // nothing remembered for this level
	}
	for m.nav.Level > model.LevelResourceTypes {
		before := m.nav.Level
		ret, _ := m.navigateParent()
		m = ret.(Model)
		if m.nav.Level == before {
			break
		}
	}
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeyLevelResources() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level < model.LevelResources {
		if cmd, ok := m.restoreLevel(model.LevelResources); ok {
			return m, cmd, true
		}
		return m, nil, true // nothing remembered for this level
	}
	for m.nav.Level > model.LevelResources {
		before := m.nav.Level
		ret, _ := m.navigateParent()
		m = ret.(Model)
		if m.nav.Level == before {
			break
		}
	}
	return m, m.loadPreview(), true
}

func (m Model) handleExplorerActionKeySaveResource() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level == model.LevelResources && m.nav.ResourceType.Kind == "Event" {
		m.warningEventsOnly = !m.warningEventsOnly
		m.rebuildEventsFromCache()
		if m.warningEventsOnly {
			m.setStatusMessage("Showing warnings only", false)
		} else {
			m.setStatusMessage("Showing all events", false)
		}
		return m, scheduleStatusClear(), true
	}
	// Save resource YAML to file (same as Scale key).
	if m.nav.Level == model.LevelResources || m.nav.Level == model.LevelOwned || m.nav.Level == model.LevelContainers {
		sel := m.selectedMiddleItem()
		if sel != nil {
			m.setStatusMessage("Exporting...", false)
			return m, m.exportResourceToFile(), true
		}
	}
	return m, nil, true
}

func (m Model) handleExplorerActionKeyPreviewDown() (tea.Model, tea.Cmd, bool) {
	if m.logPreviewActive() {
		// J: scroll toward newest (reduce fromBottom). 0 = auto-follow.
		if m.previewLog.fromBottom > 0 {
			m.previewLog.fromBottom--
		}
		m.clampPreviewScroll()
		return m, nil, true
	}
	m.previewScroll++
	m.clampPreviewScroll()
	return m, nil, true
}

func (m Model) handleExplorerActionKeyPreviewUp() (tea.Model, tea.Cmd, bool) {
	if m.logPreviewActive() {
		// K: scroll back toward older lines (increase fromBottom).
		m.previewLog.fromBottom++
		m.clampPreviewScroll()
		m, cmd := m.maybeLoadMorePreviewHistory()
		return m, cmd, true
	}
	if m.previewScroll > 0 {
		m.previewScroll--
	}
	return m, nil, true
}

// ownerRef is one parsed "owner:" column (populated by
// populateOwnerReferences): apiVersion||kind||name.
type ownerRef struct {
	kind, name, apiVersion string
}

// ownerRefsFor parses sel's "owner:" columns, skipping any that aren't the
// three-part apiVersion||kind||name shape. Shared by the handler and the
// which-key availability predicate so they can never disagree.
func ownerRefsFor(sel *model.Item) []ownerRef {
	if sel == nil {
		return nil
	}
	var owners []ownerRef
	for _, kv := range sel.Columns {
		if !strings.HasPrefix(kv.Key, "owner:") {
			continue
		}
		parts := strings.SplitN(kv.Value, "||", 3)
		if len(parts) == 3 {
			owners = append(owners, ownerRef{apiVersion: parts[0], kind: parts[1], name: parts[2]})
		}
	}
	return owners
}

func (m Model) handleExplorerActionKeyJumpOwner() (tea.Model, tea.Cmd, bool) {
	sel := m.selectedMiddleItem()
	if sel == nil {
		return m, nil, true
	}
	owners := ownerRefsFor(sel)
	if len(owners) == 0 {
		m.setStatusMessage("No owner references found", true)
		return m, scheduleStatusClear(), true
	}
	// Use first owner (most resources have exactly one).
	owner := owners[0]
	ret, cmd := m.navigateToOwner(owner.kind, owner.name, owner.apiVersion)
	return ret, cmd, true
}

// selectedIsGatewayAPI is false for Istio's same-kind Gateway.
func (m Model) selectedIsGatewayAPI() bool {
	switch m.nav.Level {
	case model.LevelResources:
		return model.IsBrowsableGatewayAPI(m.nav.ResourceType)
	case model.LevelOwned:
		rt, ok := m.resolveOwnedResourceType(m.selectedMiddleItem())
		return ok && model.IsBrowsableGatewayAPI(rt)
	}
	return false
}

func (m Model) handleExplorerActionKeyOpenBrowser() (tea.Model, tea.Cmd, bool) {
	kind := m.selectedResourceKind()
	// Ingresses and port forwards have a directly openable URL. A Service has
	// none, so Ctrl+O instead starts a port forward and opens the resolved
	// localhost URL once it is ready (the "Port Forward & Open" action, which
	// is read-only gated in executeAction).
	var action string
	switch {
	case kind == "Ingress", kind == "__port_forwards__", kind == "__port_forward_entry__", m.selectedIsGatewayAPI():
		action = "Open in Browser"
	case kind == "Service":
		action = "Port Forward & Open"
	default:
		m.setStatusMessage("Open in browser is only available for Ingress, Gateway, HTTPRoute, Service, and port forwards", true)
		return m, scheduleStatusClear(), true
	}
	sel := m.selectedMiddleItem()
	if sel == nil {
		return m, nil, true
	}
	m.actionCtx = m.buildActionCtx(sel, kind)
	ret, cmd := m.executeAction(action)
	return ret, cmd, true
}

func (m Model) handleExplorerActionKeyCopyName() (tea.Model, tea.Cmd, bool) {
	// hasSelection looks at the raw map, but selectedItemsList only returns
	// visible items — they diverge when the user filters away every selected
	// row. Fall through to cursor in that case rather than copying nothing.
	if m.hasSelection() {
		if items := m.selectedItemsList(); len(items) > 0 {
			names := make([]string, len(items))
			for i, it := range items {
				names[i] = it.Name
			}
			joined := strings.Join(names, "\n")
			m.setStatusMessage(fmt.Sprintf("Copied %d names", len(names)), false)
			return m, tea.Batch(copyToSystemClipboard(joined), scheduleStatusClear()), true
		}
	}
	sel := m.selectedMiddleItem()
	if sel != nil {
		m.setStatusMessage("Copied: "+sel.Name, false)
		return m, tea.Batch(copyToSystemClipboard(sel.Name), scheduleStatusClear()), true
	}
	return m, nil, true
}

// maxBulkYAMLCopy caps `Y` bulk copy: client-go's default rate limiter
// (QPS=5/Burst=10) serializes per-item Gets regardless of goroutine count.
const maxBulkYAMLCopy = 50

// supportsBulkYAMLCopy reports whether copyYAMLToClipboard implements a
// per-selection bulk fetch at the current navigation level. LevelContainers
// is included because container rows fan a single Pod-YAML fetch through
// ExtractContainerBlocksYAML, extracting one spec block per selected
// container name (see commands_yaml.go). Keep this in sync with the bulk
// branches in copyYAMLToClipboard.
func (m Model) supportsBulkYAMLCopy() bool {
	return m.nav.Level == model.LevelResources ||
		m.nav.Level == model.LevelOwned ||
		m.nav.Level == model.LevelContainers
}

// dispatchYAMLClipboardCopy routes Y / `:export yaml` to either the
// multi-selection bulk path (with cap + "Fetching N..." status) or the
// cursor-row single-item path. Shared so the command-bar entry behaves
// identically to the explorer keybinding — without it, `:export` would
// silently kick off uncapped sequential fetches behind the rate limiter
// with no progress indicator.
//
// See handleExplorerActionKeyCopyName for the n==0 rationale.
func (m Model) dispatchYAMLClipboardCopy() (tea.Model, tea.Cmd) {
	if m.hasSelection() && m.supportsBulkYAMLCopy() {
		n := len(m.selectedItemsList())
		if n > maxBulkYAMLCopy {
			m.setStatusMessage(fmt.Sprintf("Max %d exceeded for bulk YAML/JSON copy", maxBulkYAMLCopy), true)
			return m, scheduleStatusClear()
		}
		if n > 0 {
			m.setStatusMessage(fmt.Sprintf("Fetching %d manifests...", n), false)
			return m, m.copyYAMLToClipboard()
		}
	}
	if m.selectedMiddleItem() == nil {
		return m, nil
	}
	return m, m.copyYAMLToClipboard()
}

func (m Model) handleExplorerActionKeyCopyYAML() (tea.Model, tea.Cmd, bool) {
	// Cap check for YAML/JSON bulk copy happens at open time so the
	// user gets immediate feedback rather than after picking a format.
	// Table has no cap because it's a local string build, not a fetch.
	if m.hasSelection() && m.supportsBulkYAMLCopy() {
		if n := len(m.selectedItemsList()); n > maxBulkYAMLCopy {
			m.setStatusMessage(fmt.Sprintf("Max %d exceeded for bulk YAML/JSON copy", maxBulkYAMLCopy), true)
			return m, scheduleStatusClear(), true
		}
	}
	m.openCopyFormatPicker()
	return m, nil, true
}

func (m Model) handleExplorerActionKeyCreateTemplate() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level == model.LevelClusters {
		m.setStatusMessage("Create from template requires a selected context", true)
		return m, scheduleStatusClear(), true
	}
	if m.readOnly {
		m.setStatusMessage(readOnlyBlockedMessage("Create from template"), true)
		return m, scheduleStatusClear(), true
	}
	if m.isUnionSentinel() {
		m.setStatusMessage("Create from template requires a single cluster", true)
		return m, scheduleStatusClear(), true
	}
	templates := mergedTemplates()
	currentKind := m.nav.ResourceType.Kind
	if currentKind != "" {
		sort.SliceStable(templates, func(i, j int) bool {
			iMatch := strings.EqualFold(templates[i].Name, currentKind)
			jMatch := strings.EqualFold(templates[j].Name, currentKind)
			return iMatch && !jMatch
		})
	}
	m.templateItems = templates
	m.templateCursor = 0
	m.templateFilter.Clear()
	m.templateSearchMode = false
	m.overlay = overlayTemplates
	return m, nil, true
}

func (m Model) handleExplorerActionKeySecretEditor() (tea.Model, tea.Cmd, bool) {
	if m.isUnionSentinel() {
		m.setStatusMessage("Secret and ConfigMap editors require a single cluster", true)
		return m, scheduleStatusClear(), true
	}
	if m.nav.Level == model.LevelResources && m.nav.ResourceType.Kind == "Secret" {
		sel := m.selectedMiddleItem()
		if sel != nil {
			return m, m.loadSecretData(), true
		}
	}
	// Open configmap editor when a ConfigMap resource is selected.
	if m.nav.Level == model.LevelResources && m.nav.ResourceType.Kind == "ConfigMap" {
		sel := m.selectedMiddleItem()
		if sel != nil {
			return m, m.loadConfigMapData(), true
		}
	}
	return m, nil, true
}

func (m Model) handleExplorerActionKeyLabelEditor() (tea.Model, tea.Cmd, bool) {
	if m.isUnionSentinel() {
		m.setStatusMessage("Labels / Annotations requires a single cluster", true)
		return m, scheduleStatusClear(), true
	}
	if m.nav.Level == model.LevelResources && m.nav.ResourceType.Kind != "__port_forwards__" && m.nav.ResourceType.Kind != "__captures__" {
		sel := m.selectedMiddleItem()
		if sel != nil {
			m.labelResourceType = m.nav.ResourceType
			return m, m.loadLabelData(), true
		}
	} else if m.nav.Level == model.LevelOwned {
		sel := m.selectedMiddleItem()
		if sel != nil {
			rt, ok := m.resolveOwnedResourceType(sel)
			if ok {
				m.labelResourceType = rt
				return m, m.loadLabelData(), true
			}
		}
	}
	return m, nil, true
}

func (m Model) handleExplorerActionKeyFilterPresets() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level < model.LevelResources {
		m.setStatusMessage("Quick filters are only available at resource level", true)
		return m, scheduleStatusClear(), true
	}
	if m.activeFilterPreset != nil {
		mdl, cmd := m.clearFilterPreset()
		return mdl, cmd, true
	}
	// Open the filter preset overlay. Orphan presets require a context-wide
	// scan and are omitted at the union sentinel. Other quick filters remain
	// useful against the merged rows.
	kind := m.nav.ResourceType.Kind
	key := orphanCacheKey{kubeContext: m.nav.Context, namespace: m.orphanCacheNamespace()}
	if m.isUnionSentinel() && needsOrphanCache(kind) {
		m.filterPresets = builtinFilterPresets(kind)
	} else {
		m.filterPresets = builtinFilterPresetsWithOrphans(kind, m.orphanCache, key)
	}
	m.overlayCursor = 0
	m.overlay = overlayFilterPreset
	var loadCmd tea.Cmd
	if needsOrphanCache(kind) && !m.isUnionSentinel() {
		loadCmd = (&m).cmdLoadOrphans(key)
	}
	return m, loadCmd, true
}

func (m Model) handleExplorerActionKeyDiff() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level < model.LevelResources {
		// Diff requires two resources to compare. Cluster picker and
		// resource-type levels have nothing to diff. Don't consume the
		// key here — let it fall through to other handlers instead.
		return m, nil, false
	}
	selected := m.selectedItemsList()
	if len(selected) != 2 {
		m.setStatusMessage("Select exactly 2 resources to diff (use Space to select)", true)
		return m, scheduleStatusClear(), true
	}
	m.loading = true
	m.setStatusMessage("Loading diff...", false)
	return m, m.loadDiff(m.nav.ResourceType, selected[0], selected[1]), true
}

func (m Model) handleExplorerActionKeyErrorLog() (tea.Model, tea.Cmd, bool) {
	m.overlayErrorLog = true
	m.errorLogScroll = 0
	return m, nil, true
}

func (m Model) handleExplorerActionKeyMonitoring() (tea.Model, tea.Cmd, bool) {
	if m.nav.Level < model.LevelResourceTypes {
		m.setStatusMessage("Select a cluster first", true)
		return m, scheduleStatusClear(), true
	}
	// The dashboards live at the resource-types level. Back out to it so the
	// key works from the resource list or any deeper view, not only when the
	// resource-type column is focused.
	for m.nav.Level > model.LevelResourceTypes {
		before := m.nav.Level
		ret, _ := m.navigateParent()
		m = ret.(Model)
		if m.nav.Level == before {
			break
		}
	}
	// Cycle Cluster -> Monitoring -> Cluster. Start with the Cluster dashboard
	// unless it is already selected, in which case switch to Monitoring.
	target := "__overview__"
	if sel := m.selectedMiddleItem(); sel != nil && sel.Extra == "__overview__" {
		target = "__monitoring__"
	}
	for i, item := range m.middleItems {
		if item.Extra == target {
			m.setCursor(i)
			m.clampCursor()
			return m, m.loadPreview(), true
		}
	}
	return m, nil, true
}
