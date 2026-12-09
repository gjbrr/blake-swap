//go:build js && wasm

package link

import (
	"encoding/json"
	"testing"
	"time"

	"syscall/js"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// TestDeliverFeedsTheAppChannel: the JavaScript side calls Deliver, and the app
// reads the same envelope off the duplex it was handed. The channel is the only
// contract between the two realms.
func TestDeliverFeedsTheAppChannel(t *testing.T) {
	bridge, duplex := New(1)
	defer bridge.Close()

	want := proto.Envelope{Kind: proto.Progress, Body: "one"}

	text, err := proto.Encode(want)

	if err != nil {
		t.Fatal(err)
	}

	bridge.Deliver(text)

	select {
	case got := <-duplex.Rx:
		if got.Kind != want.Kind || got.Body != want.Body {
			t.Fatalf("delivered %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the delivered envelope never reached the app")
	}

	// A buffer of zero is clamped: a zero-capacity channel would make Deliver a
	// rendezvous with a handler that is not running yet.
	clamped, _ := New(0)

	if cap(clamped.in) != 1 {
		t.Fatalf("a zero buffer became %d", cap(clamped.in))
	}
}

// TestSendReachesTheJavaScriptTransport: the app writes to its Tx side, the pump
// posts the encoded envelope to the global the bootstrap defines.
func TestSendReachesTheJavaScriptTransport(t *testing.T) {
	posted := make(chan string, 1)

	callback := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 {
			posted <- args[0].String()
		}

		return nil
	})
	defer callback.Release()

	js.Global().Set(PostName, callback)
	defer js.Global().Delete(PostName)

	bridge, duplex := New(4)
	defer bridge.Close()

	want := proto.Envelope{Kind: proto.Progress, Body: "two"}
	duplex.Tx <- want

	select {
	case text := <-posted:
		var got proto.Envelope

		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatalf("the posted envelope is not JSON: %v", err)
		}

		if got.Kind != want.Kind || got.Body != want.Body {
			t.Fatalf("posted %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the transport never saw the envelope")
	}
}
