package app

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/janosmiko/lfk/internal/model"
)

func ctr(cpu, mem string) map[string]any {
	req := map[string]any{}
	if cpu != "" {
		req["cpu"] = cpu
	}
	if mem != "" {
		req["memory"] = mem
	}
	return map[string]any{"resources": map[string]any{"requests": req}}
}

func sidecar(cpu, mem string) map[string]any {
	c := ctr(cpu, mem)
	c["restartPolicy"] = "Always"
	return c
}

func podSpec(containers, inits []any, podReq map[string]any) map[string]any {
	spec := map[string]any{"containers": containers}
	if inits != nil {
		spec["initContainers"] = inits
	}
	if podReq != nil {
		spec["resources"] = map[string]any{"requests": podReq}
	}
	return map[string]any{"spec": spec}
}

func withOverhead(pod, overhead map[string]any) map[string]any {
	pod["spec"].(map[string]any)["overhead"] = overhead
	return pod
}

const mi = int64(1024 * 1024)

func TestPodRequests(t *testing.T) {
	tests := []struct {
		name string
		raw  map[string]any
		want resourceRequests
	}{
		{
			"app sum only", podSpec([]any{ctr("100m", "128Mi"), ctr("200m", "128Mi")}, nil, nil),
			resourceRequests{300, 256 * mi},
		},
		{
			"init larger wins", podSpec([]any{ctr("100m", "128Mi")}, []any{ctr("500m", "512Mi")}, nil),
			resourceRequests{500, 512 * mi},
		},
		{
			"init smaller", podSpec([]any{ctr("100m", "128Mi")}, []any{ctr("50m", "64Mi")}, nil),
			resourceRequests{100, 128 * mi},
		},
		{
			"sidecar added", podSpec([]any{ctr("100m", "128Mi")}, []any{sidecar("50m", "64Mi")}, nil),
			resourceRequests{150, 192 * mi},
		},
		{
			"sidecar plus larger regular init", podSpec([]any{ctr("100m", "128Mi")},
				[]any{sidecar("50m", "64Mi"), ctr("500m", "512Mi")}, nil),
			resourceRequests{550, 576 * mi},
		},
		{
			"sidecar after large init", podSpec([]any{ctr("100m", "")},
				[]any{ctr("1000m", ""), sidecar("500m", "")}, nil),
			resourceRequests{1000, 0},
		},
		{
			"sidecar before large init", podSpec([]any{ctr("100m", "")},
				[]any{sidecar("500m", ""), ctr("1000m", "")}, nil),
			resourceRequests{1500, 0},
		},
		{
			"overhead added", withOverhead(podSpec([]any{ctr("100m", "128Mi")}, nil, nil),
				map[string]any{"cpu": "50m", "memory": "64Mi"}),
			resourceRequests{150, 192 * mi},
		},
		{
			"pod-level override", podSpec([]any{ctr("100m", "128Mi")}, nil,
				map[string]any{"cpu": "2", "memory": "1Gi"}),
			resourceRequests{2000, 1024 * mi},
		},
		{"no requests", podSpec([]any{map[string]any{}}, nil, nil), resourceRequests{}},
		{
			"quantity forms", podSpec([]any{ctr("1.5", "1G"), ctr("500m", "")}, nil, nil),
			resourceRequests{2000, 1000000000},
		},
		{
			"garbage skipped", podSpec([]any{ctr("abc", "128Mi"), ctr("100m", "zzz")}, nil, nil),
			resourceRequests{100, 128 * mi},
		},
		{"nil map", nil, resourceRequests{}},
		{"wrong types", map[string]any{"spec": map[string]any{"containers": "x"}}, resourceRequests{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, podRequests(tt.raw))
		})
	}
}

func podItem(node, phase string, containers ...any) model.Item {
	raw := podSpec(containers, nil, nil)
	raw["spec"].(map[string]any)["nodeName"] = node
	raw["status"] = map[string]any{"phase": phase}
	return model.Item{Raw: raw, Status: "Running"}
}

func TestSumNodeRequests(t *testing.T) {
	tests := []struct {
		name string
		pods []model.Item
		want map[string]resourceRequests
	}{
		{"empty list non-nil", nil, map[string]resourceRequests{}},
		{"succeeded and failed skipped", []model.Item{
			podItem("n1", "Succeeded", ctr("100m", "")), podItem("n1", "Failed", ctr("100m", "")),
		}, map[string]resourceRequests{}},
		{
			"pending with node counted",
			[]model.Item{podItem("n1", "Pending", ctr("100m", "64Mi"))},
			map[string]resourceRequests{"n1": {100, 64 * mi}},
		},
		{
			"no nodeName skipped",
			[]model.Item{podItem("", "Pending", ctr("100m", ""))},
			map[string]resourceRequests{},
		},
		{"two pods summed", []model.Item{
			podItem("n1", "Running", ctr("100m", "64Mi")), podItem("n1", "Running", ctr("200m", "64Mi")),
			podItem("n2", "Running", ctr("1", "")),
		}, map[string]resourceRequests{"n1": {300, 128 * mi}, "n2": {1000, 0}}},
		{"nil raw skipped", []model.Item{{}}, map[string]resourceRequests{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sumNodeRequests(tt.pods)
			assert.NotNil(t, got)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestClusterRequests(t *testing.T) {
	_, ok := clusterRequests(dashboardData{})
	assert.False(t, ok, "nil nodeReqs means unavailable")

	d := dashboardData{
		nodes:    []nodeInfo{{name: "n1"}, {name: "n2"}},
		nodeReqs: map[string]resourceRequests{"n1": {100, 10}, "n2": {200, 20}, "gone": {999, 999}},
	}
	got, ok := clusterRequests(d)
	assert.True(t, ok)
	assert.Equal(t, resourceRequests{300, 30}, got)
}
