package k8s

import (
	"context"
	"iter"
	"net"
	"slices"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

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
	populateHTTPRouteDetails(ti, obj, status, spec)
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

// gatewayParent returns "namespace|name|sectionName|port", or "" if ref is not
// a Gateway. An unset port is 0.
func gatewayParent(ref map[string]any, routeNs string) string {
	name, _ := ref["name"].(string)
	if name == "" || !refersToGateway(ref) {
		return ""
	}
	ns, _ := ref["namespace"].(string)
	if ns == "" {
		ns = routeNs
	}
	section, _ := ref["sectionName"].(string)
	return strings.Join([]string{ns, name, section, strconv.FormatInt(getInt(ref, "port"), 10)}, "|")
}

// rejectedParents needs a False from every controller that reports on a parent,
// because several can report on the same one.
func rejectedParents(status map[string]any, routeNs string) map[string]bool {
	rejected := map[string]bool{}
	entries, _ := status["parents"].([]any)
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		ref, _ := entry["parentRef"].(map[string]any)
		parent := gatewayParent(ref, routeNs)
		conditions, _ := entry["conditions"].([]any)
		refused := slices.ContainsFunc(conditions, func(c any) bool {
			cond, _ := c.(map[string]any)
			return cond["type"] == "Accepted" && cond["status"] == "False"
		})
		previous, seen := rejected[parent]
		rejected[parent] = refused && (!seen || previous)
	}
	return rejected
}

// httpRouteParents joins the Gateway parents with commas. It drops the rejected
// ones, unless that leaves none.
func httpRouteParents(spec, status map[string]any, routeNs string) string {
	refs, _ := spec["parentRefs"].([]any)
	rejected := rejectedParents(status, routeNs)
	var all, usable []string
	for _, r := range refs {
		ref, _ := r.(map[string]any)
		parent := gatewayParent(ref, routeNs)
		if parent == "" {
			continue
		}
		all = append(all, parent)
		if !rejected[parent] {
			usable = append(usable, parent)
		}
	}
	if len(usable) == 0 {
		usable = all
	}
	return strings.Join(usable, ",")
}

func populateHTTPRouteDetails(ti *model.Item, obj, status, spec map[string]any) {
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
	add(RouteParentColumn, httpRouteParents(spec, status, routeNs))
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

// routeParent has a nil gateway if the lookup failed.
type routeParent struct {
	gateway map[string]any
	section string
	port    int
}

// resolveHTTPRouteURL prefers HTTPS on any parent. Without a usable listener
// it falls back to https with the first concrete route hostname.
func resolveHTTPRouteURL(parents iter.Seq[routeParent], hosts, path string) string {
	var hostnames []string
	if hosts != "" {
		hostnames = strings.Split(hosts, ",")
	}
	httpURL := ""
	for p := range parents {
		spec, _ := p.gateway["spec"].(map[string]any)
		status, _ := p.gateway["status"].(map[string]any)
		addr := gatewayFirstAddress(status)
		l, ok := firstWebListener(parseGatewayListeners(spec), func(l gatewayListener) bool {
			return (p.section == "" || l.name == p.section) && (p.port == 0 || l.port == p.port) && routeTarget(l, hostnames, addr) != ""
		})
		if !ok {
			continue
		}
		url := buildGatewayURL(schemeOf(l), routeTarget(l, hostnames, addr), l.port, path)
		if l.protocol == "HTTPS" {
			return url
		}
		if httpURL == "" {
			httpURL = url
		}
	}
	if httpURL != "" {
		return httpURL
	}
	if i := slices.IndexFunc(hostnames, isConcreteHost); i >= 0 {
		return "https://" + hostnames[i] + path
	}
	return ""
}

var gatewayGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}

// getGateway returns nil if the Gateway cannot be read.
func getGateway(ctx context.Context, dyn dynamic.Interface, ns, name string) map[string]any {
	// Older clusters serve Gateways only as v1beta1.
	for _, version := range []string{gatewayGVR.Version, "v1beta1"} {
		gvr := gatewayGVR.GroupResource().WithVersion(version)
		if obj, err := dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
			return obj.Object
		}
	}
	return nil
}

// HTTPRouteURL looks up the parent Gateways and resolves the route URL.
// hosts and parents are the RouteHostColumn and RouteParentColumn values.
// If every lookup fails, it uses the fallback.
func (c *Client) HTTPRouteURL(ctx context.Context, kubeCtx, hosts, path, parents string) string {
	dyn, err := c.dynamicForContext(kubeCtx)
	if err != nil {
		return resolveHTTPRouteURL(slices.Values([]routeParent{}), hosts, path)
	}
	// A route often lists one Gateway several times, once per section.
	gateways := map[string]map[string]any{}
	// Lazy, so an HTTPS match skips the remaining lookups.
	lookups := func(yield func(routeParent) bool) {
		for parent := range strings.SplitSeq(parents, ",") {
			parts := strings.Split(parent, "|")
			if len(parts) != 4 {
				continue
			}
			key := parts[0] + "/" + parts[1]
			if _, seen := gateways[key]; !seen {
				gateways[key] = getGateway(ctx, dyn, parts[0], parts[1])
			}
			port, _ := strconv.Atoi(parts[3])
			if !yield(routeParent{gateway: gateways[key], section: parts[2], port: port}) {
				return
			}
		}
	}
	return resolveHTTPRouteURL(lookups, hosts, path)
}
