KV store lab kit: nothing needs to be installed (no Go, no Python).

  kvserver   one KV node            ./kvserver            goroutine per connection (default)
                                    ./kvserver -epoll     epoll event loops (Linux only)
  kvbench    the benchmark client   ./kvbench -h          (all options)
  sweep.sh   runs kvbench at many connection counts and saves a CSV

USE THE 192.168.0.x ADDRESSES (the 10 Gb/s network), not hostnames or 134.84.x.x.
Find a machine's address with:  ip -br addr | grep 192.168
Below, A B C stand for the 3 node machines' 192.168.0.x addresses.

1. Before starting, on every machine: uptime
   A load average well above 0 means someone else is using it; numbers will be off.

2. Copy this folder to the other machines (skip if your home directory is shared):
     scp -r ~/lab-kit 192.168.0.13:~/

3. Start one node on each of the 3 node machines, default server mode
   (leave each running in its own terminal):
     cd ~/lab-kit && ./kvserver
   It prints "ready [::]:7001".

4. On the client machine, a quick check (should say "Error rate: 0.0000%"):
     ./kvbench -nodes A:7001,B:7001,C:7001 -conns 3 -duration 2s

5. Full sweep, default server (about 6 minutes):
     ./sweep.sh A B C
   While it reaches 256+ connections, watch CPU in another terminal on the client
   and on one node:  top  then press 1 (per-CPU view). Note how busy each is:
   %us = our code, %sy + %si = kernel networking, %id = idle.

6. Restart the 3 nodes in epoll mode (Ctrl-C each, then):
     ./kvserver -epoll
   and repeat the quick check from step 4.

7. Full sweep, epoll server (about 6 minutes):
     MODE=epoll ./sweep.sh A B C
   Watch top again the same way.

8. Using whichever server mode was faster (keep the nodes in that mode), a finer
   sweep around the best connection count, e.g. if 512 was best:
     MODE=epoll ./sweep.sh A B C 256 384 512 768 1024
   (MODE only labels the CSV file; set it to the mode the nodes are running.)

9. If there's time: run the client ON one of the node machines and repeat step 8.

Bring back every results-*.csv file (the server mode is in the file name) and
your notes from watching top.

One run by hand at a chosen connection count (each phase lasts -duration, default 10s):
  ./kvbench -nodes A:7001,B:7001,C:7001 -conns 512
Change only -conns. Each phase runs for a fixed time, so there is no request count to pick.

Nodes keep every key written. After many long sweeps, restart them (Ctrl-C, then
start again) to free memory; it doesn't affect correctness.

If step 4 hangs or says "connection refused": a firewall may block port 7001.
Start the nodes on another port (./kvserver -addr :9000) and use :9000 in the addresses.
Only 2 machines free? Run 3 nodes on one machine (./kvserver -addr :7001, :7002, :7003)
and the client on the other.
