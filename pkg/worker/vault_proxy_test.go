package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/platform"
)

// TestPageOriginReplacesAStaleDefault is the deployment that moved from http to https:
// the sealed proxy still names the plain-http origin, and the browser blocks every read
// through it. The page's origin must replace a proxy the page supplied earlier, while an
// operator's own setting must survive.
func TestPageOriginReplacesAStaleDefault(t *testing.T) {
	ctx := context.Background()

	vault := NewVaultDomain(platform.NewMemoryKV(), nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	// An earlier session sealed the plain-http origin as its own default.
	if err := vault.writeSecret(ctx, SecretProxy, "http://blake-swap.smesh.lol"); err != nil {
		t.Fatal(err)
	}
	if err := vault.writeSecret(ctx, secretProxyOrigin, "true"); err != nil {
		t.Fatal(err)
	}

	if r := vault.Run(ctx, "proxy.default", map[string]string{"url": "https://blake-swap.smesh.lol"}); !r.OK {
		t.Fatalf("proxy.default = %+v", r)
	}

	got, err := vault.proxyAddress(ctx)

	if err != nil {
		t.Fatalf("proxyAddress = %v", err)
	}

	if got != "https://blake-swap.smesh.lol" {
		t.Fatalf("proxy = %q, want the page's https origin", got)
	}
}

// TestOperatorProxySurvivesThePageOrigin: an explicit proxy.set is a decision, and a page
// load must not quietly undo it.
func TestOperatorProxySurvivesThePageOrigin(t *testing.T) {
	ctx := context.Background()

	vault := NewVaultDomain(platform.NewMemoryKV(), nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	if r := vault.Run(ctx, "proxy.set", map[string]string{"url": "http://127.0.0.1:8787"}); !r.OK {
		t.Fatalf("proxy.set = %+v", r)
	}

	if r := vault.Run(ctx, "proxy.default", map[string]string{"url": "https://blake-swap.smesh.lol"}); !r.OK {
		t.Fatalf("proxy.default = %+v", r)
	}

	got, err := vault.proxyAddress(ctx)

	if err != nil {
		// An http operator proxy on an https page is refused by name, which is the
		// correct answer: the browser could never use it.
		if strings.Contains(err.Error(), "this page is served over https") {
			return
		}

		t.Fatalf("proxyAddress = %v", err)
	}

	if got != "http://127.0.0.1:8787" {
		t.Fatalf("proxy = %q, want the operator's setting", got)
	}
}
