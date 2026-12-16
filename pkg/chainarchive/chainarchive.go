// Package chainarchive moves one chain's light-client store between machines.
//
// A head that has followed a chain for a while holds every header, every filter
// header and every compact filter it has verified. None of that is private: the
// chain is public, the filters are committed to by the headers, and a snapshot is
// the same data any peer would serve again. That is what makes it shareable: one
// person can hand another a chain snapshot and the second head starts at the
// first one's tip instead of downloading a chain from scratch.
//
// The archive is deliberately backend-neutral. It is captured from and applied
// to a neutrino.Store, so the IndexedDB store, a future OPFS store and the native
// file store all produce the same bytes. Applying requires an empty store: a
// merge would have to prove the two stores share every header below the shorter
// tip, and a restore that quietly kept a different chain at height N would be
// worse than one that refused.
package chainarchive

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"git.smesh.lol/nostrino/pkg/btcwire"
	"git.smesh.lol/nostrino/pkg/crypto/chainhash"
	"git.smesh.lol/nostrino/pkg/neutrino"
)

// magic identifies the format and its version. A file that does not start with
// it is not an archive, which is what a restore checks before touching a store.
var magic = [8]byte{'B', 'S', 'C', 'H', 'A', 'I', 'N', 1}

// Limits. A chain snapshot is read from a file a person picked, so the decoder
// must not trust its counts: an archive that claims four billion headers would
// otherwise be a request to allocate four billion records before the first
// checksum is seen.
const (
	// MaxHeaders is well above the 4M headers a chain can hold for a century at
	// ten-minute blocks (roughly 5.2M in 100 years), and small enough that the
	// allocation it describes is bounded.
	MaxHeaders = 8_000_000
	// MaxFilterHeaders matches MaxHeaders: one per header.
	MaxFilterHeaders = 8_000_000
	// MaxFilters is the same bound for compact filters.
	MaxFilters = 8_000_000
	// MaxFilterBytes is the largest compact filter a block can produce at the
	// project's maximum block weight, with room to spare.
	MaxFilterBytes = 1 << 20
	// MaxChainName is the longest chain name a snapshot may carry.
	MaxChainName = 32
)

// Snapshot is one chain's store as bytes on the wire.
type Snapshot struct {
	// Chain is the application's name for the chain, "btc" or "blake".
	Chain string
	// Network is the profile the store was following, such as "regtest".
	Network string
	// Anchor is the trusted starting point the store was built on.
	Anchor neutrino.Anchor
	// Headers are the verified headers above the anchor.
	Headers []Header
	// FilterHeaders are the verified filter-header chain.
	FilterHeaders []FilterHeader
	// Filters are the verified compact filters, which may start after the
	// header tip because a wallet scans from its birthday.
	Filters []Filter
}

// Header is one serialized block header at its height.
type Header struct {
	Height uint32
	Raw    []byte
}

// FilterHeader is one link of the filter-header chain.
type FilterHeader struct {
	Height uint32
	Hash   chainhash.Hash
	Header chainhash.Hash
}

// Filter is one verified compact filter with the block it belongs to.
type Filter struct {
	Height     uint32
	BlockHash  chainhash.Hash
	FilterHash chainhash.Hash
	Data       []byte
}

// Enumerable is a store that can list its heights.
//
// The neutrino.Store interface is deliberately the minimum a client needs; the
// enumerators are on neutrino.Memory, and both provided stores embed it. A
// snapshot is read-only, so requiring them here keeps a backend that cannot be
// enumerated from silently producing an empty archive.
type Enumerable interface {
	neutrino.Store

	// HeaderHeights lists the stored header heights in ascending order.
	HeaderHeights() []uint32
	// FilterHeaderHeights lists the filter-header heights in ascending order.
	FilterHeaderHeights() []uint32
	// FilterHeights lists the filter heights in ascending order.
	FilterHeights() []uint32
}

// Capture reads a whole store into a snapshot.
//
// The store's own getters are safe to call while a sync is running; each one
// takes the store's lock, so the snapshot is a set of individually consistent
// reads rather than a transaction. That is enough: the archive records the
// heights it saw, and applying it to an empty store proves every link again.
func Capture(chain, network string, store Enumerable) (*Snapshot, error) {
	anchor, ok := store.Anchor()

	if !ok {
		return nil, errors.New("chain archive: the store has no anchor")
	}

	snapshot := &Snapshot{Chain: chain, Network: network, Anchor: anchor}

	headers := map[uint32]chainhash.Hash{}

	for _, height := range store.HeaderHeights() {
		header, ok := store.Header(height)

		if !ok {
			return nil, fmt.Errorf("chain archive: header %d disappeared", height)
		}

		raw := header.SerializeAll()
		snapshot.Headers = append(snapshot.Headers, Header{Height: height, Raw: raw})
		headers[height] = header.BlockHash()
	}

	for _, height := range store.FilterHeaderHeights() {
		hash, ok := store.FilterHash(height)
		header, hasHeader := store.FilterHeader(height)

		if !ok || !hasHeader {
			return nil, fmt.Errorf("chain archive: filter header %d disappeared", height)
		}

		snapshot.FilterHeaders = append(snapshot.FilterHeaders,
			FilterHeader{Height: height, Hash: hash, Header: header})
	}

	for _, height := range store.FilterHeights() {
		filter, ok := store.Filter(height)
		hash, hasHash := store.FilterHash(height)
		blockHash, hasBlock := headers[height]

		if !ok || !hasHash || !hasBlock {
			return nil, fmt.Errorf("chain archive: filter %d has no header", height)
		}

		snapshot.Filters = append(snapshot.Filters, Filter{
			Height: height, BlockHash: blockHash, FilterHash: hash, Data: filter,
		})
	}

	return snapshot, nil
}

// Counts describes a snapshot for an operator, without quoting any of its data.
func (s *Snapshot) Counts() string {
	return fmt.Sprintf("%d headers, %d filter headers, %d filters",
		len(s.Headers), len(s.FilterHeaders), len(s.Filters))
}

// Tip returns the highest header height in the snapshot.
func (s *Snapshot) Tip() uint32 {
	if len(s.Headers) == 0 {
		return s.Anchor.Height
	}

	return s.Headers[len(s.Headers)-1].Height
}

// Apply writes the snapshot into an empty store, verifying every link.
//
// It refuses a store that already has history rather than merging: the caller
// that means to replace a chain deletes it first, and that decision is visible
// at the call site instead of hidden in a restore that silently half-merges.
func (s *Snapshot) Apply(store neutrino.Store) error {
	if _, ok := store.Anchor(); ok {
		return errors.New("chain archive: the store is not empty")
	}

	if err := store.SetAnchor(s.Anchor); err != nil {
		return fmt.Errorf("chain archive: anchor: %w", err)
	}

	if err := applyHeaders(store, s.Headers); err != nil {
		return err
	}

	if err := applyFilterHeaders(store, s.FilterHeaders); err != nil {
		return err
	}

	for _, filter := range s.Filters {
		if err := store.PutFilter(
			filter.Height, filter.BlockHash, filter.FilterHash, filter.Data,
		); err != nil {
			return fmt.Errorf("chain archive: filter %d: %w", filter.Height, err)
		}
	}

	return nil
}

// Verify checks that the snapshot is a chain before a live store is cleared for
// it.
//
// Apply proves the same thing as it writes, but the caller has to empty the
// store first, so a snapshot that does not link used to leave the user with no
// chain at all. Every header must parse, sit one above the one before it, and
// name its predecessor; the first must link from the anchor.
func (s *Snapshot) Verify() error {
	if len(s.Headers) == 0 {
		return errors.New("chain archive: no headers")
	}

	prev := s.Anchor.BlockHash
	prevHeight := s.Anchor.Height

	for _, item := range s.Headers {
		if item.Height != prevHeight+1 {
			return fmt.Errorf(
				"chain archive: header %d does not follow %d", item.Height, prevHeight,
			)
		}

		var header btcwire.BlockHeader

		if err := header.DeserializeAny(item.Raw); err != nil {
			return fmt.Errorf("chain archive: header %d: %w", item.Height, err)
		}

		if header.PrevBlock != prev {
			return fmt.Errorf(
				"chain archive: header %d does not link to %s", item.Height, prev,
			)
		}

		prev = header.BlockHash()
		prevHeight = item.Height
	}

	return nil
}

// applyHeaders writes contiguous runs, because PutHeaders proves a run links to
// the tip once rather than per header.
func applyHeaders(store neutrino.Store, headers []Header) error {
	for start := 0; start < len(headers); {
		end := start + 1

		for end < len(headers) && headers[end].Height == headers[end-1].Height+1 {
			end++
		}

		batch := make([]btcwire.BlockHeader, 0, end-start)

		for _, item := range headers[start:end] {
			var header btcwire.BlockHeader

			if err := header.DeserializeAny(item.Raw); err != nil {
				return fmt.Errorf("chain archive: header %d: %w", item.Height, err)
			}

			batch = append(batch, header)
		}

		if err := store.PutHeaders(headers[start].Height, batch); err != nil {
			return fmt.Errorf("chain archive: headers from %d: %w", headers[start].Height, err)
		}

		start = end
	}

	return nil
}

// applyFilterHeaders writes the filter-header chain the same way.
func applyFilterHeaders(store neutrino.Store, headers []FilterHeader) error {
	for start := 0; start < len(headers); {
		end := start + 1

		for end < len(headers) && headers[end].Height == headers[end-1].Height+1 {
			end++
		}

		hashes := make([]chainhash.Hash, 0, end-start)
		values := make([]chainhash.Hash, 0, end-start)

		for _, item := range headers[start:end] {
			hashes = append(hashes, item.Hash)
			values = append(values, item.Header)
		}

		if err := store.PutFilterHeaders(headers[start].Height, hashes, values); err != nil {
			return fmt.Errorf("chain archive: filter headers from %d: %w", headers[start].Height, err)
		}

		start = end
	}

	return nil
}

// Encode writes the archive in the package's binary format.
func (s *Snapshot) Encode(w io.Writer) error {
	writer := bufio.NewWriter(w)

	if _, err := writer.Write(magic[:]); err != nil {
		return err
	}

	if err := writeString(writer, s.Chain, MaxChainName); err != nil {
		return err
	}

	if err := writeString(writer, s.Network, MaxChainName); err != nil {
		return err
	}

	anchor := s.Anchor

	if err := binary.Write(writer, binary.BigEndian, anchor.Height); err != nil {
		return err
	}

	if _, err := writer.Write(anchor.BlockHash[:]); err != nil {
		return err
	}

	if err := binary.Write(writer, binary.BigEndian, anchor.FilterHeight); err != nil {
		return err
	}

	if _, err := writer.Write(anchor.FilterHeader[:]); err != nil {
		return err
	}

	if err := binary.Write(writer, binary.BigEndian, uint32(len(s.Headers))); err != nil {
		return err
	}

	for _, header := range s.Headers {
		if len(header.Raw) > MaxFilterBytes {
			return fmt.Errorf("chain archive: header %d is %d bytes", header.Height, len(header.Raw))
		}

		if err := binary.Write(writer, binary.BigEndian, header.Height); err != nil {
			return err
		}

		if err := writeBytes(writer, header.Raw); err != nil {
			return err
		}
	}

	if err := binary.Write(writer, binary.BigEndian, uint32(len(s.FilterHeaders))); err != nil {
		return err
	}

	for _, header := range s.FilterHeaders {
		if err := binary.Write(writer, binary.BigEndian, header.Height); err != nil {
			return err
		}

		if _, err := writer.Write(header.Hash[:]); err != nil {
			return err
		}

		if _, err := writer.Write(header.Header[:]); err != nil {
			return err
		}
	}

	if err := binary.Write(writer, binary.BigEndian, uint32(len(s.Filters))); err != nil {
		return err
	}

	for _, filter := range s.Filters {
		if len(filter.Data) > MaxFilterBytes {
			return fmt.Errorf("chain archive: filter %d is %d bytes", filter.Height, len(filter.Data))
		}

		if err := binary.Write(writer, binary.BigEndian, filter.Height); err != nil {
			return err
		}

		if _, err := writer.Write(filter.BlockHash[:]); err != nil {
			return err
		}

		if _, err := writer.Write(filter.FilterHash[:]); err != nil {
			return err
		}

		if err := binary.Write(writer, binary.BigEndian, uint32(len(filter.Data))); err != nil {
			return err
		}

		if _, err := writer.Write(filter.Data); err != nil {
			return err
		}
	}

	return writer.Flush()
}

// Decode reads an archive, refusing counts and lengths a chain cannot have.
func Decode(r io.Reader) (*Snapshot, error) {
	reader := bufio.NewReader(r)

	opening := make([]byte, len(magic))

	if _, err := io.ReadFull(reader, opening); err != nil {
		return nil, errors.New("chain archive: not a chain snapshot")
	}

	if string(opening) != string(magic[:]) {
		return nil, errors.New("chain archive: not a chain snapshot, or a newer version")
	}

	chain, err := readString(reader, MaxChainName)

	if err != nil {
		return nil, err
	}

	network, err := readString(reader, MaxChainName)

	if err != nil {
		return nil, err
	}

	snapshot := &Snapshot{Chain: chain, Network: network}

	if err := binary.Read(reader, binary.BigEndian, &snapshot.Anchor.Height); err != nil {
		return nil, fmt.Errorf("chain archive: anchor height: %w", err)
	}

	if _, err := io.ReadFull(reader, snapshot.Anchor.BlockHash[:]); err != nil {
		return nil, fmt.Errorf("chain archive: anchor hash: %w", err)
	}

	if err := binary.Read(reader, binary.BigEndian, &snapshot.Anchor.FilterHeight); err != nil {
		return nil, fmt.Errorf("chain archive: anchor filter height: %w", err)
	}

	if _, err := io.ReadFull(reader, snapshot.Anchor.FilterHeader[:]); err != nil {
		return nil, fmt.Errorf("chain archive: anchor filter header: %w", err)
	}

	count, err := readCount(reader, MaxHeaders)

	if err != nil {
		return nil, err
	}

	snapshot.Headers = make([]Header, 0, decodePrealloc(count))

	for index := 0; index < count; index++ {
		var height uint32

		if err := binary.Read(reader, binary.BigEndian, &height); err != nil {
			return nil, fmt.Errorf("chain archive: header %d height: %w", index, err)
		}

		raw, err := readBytes(reader, 1024)

		if err != nil {
			return nil, fmt.Errorf("chain archive: header %d: %w", index, err)
		}

		snapshot.Headers = append(snapshot.Headers, Header{Height: height, Raw: raw})
	}

	count, err = readCount(reader, MaxFilterHeaders)

	if err != nil {
		return nil, err
	}

	snapshot.FilterHeaders = make([]FilterHeader, 0, decodePrealloc(count))

	for index := 0; index < count; index++ {
		var header FilterHeader

		if err := binary.Read(reader, binary.BigEndian, &header.Height); err != nil {
			return nil, fmt.Errorf("chain archive: filter header %d height: %w", index, err)
		}

		if _, err := io.ReadFull(reader, header.Hash[:]); err != nil {
			return nil, fmt.Errorf("chain archive: filter header %d hash: %w", index, err)
		}

		if _, err := io.ReadFull(reader, header.Header[:]); err != nil {
			return nil, fmt.Errorf("chain archive: filter header %d value: %w", index, err)
		}

		snapshot.FilterHeaders = append(snapshot.FilterHeaders, header)
	}

	count, err = readCount(reader, MaxFilters)

	if err != nil {
		return nil, err
	}

	snapshot.Filters = make([]Filter, 0, decodePrealloc(count))

	for index := 0; index < count; index++ {
		var (
			filter Filter
			size   uint32
		)

		if err := binary.Read(reader, binary.BigEndian, &filter.Height); err != nil {
			return nil, fmt.Errorf("chain archive: filter %d height: %w", index, err)
		}

		if _, err := io.ReadFull(reader, filter.BlockHash[:]); err != nil {
			return nil, fmt.Errorf("chain archive: filter %d block hash: %w", index, err)
		}

		if _, err := io.ReadFull(reader, filter.FilterHash[:]); err != nil {
			return nil, fmt.Errorf("chain archive: filter %d filter hash: %w", index, err)
		}

		if err := binary.Read(reader, binary.BigEndian, &size); err != nil {
			return nil, fmt.Errorf("chain archive: filter %d size: %w", index, err)
		}

		if size > MaxFilterBytes {
			return nil, fmt.Errorf("chain archive: filter %d is %d bytes, above the %d limit",
				index, size, MaxFilterBytes)
		}

		filter.Data = make([]byte, size)

		if _, err := io.ReadFull(reader, filter.Data); err != nil {
			return nil, fmt.Errorf("chain archive: filter %d data: %w", index, err)
		}

		snapshot.Filters = append(snapshot.Filters, filter)
	}

	return snapshot, nil
}

func writeString(w io.Writer, value string, limit int) error {
	if len(value) > limit {
		return fmt.Errorf("chain archive: %q is longer than %d bytes", value, limit)
	}

	if err := binary.Write(w, binary.BigEndian, uint16(len(value))); err != nil {
		return err
	}

	_, err := io.WriteString(w, value)

	return err
}

func readString(r io.Reader, limit int) (string, error) {
	var size uint16

	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return "", fmt.Errorf("chain archive: name length: %w", err)
	}

	if int(size) > limit {
		return "", errors.New("chain archive: name is too long")
	}

	buffer := make([]byte, size)

	if _, err := io.ReadFull(r, buffer); err != nil {
		return "", fmt.Errorf("chain archive: name: %w", err)
	}

	return string(buffer), nil
}

func writeBytes(w io.Writer, value []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint16(len(value))); err != nil {
		return err
	}

	_, err := w.Write(value)

	return err
}

func readBytes(r io.Reader, limit int) ([]byte, error) {
	var size uint16

	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return nil, err
	}

	if int(size) > limit {
		return nil, errors.New("a record is too long")
	}

	buffer := make([]byte, size)

	if _, err := io.ReadFull(r, buffer); err != nil {
		return nil, err
	}

	return buffer, nil
}

// decodePrealloc bounds the capacity a count may reserve up front.
//
// The count is read before a single record is, so allocating it in full lets an
// eighty-byte file reserve hundreds of megabytes and fail on the first read. The slice
// still grows to the real count; it just has to prove the records exist as it does.
func decodePrealloc(count int) int {
	if count > decodePreallocRecords {
		return decodePreallocRecords
	}

	return count
}

// decodePreallocRecords is how many records one slice may reserve before any is read.
const decodePreallocRecords = 1024

func readCount(r io.Reader, limit int) (int, error) {
	var count uint32

	if err := binary.Read(r, binary.BigEndian, &count); err != nil {
		return 0, fmt.Errorf("chain archive: count: %w", err)
	}

	if int(count) > limit {
		return 0, fmt.Errorf("chain archive: %d records is above the %d limit", count, limit)
	}

	return int(count), nil
}
