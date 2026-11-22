//go:build !js

// Package opfs is the browser's origin private filesystem. The host build has
// no such thing, so every call reports the same unsupported error. The package
// exists in both builds so a package that chooses a storage backend compiles
// everywhere and the choice is a runtime fact, not a build tag.
package opfs

import (
	"errors"
	"io/fs"
)

// ErrUnsupported is returned outside the browser.
var ErrUnsupported = errors.New("opfs: only a browser has an origin private filesystem")

// Supported reports whether this build has an origin private filesystem.
func Supported() bool { return false }

// Write is unsupported outside the browser.
func Write(name string, data []byte) error { return ErrUnsupported }

// Read is unsupported outside the browser.
func Read(name string) ([]byte, error) { return nil, fs.ErrNotExist }

// Remove is unsupported outside the browser.
func Remove(name string) error { return ErrUnsupported }
