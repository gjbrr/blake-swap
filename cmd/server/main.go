// Command server serves the wasm application: the page, the service worker,
// their wasm modules, and the TinyGo loader they share.
//
// It is a development server, deliberately small. It serves files from disk so
// that `make wasm` followed by a refresh is the whole edit loop, and it sets
// the two headers that matter for wasm: application/wasm so streaming
// instantiation works, and no-store so a rebuilt module is never served from
// cache.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gjbrr/blake-swap/pkg/proxy"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8787", "listen address")
	dir := flag.String("dir", "web", "directory holding index.html and the wasm modules")
	head := flag.String("head", "", "participant label for this origin, such as alice or bob")
	headConfigPath := flag.String("head-config", "", "JSON head configuration (network, hrp, seeds and gateway peers) for the two-origin demo")
	open := flag.Bool("open", false, "open the application in the default browser")
	btcRPC := flag.String("btc-rpc", "", "Bitcoin node JSON-RPC URL, such as http://127.0.0.1:18443")
	blakeRPC := flag.String("blake-rpc", "", "BLAKE node JSON-RPC URL")
	btcAuth := flag.String("btc-auth", "", "Bitcoin node credentials as user:password")
	blakeAuth := flag.String("blake-auth", "", "BLAKE node credentials as user:password")
	btcCookie := flag.String("btc-cookie", "", "file holding the Bitcoin node's RPC cookie")
	blakeCookie := flag.String("blake-cookie", "", "file holding the BLAKE node's RPC cookie")
	rpcRate := flag.Float64("rpc-rate", 40, "proxy requests per second per address")
	rpcBurst := flag.Int("rpc-burst", 100, "proxy burst per address")
	allowRemote := flag.Bool("allow-remote", false,
		"listen on a non-loopback address; refused by default because the node proxy can move money")
	allowRemoteSpend := flag.Bool("allow-remote-spend", false,
		"with -allow-remote, keep the wallet methods that move money (sendtoaddress, sendrawtransaction, createwallet, importdescriptors, generatetoaddress)")
	flag.Parse()

	host, _, err := net.SplitHostPort(*addr)

	if err != nil {
		fail("%q is not a host:port: %v", *addr, err)
	}

	remote := !proxy.LoopbackOnly(host)

	if remote && !*allowRemote {
		fail("refusing to listen on %s: the node proxy can move money, so a non-loopback address needs -allow-remote", *addr)
	}

	// The default surface is the engine's own, which includes the calls that move
	// funds. A proxy widened to the network gets the read-only surface unless the
	// operator also asked for the spending one.
	proxyAllow := proxy.DefaultAllowlist

	if remote && !*allowRemoteSpend {
		proxyAllow = proxy.RemoteAllowlist()
	}

	root, err := filepath.Abs(*dir)

	if err != nil {
		fail("resolve %s: %v", *dir, err)
	}

	if _, err := os.Stat(filepath.Join(root, "index.html")); err != nil {
		fail("%s does not look like the app directory: %v", root, err)
	}

	listener, err := net.Listen("tcp", *addr)

	if err != nil {
		fail("listen on %s: %v", *addr, err)
	}

	url := fmt.Sprintf("http://%s/", listener.Addr().String())

	fmt.Printf("blake-swap wasm app\n  root: %s\n  url:  %s\n\n", root, url)

	if *open {
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(os.Stderr, "could not open a browser: %v\n", err)
		}
	}

	headConfig, err := loadHeadConfig(*head, *headConfigPath)

	if err != nil {
		fail("%v", err)
	}

	appHandler := handler(root, headConfig)

	rpcProxy, err := buildProxy(proxyConfig{
		btcRPC: *btcRPC, blakeRPC: *blakeRPC,
		btcAuth: *btcAuth, blakeAuth: *blakeAuth,
		btcCookie: *btcCookie, blakeCookie: *blakeCookie,
		rate: *rpcRate, burst: *rpcBurst, allow: proxyAllow,
	})

	if err != nil {
		fail("%v", err)
	}

	mux := http.NewServeMux()

	if rpcProxy != nil {
		mux.Handle("/rpc/", rpcProxy)

		fmt.Printf("  node proxy: /rpc/<chain>[/wallet/<name>]\n")

		defer rpcProxy.Close()
	}

	mux.Handle("/", appHandler)

	server := &http.Server{
		Handler: mux,
	}

	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		fail("serve: %v", err)
	}
}

// proxyConfig is the flag surface, kept as a struct so the builder is testable.
type proxyConfig struct {
	btcRPC, blakeRPC       string
	btcAuth, blakeAuth     string
	btcCookie, blakeCookie string
	// rate and burst bound one browser. The default is generous because a page that
	// reconciles several swaps legitimately asks its node for a few dozen calls in a row,
	// and a limit that refuses an ordinary settle would be a limit that breaks the product
	// it was meant to protect.
	rate  float64
	burst int
	// allow is the method surface. Nil would default to the full allowlist, which
	// is why a widened listen computes this explicitly.
	allow map[string]bool
}

// buildProxy configures the node proxy, or returns nil when no node is configured.
//
// A server with no node is a perfectly good static host: it serves the app and the
// browser reports that the chain is unreachable. Refusing to start would make the flag
// set mandatory for a feature the user may not want yet.
func buildProxy(cfg proxyConfig) (*proxy.Proxy, error) {
	chains := map[string]proxy.Endpoint{}

	add := func(name, url, auth, cookie string) error {
		if url == "" {
			return nil
		}

		endpoint := proxy.Endpoint{URL: url}

		switch {
		case auth != "":
			user, password, ok := strings.Cut(auth, ":")

			if !ok {
				return fmt.Errorf("%s auth must be user:password", name)
			}

			endpoint.User, endpoint.Password = user, password
		case cookie != "":
			raw, err := os.ReadFile(cookie)

			if err != nil {
				return fmt.Errorf("%s cookie: %w", name, err)
			}

			user, password, ok := strings.Cut(strings.TrimSpace(string(raw)), ":")

			if !ok {
				return fmt.Errorf("%s cookie is malformed", name)
			}

			endpoint.User, endpoint.Password = user, password
		}

		chains[name] = endpoint

		return nil
	}

	if err := add("btc", cfg.btcRPC, cfg.btcAuth, cfg.btcCookie); err != nil {
		return nil, err
	}

	if err := add("blake", cfg.blakeRPC, cfg.blakeAuth, cfg.blakeCookie); err != nil {
		return nil, err
	}

	if len(chains) == 0 {
		return nil, nil
	}

	return proxy.New(proxy.Config{
		Chains: chains, Allow: cfg.allow, RatePerSecond: cfg.rate, Burst: cfg.burst,
	})
}

// contentSecurityPolicy is the app's policy.
//
// It allows only this origin's own scripts and modules, and WebSocket connections to the
// relays the operator configures. There is no 'unsafe-inline' and no 'unsafe-eval': the page
// has no inline handlers and the wasm loader is a file, so neither is needed — and a policy
// that allowed them would be decoration.
//
// 'wasm-unsafe-eval' is required and is not the same thing: a CSP without it makes the
// browser refuse to compile a wasm module at all, and it permits only that, not JavaScript
// `eval`.
//
// connect-src has to name ws: and wss: rather than the relay origins because the relay list
// is the user's, not the server's: a server that pinned one relay would be choosing a
// network for its users.
const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self' 'wasm-unsafe-eval'; " +
	"worker-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data:; " +
	"connect-src 'self' ws: wss:; " +
	"object-src 'none'; " +
	"base-uri 'none'; " +
	"form-action 'none'; " +
	"frame-ancestors 'none'"

// defaultRelay is the relay the served app discovers gateways on. It is baked in
// because the relay is public routing information: the operator should never have
// to learn it, and a deployment that hardcodes nothing still has to answer "which
// relay" somehow.
const defaultRelay = "wss://swaprelay.smesh.lol"

// headConfig is the two-origin demo's configuration of one head.
//
// It carries the fields the page's head form shows: the two seed phrases the
// app restores into its own wallets, the two nostr+chaindata gateway URIs, and
// the network and address prefix. It is a development fixture, which is why it
// is a file rather than part of the vault.
type headConfig struct {
	Name    string `json:"name,omitempty"`
	Network string `json:"network,omitempty"`
	HRP     string `json:"hrp,omitempty"`
	// Relay is the relay discovery asks which gateways serve the two chains.
	// It is routing information: the page needs it to find a gateway at all,
	// and it is the one value a deployment should not ask the operator to type.
	Relay       string `json:"relay,omitempty"`
	BTCPhrase   string `json:"btc_phrase,omitempty"`
	BlakePhrase string `json:"blake_phrase,omitempty"`
	BTCPeer     string `json:"btc_peer,omitempty"`
	BlakePeer   string `json:"blake_peer,omitempty"`
}

// loadHeadConfig merges the label and the JSON file into what the page is given.
func loadHeadConfig(label, path string) (*headConfig, error) {
	config := &headConfig{Name: label}

	if path != "" {
		raw, err := os.ReadFile(path)

		if err != nil {
			return nil, fmt.Errorf("head config: %w", err)
		}

		if err := json.Unmarshal(raw, config); err != nil {
			return nil, fmt.Errorf("head config %s: %w", path, err)
		}

		if config.Name == "" {
			config.Name = label
		}
	}

	if config.Name == "" && config.BTCPeer == "" {
		return nil, nil
	}

	if config.Network == "" {
		config.Network = "mainnet"
	}

	if config.Relay == "" {
		config.Relay = defaultRelay
	}

	if config.HRP == "" {
		config.HRP = "bc"
	}

	return config, nil
}

// handler serves the app directory with the headers wasm needs. A head label
// is injected into the served index so two origins on one machine can say which
// participant they are.
func handler(root string, head *headConfig) http.Handler {
	files := http.FileServer(http.Dir(root))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		//
		// A rebuilt module is the common case during development, so
		// never let the browser reuse one. The modules are local files
		// and the server is not meant for production traffic.
		//
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")

		switch strings.ToLower(filepath.Ext(r.URL.Path)) {
		case ".wasm":
			w.Header().Set("Content-Type", "application/wasm")
		case ".js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case ".webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		case ".html", "":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}

		// The service worker is the one file a browser must be able to check for
		// updates on its own schedule: no-store is right for the modules and wrong
		// here, because it is also what decides whether an installed app can ever
		// replace its shell. The scope header lets the worker at "/" control the
		// whole origin, which is where the app is served from.
		if r.URL.Path == "/sw.js" {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Service-Worker-Allowed", "/")
		}

		// The head configuration is a same-origin script rather than an inline
		// one: the page's Content-Security-Policy allows no inline script, and
		// loosening it for a development fixture would weaken every build.
		if head != nil && r.URL.Path == "/head-config.js" {
			payload, err := json.Marshal(head)

			if err != nil {
				http.Error(w, "head config: "+err.Error(), http.StatusInternalServerError)
				return
			}

			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = fmt.Fprintf(w, "window.__BLAKE_SWAP_HEAD__ = %s;\n", payload)

			return
		}

		if head != nil && (r.URL.Path == "/" || r.URL.Path == "/index.html") {
			raw, err := os.ReadFile(filepath.Join(root, "index.html"))

			if err != nil {
				http.Error(w, "index.html: "+err.Error(), http.StatusInternalServerError)
				return
			}

			injected := strings.Replace(
				string(raw),
				"</head>",
				"<script src=\"/head-config.js\"></script></head>",
				1,
			)

			_, _ = w.Write([]byte(injected))

			return
		}

		files.ServeHTTP(w, r)
	})
}

// openBrowser is best-effort: a headless host has no browser, and that is not
// a failure of the server.
func openBrowser(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	default:
		for _, cmd := range []string{"xdg-open", "sensible-browser", "x-www-browser"} {
			if path, err := exec.LookPath(cmd); err == nil {
				return exec.Command(path, url).Start()
			}
		}
	}

	return fmt.Errorf("no browser launcher found")
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "server: "+format+"\n", args...)
	os.Exit(1)
}
