package worker

import (
	"context"
	"errors"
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

// unreadableOperatorFlag fails only the operator flag's read, which is a broken value,
// not an absent one.
type unreadableOperatorFlag struct {
	*platform.MemoryKV
}

func (v *unreadableOperatorFlag) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if key == "secret/"+secretProxyOperator {
		return nil, false, errors.New("the operator flag could not be read")
	}

	return v.MemoryKV.Get(ctx, key)
}

// TestUnreadableOperatorFlagIsNotOverwritten: the flag says the operator chose this
// proxy. A failed read was treated as "not set", so the page's origin overwrote a
// decision the operator had made and the flag was written back as the page's.
func TestUnreadableOperatorFlagIsNotOverwritten(t *testing.T) {
	ctx := context.Background()

	kv := &unreadableOperatorFlag{MemoryKV: platform.NewMemoryKV()}
	vault := NewVaultDomain(kv, nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	if r := vault.Run(ctx, "proxy.set", map[string]string{"url": "http://127.0.0.1:8787"}); !r.OK {
		t.Fatalf("proxy.set = %+v", r)
	}

	if r := vault.Run(ctx, "proxy.default", map[string]string{"url": "https://blake-swap.smesh.lol"}); r.OK {
		t.Fatalf("proxy.default reported success although the operator flag was unreadable: %+v", r)
	}

	status := vault.Run(ctx, "proxy.status", nil)

	if !status.OK {
		t.Fatalf("proxy.status = %+v", status)
	}

	if !strings.Contains(status.Text, "http://127.0.0.1:8787") {
		t.Fatalf("the operator's proxy was overwritten: %q", status.Text)
	}
}

// unwritableOperatorFlag fails only the operator flag's write.
type unwritableOperatorFlag struct {
	*platform.MemoryKV
}

func (v *unwritableOperatorFlag) Put(ctx context.Context, key string, value []byte) error {
	if key == "secret/"+secretProxyOperator {
		return errors.New("the operator flag could not be written")
	}

	return v.MemoryKV.Put(ctx, key, value)
}

// TestUnrecordedOperatorProxyIsReported: proxy.set with a flag that cannot be written is
// not a completed decision, because the next page load would overwrite the URL.
func TestUnrecordedOperatorProxyIsReported(t *testing.T) {
	ctx := context.Background()

	vault := NewVaultDomain(&unwritableOperatorFlag{MemoryKV: platform.NewMemoryKV()}, nil)

	if r := vault.Run(ctx, "vault.create", map[string]string{"passphrase": "p"}); !r.OK {
		t.Fatalf("create = %+v", r)
	}

	result := vault.Run(ctx, "proxy.set", map[string]string{"url": "http://127.0.0.1:8787"})

	if result.OK {
		t.Fatalf("proxy.set reported success although the operator flag was not written: %+v", result)
	}
}
