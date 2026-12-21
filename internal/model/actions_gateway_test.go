package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestActionsForGatewayAPI_OpenInBrowserFirst(t *testing.T) {
	items := ActionsForGatewayAPI()
	assert.Equal(t, "Open in Browser", items[0].Label)
	assert.Equal(t, "o", items[0].Key)
	assert.Len(t, items, len(ActionsForKind("UnknownKind"))+1)

	seen := map[string]bool{}
	for _, it := range items {
		assert.False(t, seen[it.Key], "duplicate key %q", it.Key)
		seen[it.Key] = true
	}
}

func TestIsBrowsableGatewayAPI(t *testing.T) {
	tests := []struct {
		name string
		rt   ResourceTypeEntry
		want bool
	}{
		{"gateway", ResourceTypeEntry{Kind: "Gateway", APIGroup: "gateway.networking.k8s.io"}, true},
		{"httproute", ResourceTypeEntry{Kind: "HTTPRoute", APIGroup: "gateway.networking.k8s.io"}, true},
		{"istio gateway", ResourceTypeEntry{Kind: "Gateway", APIGroup: "networking.istio.io"}, false},
		{"grpcroute", ResourceTypeEntry{Kind: "GRPCRoute", APIGroup: "gateway.networking.k8s.io"}, false},
		{"tlsroute", ResourceTypeEntry{Kind: "TLSRoute", APIGroup: "gateway.networking.k8s.io"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsBrowsableGatewayAPI(tc.rt))
		})
	}
}

func TestActionsForKind_GatewayKindsHaveNoBrowserAction(t *testing.T) {
	for _, kind := range []string{"Gateway", "HTTPRoute", "GRPCRoute", "TLSRoute", "TCPRoute", "UDPRoute"} {
		for _, it := range ActionsForKind(kind) {
			assert.NotEqual(t, "Open in Browser", it.Label, kind)
		}
	}
}
