package app

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/janosmiko/lfk/internal/ui"
)

func TestRenderBarReq_Cells(t *testing.T) {
	tests := []struct {
		name             string
		used, req, total int64
		block, shade     int
		track            int
	}{
		{"req above used", 25, 60, 100, 2, 4, 4},
		{"req below used", 50, 20, 100, 5, 0, 5},
		{"req over 100 clamped", 10, 500, 100, 1, 9, 0},
		{"no req", 50, 0, 100, 5, 0, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripANSI(renderBarReq(tt.used, tt.req, tt.total, 10))
			assert.Equal(t, tt.block, strings.Count(got, "█"))
			assert.Equal(t, tt.shade, strings.Count(got, "▒"))
			assert.Equal(t, tt.track, strings.Count(got, "░"))
		})
	}
}

func TestRenderBarReq_TotalZero(t *testing.T) {
	got := stripANSI(renderBarReq(5, 5, 0, 10))
	assert.Equal(t, "["+strings.Repeat("░", 10)+"]  N/A", got)
}

func TestRenderBar_WrapperUnchanged(t *testing.T) {
	assert.Equal(t, renderBarReq(30, 0, 100, 12), renderBar(30, 100, 12))
}

func TestRenderBarReq_NoColor(t *testing.T) {
	prev := ui.ConfigNoColor
	ui.ConfigNoColor = true
	defer func() { ui.ConfigNoColor = prev }()
	got := renderBarReq(25, 60, 100, 10)
	assert.Equal(t, 4, strings.Count(got, "▒"))
}

func TestPercentMetricBarReq_Suffix(t *testing.T) {
	b := percentMetricBarReq(26, 67, 100, 20)
	assert.Equal(t, " used 26% req 67%", b.suffix)
	assert.Len(t, b.cells, 2)

	plain := percentMetricBarReq(26, 0, 100, 20)
	assert.Equal(t, percentMetricBar(26, 100, 20).suffix, plain.suffix)
}

func TestPercentMetricBarReq_SuffixShowsUncappedRequest(t *testing.T) {
	b := percentMetricBarReq(10, 134, 100, 20)
	assert.Equal(t, " used 10% req 134%", b.suffix)
}
