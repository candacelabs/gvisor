# Try the Hive fork

The original `hive-20270101.0` preview opens a plain shell:

```sh
curl -fsSL https://raw.githubusercontent.com/candacelabs/gvisor/bdf22d3a2d51ed91df2d423d526973739defad3d/demo/try | bash
```

Run as an ordinary user on Linux x86-64 with user namespaces, Bash, `jq`
and a merged `/usr`. The [launcher](try) downloads the release once, checks
its SHA-256, and opens Bash in the fork. Try `cc hello.c && ./a.out` with
GCC installed. Exit with Ctrl-D. Run the launcher again to return to your
edits for this release. Without a terminal it uses GCC to run `hello.c`.
In scripts, enable `pipefail` to catch a failed launcher download.

## Candace Labs debug shell

Run `./demo/run` in a terminal from the [checkout](#setup) or the new demo
archive. The first launch pulls PostgreSQL 17 and Grafana with Docker Compose.
Open the printed `http://127.0.0.1:…/d/hive-io` link on the same machine.
Sign in as `admin` with the password from the file shown at startup. Read
that file in a second **host** terminal. The guest has no database credentials.

```sh
cat hello.c
cc hello.c && ./a.out
printf '/* saved by Hive */\n' > note
```

Bash prints the exit status and wall time of each complete input, including
pipelines and builtins. The `csf` counters come from PostgreSQL's
`pg_stat_statements`. Reads include size checks; writes include truncation.
SQL time measures server execution. The dashboard shows buffer hits, reads
and dirtied blocks. A buffer miss can be served from the OS cache. Background
jobs can overlap the measurement.

Match the kernel ID and command number in Grafana to see executable paths,
PIDs and process results, including compiler subprocesses. The dashboard
refreshes every five seconds. Bash builtins can run without an `execve`.
The read-only data source sees only `csf_metrics`. It stores no command
arguments or environment variables.

`hello.c` and `copy.c` link to the native CSF mount at `/hive`. Overwrite
these files with `>`; atomic append (`>>`) is unsupported. `/work` uses
tmpfs for new files and executable mappings, so running `./a.out` can show
zero SQL calls. Ctrl-D or `exit` saves `/work` as a tar archive (16 MiB
limit), publishes it with the sources in one Hive revision and prints the
revision ID. Reopen the shell to read it in a fresh kernel. A forced stop
can lose unpublished changes.

The containers stop on exit. The Docker volume retains revisions and
metrics. Keep `${XDG_STATE_HOME:-$HOME/.local/state}/csf-hive` private;
it contains the generated credentials. Use trusted test inputs only.
The embedded ptrace Sentry runs with its seccomp filter disabled inside
stock rootless gVisor. Guest networking is disabled.

## Experiment

This experiment asks **whether it makes sense to run the agent loop in Hive**,
a PostgreSQL-backed userspace kernel built on gVisor. Can an agent save its
state while it waits for a model response so a new worker can pick up where
it left off?

## Why

The long-term goal is to **constrain and formally verify the decision and
action space of an LLM-driven robot**. Within those limits, we want to use
**LLM-driven reinforcement learning (RL)** to safely improve both the
robot's **policy** (which action it chooses) and **control** (how it
executes that action).

For each robot state, we want to specify which decisions and actuator
commands are allowed. We aim to prove that every allowed transition
preserves the safety properties of the robot model and that the kernel
enforces those limits as the policy and controller change.

Saving the agent and simulator state together in PostgreSQL would let us
branch from the same decision point and compare the outcomes of different
actions in simulation before trying them on hardware.

## Run from a checkout

The demo measures how long it takes to commit selected memory pages and
read them in a fresh kernel. The notebook estimates how much of the commit
time could overlap with the wait. The agent loop, robot safety proofs and
RL training are future work.

From the repository root:

```sh
./demo/run                  # Bash in our fork; exit with Ctrl-D
./demo/run stock            # Bash in stock gVisor
./demo/run fork hello.c     # compile and run demo/work/hello.c in our fork
./demo/run stock hello.c    # run the same source in stock
./demo/run compare          # two 1 MiB trials with PostgreSQL readback
./demo/run stack 40         # disconnect inside add_two(40), resume and return 42
```

Stock and explicit commands such as `./demo/run fork hello.c` use the host
`demo/work` directory and rootless systrap. The debug shell seeds its own
database from the two C files on first use. All modes use a read-only `/usr`
and an ordinary volatile heap.

## Benchmark results

Stock gVisor and the plain fork both copied **1 MiB in about 40 µs**.
Copying the same bytes and waiting for Hive to commit all 256 pages to
PostgreSQL took **about 91 ms**, roughly three orders of magnitude longer.
A fresh kernel could then read and verify every byte.

Median of 24 trials per size and configuration on Linux x86-64 (AMD Ryzen 9
9950X3D, 32 vCPUs), with PostgreSQL 17.11 and synchronous commits enabled:

| Timed operation | 64 KiB | 256 KiB | 512 KiB | 1 MiB |
|---|---:|---:|---:|---:|
| Stock `memcpy` (µs) | 11.09 | 17.24 | 35.32 | 39.94 |
| Plain fork `memcpy` (µs) | 10.70 | 21.75 | 36.35 | 40.26 |
| Hive `memcpy` before commit (µs) | 150.80 | 261.88 | 450.42 | 840.73 |
| `CommitHive` (ms) | 8.33 | 26.30 | 47.04 | 89.18 |
| Hive copy start to commit reply (ms) | 9.14 | 28.16 | 48.45 | 90.88 |
| Fresh kernel: first read and check (ms) | 19.18 | 75.61 | 165.89 | 385.68 |

The commit reply interval includes the Hive copy, `CommitHive` and the pipe
exchange. The first read is timed separately: it covers `memcmp` and the
page faults that fetch the previous revision or the initial seed. All
timings exclude kernel startup and teardown.

[Reproduce the benchmark](#one-c-function-three-runs) or open
[Copy.ipynb](Copy.ipynb) to compare the measurements with the predictions.

## Setup

Use Linux amd64 with 4 KiB pages, user namespaces, Bash 5, jq and a merged
`/usr`. The debug shell needs local Docker with Compose v2.23.1 or newer,
OpenSSL, `flock` and GNU tar. The packaged demo includes stock gVisor.
From a checkout, put stock `runsc` on `PATH`. Install GCC for the examples
and static libc for `compare`. The `compare` and `stack` commands
each start and remove a private PostgreSQL 17 cluster under the user's state
directory. Install `pgcrypto` and set `PG_BIN` to the PostgreSQL binary
directory if needed.

For a source checkout build once from the repository root:

```sh
make build DOCKER_BUILD=false TARGETS='//:release //runsc/boot:boot_test'
```

The launcher uses `bazel-bin/release` and the Bazel boot test by default. A
packaged demo can supply the complete `demo/fork/` release and `demo/boot_test`
instead. The SQL stack example requires no gVisor build.

## A stack in SQL

`./demo/run stack` runs a six-instruction program. [stack.sql](stack.sql)
stores instructions, program counter, values and return addresses in tables.
The first client commits inside `add_two` and exits. A fresh client resumes
with only the machine ID. It executes `ADD`, rolls back, then executes `ADD`,
`RET` and `HALT`. The command checks the backend change, restored stacks and
result. Try `./demo/run stack 99`. This models a database-resident program.
A native C stack, gVisor threads and CPU registers are outside this experiment.

## One C function, three runs

`./demo/run compare` compiles [work/copy.c](work/copy.c) once in stock
gVisor. Stock and fork each time one `memcpy` into a prefilled `malloc`
buffer. Launch order alternates per pair. The same executable then runs
inside a fresh ptrace Sentry per trial under stock systrap. It verifies the
previous revision at `0x40000000`, touching every 4 KiB page, and times the
same copy into this mapping. The supervisor pauses the guest, writes **all**
pages and commits one revision. The guest times the interval from copy start
to commit reply. The next Sentry checks every byte; the supervisor checks the
final revision. The first byte goes from `00` to `fe` in the first guest and
from `fe` to `02` in the next. Standalone runs do no SQL. Nesting and clock
costs differ.

Run `HIVE_PAGES="16 64 128 256" ./demo/run compare 24` for the full sweep.
In `demo/results/`, `plain.csv` and `samples.csv` contain nanoseconds.
`clock_ns` and `repeat_ns` time an empty clock interval and another copy
after checking the output. `queries.csv` records PostgreSQL Execute times in
microseconds. Trial zero contains the seed and final readback queries.

Open [Copy.ipynb](Copy.ipynb) in Jupyter to compare fresh samples with
[predictions.csv](predictions.csv). The analysis uses NumPy, pandas and
Matplotlib. With archived data in `demo/recorded/`, `HIVE_ROUNDS=0` replays
the measurements without starting PostgreSQL or gVisor.
