package k8s

import (
	"testing"

	"github.com/stretchr/testify/assert"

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
			map[string]string{RouteHostColumn: "app.example.com", RoutePathColumn: "/api", RouteParentColumn: "infra|gw|https"},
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
			map[string]string{RouteHostColumn: "app.example.com", RouteParentColumn: "apps|gw|"},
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
			assert.Equal(t, tc.want, ResolveHTTPRouteURL(tc.gw, tc.host, "/api", ""))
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
		{"section wins", gw, "x.example.com", "/p", "plain", "http://x.example.com/p"},
		{"wildcard host match", gw, "x.example.com", "", "", "https://x.example.com:8443"},
		{"host matching both prefers https", gw, "plain.example.com", "", "", "https://plain.example.com:8443"},
		{"no match falls to first web listener", gw, "other.org", "", "", "http://other.org"},
		{"no host uses listener host", gwObj([]any{listener("a", "HTTPS", "a.example.com", 443)}, ""), "", "/x", "", "https://a.example.com/x"},
		{"no host uses address", gwObj([]any{listener("a", "HTTP", "", 80)}, "9.9.9.9"), "", "", "", "http://9.9.9.9"},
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
			assert.Equal(t, tc.want, ResolveHTTPRouteURL(tc.gw, tc.host, tc.path, tc.section))
		})
	}
}
