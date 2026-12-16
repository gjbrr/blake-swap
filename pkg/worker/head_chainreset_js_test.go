//go:build js && wasm

package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
	"github.com/gjbrr/blake-swap/pkg/proto"
)

// TestHeadChainResetRefusesAnInvalidChainName: the name used to be taken as given and
// reached idbstore.Delete and opfs.Remove. removeEntry throws on a name containing "/",
// and syscall/js turns that into a panic that kills the worker, so the validation has to
// happen before anything is deleted.
func TestHeadChainResetRefusesAnInvalidChainName(t *testing.T) {
	engine := newEngineDomain(NewVaultDomain(platform.NewMemoryKV(), nil), nil)

	cases := map[string]string{
		"slash":            "/",
		"parent traversal": "btc/../blake",
		"trailing slash":   "btc/",
		"unknown chain":    "dogecoin",
		"empty-ish spacer": " btc/ ",
	}

	for name, chain := range cases {
		t.Run(name, func(t *testing.T) {
			result := engine.headChainReset(context.Background(), proto.Request{
				Command: "head.chain-reset",
				Args:    map[string]string{"chain": chain},
			})

			if result.OK {
				t.Fatalf("chain %q was accepted", chain)
			}

			if !strings.Contains(result.Error, "btc or blake") {
				t.Fatalf("refusal does not name the accepted set: %q", result.Error)
			}
		})
	}
}
