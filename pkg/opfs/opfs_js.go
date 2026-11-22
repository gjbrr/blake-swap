//go:build js && wasm

// Package opfs is the origin's private file area: the browser's Origin Private
// File System.
//
// It exists here for one job. An installed app has no tab's lifetime and no
// filesystem of its own, and the chain data a head has verified is the largest
// thing it keeps. OPFS gives that data a home that is a file rather than a
// database row, so a snapshot can be written and read as one blob, and the
// installed app can restore its chains from it when the live store is gone.
//
// The API is asynchronous in both scopes (a window and a worker), so every call
// here awaits its promise the same way the IndexedDB store does: the goroutine
// parks, the event loop delivers the callback, and the caller continues.
package opfs

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall/js"
)

// ErrUnsupported is returned when this browser has no OPFS.
var ErrUnsupported = errors.New("opfs: this browser has no origin private filesystem")

// Supported reports whether the browser exposes an origin private filesystem.
func Supported() bool {
	storage := js.Global().Get("navigator").Get("storage")

	if storage.Type() == js.TypeUndefined {
		return false
	}

	get := storage.Get("getDirectory")

	return get.Type() == js.TypeFunction
}

// Write replaces one file with data.
//
// The write goes through a writable file stream, which is atomic with respect to
// readers of the same handle in the ways this app needs: a snapshot is written
// in full or the previous file is what remains.
func Write(name string, data []byte) error {
	directory, err := directory()

	if err != nil {
		return err
	}

	handle, err := await(directory.Call("getFileHandle", name,
		map[string]any{"create": true}))

	if err != nil {
		return fmt.Errorf("opfs: %s: %w", name, err)
	}

	writable, err := await(handle.Call("createWritable"))

	if err != nil {
		return fmt.Errorf("opfs: %s: %w", name, err)
	}

	array := js.Global().Get("Uint8Array").New(len(data))

	js.CopyBytesToJS(array, data)

	if _, err := await(writable.Call("write", array)); err != nil {
		_, _ = await(writable.Call("abort"))

		return fmt.Errorf("opfs: %s: %w", name, err)
	}

	if _, err := await(writable.Call("close")); err != nil {
		return fmt.Errorf("opfs: %s: %w", name, err)
	}

	return nil
}

// Read returns one file, or fs.ErrNotExist when it is absent.
func Read(name string) ([]byte, error) {
	directory, err := directory()

	if err != nil {
		return nil, err
	}

	handle, err := await(directory.Call("getFileHandle", name))

	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fs.ErrNotExist
		}

		return nil, fmt.Errorf("opfs: %s: %w", name, err)
	}

	file, err := await(handle.Call("getFile"))

	if err != nil {
		return nil, fmt.Errorf("opfs: %s: %w", name, err)
	}

	buffer, err := await(file.Call("arrayBuffer"))

	if err != nil {
		return nil, fmt.Errorf("opfs: %s: %w", name, err)
	}

	size := buffer.Get("byteLength").Int()
	data := make([]byte, size)

	if size > 0 {
		js.CopyBytesToGo(data, js.Global().Get("Uint8Array").New(buffer))
	}

	return data, nil
}

// Remove deletes one file, and reports a file that was already gone as success.
func Remove(name string) error {
	directory, err := directory()

	if err != nil {
		return err
	}

	if _, err := await(directory.Call("removeEntry", name)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("opfs: %s: %w", name, err)
	}

	return nil
}

// directory returns the origin's private root.
func directory() (js.Value, error) {
	storage := js.Global().Get("navigator").Get("storage")

	if storage.Type() == js.TypeUndefined {
		return js.Value{}, ErrUnsupported
	}

	return await(storage.Call("getDirectory"))
}

// await resolves a JavaScript promise without blocking the event loop.
//
// The callback sends on a buffered channel, so a promise that settles before the
// select still completes; the goroutine parks in the select and the browser's
// event loop delivers the callback.
func await(promise js.Value) (js.Value, error) {
	result := make(chan js.Value, 1)
	failure := make(chan error, 1)

	var onFulfilled, onRejected js.Func

	onFulfilled = js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) > 0 {
			result <- args[0]
		} else {
			result <- js.Undefined()
		}

		return nil
	})

	onRejected = js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) > 0 {
			reason := args[0]
			name := reason.Get("name")

			if name.Type() == js.TypeString && name.String() == "NotFoundError" {
				failure <- fs.ErrNotExist

				return nil
			}

			failure <- fmt.Errorf("%s", reason.Get("message").String())

			return nil
		}

		failure <- errors.New("the promise was rejected")

		return nil
	})

	promise.Call("then", onFulfilled).Call("catch", onRejected)

	select {
	case value := <-result:
		onFulfilled.Release()
		onRejected.Release()

		return value, nil
	case err := <-failure:
		onFulfilled.Release()
		onRejected.Release()

		return js.Value{}, err
	}
}
