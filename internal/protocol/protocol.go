// Package protocol is the wire format shared by the server and the client.
// Integers are big-endian; each request gets exactly one response.
//
//	Request:  op u8 | key_len u16 | key | [SET only: val_len u32 | value]
//	Response: status u8 | [GET with status OK only: val_len u32 | value]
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
	StatusNotFound byte = 1
	StatusErr      byte = 2 // malformed request; the server then closes the connection
)

// MaxValueLen caps values so a corrupt length can't force a huge allocation.
const MaxValueLen = 1 << 20

var (
	ErrUnknownOp     = errors.New("protocol: unknown op")
	ErrValueTooLarge = errors.New("protocol: value too large")
)

// RequestReader decodes requests from one connection into a reused buffer,
// so decoding allocates nothing once the buffer has grown.
type RequestReader struct {
	r   *bufio.Reader
	hdr [4]byte
	buf []byte // key and value of the current request
}

func NewRequestReader(r *bufio.Reader) *RequestReader {
	return &RequestReader{r: r, buf: make([]byte, 0, 512)}
}

// Next reads one request. key and value are only valid until the next call;
// value is nil for GET. Returns io.EOF on a clean close between requests.
func (rr *RequestReader) Next() (op byte, key, value []byte, err error) {
	if _, err = io.ReadFull(rr.r, rr.hdr[:3]); err != nil {
		return 0, nil, nil, err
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

	if err = readBody(rr.r, rr.hdr[:4]); err != nil {
		return 0, nil, nil, err
	}
	valLen := binary.BigEndian.Uint32(rr.hdr[:4])
	if valLen > MaxValueLen {
		return 0, nil, nil, ErrValueTooLarge
	}
	rr.buf = slices.Grow(rr.buf, int(valLen))[:keyLen+int(valLen)] // keeps the key bytes
	if err = readBody(rr.r, rr.buf[keyLen:]); err != nil {
		return 0, nil, nil, err
	}
	return op, rr.buf[:keyLen], rr.buf[keyLen:], nil
}

// WriteStatus writes a status-only response.
func WriteStatus(w *bufio.Writer, status byte) error {
	return w.WriteByte(status)
}

// WriteValue writes a GET hit: StatusOK, the value length, the value.
func WriteValue(w *bufio.Writer, value []byte) error {
	// Build the header in the writer's spare buffer to avoid an allocation.
	hdr := w.AvailableBuffer()
	hdr = append(hdr, StatusOK)
	hdr = binary.BigEndian.AppendUint32(hdr, uint32(len(value)))
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(value)
	return err
}

// AppendRequest encodes one request onto dst (value is ignored for GET).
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

// ReadResponse reads the response to a request with the given op. A GET
// value is read into buf (grown if needed) and is valid until buf is reused.
func ReadResponse(r *bufio.Reader, op byte, buf []byte) (status byte, value []byte, err error) {
	status, err = r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if op != OpGet || status != StatusOK {
		return status, nil, nil
	}
	// Peek instead of a local [4]byte, which would escape to the heap.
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

// readBody reads the middle of a message, where any EOF means truncation.
func readBody(r io.Reader, p []byte) error {
	_, err := io.ReadFull(r, p)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
