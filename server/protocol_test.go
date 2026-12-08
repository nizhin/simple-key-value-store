package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

// Client-side helpers: the encoding the benchmark client performs, written
// in Go so the tests can talk to the server.

// appendRequest encodes one request onto dst. value is ignored for GET.
func appendRequest(dst []byte, op byte, key, value []byte) []byte {
	dst = append(dst, op)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(key)))
	dst = append(dst, key...)
	if op == OpSet {
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(value)))
		dst = append(dst, value...)
	}
	return dst
}

// readResponse reads the response to a request with the given op.
func readResponse(r *bufio.Reader, op byte) (status byte, value []byte, err error) {
	status, err = r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if op != OpGet || status != StatusOK {
		return status, nil, nil
	}
	var n [4]byte
	if _, err = io.ReadFull(r, n[:]); err != nil {
		return 0, nil, err
	}
	value = make([]byte, binary.BigEndian.Uint32(n[:]))
	_, err = io.ReadFull(r, value)
	return status, value, err
}

func readerOf(b []byte) *requestReader {
	return newRequestReader(bufio.NewReader(bytes.NewReader(b)))
}

// The exact bytes on the wire. The Python client must produce the same.
func TestRequestWireFormat(t *testing.T) {
	set := appendRequest(nil, OpSet, []byte("ab"), []byte("xyz"))
	wantSet := []byte{0x01, 0x00, 0x02, 'a', 'b', 0x00, 0x00, 0x00, 0x03, 'x', 'y', 'z'}
	if !bytes.Equal(set, wantSet) {
		t.Errorf("SET encodes as % x, want % x", set, wantSet)
	}
	get := appendRequest(nil, OpGet, []byte("ab"), nil)
	wantGet := []byte{0x02, 0x00, 0x02, 'a', 'b'}
	if !bytes.Equal(get, wantGet) {
		t.Errorf("GET encodes as % x, want % x", get, wantGet)
	}
}

func TestResponseWireFormat(t *testing.T) {
	var buf bytes.Buffer
	w := bufio.NewWriter(&buf)
	writeStatus(w, StatusOK)
	writeStatus(w, StatusNotFound)
	writeValue(w, []byte("xyz"))
	writeValue(w, []byte{})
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
		stream = appendRequest(stream, r.op, []byte(r.key), []byte(r.value))
	}

	rr := readerOf(stream)
	for i, want := range reqs {
		op, key, value, err := rr.next()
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
	if _, _, _, err := rr.next(); err != io.EOF {
		t.Errorf("after the last request: got %v, want io.EOF", err)
	}
}

// A connection that closes partway through a request is reported as
// io.ErrUnexpectedEOF; one that closes between requests as io.EOF.
func TestRequestTruncated(t *testing.T) {
	frames := map[string][]byte{
		"SET": appendRequest(nil, OpSet, []byte("key"), []byte("value")),
		"GET": appendRequest(nil, OpGet, []byte("key"), nil),
	}
	for name, frame := range frames {
		if _, _, _, err := readerOf(nil).next(); err != io.EOF {
			t.Errorf("%s, 0 bytes: got %v, want io.EOF", name, err)
		}
		for n := 1; n < len(frame); n++ {
			_, _, _, err := readerOf(frame[:n]).next()
			if err != io.ErrUnexpectedEOF {
				t.Errorf("%s cut to %d of %d bytes: got %v, want io.ErrUnexpectedEOF", name, n, len(frame), err)
			}
		}
	}
}

func TestRequestUnknownOp(t *testing.T) {
	for _, op := range []byte{0, 3, 255} {
		_, _, _, err := readerOf([]byte{op, 0, 1, 'k'}).next()
		if !errors.Is(err, errUnknownOp) {
			t.Errorf("op %d: got %v, want errUnknownOp", op, err)
		}
	}
}

// An oversized length prefix is rejected before anything is allocated.
func TestRequestValueTooLarge(t *testing.T) {
	frame := []byte{OpSet, 0, 1, 'k'}
	frame = binary.BigEndian.AppendUint32(frame, MaxValueLen+1)
	if _, _, _, err := readerOf(frame).next(); !errors.Is(err, errValueTooLarge) {
		t.Errorf("got %v, want errValueTooLarge", err)
	}

	// Exactly MaxValueLen is allowed.
	frame = appendRequest(nil, OpSet, []byte("k"), make([]byte, MaxValueLen))
	if _, _, v, err := readerOf(frame).next(); err != nil || len(v) != MaxValueLen {
		t.Errorf("value of MaxValueLen: got len %d, err %v", len(v), err)
	}
}
