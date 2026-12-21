package app

import (
	"regexp"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/janosmiko/lfk/internal/ui"
)

func reqData() dashboardData {
	return dashboardData{
		nodes: []nodeInfo{{name: "n1", cpuUsed: 1000, cpuAlloc: 4000, memUsed: 1024 * mi, memAlloc: 4096 * mi}},
		// cluster used 26% of CPU, requested 67%
		totalCPUUsed: 1040, totalCPUAlloc: 4000,
		totalMemUsed: 1024 * mi, totalMemAlloc: 4096 * mi,
		nodeReqs: map[string]resourceRequests{"n1": {2680, 2048 * mi}},
	}
}

func TestMergeDashboardSection_NodeReqs(t *testing.T) {
	acc := dashboardData{}
	reqs := map[string]resourceRequests{"n1": {1, 2}}
	mergeDashboardSection(&acc, dashboardData{nodeReqs: reqs})
	assert.Equal(t, reqs, acc.nodeReqs)

	mergeDashboardSection(&acc, dashboardData{nsCount: 3})
	assert.Equal(t, reqs, acc.nodeReqs, "nil partial must not clobber")
}

func TestDashboardResourcesSection_ShowsRequests(t *testing.T) {
	w := dashboardWidths{bar: 30, node: 10, sep: 60, label: 6, content: 90}
	lines := dashboardResourcesSection(nil, reqData(), w, false)
	joined := stripANSI(strings.Join(lines, "\n"))
	assert.Contains(t, joined, "used 26% req 67%")
}

func TestDashboardResourcesSection_NilReqsUnchanged(t *testing.T) {
	d := reqData()
	d.nodeReqs = nil
	w := dashboardWidths{bar: 30, node: 10, sep: 60, label: 6, content: 90}
	joined := stripANSI(strings.Join(dashboardResourcesSection(nil, d, w, false), "\n"))
	assert.NotContains(t, joined, "req")
}

func TestDashboardResourcesSection_NarrowFits(t *testing.T) {
	for _, content := range []int{24, 30, 40, 50, 90} {
		w := dashboardWidths{bar: max(content-17, 8), node: 10, sep: 20, label: 6, content: content}
		for _, spark := range []bool{false, true} {
			for _, l := range dashboardResourcesSection(nil, reqData(), w, spark) {
				assert.LessOrEqual(t, lipgloss.Width(l), w.content, "content=%d line=%q", content, stripANSI(l))
			}
		}
	}
}

func TestDashboardResourcesSection_FallsBackToShortSuffixWhenNarrow(t *testing.T) {
	w := dashboardWidths{bar: 8, node: 10, sep: 20, label: 6, content: 30}
	joined := stripANSI(strings.Join(dashboardResourcesSection(nil, reqData(), w, false), "\n"))
	assert.NotContains(t, joined, "used")
	assert.Contains(t, joined, "26%")
}

func TestDashboardNodesSection_ShowsRequestShade(t *testing.T) {
	w := dashboardWidths{bar: 30, node: 10, sep: 60, label: 6, content: 90}
	joined := stripANSI(strings.Join(dashboardNodesSection(nil, reqData(), w), "\n"))
	assert.Contains(t, joined, "▒")

	d := reqData()
	d.nodeReqs = nil
	joined = stripANSI(strings.Join(dashboardNodesSection(nil, d, w), "\n"))
	assert.NotContains(t, joined, "▒")
}

func TestComposeDashboard_WithRequests(t *testing.T) {
	m := basePush80Model()
	content, _ := m.composeDashboard(reqData())
	view := stripANSI(content)
	require.Contains(t, view, "req 67%")
	for l := range strings.SplitSeq(content, "\n") {
		assert.LessOrEqual(t, lipgloss.Width(l), m.dashboardContentWidth(false)+0, l)
	}
}

func TestDashboardResourcesSection_ZeroRequestsKeepBarWidth(t *testing.T) {
	d := reqData()
	d.nodeReqs = map[string]resourceRequests{"n1": {}}
	w := dashboardWidths{bar: 25, node: 10, sep: 20, label: 5, content: 41}
	joined := stripANSI(strings.Join(dashboardResourcesSection(nil, d, w, false), "\n"))
	m := regexp.MustCompile(`\[(.*?)\]`).FindStringSubmatch(joined)
	require.NotNil(t, m)
	assert.Equal(t, 25, lipgloss.Width(m[1]), "no suffix is rendered, so no space is reserved")
}

func TestDashboardResourcesSection_NarrowKeepsShading(t *testing.T) {
	prev := ui.ConfigNoColor
	ui.ConfigNoColor = true
	defer func() { ui.ConfigNoColor = prev }()
	w := dashboardWidths{bar: 8, node: 10, sep: 20, label: 6, content: 30}
	joined := stripANSI(strings.Join(dashboardResourcesSection(nil, reqData(), w, false), "\n"))
	assert.Contains(t, joined, "▒", "shading stays when only the long suffix does not fit")
	assert.NotContains(t, joined, "used")
}

func TestDashboardResourcesSection_LargeRequestPercentFits(t *testing.T) {
	d := reqData()
	d.totalCPUUsed = 4000
	d.nodeReqs = map[string]resourceRequests{"n1": {49360, 2048 * mi}} // 1234% of 4000m
	w := dashboardWidths{bar: 28, node: 10, sep: 20, label: 6, content: 45}
	lines := dashboardResourcesSection(nil, d, w, false)
	for _, l := range lines {
		assert.LessOrEqual(t, lipgloss.Width(l), w.content)
	}
	assert.Contains(t, stripANSI(strings.Join(lines, "\n")), "used 100% req 1234%")
}

func TestDashboardResourcesSection_OneResourceRequested(t *testing.T) {
	tests := []struct {
		name         string
		req          resourceRequests
		cpuSuf, mem  string
		cpuNo, memNo bool
	}{
		{"cpu only", resourceRequests{2680, 0}, "req 67%", "", false, true},
		{"mem only", resourceRequests{0, 2048 * mi}, "", "req 50%", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := reqData()
			d.nodeReqs = map[string]resourceRequests{"n1": tt.req}
			w := dashboardWidths{bar: 30, node: 10, sep: 20, label: 6, content: 90}
			var cpuLine, memLine string
			for _, l := range dashboardResourcesSection(nil, d, w, false) {
				l = stripANSI(l)
				if strings.Contains(l, "CPU") {
					cpuLine = l
				}
				if strings.Contains(l, "Mem") {
					memLine = l
				}
			}
			assert.Equal(t, tt.cpuNo, !strings.Contains(cpuLine, "req"))
			assert.Equal(t, tt.memNo, !strings.Contains(memLine, "req"))
			assert.Contains(t, cpuLine+memLine, tt.cpuSuf+tt.mem)
			assert.LessOrEqual(t, lipgloss.Width(cpuLine), w.content)
			assert.LessOrEqual(t, lipgloss.Width(memLine), w.content)
		})
	}
}
