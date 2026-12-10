//go:build linux

package server

import (
	"os"
	"strings"
	"testing"
	"time"

	"simple-key-value-store/internal/protocol"

	"simple-key-value-store/internal/store"
)

// KV_TEST_EPOLL=1 runs every server test against EpollServer instead.
func init() {
	if os.Getenv("KV_TEST_EPOLL") == "1" {
		newTestServer = func(st *store.Store) testServer {
			s, err := NewEpoll(st, 2)
			if err != nil {
				panic(err)
			}
			return s
		}
	}
}

// A request that arrives one byte at a time still gets exactly one reply.
func TestServerSplitRequest(t *testing.T) {
	addr := startServer(t)
	c := dial(t, addr)
	req := protocol.AppendRequest(nil, protocol.OpSet, []byte("split"), []byte("value"))
	for i := range req {
		if _, err := c.conn.Write(req[i : i+1]); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond) // make each byte its own TCP segment
	}
	if status, err := c.r.ReadByte(); err != nil || status != protocol.StatusOK {
		t.Fatalf("SET: status %d, err %v", status, err)
	}
	if status, v := c.do(protocol.OpGet, "split", ""); status != protocol.StatusOK || v != "value" {
		t.Errorf("GET: status %d, value %q", status, v)
	}
}

// A value larger than the loop's read buffer arrives over several reads.
func TestServerLargeValue(t *testing.T) {
	addr := startServer(t)
	c := dial(t, addr)
	big := strings.Repeat("x", 3*connBufferSize+7)
	if status, _ := c.do(protocol.OpSet, "big", big); status != protocol.StatusOK {
		t.Fatalf("SET: status %d", status)
	}
	if status, v := c.do(protocol.OpGet, "big", ""); status != protocol.StatusOK || v != big {
		t.Errorf("GET: status %d, %d bytes", status, len(v))
	}
}
