// Package protocol is the wire format shared by the KV server and the
// benchmark client.
//
// Each request gets exactly one response. Integers are big-endian.
//
//	Request:  op u8 | key_len u16 | key | [SET only: val_len u32 | value]
//	Response: status u8 | [GET with status OK only: val_len u32 | value]
//
// Every variable-length field is preceded by its length, so both sides read
// exactly the bytes they need: no scanning for delimiters, no text to parse.
// This is most of the per-request saving over HTTP + JSON.
package protocol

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

// MaxValueLen caps a value, so a corrupt length prefix can't make either side
// allocate up to 4 GiB. Keys are capped at 64 KiB by their u16 prefix.
const MaxValueLen = 1 << 20

var (
	ErrUnknownOp     = errors.New("protocol: unknown op")
	ErrValueTooLarge = errors.New("protocol: value too large")
)

// ---- Server side: decode requests, encode responses ----

// RequestReader decodes the requests arriving on one connection.
//
// It reads every request into the same buffer, so once that buffer has grown
// to fit the largest request seen, decoding a request allocates nothing.
type RequestReader struct {
	r   *bufio.Reader
	hdr [4]byte // scratch space for the fixed-size header fields
	buf []byte  // key and value of the current request, back to back
}

func NewRequestReader(r *bufio.Reader) *RequestReader {
	return &RequestReader{r: r, buf: make([]byte, 0, 512)}
}

// Next reads one request. The returned key and value point into the reader's
// buffer and are only valid until the next call; anything that keeps them
// (the store) must copy them. value is nil for GET.
//
// Errors: io.EOF if the connection closed cleanly between two requests,
// io.ErrUnexpectedEOF if it closed partway through one, ErrUnknownOp or
// ErrValueTooLarge for a malformed request, or the connection's read error.
func (rr *RequestReader) Next() (op byte, key, value []byte, err error) {
	// op (1 byte) + key_len (2 bytes).
	if _, err = io.ReadFull(rr.r, rr.hdr[:3]); err != nil {
		return 0, nil, nil, err // io.EOF here means a clean close
	}
	op = rr.hdr[0]
	if op != OpSet && op != OpGet {
		return 0, nil, nil, ErrUnknownOp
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
		return 0, nil, nil, ErrValueTooLarge
	}
	// slices.Grow keeps the key bytes already in buf[:keyLen].
	rr.buf = slices.Grow(rr.buf, int(valLen))[:keyLen+int(valLen)]
	if err = readBody(rr.r, rr.buf[keyLen:]); err != nil {
		return 0, nil, nil, err
	}
	return op, rr.buf[:keyLen], rr.buf[keyLen:], nil
}

// WriteStatus writes a response that is only a status byte: every SET reply,
// a GET miss, or an error.
func WriteStatus(w *bufio.Writer, status byte) error {
	return w.WriteByte(status)
}

// WriteValue writes a GET hit: StatusOK, the value's length, then the value.
func WriteValue(w *bufio.Writer, value []byte) error {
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

// ---- Client side: encode requests, decode responses ----

// AppendRequest encodes one request onto dst and returns the extended slice.
// value is ignored for GET. Reusing dst across calls avoids allocations.
func AppendRequest(dst []byte, op byte, key, value []byte) []byte {
	dst = append(dst, op)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(key)))
	dst = append(dst, key...)
	if op == OpSet {
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(value)))
		dst = append(dst, value...)
	}
	return dst
}

// ReadResponse reads the response to a request with the given op. For a GET
// hit, the value is read into buf (grown if needed) and returned; it is only
// valid until buf is reused. Pass the returned value back in as buf (as
// value[:0]) to reuse its memory on the next call.
func ReadResponse(r *bufio.Reader, op byte, buf []byte) (status byte, value []byte, err error) {
	status, err = r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if op != OpGet || status != StatusOK {
		return status, nil, nil
	}
	// Read the length straight out of the reader's buffer. A local [4]byte
	// passed to io.ReadFull would escape to the heap: one allocation per GET.
	hdr, err := r.Peek(4)
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr)
	r.Discard(4)
	if n > MaxValueLen {
		return 0, nil, ErrValueTooLarge
	}
	value = slices.Grow(buf[:0], int(n))[:n]
	if err = readBody(r, value); err != nil {
		return 0, nil, err
	}
	return status, value, nil
}

// readBody reads len(p) bytes from the middle of a message. Running out of
// data here always means a truncated message, so a plain io.EOF (zero bytes
// read) is reported as io.ErrUnexpectedEOF too.
func readBody(r io.Reader, p []byte) error {
	_, err := io.ReadFull(r, p)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
