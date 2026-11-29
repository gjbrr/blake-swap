//go:build !js

package worker

// deleteHeadWalletStore exists only in the browser: a host build keeps its wallet in a
// file store owned by the caller, which is not this package's to delete.
func deleteHeadWalletStore(*headPlan) error { return nil }
