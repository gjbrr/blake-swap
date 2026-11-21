package localwallet

import (
	"context"
	"fmt"

	"git.smesh.lol/nostrino/pkg/chaindata"
	"git.smesh.lol/nostrino/pkg/chainsource"
	"git.smesh.lol/nostrino/pkg/neutrino"
	"git.smesh.lol/tinywallet/pkg/domain"
)

// NostrinoChain is the domain.Chain the head worker drives: nostrino's verified
// chain source behind the tinywallet domain, with no JSON-RPC anywhere.
//
// It is the missing adapter between the two modules. The domain asks for
// position, sync, filters, matches, blocks and broadcast; nostrino answers all
// of them from a client that has verified the headers and filters itself.
type NostrinoChain struct {
	client *neutrino.Client
	source *chainsource.Nostrino
}

// NewNostrinoChain builds the adapter over a connected nostrino client.
func NewNostrinoChain(client *neutrino.Client) (*NostrinoChain, error) {
	if client == nil {
		return nil, fmt.Errorf("nostrino chain: nil client")
	}

	source, err := chainsource.New(client)

	if err != nil {
		return nil, fmt.Errorf("nostrino chain: %w", err)
	}

	return &NostrinoChain{client: client, source: source}, nil
}

// Position reports the verified tip and the filter tip.
func (c *NostrinoChain) Position() (chaindata.Position, error) {
	return c.source.Position(backgroundContext{})
}

// Sync advances the chain from a height and returns where it stopped.
func (c *NostrinoChain) Sync(from uint32) (chaindata.Position, error) {
	return c.source.Sync(backgroundContext{}, from)
}

// Prepare verifies headers and filter headers without downloading filters.
func (c *NostrinoChain) Prepare() (chaindata.Position, error) {
	return c.source.Prepare(backgroundContext{})
}

// FetchFilters downloads and verifies one bounded filter range. The download
// belongs to the client: the source only reads what the client has stored.
func (c *NostrinoChain) FetchFilters(from, to uint32) error {
	if to < from {
		return nil
	}

	return c.client.FetchFilters(context.Background(), from, to)
}

// Match returns the heights whose filters mention any of the scripts.
func (c *NostrinoChain) Match(scripts [][]byte) ([]uint32, error) {
	return c.source.Match(backgroundContext{}, scripts)
}

// Block returns the raw block at a height.
func (c *NostrinoChain) Block(height uint32) ([]byte, error) {
	return c.source.Block(backgroundContext{}, height)
}

// Broadcast sends a signed transaction to the chain's peer.
func (c *NostrinoChain) Broadcast(raw []byte) error {
	return c.source.Broadcast(backgroundContext{}, raw)
}

// backgroundContext is a request that is never cancelled.
//
// The domain's Chain interface has no context parameter, so a call either
// completes or fails on its own; there is nothing above it to cancel it. The
// source only uses the context to abandon a request before it starts, and a nil
// Done channel never fires.
type backgroundContext struct{}

func (backgroundContext) Done() <-chan struct{} { return nil }
func (backgroundContext) Err() string           { return "" }

var _ domain.Chain = (*NostrinoChain)(nil)
