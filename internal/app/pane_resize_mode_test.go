package app

import (
	"os"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/janosmiko/lfk/internal/model"
)

func resizeKeys(t *testing.T, m Model, keys ...string) Model {
	t.Helper()
	for _, k := range keys {
		ret, _ := m.handleKey(keyMsg(k))
		m = ret.(Model)
	}
	return m
}

func resizeModeModel(t *testing.T) Model {
	t.Helper()
	m := resizeKeys(t, basePush80Model(), "ctrl+w")
	require.True(t, m.paneResize.mode)
	return m
}

func TestPaneResizeModeEnterAndExit(t *testing.T) {
	isolateViewerPrefs(t)
	for _, exit := range []string{"esc", "enter", "q", "ctrl+w", "ctrl+c"} {
		t.Run(exit, func(t *testing.T) {
			m := resizeKeys(t, resizeModeModel(t), exit)
			assert.False(t, m.paneResize.mode)
			assert.NotEqual(t, overlayQuitConfirm, m.overlay)
			assert.False(t, m.shuttingDown, "leaving the mode must not also quit")
		})
	}
}

func TestPaneResizeModeIgnoresOtherKeys(t *testing.T) {
	m := resizeModeModel(t)
	before := widthsOf(m)
	cursor := m.cursor()
	m = resizeKeys(t, m, "j", "x", "P")
	assert.True(t, m.paneResize.mode)
	assert.Equal(t, before, widthsOf(m))
	assert.Equal(t, cursor, m.cursor())
}

func TestPaneResizeModeDirections(t *testing.T) {
	isolateViewerPrefs(t)
	tests := []struct {
		key  string
		want func(l, mid, r int) []int
	}{
		{"l", func(l, mid, r int) []int { return []int{l + 2, mid - 2, r} }},
		{"right", func(l, mid, r int) []int { return []int{l + 2, mid - 2, r} }},
		{"h", func(l, mid, r int) []int { return []int{l - 2, mid + 2, r} }},
		{"left", func(l, mid, r int) []int { return []int{l - 2, mid + 2, r} }},
		{"L", func(l, mid, r int) []int { return []int{l, mid + 2, r - 2} }},
		{"shift+right", func(l, mid, r int) []int { return []int{l, mid + 2, r - 2} }},
		{"H", func(l, mid, r int) []int { return []int{l, mid - 2, r + 2} }},
		{"shift+left", func(l, mid, r int) []int { return []int{l, mid - 2, r + 2} }},
	}
	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			m := resizeModeModel(t)
			l, mid, r := m.explorerColumnWidths()
			m = resizeKeys(t, m, tc.key)
			assert.Equal(t, tc.want(l, mid, r), widthsOf(m))
		})
	}
}

func TestPaneResizeModeCountPrefix(t *testing.T) {
	isolateViewerPrefs(t)
	m := resizeModeModel(t)
	l, _, _ := m.explorerColumnWidths()
	m = resizeKeys(t, m, "5", "l")
	l2, _, _ := m.explorerColumnWidths()
	assert.Equal(t, l+10, l2)
	m = resizeKeys(t, m, "l")
	l3, _, _ := m.explorerColumnWidths()
	assert.Equal(t, l2+2, l3, "count is consumed")
}

func TestPaneResizeModeClamps(t *testing.T) {
	isolateViewerPrefs(t)
	m := resizeKeys(t, resizeModeModel(t), "9", "9", "9", "h")
	l, _, _ := m.explorerColumnWidths()
	assert.Equal(t, minPaneWidth, l)

	m = resizeKeys(t, resizeModeModel(t), "9", "9", "9", "L")
	_, mid, r := m.explorerColumnWidths()
	assert.Equal(t, minPaneWidth, r)
	assert.GreaterOrEqual(t, mid, minPaneWidth)

	m = resizeKeys(t, resizeModeModel(t), "9", "9", "9", "l")
	l, mid, r = m.explorerColumnWidths()
	assert.GreaterOrEqual(t, mid, minPaneWidth)
	_, _, r0 := resizeModeModel(t).explorerColumnWidths()
	assert.Equal(t, r0, r, "right pane stays pinned")
	assert.Equal(t, m.width-6, l+mid+r)
}

func TestPaneResizeModeHiddenSidebarIgnoresLeftDivider(t *testing.T) {
	isolateViewerPrefs(t)
	m := basePush80Model()
	m.hideLeftPane = true
	m = resizeKeys(t, m, "ctrl+w")
	before := widthsOf(m)
	m = resizeKeys(t, m, "l", "h")
	assert.Equal(t, before, widthsOf(m))
	m = resizeKeys(t, m, "L")
	assert.NotEqual(t, before, widthsOf(m))
}

func TestPaneResizeModeResetBoth(t *testing.T) {
	isolateViewerPrefs(t)
	m := resizeModeModel(t)
	def := widthsOf(m)
	m = resizeKeys(t, m, "3", "l", "H", "=")
	assert.Equal(t, def, widthsOf(m))
}

func TestPaneResizeModePersistsOnceOnExit(t *testing.T) {
	path := isolateViewerPrefs(t)
	m := resizeModeModel(t)
	m = resizeKeys(t, m, "l", "l", "L")
	_, err := os.Stat(path)
	require.True(t, os.IsNotExist(err), "nothing saved while resizing")

	m = resizeKeys(t, m, "esc")
	s := readPrefsFile(t, path)
	require.NotNil(t, s.ExplorerLeftPermille)
	require.NotNil(t, s.ExplorerRightPermille)
	assert.Equal(t, m.paneResize.leftPermille, *s.ExplorerLeftPermille)
	assert.Equal(t, m.paneResize.rightPermille, *s.ExplorerRightPermille)
}

func TestPaneResizeModeNoSaveWhenUnchanged(t *testing.T) {
	path := isolateViewerPrefs(t)
	m := resizeKeys(t, resizeModeModel(t), "esc")
	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err))

	_ = resizeKeys(t, m, "ctrl+w", "l", "h", "esc")
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "moving back to the start saves nothing")
}

func TestPaneResizeModeOnlyMovedSideIsSaved(t *testing.T) {
	path := isolateViewerPrefs(t)
	m := resizeKeys(t, resizeModeModel(t), "l", "esc")
	assert.NotZero(t, m.paneResize.leftPermille)
	assert.Zero(t, m.paneResize.rightPermille)
	s := readPrefsFile(t, path)
	assert.Nil(t, s.ExplorerRightPermille)
}

func TestPaneResizeModePerLevelSavesCurrentLevel(t *testing.T) {
	path := isolateViewerPrefs(t)
	m := basePush80Model()
	m.nav.Level = model.LevelResourceTypes
	m.paneResize.perLevel = true
	m = resizeKeys(t, m, "ctrl+w", "l", "esc")
	require.Contains(t, m.paneResize.levels, model.LevelResourceTypes)
	assert.Contains(t, readPrefsFile(t, path).ExplorerPaneWidths, "resource_types")

	snapshot := m
	m.nav.Level = model.LevelResources
	_ = resizeKeys(t, m, "ctrl+w", "l", "esc")
	assert.NotContains(t, snapshot.paneResize.levels, model.LevelResources)
}

func TestPaneResizeModeRefusedInFullscreen(t *testing.T) {
	isolateViewerPrefs(t)
	for name, set := range map[string]func(*Model){
		"middle":    func(m *Model) { m.fullscreenMiddle = true },
		"dashboard": func(m *Model) { m.fullscreenDashboard = true },
	} {
		t.Run(name, func(t *testing.T) {
			m := basePush80Model()
			set(&m)
			m = resizeKeys(t, m, "ctrl+w")
			assert.False(t, m.paneResize.mode)
			assert.True(t, m.hasStatusMessage())
		})
	}
}

func TestPaneResizeModeNotEnteredWhileInputFocused(t *testing.T) {
	m := basePush80Model()
	m.filterActive = true
	m = resizeKeys(t, m, "ctrl+w")
	assert.False(t, m.paneResize.mode)
}

// A click can switch level or tab, or start a drag that rebuilds the state,
// so it saves and leaves the mode before it acts.
func TestPaneResizeModeClickSavesAndExits(t *testing.T) {
	path := isolateViewerPrefs(t)
	m := resizeKeys(t, resizeModeModel(t), "l", "l")
	ret, _ := m.handleMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 40, Y: 5})
	m = ret.(Model)
	assert.False(t, m.paneResize.mode)
	s := readPrefsFile(t, path)
	require.NotNil(t, s.ExplorerLeftPermille, "keyboard edits saved before the click acts")
}

// Outside the explorer the mode must not swallow the viewer's keys.
func TestPaneResizeModeLeavesWhenNotInExplorer(t *testing.T) {
	isolateViewerPrefs(t)
	m := resizeModeModel(t)
	m.mode = modeLogs
	m = resizeKeys(t, m, "l")
	assert.False(t, m.paneResize.mode)
}

func TestPaneResizeModeHintBar(t *testing.T) {
	m := basePush80Model()
	normal := stripANSI(m.statusBar())
	assert.NotContains(t, normal, "reset")

	m = resizeKeys(t, m, "ctrl+w")
	bar := stripANSI(m.statusBar())
	for _, want := range []string{"h/l", "H/L", "=", "esc"} {
		assert.Contains(t, bar, want)
	}
}
