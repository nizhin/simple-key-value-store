// Command kvserver runs one node of the in-memory KV cluster.
//
// Run one node per machine (or several on one machine, on different ports):
//
//	kvserver                         # listens on port 7001, all interfaces
//	kvserver -addr 127.0.0.1:7002    # local connections only
//
// The nodes don't talk to each other: the benchmark client decides which node
// owns each key (consistent hashing, see internal/ring) and sends requests
// straight to that node, so no request pays for an extra hop through a router.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"simple-key-value-store/internal/server"
	"simple-key-value-store/internal/store"
)

func main() {
	// ":7001" means every network interface, so clients on other machines
	// can connect. Use 127.0.0.1:<port> to accept local connections only.
	addr := flag.String("addr", ":7001", "address to listen on (host:port)")
	shards := flag.Int("shards", 256, "number of store shards (rounded up to a power of two)")
	epoll := flag.Bool("epoll", false, "serve with epoll event loops instead of a goroutine per connection (Linux only)")
	loops := flag.Int("loops", 0, "event loops for -epoll (0: one per CPU the Go runtime uses)")
	flag.Parse()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	var srv interface {
		Serve(net.Listener) error
		Close()
	} = server.New(store.New(*shards))
	if *epoll {
		es, err := server.NewEpoll(store.New(*shards), *loops)
		if err != nil {
			log.Fatal(err)
		}
		srv = es
	}

	// Shut down cleanly on Ctrl-C or `kill`.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		srv.Close()
	}()

	// Launch scripts wait for this line before starting the benchmark.
	fmt.Printf("ready %s\n", ln.Addr())
	if err := srv.Serve(ln); err != nil {
		log.Fatal(err)
	}
}
