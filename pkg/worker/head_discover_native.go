//go:build !js

package worker

import (
	"errors"

	"git.smesh.lol/nostrino/pkg/registry"
	"git.smesh.lol/nostrino/pkg/relay"
)

// registryTransport is the host's relay transport for discovery. The host build
// has no WebSocket client for a relay, so discovery is supplied through the
// domain's seam instead: the tests inject their own, and a production host
// binary reports that it has none rather than failing somewhere less obvious.
func registryTransport() func(string) (relay.Transport, error) {
	return func(string) (relay.Transport, error) {
		return nil, errors.New("worker: this build has no relay WebSocket transport for discovery")
	}
}

// registryType keeps the registry import meaningful on the host build, where the
// seam carries the type rather than this file.
var _ = registry.Info{}
