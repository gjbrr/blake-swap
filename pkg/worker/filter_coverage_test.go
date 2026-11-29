package worker

import (
	"strings"
	"testing"
)

// TestCheckFilterCoverageAcceptsNormalLag is the case that shipped wrong: a node four blocks
// behind builds its index after its headers, so refusing that refuses a healthy gateway.
func TestCheckFilterCoverageAcceptsNormalLag(t *testing.T) {
	for _, lag := range []uint32{0, 1, 4, 144} {
		if err := checkFilterCoverage("btc", 978059, 978059-lag); err != nil {
			t.Fatalf("lag %d refused: %v", lag, err)
		}
	}
}

// TestCheckFilterCoverageRefusesAStaleIndex is the case that hung: twenty-one thousand
// blocks of missing filters is a back end that cannot serve this chain, and saying so is the
// only useful outcome.
func TestCheckFilterCoverageRefusesAStaleIndex(t *testing.T) {
	err := checkFilterCoverage("blake", 984037, 962920)

	if err == nil {
		t.Fatal("a 21117-block gap was accepted")
	}

	if !strings.Contains(err.Error(), "21117 behind") {
		t.Fatalf("the refusal does not name the shortfall: %q", err)
	}
}

// TestCheckFilterCoverageAllowsAnUnindexedPeer: a peer with no filter header at all is not
// a lag, it is a peer that has not been asked yet, and the scan decides whether it can serve.
func TestCheckFilterCoverageAllowsAnUnindexedPeer(t *testing.T) {
	if err := checkFilterCoverage("btc", 978059, 0); err != nil {
		t.Fatalf("filters=0 refused: %v", err)
	}
}

// TestScanStartClampsToTheFiltersThatExist: a scan that begins above the available filters
// waits for a block that has no filter, which is the hang the clamp removes.
func TestScanStartClampsToTheFiltersThatExist(t *testing.T) {
	if got := scanStart(984037, 962920); got != 962920 {
		t.Fatalf("scanStart = %d, want the filter tip 962920", got)
	}

	if got := scanStart(978059, 978055); got != 978055 {
		t.Fatalf("scanStart = %d, want the filter tip 978055", got)
	}

	if got := scanStart(978059, 0); got != 978059 {
		t.Fatalf("scanStart = %d, want the header tip when no filter is known", got)
	}
}
