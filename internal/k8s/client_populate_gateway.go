package k8s

import (
	"context"
	"net"
	"slices"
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

func httpRouteHosts(spec map[string]any) string {
	list, _ := spec["hostnames"].([]any)
	hosts := make([]string, 0, len(list))
	for _, h := range list {
		if s, _ := h.(string); s != "" {
			hosts = append(hosts, s)
		}
	}
	return strings.Join(hosts, ",")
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

// refersToGateway treats only an omitted group as the default, because an
// explicit "" means the core group.
func refersToGateway(ref map[string]any) bool {
	kind, hasKind := ref["kind"].(string)
	group, hasGroup := ref["group"].(string)
	return (!hasKind || kind == "Gateway") && (!hasGroup || group == gatewayGVR.Group)
}

// httpRouteParent returns "namespace|name|sectionName|port" for the first
// parentRef that is a Gateway. An unset port is 0.
func httpRouteParent(spec map[string]any, routeNs string) string {
	refs, _ := spec["parentRefs"].([]any)
	for _, r := range refs {
		ref, _ := r.(map[string]any)
		name, _ := ref["name"].(string)
		if name == "" || !refersToGateway(ref) {
			continue
		}
		ns, _ := ref["namespace"].(string)
		if ns == "" {
			ns = routeNs
		}
		section, _ := ref["sectionName"].(string)
		return strings.Join([]string{ns, name, section, strconv.FormatInt(getInt(ref, "port"), 10)}, "|")
	}
	return ""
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
	add(RouteHostColumn, httpRouteHosts(spec))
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

// routeTarget returns the concrete host that l serves for the route, or "".
// addr stands in only for a route without hostnames.
func routeTarget(l gatewayListener, hosts []string, addr string) string {
	if len(hosts) == 0 {
		if isConcreteHost(l.hostname) {
			return l.hostname
		}
		if hostMatches(l.hostname, addr) {
			return addr
		}
		return ""
	}
	for _, h := range hosts {
		if isConcreteHost(h) && hostMatches(l.hostname, h) {
			return h
		}
		if !isConcreteHost(h) && isConcreteHost(l.hostname) && hostMatches(h, l.hostname) {
			return l.hostname
		}
	}
	return ""
}

// ResolveHTTPRouteURL builds the URL for an HTTPRoute from its parent Gateway
// object. hosts is the RouteHostColumn value. Without a usable listener it
// falls back to https with the first concrete route hostname.
func ResolveHTTPRouteURL(gateway map[string]any, hosts, path, section string, port int) string {
	var hostnames []string
	if hosts != "" {
		hostnames = strings.Split(hosts, ",")
	}
	spec, _ := gateway["spec"].(map[string]any)
	status, _ := gateway["status"].(map[string]any)
	addr := gatewayFirstAddress(status)
	l, ok := firstWebListener(parseGatewayListeners(spec), func(l gatewayListener) bool {
		return (section == "" || l.name == section) && (port == 0 || l.port == port) && routeTarget(l, hostnames, addr) != ""
	})
	if ok {
		return buildGatewayURL(schemeOf(l), routeTarget(l, hostnames, addr), l.port, path)
	}
	if i := slices.IndexFunc(hostnames, isConcreteHost); i >= 0 {
		return "https://" + hostnames[i] + path
	}
	return ""
}

var gatewayGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}

// HTTPRouteURL looks up the parent Gateway and resolves the route URL.
// hosts and parent are the RouteHostColumn and RouteParentColumn values.
// A failed lookup uses the fallback.
func (c *Client) HTTPRouteURL(ctx context.Context, kubeCtx, hosts, path, parent string) string {
	parts := strings.Split(parent, "|")
	if len(parts) != 4 {
		return ResolveHTTPRouteURL(nil, hosts, path, "", 0)
	}
	port, _ := strconv.Atoi(parts[3])
	var gw map[string]any
	if dyn, err := c.dynamicForContext(kubeCtx); err == nil {
		// Older clusters serve Gateways only as v1beta1.
		for _, version := range []string{gatewayGVR.Version, "v1beta1"} {
			gvr := gatewayGVR.GroupResource().WithVersion(version)
			if obj, err := dyn.Resource(gvr).Namespace(parts[0]).Get(ctx, parts[1], metav1.GetOptions{}); err == nil {
				gw = obj.Object
				break
			}
		}
	}
	return ResolveHTTPRouteURL(gw, hosts, path, parts[2], port)
}
