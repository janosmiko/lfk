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

// parseQty parses one quantity from a requests map. milli selects MilliValue.
// ok is false when the key is missing or unparsable.
func parseQty(m map[string]any, key string, milli bool) (int64, bool) {
	s, _ := m[key].(string)
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0, false
	}
	if milli {
		return q.MilliValue(), true
	}
	return q.Value(), true
}

func parseRequests(m map[string]any) resourceRequests {
	cpu, _ := parseQty(m, "cpu", true)
	mem, _ := parseQty(m, "memory", false)
	return resourceRequests{cpu, mem}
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
	return parseRequests(nestedMap(cm, "resources", "requests"))
}

// effectiveRequests follows kubectl: walk init containers in order with a
// running sidecar sum. A regular init peaks at its own request plus the
// sidecars started before it. The pod needs max(app + sidecars, init peak).
func effectiveRequests(spec map[string]any) resourceRequests {
	var app, sidecars, initPeak resourceRequests
	containers, _ := spec["containers"].([]any)
	for _, c := range containers {
		app = app.add(containerRequests(c))
	}
	inits, _ := spec["initContainers"].([]any)
	for _, c := range inits {
		cm, _ := c.(map[string]any)
		req := containerRequests(c)
		if cm["restartPolicy"] == "Always" {
			sidecars = sidecars.add(req)
			initPeak = initPeak.max(sidecars)
		} else {
			initPeak = initPeak.max(req.add(sidecars))
		}
	}
	return app.add(sidecars).max(initPeak)
}

// podRequests returns a pod's effective CPU and memory requests. Pod-level
// spec.resources.requests overrides the container-derived value per resource,
// and spec.overhead is added on top.
func podRequests(raw map[string]any) resourceRequests {
	spec := nestedMap(raw, "spec")
	if spec == nil {
		return resourceRequests{}
	}
	r := effectiveRequests(spec)
	podReq := nestedMap(spec, "resources", "requests")
	if v, ok := parseQty(podReq, "cpu", true); ok {
		r.cpu = v
	}
	if v, ok := parseQty(podReq, "memory", false); ok {
		r.mem = v
	}
	return r.add(parseRequests(nestedMap(spec, "overhead")))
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
