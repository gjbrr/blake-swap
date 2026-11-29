package worker

import (
	"errors"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/rpc"
)

// TestNoNodePathIsLearnedOnce is the static deployment: the first 405 makes the session
// remember there is no node, and every later chain read refuses without a round trip.
func TestNoNodePathIsLearnedOnce(t *testing.T) {
	d := &engineDomain{}

	refusal := rpc.Permanent(errors.New(
		"rpc: no RPC proxy at https://app.example/rpc/blake (HTTP 405)"))

	d.noteNoNode(refusal)

	if !d.noNodePath {
		t.Fatal("a 405 from the page origin was not recorded as no node path")
	}

	if err := d.connect(t.Context()); !errors.Is(err, ErrNoNodePath) {
		t.Fatalf("connect = %v, want ErrNoNodePath", err)
	}
}

// TestUnrelatedFailureDoesNotDisableTheNodePath: a node that is down must keep retrying,
// because unlike a 405 it can come back.
func TestUnrelatedFailureDoesNotDisableTheNodePath(t *testing.T) {
	d := &engineDomain{}

	d.noteNoNode(rpc.Transient(errors.New("rpc: node returned HTTP 502")))

	if d.noNodePath {
		t.Fatal("a transient failure disabled the node path")
	}
}
