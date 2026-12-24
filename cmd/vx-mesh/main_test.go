package main

import "testing"

func TestTheRelayListensOnItsNodesAddressAlone(t *testing.T) {
	if got, err := relayAddress("10.0.0.2"); err != nil || got != "10.0.0.2:15002" {
		t.Fatal(got, err)
	}
	for _, none := range []string{"", "0.0.0.0", "::", "node"} {
		if got, err := relayAddress(none); err == nil {
			t.Fatalf("%q: listens on %s", none, got)
		}
	}
}
