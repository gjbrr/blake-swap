# Build and run the browser app.
#
# The Python engine builds and tests are separate (scripts/test.sh, Makefile
# would only get in their way); this file owns the wasm side only.
#
#   make          build both wasm instances and copy the loader
#   make server   build the development server binary (also TinyGo)
#   make serve    build everything, then run the server against the local rig
#   make verify   build, then prove the worker's greeting reaches the page
#   make test     native Go tests (packages that are not wasm-only)
#   make two-head the two-head browser demo: nodes, relays, gateways, two origins
#   make clean    remove generated wasm, the server binary and the loader

TINYGO   ?= tinygo
GO       ?= go
TINYGOROOT := $(shell $(TINYGO) env TINYGOROOT)

WEB    := web
LOADER := $(WEB)/wasm_exec.js
BIN    := bin
SERVER := $(BIN)/blake-swap-app

# Everything the wasm modules are built from.
SOURCES := $(shell find pkg cmd -name '*.go' -not -name native_stub.go) go.mod go.sum

# Packages that build for the host. Everything except the browser seams and
# the wasm entry points is host-buildable, which is what makes the value layer
# testable without a browser.
NATIVE_PKGS := ./pkg/... ./internal/... ./cmd/...

# Packages whose tests also run under TinyGo wasm. They are the ones the
# browser client will link, so a host-only pass would not be enough.
WASM_TEST_PKGS := ./pkg/decimal ./pkg/amount ./pkg/fees ./pkg/timeout ./pkg/state ./pkg/model ./pkg/wire ./pkg/reconcile ./pkg/htlc ./pkg/psbt ./pkg/market ./pkg/keys ./pkg/nip44 ./pkg/event ./pkg/vault ./pkg/rpc ./pkg/contract ./pkg/observe ./pkg/fund ./pkg/settle ./pkg/store ./pkg/nostr ./pkg/coord ./pkg/marketflow ./pkg/client ./pkg/vaultbackup ./pkg/platform ./pkg/worker ./pkg/swap ./pkg/link ./pkg/opfs ./pkg/page

.PHONY: all wasm server serve verify test wasmtest demo flow two-head nostrino-live fmt vet clean

all: wasm

check-tinygo:
	@if [ -z "$(TINYGOROOT)" ]; then \
		echo "tinygo is not installed or not on PATH: TINYGOROOT is empty" >&2; \
		exit 1; \
	fi

wasm: check-tinygo $(WEB)/page.wasm $(WEB)/worker.wasm

# TinyGo ships the loader; copy it so the app is self-contained on disk.
$(LOADER): $(TINYGOROOT)/targets/wasm_exec.js
	cp $< $@

# The two instances are separate modules with separate mains. They share the
# loader and must be rebuilt together whenever the shared packages change.
$(WEB)/page.wasm: $(SOURCES) $(LOADER)
	$(TINYGO) build -target=wasm -o $@ ./cmd/webpage

$(WEB)/worker.wasm: $(SOURCES) $(LOADER)
	$(TINYGO) build -target=wasm -o $@ ./cmd/webworker

# The server is TinyGo too: one toolchain builds the whole app, and the
# binary starts instantly instead of compiling on first request.
server: $(SERVER)

$(SERVER): $(SOURCES) $(LOADER)
	@mkdir -p $(BIN)
	$(TINYGO) build -o $@ ./cmd/server

# The development loop: build the app and serve it against the running rig.
#
# It delegates to scripts/serve-dev.sh, which reads the rig's own description so nobody
# copies four paths by hand. `make serve ARGS="--addr 127.0.0.1:9000"` passes options
# through.
serve:
	./scripts/serve-dev.sh $(ARGS)

verify: wasm
	./scripts/verify-hello.sh

test:
	$(GO) test -p 1 -timeout 45m $(NATIVE_PKGS)

# Run the value-layer tests compiled to wasm. This is how a package that
# accidentally depends on something TinyGo lacks gets caught here rather than
# at browser runtime.
# The rig suites skip when no rig is present, and a skipped suite exits 0. This
# target requires one, so a run that was meant to exercise the rig cannot pass
# without doing so.
rigtest:
	BLAKE_SWAP_REQUIRE_RIG=1 NOSTRINO_RIG=1 $(GO) test -p 1 -timeout 45m \
		./internal/rigsuites/ ./pkg/localwallet/ ./internal/relaycheck/ ./internal/vectors/

wasmtest:
	# One build job at a time: wasm-opt and the asyncify pass are the memory
	# peak, and TinyGo's default of 8 parallel jobs would run several of them
	# together. The packages are small; the wall time is dominated by the
	# biggest single binary, not by the number of jobs.
	$(TINYGO) test -target=wasm -p 1 $(WASM_TEST_PKGS)

fmt:
	$(GO) fmt ./pkg/... ./cmd/...

vet:
	$(GO) vet $(NATIVE_PKGS)
	# The host pass cannot see a *_js.go file. The browser modules are the product, so
	# the same vet runs against the wasm build of everything they link.
	GOOS=js GOARCH=wasm $(GO) vet ./pkg/... ./cmd/webpage ./cmd/webworker

clean:
	rm -f $(WEB)/page.wasm $(WEB)/worker.wasm $(LOADER)
	rm -rf $(BIN)

# The two-head browser demo: regtest nodes, both relays, the chain-data
# gateways and the two origins, in one command. Ctrl-C stops the origins; the
# relays and gateways keep running for the next start.
two-head:
	./scripts/two-head-sim

# The CLI demos and the live gateway probe. They are shell scripts that own
# their own arguments; these targets are the entry points the README documents.
demo:
	./scripts/demo-swap

flow:
	./scripts/cli-flow

nostrino-live:
	./scripts/nostrino-live-check
