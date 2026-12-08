// Wire protocol shared by the server and the benchmark client.
//
// Each request gets exactly one response, and a client must read that response
// before it sends its next request (no pipelining). Integers are big-endian.
//
//	Request:  op u8 | key_len u16 | key | [SET only: val_len u32 | value]
//	Response: status u8 | [GET with status OK only: val_len u32 | value]
//
// Every variable-length field is preceded by its length, so both sides read
// exactly the bytes they need: no scanning for delimiters, no text to parse.
// This is most of the per-request saving over HTTP + JSON.

package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"slices"
)

// Request operations.
const (
	OpSet byte = 1
	OpGet byte = 2
)

// Response statuses.
const (
	StatusOK       byte = 0
	StatusNotFound byte = 1 // GET of a key that was never set
	StatusErr      byte = 2 // malformed request; the server closes the connection after sending it
)

// MaxValueLen caps a SET value, so a corrupt length prefix can't make the
// server allocate up to 4 GiB. Keys are capped at 64 KiB by their u16 prefix.
const MaxValueLen = 1 << 20

var (
	errUnknownOp     = errors.New("protocol: unknown op")
	errValueTooLarge = errors.New("protocol: value too large")
)

// requestReader decodes the requests arriving on one connection.
//
// It reads every request into the same buffer, so once that buffer has grown
// to fit the largest request seen, decoding a request allocates nothing.
type requestReader struct {
	r   *bufio.Reader
	hdr [4]byte // scratch space for the fixed-size header fields
	buf []byte  // key and value of the current request, back to back
}

func newRequestReader(r *bufio.Reader) *requestReader {
	return &requestReader{r: r, buf: make([]byte, 0, 512)}
}

// next reads one request. The returned key and value point into the reader's
// buffer and are only valid until the next call; anything that keeps them
// (the store) must copy them. value is nil for GET.
//
// Errors: io.EOF if the connection closed cleanly between two requests,
// io.ErrUnexpectedEOF if it closed partway through one, errUnknownOp or
// errValueTooLarge for a malformed request, or the connection's read error.
func (rr *requestReader) next() (op byte, key, value []byte, err error) {
	// op (1 byte) + key_len (2 bytes).
	if _, err = io.ReadFull(rr.r, rr.hdr[:3]); err != nil {
		return 0, nil, nil, err // io.EOF here means a clean close
	}
	op = rr.hdr[0]
	if op != OpSet && op != OpGet {
		return 0, nil, nil, errUnknownOp
	}
	keyLen := int(binary.BigEndian.Uint16(rr.hdr[1:3]))

	rr.buf = slices.Grow(rr.buf[:0], keyLen)[:keyLen]
	if err = readBody(rr.r, rr.buf); err != nil {
		return 0, nil, nil, err
	}
	if op == OpGet {
		return op, rr.buf, nil, nil
	}

	// SET: val_len (4 bytes) + value, stored right after the key.
	if err = readBody(rr.r, rr.hdr[:4]); err != nil {
		return 0, nil, nil, err
	}
	valLen := binary.BigEndian.Uint32(rr.hdr[:4])
	if valLen > MaxValueLen {
		return 0, nil, nil, errValueTooLarge
	}
	// slices.Grow keeps the key bytes already in buf[:keyLen].
	rr.buf = slices.Grow(rr.buf, int(valLen))[:keyLen+int(valLen)]
	if err = readBody(rr.r, rr.buf[keyLen:]); err != nil {
		return 0, nil, nil, err
	}
	return op, rr.buf[:keyLen], rr.buf[keyLen:], nil
}

// readBody reads len(p) bytes from the middle of a request. Running out of
// data here always means a truncated request, so a plain io.EOF (zero bytes
// read) is reported as io.ErrUnexpectedEOF too.
func readBody(r io.Reader, p []byte) error {
	_, err := io.ReadFull(r, p)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// writeStatus writes a response that is only a status byte: every SET reply,
// a GET miss, or an error.
func writeStatus(w *bufio.Writer, status byte) error {
	return w.WriteByte(status)
}

// writeValue writes a GET hit: StatusOK, the value's length, then the value.
func writeValue(w *bufio.Writer, value []byte) error {
	// Build the 5-byte header directly in the writer's free buffer space
	// (AvailableBuffer), so it doesn't need its own allocation per reply.
	hdr := w.AvailableBuffer()
	hdr = append(hdr, StatusOK)
	hdr = binary.BigEndian.AppendUint32(hdr, uint32(len(value)))
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(value)
	return err
}
