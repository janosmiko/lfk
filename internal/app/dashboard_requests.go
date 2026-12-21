package app

import (
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/janosmiko/lfk/internal/model"
)

// resourceRequests holds summed pod requests: CPU in millicores, memory in bytes.
type resourceRequests struct {
	cpu, mem int64
}

func (r resourceRequests) add(o resourceRequests) resourceRequests {
	return resourceRequests{r.cpu + o.cpu, r.mem + o.mem}
}

func (r resourceRequests) max(o resourceRequests) resourceRequests {
	return resourceRequests{max(r.cpu, o.cpu), max(r.mem, o.mem)}
}

// parseRequests reads cpu and memory from a requests map and skips unparsable values.
func parseRequests(m map[string]any) (r resourceRequests, hasCPU, hasMem bool) {
	if s, ok := m["cpu"].(string); ok {
		if q, err := resource.ParseQuantity(s); err == nil {
			r.cpu, hasCPU = q.MilliValue(), true
		}
	}
	if s, ok := m["memory"].(string); ok {
		if q, err := resource.ParseQuantity(s); err == nil {
			r.mem, hasMem = q.Value(), true
		}
	}
	return r, hasCPU, hasMem
}

func nestedMap(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		next, _ := m[k].(map[string]any)
		if next == nil {
			return nil
		}
		m = next
	}
	return m
}

func containerRequests(c any) resourceRequests {
	cm, _ := c.(map[string]any)
	r, _, _ := parseRequests(nestedMap(cm, "resources", "requests"))
	return r
}

// effectiveRequests applies the kubectl rule: max(app sum, largest regular
// init) plus the sum of sidecar init containers.
func effectiveRequests(spec map[string]any) resourceRequests {
	var app, regularInit, sidecars resourceRequests
	containers, _ := spec["containers"].([]any)
	for _, c := range containers {
		app = app.add(containerRequests(c))
	}
	inits, _ := spec["initContainers"].([]any)
	for _, c := range inits {
		cm, _ := c.(map[string]any)
		if cm["restartPolicy"] == "Always" {
			sidecars = sidecars.add(containerRequests(c))
		} else {
			regularInit = regularInit.max(containerRequests(c))
		}
	}
	return app.max(regularInit).add(sidecars)
}

// podRequests returns a pod's effective CPU and memory requests. Pod-level
// spec.resources.requests overrides the container-derived value per resource.
func podRequests(raw map[string]any) resourceRequests {
	spec := nestedMap(raw, "spec")
	if spec == nil {
		return resourceRequests{}
	}
	r := effectiveRequests(spec)
	if pod, hasCPU, hasMem := parseRequests(nestedMap(spec, "resources", "requests")); hasCPU || hasMem {
		if hasCPU {
			r.cpu = pod.cpu
		}
		if hasMem {
			r.mem = pod.mem
		}
	}
	return r
}

// sumNodeRequests sums requests of scheduled, non-terminated pods per node.
func sumNodeRequests(pods []model.Item) map[string]resourceRequests {
	out := map[string]resourceRequests{}
	for _, p := range pods {
		node, _ := nestedMap(p.Raw, "spec")["nodeName"].(string)
		phase, _ := nestedMap(p.Raw, "status")["phase"].(string)
		if node == "" || phase == "Succeeded" || phase == "Failed" {
			continue
		}
		out[node] = out[node].add(podRequests(p.Raw))
	}
	return out
}

// clusterRequests sums requests over the nodes shown in the dashboard.
// ok is false when pod data has not arrived.
func clusterRequests(d dashboardData) (resourceRequests, bool) {
	if d.nodeReqs == nil {
		return resourceRequests{}, false
	}
	var total resourceRequests
	for _, n := range d.nodes {
		total = total.add(d.nodeReqs[n.name])
	}
	return total, true
}
