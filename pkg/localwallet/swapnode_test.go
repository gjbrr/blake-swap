package localwallet

import "github.com/gjbrr/blake-swap/pkg/swap"

// The head worker and the headless two-head test pass this adapter to the swap
// engine, so the engine's whole node surface must be satisfied, not just the
// wallet subset.
var _ swap.Node = (*Node)(nil)
