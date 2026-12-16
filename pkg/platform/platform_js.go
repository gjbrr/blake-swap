//go:build js && wasm

package platform

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall/js"
	"time"

	"github.com/gjbrr/blake-swap/pkg/rpc"
)

// JSClock is the browser's clock.
type JSClock struct{}

// Now implements Clock.
func (JSClock) Now() time.Time {
	return time.UnixMilli(int64(js.Global().Get("Date").New().Call("getTime").Int()))
}

// JSConsole is the browser's console.
type JSConsole struct {
	// Prefix is prepended to every line, so a worker's output is distinguishable
	// from the page's.
	Prefix string
}

// Log implements Console.
func (c JSConsole) Log(message string) {
	js.Global().Get("console").Call("log", c.Prefix+message)
}

// IndexedDB is a KV over the browser's IndexedDB.
//
// IndexedDB is asynchronous, so each operation here is a promise that is resolved by
// a JavaScript callback. The Go side waits on that callback with a channel: a
// synchronous-looking KV is possible only because goroutines make the wait cheap, and
// pretending otherwise would mean either blocking the JavaScript thread or inventing a
// second, hand-rolled event loop.
type IndexedDB struct {
	// Database and Store name the database and object store.
	Database string
	Store    string

	once sync.Once
	db   js.Value
	err  error
}

// Close closes the database connection.
//
// It is not required for correctness, but an open connection keeps the database's
// pending writes visible to a later open in the same page only if it stays open; a
// worker that is replaced mid-run should hand the database back rather than leave a
// connection behind that a new worker would then race.
func (i *IndexedDB) Close() error {
	if i.db.IsUndefined() {
		return nil
	}

	i.db.Call("close")
	i.db = js.Undefined()

	return nil
}

// NewIndexedDB returns a handle; the database is opened on first use.
func NewIndexedDB(database, storeName string) *IndexedDB {
	return &IndexedDB{Database: database, Store: storeName}
}

// open opens the database once.
func (i *IndexedDB) open(ctx context.Context) (js.Value, error) {
	i.once.Do(func() {
		request := js.Global().Get("indexedDB").Call("open", i.Database, 1)

		// Create the object store on first upgrade.
		request.Set("onupgradeneeded", js.FuncOf(func(this js.Value, args []js.Value) any {
			event := args[0]
			database := event.Get("target").Get("result")

			if !database.Get("objectStoreNames").Call("contains", i.Store).Bool() {
				database.Call("createObjectStore", i.Store)
			}

			return nil
		}))

		done := make(chan struct{})

		request.Set("onsuccess", js.FuncOf(func(this js.Value, args []js.Value) any {
			i.db = args[0].Get("target").Get("result")
			close(done)

			return nil
		}))

		request.Set("onerror", js.FuncOf(func(this js.Value, args []js.Value) any {
			i.err = fmt.Errorf("indexeddb: %v", args[0].Get("target").Get("error").Get("message").String())
			close(done)

			return nil
		}))

		<-done
	})

	return i.db, i.err
}

// store runs one transaction against the object store.
//
// `operation` receives the store and returns the request whose result is wanted; a nil
// result means the caller does not need one.
func (i *IndexedDB) store(
	ctx context.Context, mode string, operation func(store js.Value) js.Value,
) (js.Value, error) {
	db, err := i.open(ctx)

	if err != nil {
		return js.Undefined(), err
	}

	transaction := db.Call("transaction", i.Store, mode)
	store := transaction.Call("objectStore", i.Store)

	request := operation(store)

	if request.IsUndefined() || request.IsNull() {
		return js.Undefined(), nil
	}

	done := make(chan struct{})
	finished := sync.Once{}
	finish := func() { finished.Do(func() { close(done) }) }

	var (
		result js.Value
		failed error
	)

	//
	// The request callbacks only record what happened. The transaction's oncomplete is
	// what says the write committed: IndexedDB rolls a readwrite transaction back as a
	// whole, and a quota abort at commit is not visible from the request that succeeded.
	// Waiting on the request alone reported that abort as success.
	//
	request.Set("onsuccess", js.FuncOf(func(this js.Value, args []js.Value) any {
		result = args[0].Get("target").Get("result")

		return nil
	}))

	request.Set("onerror", js.FuncOf(func(this js.Value, args []js.Value) any {
		failed = indexedDBFailure(args[0])

		return nil
	}))

	transaction.Set("oncomplete", js.FuncOf(func(this js.Value, args []js.Value) any {
		finish()

		return nil
	}))

	transaction.Set("onabort", js.FuncOf(func(this js.Value, args []js.Value) any {
		if failed == nil {
			failed = indexedDBFailure(args[0])
		}

		finish()

		return nil
	}))

	<-done

	return result, failed
}

// indexedDBFailure renders a request's or a transaction's failure.
func indexedDBFailure(event js.Value) error {
	target := event.Get("target")

	if message := target.Get("error"); !message.IsUndefined() && !message.IsNull() {
		return fmt.Errorf("indexeddb: %v", message.Get("message").String())
	}

	return fmt.Errorf("indexeddb: the transaction did not commit")
}

// Get implements KV.
func (i *IndexedDB) Get(ctx context.Context, key string) ([]byte, bool, error) {
	result, err := i.store(ctx, "readonly", func(store js.Value) js.Value {
		return store.Call("get", key)
	})

	if err != nil {
		return nil, false, err
	}

	if result.IsUndefined() || result.IsNull() {
		return nil, false, nil
	}

	buffer := js.Global().Get("Uint8Array").New(result)

	decoded := make([]byte, buffer.Length())
	js.CopyBytesToGo(decoded, buffer)

	return decoded, true, nil
}

// Put implements KV.
func (i *IndexedDB) Put(ctx context.Context, key string, value []byte) error {
	buffer := js.Global().Get("Uint8Array").New(len(value))
	js.CopyBytesToJS(buffer, value)

	_, err := i.store(ctx, "readwrite", func(store js.Value) js.Value {
		return store.Call("put", buffer, key)
	})

	return err
}

// Delete implements KV.
func (i *IndexedDB) Delete(ctx context.Context, key string) error {
	_, err := i.store(ctx, "readwrite", func(store js.Value) js.Value {
		return store.Call("delete", key)
	})

	return err
}

// ReplaceAll implements KV.
//
// One readwrite transaction: clear the store, put every entry, and wait for the
// transaction itself to complete. Waiting on a per-request callback would be wrong here
// even though every individual put succeeded: IndexedDB rolls a transaction back as a
// whole, and only `oncomplete` says it committed. A partial restore would leave a store
// whose header and verifier disagree with its records, which is unrecoverable from inside
// the client.
func (i *IndexedDB) ReplaceAll(ctx context.Context, entries map[string][]byte) error {
	db, err := i.open(ctx)

	if err != nil {
		return err
	}

	transaction := db.Call("transaction", i.Store, "readwrite")
	store := transaction.Call("objectStore", i.Store)

	store.Call("clear")

	for key, value := range entries {
		buffer := js.Global().Get("Uint8Array").New(len(value))
		js.CopyBytesToJS(buffer, value)

		store.Call("put", buffer, key)
	}

	done := make(chan struct{})

	var failed error

	transaction.Set("oncomplete", js.FuncOf(func(this js.Value, args []js.Value) any {
		close(done)

		return nil
	}))

	failure := func(event js.Value) any {
		target := event.Get("target")

		if message := target.Get("error"); !message.IsUndefined() && !message.IsNull() {
			failed = fmt.Errorf("indexeddb: %v", message.Get("message").String())
		} else {
			failed = fmt.Errorf("indexeddb: the replace transaction did not commit")
		}

		close(done)

		return nil
	}

	transaction.Set("onerror", js.FuncOf(func(this js.Value, args []js.Value) any {
		return failure(args[0])
	}))

	transaction.Set("onabort", js.FuncOf(func(this js.Value, args []js.Value) any {
		return failure(args[0])
	}))

	<-done

	return failed
}

// Keys implements KV.
func (i *IndexedDB) Keys(ctx context.Context, prefix string) ([]string, error) {
	result, err := i.store(ctx, "readonly", func(store js.Value) js.Value {
		return store.Call("getAllKeys")
	})

	if err != nil {
		return nil, err
	}

	if result.IsUndefined() || result.IsNull() {
		return nil, nil
	}

	length := result.Length()
	keys := make([]string, 0, length)

	for index := 0; index < length; index++ {
		key := result.Index(index).String()

		if len(key) >= len(prefix) && key[:len(prefix)] == prefix {
			keys = append(keys, key)
		}
	}

	sortStrings(keys)

	return keys, nil
}

// WebSocket is a Conn over the browser's WebSocket.
//
// It is the relay seam: the nostr client speaks frames to this, and the browser
// provides the socket. Messages arrive as events, so reads are queued on a channel that
// the Go side drains.
type WebSocket struct {
	socket  js.Value
	inbound chan []byte
	closed  chan struct{}
	once    sync.Once
	err     error
}

// liveSockets counts the sockets this worker opened and has not closed.
//
// It exists because the browser has its own limits: a client that leaks a connection per
// operation eventually cannot open one, and the failure looks like a relay that never
// answers. The count is reported when an open times out, which is the moment the question
// is asked.
var liveSockets int32

// DialWebSocket opens one connection.
//
// The connection is awaited before returning, because a caller that gets a Conn has to
// be able to send immediately: a relay that is unreachable must fail here, where the
// error names the relay, rather than as a mysterious send failure later.
func DialWebSocket(ctx context.Context, url string) (*WebSocket, error) {
	//
	// Retries, and only for an open that never reported itself.
	//
	// A browser can drop a socket's open event: the connection is made, the handlers are
	// attached, and no callback arrives, which from here looks exactly like a relay that is
	// not answering. It was measured on this client: most attempts open in ten milliseconds
	// and an occasional one reports nothing for the whole deadline, against a relay that
	// Node opens in two milliseconds from the same container. A websocket connect has no
	// side effects, so another socket is a new chance at the same thing — and the attempts
	// are bounded, because a relay that is genuinely unreachable has to fail here rather
	// than hold the command that asked.
	//
	for attempt := 1; attempt <= silentOpenAttempts; attempt++ {
		conn, err := dialOnce(ctx, url, openDeadline)

		if err == nil {
			return conn, nil
		}

		if !errors.Is(err, errOpenSilent) {
			return nil, err
		}

		println("websocket: " + url + " did not report an open in " + openDeadline.String() +
			"; attempt " + strconv.Itoa(attempt) + " of " + strconv.Itoa(silentOpenAttempts))
	}

	return nil, fmt.Errorf(
		"websocket: %s did not report an open in %d attempts of %s",
		url, silentOpenAttempts, openDeadline)
}

// silentOpenAttempts is how many sockets one dial may open while the browser drops the open
// event.
//
// It is patience, not a retry budget for a dead relay: six attempts is thirty seconds, which is
// the scale of the relay's own stall measured on this harness — a publish that broadcasts to a
// slow subscriber holds the accept loop for around fifteen seconds, and the market command that
// asked is the one that fails if the dials give up first. A relay that is genuinely down still
// fails here, with a sentence, before the caller's own timeout.
const silentOpenAttempts = 6

// openDeadline is how long one socket may stay silent before it is abandoned.
//
// It is short on purpose: an open that has not happened in seconds will not happen, and the
// wait it would otherwise consume belongs to the command that asked.
const openDeadline = 5 * time.Second

// errOpenSilent reports a socket that never said anything about opening.
var errOpenSilent = errors.New("websocket: the browser did not report an open")

// dialOnce opens one socket and waits for its open, its failure or the open deadline.
func dialOnce(ctx context.Context, url string, open time.Duration) (*WebSocket, error) {
	socket := js.Global().Get("WebSocket").New(url)

	atomic.AddInt32(&liveSockets, 1)

	conn := &WebSocket{
		socket:  socket,
		inbound: make(chan []byte, 64),
		closed:  make(chan struct{}),
	}

	opened := make(chan struct{})

	socket.Set("onopen", js.FuncOf(func(this js.Value, args []js.Value) any {
		close(opened)

		return nil
	}))

	socket.Set("onmessage", js.FuncOf(func(this js.Value, args []js.Value) any {
		frame, err := inboundFrame(args[0])

		if err != nil {
			conn.fail(err)
			conn.shutdown()

			return nil
		}

		select {
		case conn.inbound <- frame:
		case <-conn.closed:
		default:
			// A full queue means the consumer is not reading; dropping the frame is
			// reported rather than blocking the JavaScript thread.
			conn.fail(fmt.Errorf("websocket: inbound queue is full"))
		}

		return nil
	}))

	socket.Set("onclose", js.FuncOf(func(this js.Value, args []js.Value) any {
		conn.fail(fmt.Errorf("websocket: closed by the relay"))
		conn.shutdown()

		return nil
	}))

	socket.Set("onerror", js.FuncOf(func(this js.Value, args []js.Value) any {
		conn.fail(fmt.Errorf("websocket: the relay reported an error"))
		conn.shutdown()

		return nil
	}))

	//
	// The deadline is its own case, not a call to close() that waits for onclose.
	//
	// Closing a socket that is still connecting does not reliably fire its close event: it
	// was measured here, and it is the difference between a command that reports a relay it
	// could not reach and a command that never returns at all. The browser's callback is not
	// something this side can wait on, so the timer says so itself.
	//
	deadlineHit := make(chan struct{})

	var silent int32

	deadline := time.AfterFunc(open, func() {
		atomic.StoreInt32(&silent, 1)
		socket.Call("close")
		close(deadlineHit)
	})

	defer deadline.Stop()

	select {
	case <-opened:
		return conn, nil
	case <-deadlineHit:
		atomic.AddInt32(&liveSockets, -1)

		return nil, errOpenSilent
	case <-conn.closed:
		return nil, conn.failure()
	case <-ctx.Done():
		socket.Call("close")
		atomic.AddInt32(&liveSockets, -1)

		return nil, ctx.Err()
	}
}

// fail records the first failure.
func (w *WebSocket) fail(err error) {
	if w.err == nil {
		w.err = err
	}
}

// failure returns the recorded error, or a generic one.
func (w *WebSocket) failure() error {
	if w.err != nil {
		return w.err
	}

	return fmt.Errorf("websocket: closed")
}

// shutdown closes the inbound channel exactly once.
func (w *WebSocket) shutdown() {
	w.once.Do(func() {
		close(w.closed)
		atomic.AddInt32(&liveSockets, -1)
	})
}

// Send implements nostr.Conn.
func (w *WebSocket) Send(ctx context.Context, payload string) error {
	select {
	case <-w.closed:
		return w.failure()
	default:
	}

	w.socket.Call("send", payload)

	return nil
}

// jsStringLength is JavaScript's own length property. syscall/js cannot read it off a
// string primitive (its Get panics on a non-object), and converting the frame to a Go
// string first is the copy this check exists to avoid.
var jsStringLength = js.Global().Call("eval", "(s) => s.length")

// inboundFrame returns the bytes of one MessageEvent, refusing a frame above the cap the
// host reader applies.
//
// A relay chooses the frame size, and a browser string of two gigabytes is already in the
// heap before this code runs; converting it to a byte slice doubles it. The length is read
// on the JavaScript side, where it is a field, before any copy.
func inboundFrame(event js.Value) ([]byte, error) {
	data := event.Get("data")

	if data.Type() == js.TypeString && jsStringLength.Invoke(data).Int() > maxFrameBytes {
		return nil, fmt.Errorf(
			"websocket: the relay sent a frame above the %d-byte limit", maxFrameBytes,
		)
	}

	return []byte(data.String()), nil
}

// Receive implements nostr.Conn.
func (w *WebSocket) Receive(ctx context.Context) (string, error) {
	select {
	case frame := <-w.inbound:
		return string(frame), nil
	case <-w.closed:
		return "", w.failure()
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Close implements nostr.Conn.
func (w *WebSocket) Close() error {
	w.socket.Call("close")
	w.shutdown()

	return nil
}

// Fetch is the browser implementation of rpc.Transport: a POST over fetch.
//
// The node credentials never enter the browser: this talks to the app server's proxy,
// which holds them. That is why there is no user or password here.
type Fetch struct {
	// URL is the proxy endpoint.
	URL string
	// Timeout bounds one request.
	Timeout time.Duration
}

// GetBytes fetches a URL with the browser's own fetch and returns the status and the body.
//
// It is for the block service, which answers a raw block and not a JSON-RPC envelope: the
// worker needs the bytes and the status, because a 404 is a cache miss that sends the client
// to the tunnel and anything else is a broken service. A body larger than max is refused
// rather than buffered.
func GetBytes(ctx context.Context, address string, timeout time.Duration, max int) (int, []byte, error) {
	if address == "" {
		return 0, nil, fmt.Errorf("fetch: no URL")
	}

	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	controller := js.Global().Get("AbortController").New()
	signal := controller.Get("signal")

	cancel := time.AfterFunc(timeout, func() { controller.Call("abort") })
	defer cancel.Stop()

	options := js.Global().Get("Object").New()
	options.Set("method", "GET")
	options.Set("signal", signal)

	response := make(chan js.Value, 1)
	failure := make(chan error, 1)

	js.Global().Call("fetch", address, options).Call("then",
		js.FuncOf(func(this js.Value, args []js.Value) any {
			response <- args[0]

			return nil
		}),
	).Call("catch", js.FuncOf(func(this js.Value, args []js.Value) any {
		failure <- fmt.Errorf("fetch: %v (%s)", args[0].Call("toString").String(), address)

		return nil
	}))

	var got js.Value

	select {
	case err := <-failure:
		return 0, nil, err
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case got = <-response:
	}

	status := got.Get("status").Int()

	raw, err := readFetchBody(got, max)

	if err != nil {
		if status == 200 {
			return status, nil, err
		}

		// A refusal's body is a short sentence, and a failure to read it does not change the
		// status the caller acts on.
		return status, nil, nil
	}

	if len(raw) > max {
		return status, nil, fmt.Errorf("fetch: %s answered %d bytes, limit %d", address, len(raw), max)
	}

	return status, raw, nil
}

// NewTransport returns the browser's transport for one JSON-RPC endpoint.
//
// Credentials are accepted and dropped on purpose: a page reaches the chains through
// the app server's proxy, which holds them, so a password that arrived here would be a
// secret in the one place that cannot keep one. The parameter exists so this has the
// same signature as the host factory and the chain package does not branch.
func NewTransport(url, user, password string, timeout time.Duration) rpc.Transport {
	return &Fetch{URL: url, Timeout: timeout}
}

// Do implements rpc.Transport.
func (f *Fetch) Do(ctx context.Context, body []byte) ([]byte, error) {
	if f.URL == "" {
		return nil, fmt.Errorf("fetch: no proxy URL configured")
	}

	controller := js.Global().Get("AbortController").New()
	signal := controller.Get("signal")

	timeout := f.Timeout

	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	cancel := time.AfterFunc(timeout, func() { controller.Call("abort") })
	defer cancel.Stop()

	buffer := js.Global().Get("Uint8Array").New(len(body))
	js.CopyBytesToJS(buffer, body)

	//
	// Log the attempt. A fetch that fails with a bare "TypeError: NetworkError" is
	// the browser's summary of a refusal it will not explain: a CSP violation, a
	// mixed-content block, a connection reset and a CORS preflight failure are all
	// that one string. The URL is what makes them distinguishable, and without it
	// the console reads as if the node were down.
	//
	location := js.Global().Get("location")

	JSConsole{}.Log("fetch: POST " + f.URL +
		" | page origin " + location.Get("origin").String() +
		" protocol " + location.Get("protocol").String() +
		" secure " + boolString(js.Global().Get("isSecureContext")))

	options := js.Global().Get("Object").New()
	options.Set("method", "POST")
	options.Set("body", buffer)
	options.Set("signal", signal)
	options.Set("headers", js.Global().Get("Object").New())
	options.Get("headers").Set("Content-Type", "application/json")

	response := make(chan js.Value, 1)
	failure := make(chan error, 1)

	js.Global().Call("fetch", f.URL, options).Call("then",
		js.FuncOf(func(this js.Value, args []js.Value) any {
			response <- args[0]

			return nil
		}),
	).Call("catch", js.FuncOf(func(this js.Value, args []js.Value) any {
		failure <- fmt.Errorf("fetch: %v (%s)", args[0].Call("toString").String(), f.URL)

		return nil
	}))

	select {
	case err := <-failure:
		return nil, err
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-response:
		//
		// The status decides first. A host that serves no RPC endpoint answers 405 to
		// every POST with an empty body, and reading that body first turns an
		// unambiguous "there is no proxy here" into a JSON parse failure that the retry
		// policy treats as transient: three round trips and several seconds spent
		// confirming what the first status line already said.
		//
		if status := result.Get("status").Int(); status >= 400 {
			return nil, httpStatusError(status, f.URL)
		}

		return readFetchBody(result, maxFrameBytes)
	}
}

// httpStatusError turns a non-success response status into the error the retry policy
// will act on: permanent for a refusal no retry can change, transient for a server that
// is having a bad moment.
func httpStatusError(status int, url string) error {
	message := fmt.Sprintf("rpc: node returned HTTP %d (%s)", status, url)

	switch {
	case status == 401:
		return fmt.Errorf("rpc: node rejected the credentials (401) (%s)", url)
	case status == 403:
		return fmt.Errorf("rpc: node refused the request (403) (%s)", url)
	case status == 405 || status == 404:
		return rpc.Permanent(fmt.Errorf(
			"rpc: no RPC proxy at %s (HTTP %d); this deployment serves no /rpc/ "+
				"endpoint, so the wallet is in node mode against a static host", url, status))
	case status >= 500:
		return rpc.Transient(fmt.Errorf("%s", message))
	default:
		return fmt.Errorf("%s", message)
	}
}

// readFetchBody reads a fetch response body into bytes.
func readFetchBody(response js.Value, max int) ([]byte, error) {
	body := response.Get("body")

	if body.IsUndefined() || body.IsNull() {
		return nil, nil
	}

	reader := body.Call("getReader")
	buffer := make([]byte, 0, 64*1024)

	for {
		chunk := make(chan js.Value, 1)
		failure := make(chan error, 1)

		reader.Call("read").Call("then",
			js.FuncOf(func(this js.Value, args []js.Value) any {
				chunk <- args[0]

				return nil
			}),
		).Call("catch", js.FuncOf(func(this js.Value, args []js.Value) any {
			failure <- fmt.Errorf("fetch: %v", args[0].Call("toString").String())

			return nil
		}))

		select {
		case err := <-failure:
			return nil, err
		case result := <-chunk:
			if result.Get("done").Bool() {
				return buffer, nil
			}

			value := result.Get("value")

			//
			// arrayBuffer would buffer the whole body before Go saw a byte, so a
			// peer-supplied URL could exhaust the wasm heap before the size check.
			// The chunks are read and cancelled at the limit instead.
			//
			if value.Length() > max-len(buffer) {
				reader.Call("cancel")

				return nil, fmt.Errorf("fetch: the body is larger than %d bytes", max)
			}

			part := js.Global().Get("Uint8Array").New(value)

			if part.Length() == 0 {
				continue
			}

			appended := make([]byte, part.Length())
			js.CopyBytesToGo(appended, part)

			buffer = append(buffer, appended...)
		}
	}
}

// readRandom fills p from WebCrypto.
//
// A wasm build's crypto/rand is routed through the runtime's entropy source, which is
// not a guarantee this code can make about the browser; WebCrypto is. The key that
// protects a swap's secret is derived from a passphrase, but the nonces that make two
// seals differ come from here.
func readRandom(p []byte) (int, error) {
	buffer := js.Global().Get("Uint8Array").New(len(p))

	js.Global().Get("crypto").Call("getRandomValues", buffer)

	js.CopyBytesToGo(p, buffer)

	return len(p), nil
}

// boolString renders a JS boolean for a log line.
func boolString(value js.Value) string {
	if value.Type() == js.TypeBoolean && value.Bool() {
		return "true"
	}

	return "false"
}
