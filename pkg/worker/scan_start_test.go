package worker

import "testing"

// TestScanStartClampsToTheFiltersThatExist: a scan that begins above the available filters
// waits for a block that has no filter.
func TestScanStartClampsToTheFiltersThatExist(t *testing.T) {
	if got := scanStart(984069, 964295); got != 964295 {
		t.Fatalf("scanStart = %d, want the filter tip 964295", got)
	}

	if got := scanStart(978085, 978084); got != 978084 {
		t.Fatalf("scanStart = %d, want the filter tip 978084", got)
	}

	if got := scanStart(978085, 0); got != 978085 {
		t.Fatalf("scanStart = %d, want the header tip when no filter is known", got)
	}
}
