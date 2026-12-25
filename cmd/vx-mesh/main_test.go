package main

import (
	"testing"

	"github.com/AryanMashalkar/vx-karpenter/internal/mesh"
)

func TestTheRelayListensOnItsNodesAddressAlone(t *testing.T) {
	if got, err := nodeAddress("10.0.0.2", mesh.RelayPort); err != nil || got != "10.0.0.2:15002" {
		t.Fatal(got, err)
	}
	for _, none := range []string{"", "0.0.0.0", "::", "node"} {
		if got, err := nodeAddress(none, mesh.RelayPort); err == nil {
			t.Fatalf("%q: listens on %s", none, got)
		}
	}
}
