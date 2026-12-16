//go:build js && wasm

package platform

import (
	"context"
	"strings"
	"syscall/js"
	"testing"
)

// TestIndexedDBPutWaitsForCommit: a readwrite transaction can abort at commit after every
// request has reported success, which is what a quota failure looks like. Waiting on the
// request alone reported that abort as a successful write, and the caller then believed a
// sealed record was on disk when it was not.
//
// The stub indexedDB fires the put request's onsuccess and then the transaction's
// onabort, which is the order the browser uses.
func TestIndexedDBPutWaitsForCommit(t *testing.T) {
	installIndexedDBStub(t)

	store := NewIndexedDB("commit-test", "records")

	if err := store.Put(context.Background(), "k", []byte("value")); err == nil {
		t.Fatal("Put reported success although the transaction aborted at commit")
	}
}

// installIndexedDBStub replaces the browser's indexedDB with one whose writes commit
// only as far as an aborted transaction.
func installIndexedDBStub(t *testing.T) {
	t.Helper()

	global := js.Global()

	object := func() js.Value { return global.Get("Object").New() }

	database := object()
	database.Set("close", js.FuncOf(func(this js.Value, args []js.Value) any { return nil }))

	names := object()
	names.Set("contains", js.FuncOf(func(this js.Value, args []js.Value) any { return false }))
	database.Set("objectStoreNames", names)

	objectStore := object()
	transaction := object()

	database.Set("transaction", js.FuncOf(func(this js.Value, args []js.Value) any {
		return transaction
	}))

	transaction.Set("objectStore", js.FuncOf(func(this js.Value, args []js.Value) any {
		return objectStore
	}))

	objectStore.Set("put", js.FuncOf(func(this js.Value, args []js.Value) any {
		request := object()

		// The callbacks are deferred: the caller attaches its handlers after the
		// operation returns, exactly as the real IndexedDB request works.
		global.Call("setTimeout", js.FuncOf(func(this js.Value, args []js.Value) any {
			success := object()
			successTarget := object()
			success.Set("target", successTarget)
			request.Call("onsuccess", success)

			abort := object()
			abortTarget := object()
			quota := object()
			quota.Set("message", "quota exceeded")
			abortTarget.Set("error", quota)
			abort.Set("target", abortTarget)

			// A caller that only watches the request never registers this handler;
			// guarding it keeps that caller's failure an assertion rather than a
			// panic inside the stub.
			if handler := transaction.Get("onabort"); handler.Type() == js.TypeFunction {
				transaction.Call("onabort", abort)
			}

			return nil
		}), 0)

		return request
	}))

	fake := object()
	fake.Set("open", js.FuncOf(func(this js.Value, args []js.Value) any {
		request := object()

		global.Call("setTimeout", js.FuncOf(func(this js.Value, args []js.Value) any {
			event := object()
			target := object()
			target.Set("result", database)
			event.Set("target", target)
			request.Call("onsuccess", event)

			return nil
		}), 0)

		return request
	}))

	global.Set("indexedDB", fake)
}

// TestInboundFrameRefusesAnOversizeMessage: the browser reader had no frame cap at all,
// while the host reader has had one since it was written. A relay chooses the frame size,
// and the string is already in the heap, so the check has to run before the byte copy.
func TestInboundFrameRefusesAnOversizeMessage(t *testing.T) {
	event := js.Global().Get("Object").New()

	event.Set("data", js.ValueOf(strings.Repeat("x", maxFrameBytes+1)))

	if _, err := inboundFrame(event); err == nil {
		t.Fatal("an oversize frame was accepted")
	}

	small := js.Global().Get("Object").New()

	small.Set("data", "hello")

	frame, err := inboundFrame(small)

	if err != nil {
		t.Fatal(err)
	}

	if string(frame) != "hello" {
		t.Fatalf("frame = %q", frame)
	}
}

// TestReadFetchBodyRefusesAnOversizeBody: arrayBuffer buffers the whole body before Go sees
// a byte, so the size check after it ran on a body the wasm heap had already paid for. The
// reader is now consumed chunk by chunk and cancelled at the limit.
func TestReadFetchBodyRefusesAnOversizeBody(t *testing.T) {
	response := js.Global().Call("eval", `({
		body: {
			getReader: () => {
				let served = 0;
				return {
					read: () => served++ < 3
						? Promise.resolve({done: false, value: new Uint8Array(8)})
						: Promise.resolve({done: true}),
					cancel: () => {},
				};
			},
		},
	})`)

	if _, err := readFetchBody(response, 10); err == nil {
		t.Fatal("an oversize body was buffered and accepted")
	}

	// The same reader under the limit returns three chunks of eight bytes.
	second := js.Global().Call("eval", `({
		body: {
			getReader: () => {
				let served = 0;
				return {
					read: () => served++ < 3
						? Promise.resolve({done: false, value: new Uint8Array(8)})
						: Promise.resolve({done: true}),
					cancel: () => {},
				};
			},
		},
	})`)

	body, err := readFetchBody(second, 64)

	if err != nil {
		t.Fatal(err)
	}

	if len(body) != 24 {
		t.Fatalf("body = %d bytes, want 24", len(body))
	}
}
