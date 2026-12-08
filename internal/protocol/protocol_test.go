package protocol

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

func readerOf(b []byte) *RequestReader {
	return NewRequestReader(bufio.NewReader(bytes.NewReader(b)))
}

// The exact bytes on the wire. Any client in any language must produce these.
func TestRequestWireFormat(t *testing.T) {
	set := AppendRequest(nil, OpSet, []byte("ab"), []byte("xyz"))
	wantSet := []byte{0x01, 0x00, 0x02, 'a', 'b', 0x00, 0x00, 0x00, 0x03, 'x', 'y', 'z'}
	if !bytes.Equal(set, wantSet) {
		t.Errorf("SET encodes as % x, want % x", set, wantSet)
	}
	get := AppendRequest(nil, OpGet, []byte("ab"), []byte("ignored"))
	wantGet := []byte{0x02, 0x00, 0x02, 'a', 'b'}
	if !bytes.Equal(get, wantGet) {
		t.Errorf("GET encodes as % x, want % x", get, wantGet)
	}
}

func TestResponseWireFormat(t *testing.T) {
	var buf bytes.Buffer
	w := bufio.NewWriter(&buf)
	WriteStatus(w, StatusOK)
	WriteStatus(w, StatusNotFound)
	WriteValue(w, []byte("xyz"))
	WriteValue(w, []byte{})
	w.Flush()
	want := []byte{
		0x00,                                        // SET reply
		0x01,                                        // GET miss
		0x00, 0x00, 0x00, 0x00, 0x03, 'x', 'y', 'z', // GET hit
		0x00, 0x00, 0x00, 0x00, 0x00, // GET hit, empty value
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("responses encode as % x, want % x", buf.Bytes(), want)
	}
}

// Several requests back to back on one stream decode one by one, including
// edge cases: empty key, longest key, empty value, binary bytes.
func TestRequestRoundTrip(t *testing.T) {
	type req struct {
		op         byte
		key, value string
	}
	reqs := []req{
		{OpSet, "key_1", "value_1"},
		{OpGet, "key_1", ""},
		{OpSet, "", "empty key"},
		{OpSet, "empty value", ""},
		{OpSet, strings.Repeat("k", 65535), strings.Repeat("v", 70000)}, // bigger than the initial buffer
		{OpSet, "bin\x00\xff", "\x00\x01\x02\xff"},
		{OpGet, "short", ""}, // shorter than the previous request: buffer reuse must not leak old bytes
	}
	var stream []byte
	for _, r := range reqs {
		stream = AppendRequest(stream, r.op, []byte(r.key), []byte(r.value))
	}

	rr := readerOf(stream)
	for i, want := range reqs {
		op, key, value, err := rr.Next()
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if op != want.op || string(key) != want.key || string(value) != want.value {
			t.Errorf("request %d: got op=%d key=%.20q value=%.20q, want op=%d key=%.20q value=%.20q",
				i, op, key, value, want.op, want.key, want.value)
		}
		if op == OpGet && value != nil {
			t.Errorf("request %d: GET returned a non-nil value", i)
		}
	}
	if _, _, _, err := rr.Next(); err != io.EOF {
		t.Errorf("after the last request: got %v, want io.EOF", err)
	}
}

// A connection that closes partway through a request is reported as
// io.ErrUnexpectedEOF; one that closes between requests as io.EOF.
func TestRequestTruncated(t *testing.T) {
	frames := map[string][]byte{
		"SET": AppendRequest(nil, OpSet, []byte("key"), []byte("value")),
		"GET": AppendRequest(nil, OpGet, []byte("key"), nil),
	}
	for name, frame := range frames {
		if _, _, _, err := readerOf(nil).Next(); err != io.EOF {
			t.Errorf("%s, 0 bytes: got %v, want io.EOF", name, err)
		}
		for n := 1; n < len(frame); n++ {
			_, _, _, err := readerOf(frame[:n]).Next()
			if err != io.ErrUnexpectedEOF {
				t.Errorf("%s cut to %d of %d bytes: got %v, want io.ErrUnexpectedEOF", name, n, len(frame), err)
			}
		}
	}
}

func TestRequestUnknownOp(t *testing.T) {
	for _, op := range []byte{0, 3, 255} {
		_, _, _, err := readerOf([]byte{op, 0, 1, 'k'}).Next()
		if !errors.Is(err, ErrUnknownOp) {
			t.Errorf("op %d: got %v, want ErrUnknownOp", op, err)
		}
	}
}

// An oversized length prefix is rejected before anything is allocated.
func TestRequestValueTooLarge(t *testing.T) {
	frame := []byte{OpSet, 0, 1, 'k'}
	frame = binary.BigEndian.AppendUint32(frame, MaxValueLen+1)
	if _, _, _, err := readerOf(frame).Next(); !errors.Is(err, ErrValueTooLarge) {
		t.Errorf("got %v, want ErrValueTooLarge", err)
	}

	// Exactly MaxValueLen is allowed.
	frame = AppendRequest(nil, OpSet, []byte("k"), make([]byte, MaxValueLen))
	if _, _, v, err := readerOf(frame).Next(); err != nil || len(v) != MaxValueLen {
		t.Errorf("value of MaxValueLen: got len %d, err %v", len(v), err)
	}
}

// ReadResponse decodes what WriteStatus and WriteValue produce, and reuses
// the caller's buffer.
func TestReadResponse(t *testing.T) {
	var stream bytes.Buffer
	w := bufio.NewWriter(&stream)
	WriteStatus(w, StatusOK)       // reply to a SET
	WriteValue(w, []byte("hello")) // GET hit
	WriteStatus(w, StatusNotFound) // GET miss
	WriteValue(w, []byte("hi"))    // GET hit, shorter value
	WriteStatus(w, StatusErr)      // error
	w.Flush()
	r := bufio.NewReader(&stream)

	type want struct {
		op, status byte
		value      string
	}
	buf := make([]byte, 0, 64)
	for i, wt := range []want{
		{OpSet, StatusOK, ""},
		{OpGet, StatusOK, "hello"},
		{OpGet, StatusNotFound, ""},
		{OpGet, StatusOK, "hi"},
		{OpGet, StatusErr, ""},
	} {
		status, value, err := ReadResponse(r, wt.op, buf)
		if err != nil || status != wt.status || string(value) != wt.value {
			t.Errorf("response %d: got status %d, value %q, err %v; want status %d, value %q",
				i, status, value, err, wt.status, wt.value)
		}
		if value != nil && &value[:1][0] != &buf[:1][0] {
			t.Errorf("response %d: value was not read into the caller's buffer", i)
		}
	}
	if _, _, err := ReadResponse(r, OpGet, buf); err != io.EOF {
		t.Errorf("after the last response: got %v, want io.EOF", err)
	}
}

func TestReadResponseTruncated(t *testing.T) {
	var stream bytes.Buffer
	w := bufio.NewWriter(&stream)
	WriteValue(w, []byte("hello"))
	w.Flush()
	full := stream.Bytes()
	for n := 1; n < len(full); n++ {
		_, _, err := ReadResponse(bufio.NewReader(bytes.NewReader(full[:n])), OpGet, nil)
		if err != io.ErrUnexpectedEOF {
			t.Errorf("cut to %d of %d bytes: got %v, want io.ErrUnexpectedEOF", n, len(full), err)
		}
	}
}
