// Command kvserver runs one KV node. Nodes don't talk to each other: the
// client routes each key to its node.
//
//	kvserver                        # port 7001, all interfaces
//	kvserver -addr 127.0.0.1:7002   # local only
//	kvserver -epoll=false           # goroutine server (epoll is the Linux default)
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"simple-key-value-store/internal/server"
	"simple-key-value-store/internal/store"
)

func main() {
	addr := flag.String("addr", ":7001", "address to listen on (host:port)")
	shards := flag.Int("shards", 256, "number of store shards (rounded up to a power of two)")
	epoll := flag.Bool("epoll", runtime.GOOS == "linux", "serve with epoll event loops instead of a goroutine per connection (Linux only; default on Linux)")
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

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		srv.Close()
	}()

	mode := "goroutine-per-connection"
	if *epoll {
		mode = "epoll"
	}
	fmt.Printf("ready %s (%s server)\n", ln.Addr(), mode) // scripts wait for this line
	if err := srv.Serve(ln); err != nil {
		log.Fatal(err)
	}
}
