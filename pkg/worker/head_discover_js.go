//go:build js && wasm

package worker

import (
	"git.smesh.lol/nostrino/pkg/jsws"
	"git.smesh.lol/nostrino/pkg/relay"
)

// registryTransport is the browser's relay transport: the page's own WebSocket.
// A Go net dialer in wasm has no netdev and cannot resolve a host, so every
// relay connection in the browser goes through this one function, which is also
// what dialPeer uses for the tunnel.
func registryTransport() func(string) (relay.Transport, error) {
	return func(url string) (relay.Transport, error) {
		return jsws.Dial(url)
	}
}
