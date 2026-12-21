package k8s

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/janosmiko/lfk/internal/model"
)

func listener(name, proto, host string, port int) map[string]any {
	l := map[string]any{"name": name, "protocol": proto, "port": int64(port)}
	if host != "" {
		l["hostname"] = host
	}
	return l
}

func gwObj(listeners []any, addr string) map[string]any {
	obj := map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"spec":       map[string]any{"listeners": listeners},
	}
	if addr != "" {
		obj["status"] = map[string]any{"addresses": []any{map[string]any{"value": addr}}}
	}
	return obj
}

func TestPopulateGateway_URL(t *testing.T) {
	tests := []struct {
		name      string
		listeners []any
		addr      string
		want      string
	}{
		{"https preferred over http", []any{listener("a", "HTTP", "a.example.com", 80), listener("b", "HTTPS", "b.example.com", 443)}, "", "https://b.example.com"},
		{"http with host", []any{listener("a", "HTTP", "a.example.com", 80)}, "", "http://a.example.com"},
		{"non default port", []any{listener("a", "HTTPS", "a.example.com", 8443)}, "", "https://a.example.com:8443"},
		{"wildcard skipped", []any{listener("a", "HTTPS", "*.example.com", 443)}, "", ""},
		{"wildcard falls to address https", []any{listener("a", "HTTPS", "*.example.com", 443)}, "1.2.3.4", "https://1.2.3.4"},
		{"no hostname uses address http port", []any{listener("a", "HTTP", "", 8080)}, "1.2.3.4", "http://1.2.3.4:8080"},
		{"tcp only has no url", []any{listener("a", "TCP", "", 9000)}, "1.2.3.4", ""},
		{"no listeners", nil, "1.2.3.4", ""},
		{"ipv6 address without port", []any{listener("a", "HTTPS", "", 443)}, "2001:db8::1", "https://[2001:db8::1]"},
		{"ipv6 address with port", []any{listener("a", "HTTP", "", 8080)}, "2001:db8::1", "http://[2001:db8::1]:8080"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ti := model.Item{}
			populateResourceDetails(&ti, gwObj(tc.listeners, tc.addr), "Gateway")
			got := columnsToMap(ti.Columns)["__ingress_url"]
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestPopulateGateway_IgnoresIstio(t *testing.T) {
	obj := gwObj([]any{listener("a", "HTTP", "a.example.com", 80)}, "")
	obj["apiVersion"] = "networking.istio.io/v1"
	ti := model.Item{}
	populateResourceDetails(&ti, obj, "Gateway")
	assert.Empty(t, columnsToMap(ti.Columns)["__ingress_url"])
}

func TestPopulateHTTPRoute_Columns(t *testing.T) {
	tests := []struct {
		name string
		spec map[string]any
		want map[string]string
	}{
		{
			"full",
			map[string]any{
				"hostnames":  []any{"*.wild.com", "app.example.com"},
				"parentRefs": []any{map[string]any{"name": "gw", "namespace": "infra", "sectionName": "https"}},
				"rules": []any{map[string]any{"matches": []any{
					map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/api"}},
				}}},
			},
			map[string]string{RouteHostColumn: "*.wild.com,app.example.com", RoutePathColumn: "/api", RouteParentColumn: "infra|gw|https|0"},
		},
		{
			"root path omitted, parent ns defaults to route ns",
			map[string]any{
				"hostnames":  []any{"app.example.com"},
				"parentRefs": []any{map[string]any{"name": "gw"}},
				"rules": []any{map[string]any{"matches": []any{
					map[string]any{"path": map[string]any{"value": "/"}},
				}}},
			},
			map[string]string{RouteHostColumn: "app.example.com", RouteParentColumn: "apps|gw||0"},
		},
		{
			"regex path omitted",
			map[string]any{
				"rules": []any{map[string]any{"matches": []any{
					map[string]any{"path": map[string]any{"type": "RegularExpression", "value": "/x.*"}},
				}}},
			},
			map[string]string{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obj := map[string]any{
				"apiVersion": "gateway.networking.k8s.io/v1",
				"metadata":   map[string]any{"namespace": "apps"},
				"spec":       tc.spec,
			}
			ti := model.Item{}
			populateResourceDetails(&ti, obj, "HTTPRoute")
			assert.Equal(t, tc.want, columnsToMap(ti.Columns))
		})
	}
}

func TestPopulateGatewayAPI_KeepsGenericColumns(t *testing.T) {
	tests := []struct {
		apiVersion string
		kind       string
		wantHidden bool
	}{
		{"gateway.networking.k8s.io/v1", "Gateway", true},
		{"gateway.networking.k8s.io/v1", "HTTPRoute", true},
		{"networking.istio.io/v1", "Gateway", false},
		{"example.com/v1", "HTTPRoute", false},
	}
	for _, tc := range tests {
		t.Run(tc.apiVersion+" "+tc.kind, func(t *testing.T) {
			obj := gwObj([]any{listener("a", "HTTPS", "a.example.com", 443)}, "")
			obj["apiVersion"] = tc.apiVersion
			obj["spec"].(map[string]any)["hostnames"] = []any{"a.example.com"}
			obj["status"] = map[string]any{"conditions": []any{map[string]any{
				"type": "Programmed", "status": "False", "reason": "Invalid", "message": "bad listener",
				"lastTransitionTime": "2026-01-02T00:00:00Z",
			}}}

			generic := model.Item{}
			populateGenericCRDResource(&generic, obj["status"].(map[string]any))
			ti := model.Item{}
			populateResourceDetails(&ti, obj, tc.kind)

			got := columnsToMap(ti.Columns)
			assert.Equal(t, "Invalid", got["Reason"])
			assert.Equal(t, "bad listener", got["Message"])
			assert.Subset(t, got, columnsToMap(generic.Columns))
			assert.Equal(t, generic.Status, ti.Status)
			assert.Equal(t, tc.wantHidden, len(ti.Columns) > len(generic.Columns))
		})
	}
}

func TestHTTPRouteParents(t *testing.T) {
	service := map[string]any{"kind": "Service", "group": "", "name": "svc"}
	tests := []struct {
		name string
		refs []any
		want string
	}{
		{"defaults", []any{map[string]any{"name": "gw"}}, "apps|gw||0"},
		{"explicit kind and group", []any{map[string]any{"kind": "Gateway", "group": "gateway.networking.k8s.io", "name": "gw"}}, "apps|gw||0"},
		{"section and port", []any{map[string]any{"name": "gw", "sectionName": "web", "port": int64(8443)}}, "apps|gw|web|8443"},
		{"every gateway, services skipped", []any{service, map[string]any{"name": "gw"}, map[string]any{"name": "gw2", "namespace": "infra"}}, "apps|gw||0,infra|gw2||0"},
		{"empty group means core", []any{map[string]any{"kind": "Gateway", "group": "", "name": "gw"}}, ""},
		{"other group", []any{map[string]any{"kind": "Gateway", "group": "networking.istio.io", "name": "gw"}}, ""},
		{"other kind in the default group", []any{map[string]any{"kind": "ListenerSet", "name": "ls"}}, ""},
		{"no gateway", []any{service}, ""},
		{"no refs", nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, httpRouteParents(map[string]any{"parentRefs": tc.refs}, nil, "apps"))
		})
	}
}

func TestHTTPRouteURL_FromPopulatedColumns(t *testing.T) {
	anyHost := listener("any", "HTTPS", "", 443)
	other := listener("other", "HTTPS", "other.org", 443)
	wild := listener("wild", "HTTPS", "*.example.com", 443)
	gwRef := map[string]any{"name": "gw"}
	tests := []struct {
		name      string
		listeners []any
		hostnames []any
		ref       map[string]any
		want      string
	}{
		{"wildcard skips an unrelated listener", []any{other, listener("a", "HTTP", "x.apps.example.com", 80)}, []any{"*.apps.example.com"}, gwRef, "http://x.apps.example.com/p"},
		{"wildcard with only an unrelated listener", []any{other}, []any{"*.apps.example.com"}, gwRef, ""},
		{"wildcard with a wildcard listener", []any{wild}, []any{"*.apps.example.com"}, gwRef, ""},
		{"wildcard with a host-less listener", []any{anyHost}, []any{"*.apps.example.com"}, gwRef, ""},
		{"wildcard then concrete on a host-less listener", []any{anyHost}, []any{"*.apps.example.com", "b.example.com"}, gwRef, "https://b.example.com/p"},
		{"second hostname matches the listener", []any{wild}, []any{"a.other.com", "b.example.com"}, gwRef, "https://b.example.com/p"},
		{"no hostname matches falls back to the first concrete", []any{other}, []any{"*.x.com", "a.x.com", "b.x.com"}, gwRef, "https://a.x.com/p"},
		{"service parent is not looked up", []any{listener("a", "HTTP", "", 80)}, []any{"a.x.com"}, map[string]any{"kind": "Service", "group": "", "name": "gw"}, "https://a.x.com/p"},
		{"port selects the listener", []any{anyHost, listener("alt", "HTTP", "", 8080)}, []any{"a.x.com"}, map[string]any{"name": "gw", "port": int64(8080)}, "http://a.x.com:8080/p"},
		{"no hostnames prefers https", []any{listener("a", "HTTP", "", 80), anyHost}, nil, gwRef, "https://9.9.9.9/p"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gw := gwObj(tc.listeners, "9.9.9.9")
			gw["kind"] = "Gateway"
			gw["metadata"] = map[string]any{"name": "gw", "namespace": "apps"}
			// The tracker guesses "gatewaies" as the plural, so create through the real GVR.
			dyn := newFakeDynClient()
			_, err := dyn.Resource(gatewayGVR).Namespace("apps").Create(t.Context(), &unstructured.Unstructured{Object: gw}, metav1.CreateOptions{})
			require.NoError(t, err)

			ti := model.Item{}
			populateResourceDetails(&ti, map[string]any{
				"apiVersion": "gateway.networking.k8s.io/v1",
				"metadata":   map[string]any{"namespace": "apps"},
				"spec": map[string]any{
					"hostnames":  tc.hostnames,
					"parentRefs": []any{tc.ref},
					"rules": []any{map[string]any{"matches": []any{
						map[string]any{"path": map[string]any{"value": "/p"}},
					}}},
				},
			}, "HTTPRoute")
			cols := columnsToMap(ti.Columns)

			got := newFakeClient(nil, dyn).HTTPRouteURL(t.Context(), "ctx", cols[RouteHostColumn], cols[RoutePathColumn], cols[RouteParentColumn])
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestHTTPRouteURL_MultipleParents(t *testing.T) {
	dyn := newFakeDynClient()
	for name, listeners := range map[string][]any{
		"both":  {listener("http", "HTTP", "", 80), listener("https", "HTTPS", "", 8443)},
		"other": {listener("https", "HTTPS", "other.org", 443)},
		"plain": {listener("http", "HTTP", "", 8080)},
		"alt":   {listener("http", "HTTP", "", 9090)},
	} {
		gw := gwObj(listeners, "")
		gw["kind"] = "Gateway"
		gw["metadata"] = map[string]any{"name": name, "namespace": "apps"}
		_, err := dyn.Resource(gatewayGVR).Namespace("apps").Create(t.Context(), &unstructured.Unstructured{Object: gw}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	tests := []struct {
		name    string
		parents string
		want    string
	}{
		{"https section listed second", "apps|both|http|0,apps|both|https|0", "https://a.x.com:8443/p"},
		{"https on the second gateway", "apps|plain||0,apps|both||0", "https://a.x.com:8443/p"},
		{"first gateway has no matching listener", "apps|other||0,apps|plain||0", "http://a.x.com:8080/p"},
		{"first gateway is missing", "apps|gone||0,apps|plain||0", "http://a.x.com:8080/p"},
		{"first of two http gateways", "apps|plain||0,apps|alt||0", "http://a.x.com:8080/p"},
		{"no gateway matches falls back to https", "apps|other||0,apps|gone||0", "https://a.x.com/p"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := newFakeClient(nil, dyn).HTTPRouteURL(t.Context(), "ctx", "a.x.com", "/p", tc.parents)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestPopulateHTTPRoute_SkipsRejectedParents(t *testing.T) {
	plain := map[string]any{"name": "plain"}
	secure := map[string]any{"name": "secure", "namespace": "infra"}
	parentStatus := func(ref map[string]any, accepted string) any {
		return map[string]any{"parentRef": ref, "conditions": []any{
			map[string]any{"type": "ResolvedRefs", "status": "True"},
			map[string]any{"type": "Accepted", "status": accepted},
		}}
	}
	tests := []struct {
		name   string
		refs   []any
		status []any
		want   string
	}{
		{"rejected parent is skipped", []any{plain, secure}, []any{parentStatus(plain, "True"), parentStatus(secure, "False")}, "apps|plain||0"},
		{"status spells out the route namespace", []any{plain, secure}, []any{parentStatus(map[string]any{"name": "plain", "namespace": "apps"}, "False")}, "infra|secure||0"},
		{"another section is rejected", []any{plain, secure}, []any{parentStatus(map[string]any{"name": "plain", "sectionName": "web"}, "False")}, "apps|plain||0,infra|secure||0"},
		{"accepted by one of two controllers", []any{plain, secure}, []any{parentStatus(plain, "False"), parentStatus(plain, "True")}, "apps|plain||0,infra|secure||0"},
		{"rejected by the second of two controllers", []any{plain, secure}, []any{parentStatus(plain, "True"), parentStatus(plain, "False")}, "apps|plain||0,infra|secure||0"},
		{"unknown is not a rejection", []any{plain, secure}, []any{parentStatus(plain, "Unknown")}, "apps|plain||0,infra|secure||0"},
		{"only parent is rejected", []any{plain}, []any{parentStatus(plain, "False")}, "apps|plain||0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ti := model.Item{}
			populateResourceDetails(&ti, map[string]any{
				"apiVersion": "gateway.networking.k8s.io/v1",
				"metadata":   map[string]any{"namespace": "apps"},
				"spec":       map[string]any{"parentRefs": tc.refs},
				"status":     map[string]any{"parents": tc.status},
			}, "HTTPRoute")
			assert.Equal(t, tc.want, columnsToMap(ti.Columns)[RouteParentColumn])
		})
	}
}

func TestHTTPRouteURL_StopsAtFirstHTTPS(t *testing.T) {
	gw := gwObj([]any{listener("web", "HTTPS", "", 8443)}, "")
	gw["kind"] = "Gateway"
	gw["metadata"] = map[string]any{"name": "gw", "namespace": "apps"}
	dyn := newFakeDynClient()
	_, err := dyn.Resource(gatewayGVR).Namespace("apps").Create(t.Context(), &unstructured.Unstructured{Object: gw}, metav1.CreateOptions{})
	require.NoError(t, err)
	dyn.ClearActions()

	got := newFakeClient(nil, dyn).HTTPRouteURL(t.Context(), "ctx", "a.x.com", "", "apps|gw||0,apps|other||0")
	assert.Equal(t, "https://a.x.com:8443", got)
	assert.Len(t, dyn.Actions(), 1)
}

func TestHTTPRouteURL_FetchesEachGatewayOnce(t *testing.T) {
	dyn := newFakeDynClient()
	for ns, l := range map[string]any{
		"apps":  listener("web", "HTTP", "", 80),
		"infra": listener("web", "HTTPS", "", 8443),
	} {
		gw := gwObj([]any{l}, "")
		gw["kind"] = "Gateway"
		gw["metadata"] = map[string]any{"name": "gw", "namespace": ns}
		_, err := dyn.Resource(gatewayGVR).Namespace(ns).Create(t.Context(), &unstructured.Unstructured{Object: gw}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	dyn.ClearActions()

	got := newFakeClient(nil, dyn).HTTPRouteURL(t.Context(), "ctx", "a.x.com", "", "apps|gw|web|0,apps|gw||80,infra|gw||0")
	assert.Equal(t, "https://a.x.com:8443", got, "same name in another namespace is a different Gateway")
	assert.Len(t, dyn.Actions(), 2)
}

func TestHTTPRouteURL_V1Beta1Gateway(t *testing.T) {
	gw := gwObj([]any{listener("alt", "HTTP", "", 8080)}, "")
	gw["apiVersion"] = "gateway.networking.k8s.io/v1beta1"
	gw["kind"] = "Gateway"
	gw["metadata"] = map[string]any{"name": "gw", "namespace": "apps"}
	dyn := newFakeDynClient()
	gvr := gatewayGVR.GroupResource().WithVersion("v1beta1")
	_, err := dyn.Resource(gvr).Namespace("apps").Create(t.Context(), &unstructured.Unstructured{Object: gw}, metav1.CreateOptions{})
	require.NoError(t, err)

	got := newFakeClient(nil, dyn).HTTPRouteURL(t.Context(), "ctx", "a.x.com", "/p", "apps|gw||0")
	assert.Equal(t, "http://a.x.com:8080/p", got)
}

func TestHostMatches(t *testing.T) {
	tests := []struct {
		pattern, host string
		want          bool
	}{
		{"", "example.com", true},
		{"example.com", "example.com", true},
		{"example.com", "a.example.com", false},
		{"*.example.com", "a.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", ".example.com", false},
		{"*.example.com", "notexample.com", false},
	}
	for _, tc := range tests {
		t.Run(tc.pattern+" "+tc.host, func(t *testing.T) {
			assert.Equal(t, tc.want, hostMatches(tc.pattern, tc.host))
		})
	}
}

func TestResolveHTTPRouteURL_HostlessListener(t *testing.T) {
	demo := gwObj([]any{
		listener("secure", "HTTPS", "demo.example.com", 443),
		listener("plain", "HTTP", "", 80),
	}, "")
	wild := gwObj([]any{
		listener("plain", "HTTP", "", 80),
		listener("secure", "HTTPS", "*.example.com", 443),
	}, "")
	tests := []struct {
		name string
		gw   map[string]any
		host string
		want string
	}{
		{"route only attaches to the host-less listener", demo, "app.example.com", "http://app.example.com/api"},
		{"route matches the HTTPS listener", demo, "demo.example.com", "https://demo.example.com/api"},
		{"wildcard HTTPS beats host-less HTTP", wild, "app.example.com", "https://app.example.com/api"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveHTTPRouteURL(slices.Values([]routeParent{{gateway: tc.gw}}), tc.host, "/api"))
		})
	}
}

func TestResolveHTTPRouteURL(t *testing.T) {
	gw := gwObj([]any{
		listener("plain", "HTTP", "plain.example.com", 80),
		listener("secure", "HTTPS", "*.example.com", 8443),
	}, "1.2.3.4")
	tests := []struct {
		name    string
		gw      map[string]any
		host    string
		path    string
		section string
		want    string
	}{
		{"section wins", gw, "plain.example.com", "/p", "plain", "http://plain.example.com/p"},
		{"section with another hostname falls back", gw, "x.example.com", "/p", "plain", "https://x.example.com/p"},
		{"wildcard host match", gw, "x.example.com", "", "", "https://x.example.com:8443"},
		{"host matching both prefers https", gw, "plain.example.com", "", "", "https://plain.example.com:8443"},
		{"no match falls back to https", gw, "other.org", "", "", "https://other.org"},
		{"no host uses listener host", gwObj([]any{listener("a", "HTTPS", "a.example.com", 443)}, ""), "", "/x", "", "https://a.example.com/x"},
		{"no host uses address", gwObj([]any{listener("a", "HTTP", "", 80)}, "9.9.9.9"), "", "", "", "http://9.9.9.9"},
		{"address skips a wildcard listener", gwObj([]any{listener("a", "HTTP", "", 80), listener("b", "HTTPS", "*.example.com", 443)}, "9.9.9.9"), "", "", "", "http://9.9.9.9"},
		{"address with only a wildcard listener", gwObj([]any{listener("b", "HTTPS", "*.example.com", 443)}, "9.9.9.9"), "", "", "", ""},
		{"no host no address", gwObj([]any{listener("a", "HTTP", "", 80)}, ""), "", "", "", ""},
		{"section naming a tcp listener falls back", gwObj([]any{listener("t", "TCP", "", 9), listener("w", "HTTP", "", 80)}, ""), "app.example.com", "/p", "t", "https://app.example.com/p"},
		{"unmatched section falls back", gw, "app.example.com", "", "nope", "https://app.example.com"},
		{"ipv6 address target", gwObj([]any{listener("a", "HTTP", "", 80)}, "2001:db8::1"), "", "/x", "", "http://[2001:db8::1]/x"},
		{"gateway missing falls back to https", nil, "app.example.com", "/p", "", "https://app.example.com/p"},
		{"gateway missing and no host", nil, "", "", "", ""},
		{"only tcp listeners falls back", gwObj([]any{listener("a", "TCP", "", 9)}, ""), "app.example.com", "", "", "https://app.example.com"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveHTTPRouteURL(slices.Values([]routeParent{{gateway: tc.gw, section: tc.section}}), tc.host, tc.path))
		})
	}
}

func TestResolveHTTPRouteURL_SectionAndPort(t *testing.T) {
	gw := gwObj([]any{
		listener("plain", "HTTP", "", 80),
		listener("alt", "HTTP", "", 8080),
		listener("alt-tls", "HTTPS", "", 8443),
	}, "")
	tests := []struct {
		name    string
		section string
		port    int
		want    string
	}{
		{"port beats the https preference", "", 80, "http://a.x.com"},
		{"section and port agree", "alt", 8080, "http://a.x.com:8080"},
		{"section and port disagree", "alt", 80, "https://a.x.com"},
		{"unknown port", "", 9999, "https://a.x.com"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveHTTPRouteURL(slices.Values([]routeParent{{gw, tc.section, tc.port}}), "a.x.com", ""))
		})
	}
}
