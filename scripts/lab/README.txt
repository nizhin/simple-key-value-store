KV store lab kit: nothing needs to be installed (no Go, no Python).

  kvserver   one KV node            ./kvserver              epoll event loops (default on Linux)
                                    ./kvserver -epoll=false goroutine per connection
  kvbench    the benchmark client   ./kvbench -h          (all options)
  sweep.sh   runs kvbench at many connection counts and saves a CSV

USE THE 192.168.0.x ADDRESSES (the 10 Gb/s network), not hostnames or 134.84.x.x.
Find a machine's address with:  ip -br addr | grep 192.168
Below, A B C stand for the 3 node machines' 192.168.0.x addresses.

1. Before starting, on every machine: uptime
   A load average well above 0 means someone else is using it; numbers will be off.

2. Copy this folder to the other machines (skip if your home directory is shared):
     scp -r ~/lab-kit 192.168.0.13:~/

3. Start one node on each of the 3 node machines (leave each running in its own terminal):
     cd ~/lab-kit && ./kvserver
   It prints "ready [::]:7001 (epoll server)".

4. On the client machine, a quick check (should say "Error rate: 0.0000%"):
     ./kvbench -nodes A:7001,B:7001,C:7001 -conns 3 -duration 2s

   The final configuration, exactly what the professor runs (768 connections, 10 s per phase):
     ./kvbench -nodes A:7001,B:7001,C:7001

5. Full sweep (about 6 minutes):
     ./sweep.sh A B C
   While it reaches 256+ connections, watch CPU in another terminal on the client
   and on one node:  top  then press 1 (per-CPU view). Note how busy each is:
   %us = our code, %sy + %si = kernel networking, %id = idle.

6. Optional comparison with the goroutine server: restart the 3 nodes (Ctrl-C each, then)
     ./kvserver -epoll=false
   and repeat the quick check from step 4.

7. Full sweep, goroutine server (about 6 minutes):
     MODE=goroutine ./sweep.sh A B C
   Watch top again the same way.

8. A finer sweep around the best connection count, e.g.:
     ./sweep.sh A B C 512 640 768 896 1024
   (MODE only labels the CSV file; it defaults to epoll. Set MODE=goroutine if the
   nodes run with -epoll=false.)

9. If there's time: run the client ON one of the node machines and repeat step 8.

Bring back every results-*.csv file (the server mode is in the file name) and
your notes from watching top.

One run by hand at another connection count (default 768; each phase lasts -duration, default 10s):
  ./kvbench -nodes A:7001,B:7001,C:7001 -conns 512
Change only -conns. Each phase runs for a fixed time, so there is no request count to pick.

Nodes keep every key written. After many long sweeps, restart them (Ctrl-C, then
start again) to free memory; it doesn't affect correctness.

If step 4 hangs or says "connection refused": a firewall may block port 7001.
Start the nodes on another port (./kvserver -addr :9000) and use :9000 in the addresses.
Only 2 machines free? Run 3 nodes on one machine (./kvserver -addr :7001, :7002, :7003)
and the client on the other.
