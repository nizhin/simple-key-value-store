KV store lab kit: nothing needs to be installed (no Go, no Python).

  kvserver   one KV node            ./kvserver            (port 7001, all interfaces)
  kvbench    the benchmark client   ./kvbench -h          (all options)
  sweep.sh   runs kvbench at many connection counts and saves a CSV

USE THE 192.168.0.x ADDRESSES (the 10 Gb/s network), not hostnames or 134.84.x.x.
Find a machine's address with:  ip -br addr | grep 192.168

1. Before starting, on every machine: uptime
   A load average well above 0 means someone else is using it; numbers will be off.

2. Copy this folder to the other machines (skip if your home directory is shared):
     scp -r ~/lab-kit 192.168.0.13:~/

3. Start one node on each of 3 machines (leave each running in its own terminal):
     cd ~/lab-kit && ./kvserver
   It prints "ready [::]:7001". Stop it later with Ctrl-C.

4. On the client machine, a quick check (should say "Error rate: 0.0000%"):
     ./kvbench -nodes 192.168.0.13:7001,192.168.0.14:7001,192.168.0.15:7001 -conns 3 -duration 2s

5. The full sweep (11 connection counts x 2 phases x 5 s x 3 runs: about 6 minutes):
     ./sweep.sh 192.168.0.13 192.168.0.14 192.168.0.15

6. While step 5 reaches 256+ connections, watch CPU in another terminal on the
   client and on one node:  top  then press 1 (per-CPU view)
   Note: how busy (%us = our code, %sy + %si = kernel networking, %id = idle).

7. A finer sweep around the best result from step 5, e.g. if 512 was best:
     ./sweep.sh 192.168.0.13 192.168.0.14 192.168.0.15 256 384 512 768 1024

8. The other layout: run the client ON one of the node machines and repeat 5.

Bring back every results-*.csv file and your notes from step 6.

One run by hand at a chosen connection count (each phase lasts -duration, default 10s):
  ./kvbench -nodes A:7001,B:7001,C:7001 -conns 512
Change only -conns. Each phase runs for a fixed time, so there is no request count to pick.

If step 4 hangs or says "connection refused": a firewall may block port 7001.
Start the nodes on another port (./kvserver -addr :9000) and use :9000 in the addresses.
Only 2 machines free? Run 3 nodes on one machine (./kvserver -addr :7001, :7002, :7003)
and the client on the other.
