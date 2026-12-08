// Command server runs one node of the in-memory KV cluster.
//
// Start one process per node, each on its own address:
//
//	server -addr 127.0.0.1:7001
//	server -addr 127.0.0.1:7002
//	server -addr 127.0.0.1:7003
//
// The nodes don't talk to each other: the benchmark client decides which node
// owns each key (consistent hashing, see ring.go) and sends requests straight
// to that node, so no request pays for an extra hop through a router.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7001", "address to listen on")
	shards := flag.Int("shards", 256, "number of store shards (rounded up to a power of two)")
	flag.Parse()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	srv := NewServer(NewStore(*shards))

	// Shut down cleanly on Ctrl-C or `kill`.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		srv.Close()
	}()

	// The launcher waits for this line before starting the benchmark.
	fmt.Printf("ready %s\n", ln.Addr())
	if err := srv.Serve(ln); err != nil {
		log.Fatal(err)
	}
}
