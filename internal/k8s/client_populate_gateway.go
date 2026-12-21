package k8s

import (
	"context"
	"net"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/janosmiko/lfk/internal/model"
)

// Hidden columns that carry what an HTTPRoute needs to build its URL on demand.
const (
	RouteHostColumn   = "__route_host"
	RoutePathColumn   = "__route_path"
	RouteParentColumn = "__route_parent"
)

type gatewayListener struct {
	hostname string
	protocol string
	port     int
	name     string
}

func (l gatewayListener) isWeb() bool { return l.protocol == "HTTP" || l.protocol == "HTTPS" }

func isConcreteHost(h string) bool { return h != "" && !strings.HasPrefix(h, "*") }

func parseGatewayListeners(spec map[string]any) []gatewayListener {
	raw, _ := spec["listeners"].([]any)
	out := make([]gatewayListener, 0, len(raw))
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		l := gatewayListener{port: int(getInt(m, "port"))}
		l.hostname, _ = m["hostname"].(string)
		l.protocol, _ = m["protocol"].(string)
		l.name, _ = m["name"].(string)
		out = append(out, l)
	}
	return out
}

func gatewayFirstAddress(status map[string]any) string {
	addrs, _ := status["addresses"].([]any)
	if len(addrs) == 0 {
		return ""
	}
	first, _ := addrs[0].(map[string]any)
	v, _ := first["value"].(string)
	return v
}

// buildGatewayURL omits the scheme's default port and brackets bare IPv6 hosts.
func buildGatewayURL(scheme, host string, port int, path string) string {
	defaultPort := map[string]int{"https": 443, "http": 80}[scheme]
	switch {
	case port > 0 && port != defaultPort:
		host = net.JoinHostPort(host, strconv.Itoa(port))
	case strings.Contains(host, ":"):
		host = "[" + host + "]"
	}
	return scheme + "://" + host + path
}

func schemeOf(l gatewayListener) string {
	if l.protocol == "HTTPS" {
		return "https"
	}
	return "http"
}

// firstWebListener prefers HTTPS listeners over HTTP ones.
func firstWebListener(listeners []gatewayListener, ok func(gatewayListener) bool) (gatewayListener, bool) {
	for _, proto := range []string{"HTTPS", "HTTP"} {
		for _, l := range listeners {
			if l.protocol == proto && ok(l) {
				return l, true
			}
		}
	}
	return gatewayListener{}, false
}

// gatewayURL picks the URL a browser should open for a Gateway, or "".
func gatewayURL(spec, status map[string]any) string {
	listeners := parseGatewayListeners(spec)
	if l, ok := firstWebListener(listeners, func(l gatewayListener) bool { return isConcreteHost(l.hostname) }); ok {
		return buildGatewayURL(schemeOf(l), l.hostname, l.port, "")
	}
	addr := gatewayFirstAddress(status)
	if addr == "" {
		return ""
	}
	if l, ok := firstWebListener(listeners, func(gatewayListener) bool { return true }); ok {
		return buildGatewayURL(schemeOf(l), addr, l.port, "")
	}
	return ""
}

// populateGatewayAPIDetails skips look-alike kinds such as Istio's Gateway.
func populateGatewayAPIDetails(ti *model.Item, obj map[string]any, kind string, status, spec map[string]any) {
	if apiVersion, _ := obj["apiVersion"].(string); !strings.HasPrefix(apiVersion, "gateway.networking.k8s.io/") {
		return
	}
	if kind == "Gateway" {
		populateGatewayDetails(ti, status, spec)
		return
	}
	populateHTTPRouteDetails(ti, obj, spec)
}

func populateGatewayDetails(ti *model.Item, status, spec map[string]any) {
	if url := gatewayURL(spec, status); url != "" {
		ti.Columns = append(ti.Columns, model.KeyValue{Key: "__ingress_url", Value: url})
	}
}

func httpRouteFirstHost(spec map[string]any) string {
	list, _ := spec["hostnames"].([]any)
	for _, h := range list {
		if s, ok := h.(string); ok && isConcreteHost(s) {
			return s
		}
	}
	return ""
}

func httpRouteFirstPath(spec map[string]any) string {
	rules, _ := spec["rules"].([]any)
	if len(rules) == 0 {
		return ""
	}
	rule, _ := rules[0].(map[string]any)
	matches, _ := rule["matches"].([]any)
	if len(matches) == 0 {
		return ""
	}
	match, _ := matches[0].(map[string]any)
	p, _ := match["path"].(map[string]any)
	typ, _ := p["type"].(string)
	val, _ := p["value"].(string)
	if (typ != "" && typ != "PathPrefix" && typ != "Exact") || val == "/" {
		return ""
	}
	return val
}

// httpRouteParent returns "namespace|name|sectionName" for the first parentRef.
func httpRouteParent(spec map[string]any, routeNs string) string {
	refs, _ := spec["parentRefs"].([]any)
	if len(refs) == 0 {
		return ""
	}
	ref, _ := refs[0].(map[string]any)
	name, _ := ref["name"].(string)
	if name == "" {
		return ""
	}
	ns, _ := ref["namespace"].(string)
	if ns == "" {
		ns = routeNs
	}
	section, _ := ref["sectionName"].(string)
	return ns + "|" + name + "|" + section
}

func populateHTTPRouteDetails(ti *model.Item, obj, spec map[string]any) {
	if spec == nil {
		return
	}
	meta, _ := obj["metadata"].(map[string]any)
	routeNs, _ := meta["namespace"].(string)
	add := func(key, val string) {
		if val != "" {
			ti.Columns = append(ti.Columns, model.KeyValue{Key: key, Value: val})
		}
	}
	add(RouteHostColumn, httpRouteFirstHost(spec))
	add(RoutePathColumn, httpRouteFirstPath(spec))
	add(RouteParentColumn, httpRouteParent(spec, routeNs))
}

func hostMatches(pattern, host string) bool {
	if pattern == "" {
		return true
	}
	if strings.HasPrefix(pattern, "*.") {
		return strings.HasSuffix(host, pattern[1:]) && len(host) > len(pattern)-1
	}
	return pattern == host
}

// pickRouteListener returns false when the route's sectionName names a
// listener that is missing or not HTTP/HTTPS, so the caller falls back.
func pickRouteListener(listeners []gatewayListener, section, host string) (gatewayListener, bool) {
	if section != "" {
		for _, l := range listeners {
			if l.name == section && l.isWeb() {
				return l, true
			}
		}
		return gatewayListener{}, false
	}
	if host != "" {
		if l, ok := firstWebListener(listeners, func(l gatewayListener) bool { return hostMatches(l.hostname, host) }); ok {
			return l, true
		}
	}
	for _, l := range listeners {
		if l.isWeb() {
			return l, true
		}
	}
	return gatewayListener{}, false
}

// ResolveHTTPRouteURL builds the URL for an HTTPRoute from its parent Gateway
// object. Without a usable listener it falls back to https with the route hostname.
func ResolveHTTPRouteURL(gateway map[string]any, host, path, section string) string {
	fallback := ""
	if host != "" {
		fallback = "https://" + host + path
	}
	if gateway == nil {
		return fallback
	}
	spec, _ := gateway["spec"].(map[string]any)
	status, _ := gateway["status"].(map[string]any)
	l, ok := pickRouteListener(parseGatewayListeners(spec), section, host)
	if !ok {
		return fallback
	}
	target := host
	if target == "" && isConcreteHost(l.hostname) {
		target = l.hostname
	}
	if target == "" {
		target = gatewayFirstAddress(status)
	}
	if target == "" {
		return ""
	}
	return buildGatewayURL(schemeOf(l), target, l.port, path)
}

var gatewayGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}

// HTTPRouteURL looks up the parent Gateway and resolves the route URL.
// parent is the RouteParentColumn value. A failed lookup uses the fallback.
func (c *Client) HTTPRouteURL(ctx context.Context, kubeCtx, host, path, parent string) string {
	parts := strings.SplitN(parent, "|", 3)
	if len(parts) != 3 {
		return ResolveHTTPRouteURL(nil, host, path, "")
	}
	var gw map[string]any
	if dyn, err := c.dynamicForContext(kubeCtx); err == nil {
		if obj, err := dyn.Resource(gatewayGVR).Namespace(parts[0]).Get(ctx, parts[1], metav1.GetOptions{}); err == nil {
			gw = obj.Object
		}
	}
	return ResolveHTTPRouteURL(gw, host, path, parts[2])
}
