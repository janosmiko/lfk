package app

import (
	"fmt"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"

	"github.com/janosmiko/lfk/internal/model"
)

func nodeRowModel(t *testing.T, logPreview bool) Model {
	t.Helper()
	m := withSelectedResource(t, basePush80Model(), "Node", "", "node-1")
	for i := range 100 {
		m.middleItems[0].Columns = append(m.middleItems[0].Columns,
			model.KeyValue{Key: fmt.Sprintf("Field%d", i), Value: "node-detail"})
	}
	m.fullLogPreview = logPreview
	return m
}

func TestLogPreviewShowsDetailsForRowWithoutLogs(t *testing.T) {
	got := stripANSI(nodeRowModel(t, true).renderRightColumn(60, 20))
	assert.Contains(t, got, "node-detail")
	assert.Equal(t, stripANSI(nodeRowModel(t, false).renderRightColumn(60, 20)), got)
}

func TestLogPreviewKeepsSplitForRowWithoutLogs(t *testing.T) {
	m := nodeRowModel(t, true)
	m.rightItems = []model.Item{{Name: "pod-1", Kind: "Pod"}}
	want := nodeRowModel(t, false)
	want.rightItems = m.rightItems
	assert.True(t, want.hasSplitPreview())
	assert.True(t, m.hasSplitPreview())
}

func TestLogPreviewScrollsDetailsForRowWithoutLogs(t *testing.T) {
	m := nodeRowModel(t, true)

	ret, _, _ := m.handleExplorerActionKeyPreviewDown()
	m = ret.(Model)
	assert.Equal(t, 1, m.previewScroll, "J scrolls the details")

	ret, _, _ = m.handleExplorerActionKeyPreviewUp()
	m = ret.(Model)
	assert.Equal(t, 0, m.previewScroll, "K scrolls the details")

	ret, _ = m.handleMouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 100})
	m = ret.(Model)
	assert.Positive(t, m.previewScroll, "the wheel scrolls the details")
	assert.Zero(t, m.previewLog.fromBottom)

	m.previewScroll = 10000
	m.clampPreviewScroll()
	assert.Less(t, m.previewScroll, 10000, "the scroll stops at the end of the details")
}

func TestLogPreviewStaysOnAcrossRowWithoutLogs(t *testing.T) {
	m := nodeRowModel(t, true)
	m, _ = m.maybeRestartOrCancelPreviewLog()
	assert.True(t, m.fullLogPreview)

	m = withSelectedPod(t, m, "ns", "pod-1")
	assert.Contains(t, stripANSI(m.renderRightColumn(60, 20)), "LIVE LOGS")
}

func TestToggleLogPreviewSaysWhenRowHasNoLogs(t *testing.T) {
	ret, _ := nodeRowModel(t, false).handleExplorerToggleLogPreview()
	m := ret.(Model)
	assert.True(t, m.fullLogPreview)
	assert.Contains(t, m.statusMessage, "no logs")
}
