package app

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/janosmiko/lfk/internal/ui"
)

// reqBarWidth shrinks the cluster bar so the widest " used 100% req 100%"
// suffix fits. ok is false when it cannot fit even at the 8-cell floor.
func reqBarWidth(w dashboardWidths) (int, bool) {
	const widest = " used 100% req 100%"
	bar := max(w.bar-(lipgloss.Width(widest)-lipgloss.Width(" 100%")), 8)
	// "  " + label + "  " + "[" + bar + "]" + suffix
	return bar, 4+w.label+2+bar+lipgloss.Width(widest) <= w.content
}

// reqFill returns the cells that show requests beyond usage, and the
// requested percentage. Only the cell count is clamped, so the percentage can
// exceed 100.
func reqFill(req, total int64, usedFilled, width int) (int, float64) {
	pct := float64(req) / float64(total) * 100
	reqFilled := min(int(min(pct, 100)/100*float64(width)), width)
	return max(reqFilled-usedFilled, 0), pct
}

// renderBarReq renders renderBar's bar with a second shade for requests that
// exceed usage. req <= 0 renders exactly like renderBar.
func renderBarReq(used, req, total int64, width int) string {
	if total <= 0 {
		return "[" + strings.Repeat("░", width) + "]  N/A"
	}
	filled, style, pct := barFill(used, total, width)
	reqOnly := 0
	if req > 0 {
		reqOnly, _ = reqFill(req, total, filled, width)
	}
	return "[" + style.Render(strings.Repeat("█", filled)) +
		ui.StatusOther.Render(strings.Repeat("▒", reqOnly)) +
		strings.Repeat("░", width-filled-reqOnly) + "] " + formatBarPct(pct)
}

// percentMetricBarReq is percentMetricBar with a request shade and an
// " used N% req M%" suffix. req <= 0 matches percentMetricBar.
func percentMetricBarReq(used, req, total int64, width int) metricBar {
	return percentMetricBarShade(used, req, total, width, true)
}

// percentMetricBarShade keeps the request shade but shows the short " NN%"
// suffix when longSuffix is false.
func percentMetricBarShade(used, req, total int64, width int, longSuffix bool) metricBar {
	b := metricBar{classic: renderBarReq(used, req, total, width), width: width, suffix: "  N/A"}
	if total <= 0 {
		return b
	}
	filled, style, pct := barFill(used, total, width)
	b.cells = []barCell{{n: filled, style: style}}
	b.suffix = " " + formatBarPct(pct)
	if req > 0 {
		reqOnly, reqPct := reqFill(req, total, filled, width)
		b.cells = append(b.cells, barCell{n: reqOnly, style: ui.StatusOther})
		if !longSuffix {
			return b
		}
		b.suffix = fmt.Sprintf(" used %.0f%% req %.0f%%", pct, reqPct)
		b.classic = strings.Replace(b.classic, "] "+formatBarPct(pct), "]"+b.suffix, 1)
	}
	return b
}
