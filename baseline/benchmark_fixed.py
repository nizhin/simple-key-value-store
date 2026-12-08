"""The provided benchmark script with only its correctness bugs fixed.

Used to measure honest baseline numbers for the README. The structure follows
benchmark_original.py so the two are easy to diff. Changes:

  1. Throughput counts the operations actually performed (the original divided
     threads * ops * 2 by the time: double the real count).
  2. GETs read keys that were SET earlier (the original only got odd keys, which
     were never set, so every GET was a 404) and the returned value is checked.
  3. Failed operations are counted and reported as an error rate.
  4. The monitor thread no longer drains the latency samples the final average
     is computed from.
  5. time.perf_counter() instead of time.time(); no busy-wait on start_event.
  6. Optional: one persistent HTTP connection per thread (--session).
  7. URL, thread count and op count are command-line flags.

Usage: python benchmark_fixed.py [--url URL] [--threads N] [--ops N] [--session]
"""
import argparse
import threading
import queue
import requests
import time

parser = argparse.ArgumentParser()
parser.add_argument("--url", default="http://127.0.0.1:8080")
parser.add_argument("--threads", type=int, default=3)
parser.add_argument("--ops", type=int, default=100, help="operations per thread")
parser.add_argument("--session", action="store_true",
                    help="reuse one TCP connection per thread (requests.Session)")
args = parser.parse_args()

BASE_URL = args.url
NUM_THREADS = args.threads
OPS_PER_THREAD = args.ops
PRINT_INTERVAL = 3

operations_queue = queue.Queue()
latencies = []           # successful-op latencies; list.append is atomic under the GIL
errors = [0]
errors_lock = threading.Lock()
start_event = threading.Event()
thread_local = threading.local()


def http():
    """The HTTP client for this thread: a persistent Session, or the module."""
    if not args.session:
        return requests
    if not hasattr(thread_local, "session"):
        thread_local.session = requests.Session()
    return thread_local.session


def kv_store_operation(op_type, key, value):
    try:
        if op_type == 'set':
            response = http().post(f"{BASE_URL}/{key}", json={'value': value})
            response.raise_for_status()
        else:
            response = http().get(f"{BASE_URL}/{key}")
            response.raise_for_status()
            got = response.json().get('value')
            if got != value:
                raise ValueError(f"expected {value!r}, got {got!r}")
        return True
    except Exception as e:
        print(f"Error during {op_type} operation for key '{key}': {e}")
        return False


def worker_thread():
    start_event.wait()
    while True:
        try:
            op, key, value = operations_queue.get_nowait()
        except queue.Empty:
            return
        start_time = time.perf_counter()
        ok = kv_store_operation(op, key, value)
        latency = time.perf_counter() - start_time
        if ok:
            latencies.append(latency)
        else:
            with errors_lock:
                errors[0] += 1


def monitor_performance():
    seen = 0
    last_print = time.perf_counter()
    while True:
        time.sleep(PRINT_INTERVAL)
        now = time.perf_counter()
        window = latencies[seen:]      # read new samples without removing them
        seen += len(window)
        if window:
            print(f"[Last {PRINT_INTERVAL} seconds] Throughput: {len(window) / (now - last_print):.2f} ops/sec, "
                  f"Avg Latency: {sum(window) / len(window):.5f} sec/ops")
        last_print = now


# First half: SET key_0..key_{n-1}. Second half: GET the same keys, in the same
# order, so each key was set long before it is read.
total_planned = NUM_THREADS * OPS_PER_THREAD
n_keys = total_planned // 2
for i in range(n_keys):
    operations_queue.put(('set', f"key_{i}", f"value_{i}"))
for i in range(total_planned - n_keys):
    operations_queue.put(('get', f"key_{i}", f"value_{i}"))

threads = [threading.Thread(target=worker_thread) for _ in range(NUM_THREADS)]
threading.Thread(target=monitor_performance, daemon=True).start()
for thread in threads:
    thread.start()

start_time = time.perf_counter()
start_event.set()
for thread in threads:
    thread.join()
total_time = time.perf_counter() - start_time

ok_ops = len(latencies)
total_ops = ok_ops + errors[0]
average_latency = sum(latencies) / ok_ops if ok_ops else float('nan')

print("\nFinal Results:")
print(f"Total operations: {total_ops} ({ok_ops} succeeded, {errors[0]} failed)")
print(f"Total time: {total_time:.2f} seconds")
print(f"Throughput: {ok_ops / total_time:.2f} successful operations per second")
print(f"Average Latency: {average_latency:.5f} seconds per operation")
print(f"Error rate: {100 * errors[0] / total_ops:.2f}%")
