package worker

import "testing"

// TestPeerHeightIsStale: four blocks above what we verified is a peer that has a block we have
// not fetched; twenty-two thousand is a peer that cannot answer for its own chain. The first
// must not be treated as broken, which is a bug that shipped.
func TestPeerHeightIsStale(t *testing.T) {
	cases := []struct {
		name    string
		served  uint32
		claimed int32
		stale   bool
	}{
		{name: "same height", served: 984069, claimed: 984069},
		{name: "four ahead", served: 984069, claimed: 984073},
		{name: "one ahead", served: 984069, claimed: 984070},
		{name: "tolerance edge", served: 984069, claimed: 984069 + peerHeightTolerance},
		{name: "past tolerance", served: 984069, claimed: 984069 + peerHeightTolerance + 1, stale: true},
		{name: "checkpoint against the tip", served: 961631, claimed: 984033, stale: true},
		{name: "peer said nothing", served: 984069, claimed: 0},
	}

	for _, item := range cases {
		if got := peerHeightIsStale(item.served, item.claimed); got != item.stale {
			t.Fatalf("%s: stale=%v, want %v", item.name, got, item.stale)
		}
	}
}
