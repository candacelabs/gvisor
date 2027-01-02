# Candace Labs · CSF Hive Kernel

In a Linux x86-64 terminal with Docker, Compose v2.26.0 or newer and
stock `runsc` registered with Docker, run:

```sh
curl -fsSL https://raw.githubusercontent.com/candacelabs/gvisor/7a48030dd91070f344f0b886d9f353bc2ac5a74d/demo/try | bash
```

The [launcher](try) downloads the [preview](https://github.com/candacelabs/gvisor/releases/tag/hive-20270102.0)
once and checks its SHA-256. The archive includes
[`dis`](https://github.com/candacelabs/dis/tree/04e5b773c88f7d7605f2d0a04c23012ffa35a095),
the fork and a stock gVisor release for comparison. Exit with Ctrl-D and repeat the
command to return to your files. Without a terminal the launcher uses
host GCC to run `hello.c`. In scripts, enable `pipefail` to catch a failed
download. See [Setup](#setup) for requirements.

Use disposable data. If Hive cannot read the size of `work.tar`, it
stops before opening the shell and leaves the saved revision intact.

## Candace Labs debug shell

The command takes you directly to `hive /src ›`. Startup prints
[two kernel versions and boot IDs](#interactive-demo-topology) on the
way to this single prompt. Open the printed
`http://127.0.0.1:…/d/hive-io` link on the Docker host. Sign in to Grafana
as `admin` with the password from the file shown at startup. Read that
file in a second **host** terminal.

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
The read-only data source sees only `csf_metrics`. The trace omits command
arguments and environment variables. If the trace queue fills, the shell
reports dropped events. An unobserved exit is marked at session end.

## Interactive demo topology

**PostgreSQL and Bash share one Docker container and run under different
kernels.** Grafana runs in a second container on the same Docker host.
The host can be a physical machine or an existing VM, such as a KVM guest.
In the tested configuration, stock `runsc` uses its default `systrap`
platform and neither sandbox starts another VM.

```text
Linux host · one Docker Engine
├── Container 1: dis devcontainer
│   └── Outer sandbox: stock gVisor (systrap)
│       ├── PostgreSQL 17 · PID 1, user postgres
│       │   ├── csf          · Hive revisions
│       │   └── csf_metrics  · command and process records
│       └── Fork's runsc hive-shell · database client
│           └── Inner sandbox: CSF Hive Kernel (ptrace)
│               ├── Bash, GCC, vi and your programs
│               ├── /hive    · native CSF mount
│               └── /src     · working directory on tmpfs
└── Container 2: Grafana (Docker's default runtime)
```

### Who starts what

The launcher runs [these steps](shell) automatically. `dis shell`
and `runsc hive-shell` are two stages of the same launch.

1. `dis up` asks Docker to start the devcontainer with the host's registered
   stock `runsc`, selected by [`dis.runtime`](.dis/Dockerfile). The launcher
   checks PostgreSQL and both databases before it starts Grafana.
2. Docker Compose starts [Grafana](compose.yaml) alongside `dis`. With the
   tested `runc` default, the host Linux kernel handles Grafana's system
   calls. If Docker defaults to `runsc`, Grafana gets its own gVisor sandbox.
3. `dis shell` uses Docker exec to run [`/workspace/enter`](enter) in the
   existing devcontainer. That script immediately hands control to the
   fork's `runsc hive-shell`. Stock gVisor handles system calls from the
   fork and PostgreSQL.
4. The fork starts the inner kernel, which handles system calls from
   Bash and its children. This is where you get the prompt. Docker still
   sees two containers.

At the Hive prompt, `cat /proc/sys/kernel/random/boot_id` prints the **Hive
kernel** ID. The launcher reads the **Stock kernel** ID before it starts
the fork.

### Data flow and shutdown

The fork connects to PostgreSQL through `/workspace/socket`. It uses `csf`
for workspace data and writes execution records to `csf_metrics`. Grafana
mounts the same Unix socket directory at `/socket` and reads only
`csf_metrics`. The inner shell has no database socket, credentials or
external network access.

The shell starts in `/src`. `hello.c` and `copy.c` link to the native CSF
mount at `/hive`. GCC reads the source directly from PostgreSQL without
a checkout. Overwrite these files with `>`; atomic append (`>>`) is
unsupported.

The native mount supports only predeclared names and cannot map ELF
executables. The demo uses tmpfs for new files and executables, so running
`./a.out` can show zero SQL calls. On entry, Bash extracts the previous
`work.tar` into `/src` if present. Ctrl-D or `exit` saves `/src` to that
archive (16 MiB limit), publishes it with the sources in one Hive revision
and prints the revision ID. Each archive write replaces the growing
PostgreSQL value, so large saves can be slow.
A forced stop can lose unpublished changes and leave the interrupted
worker's staging rows in PostgreSQL.

On a clean exit, both nested kernels stop and the launcher removes both
containers. A named Docker volume retains revisions and metrics across
devcontainer replacements. On the same Docker host with the same state
directory, files saved by `hive-20270101.1` through `hive-20270101.3`
reopen in `/src`.
Update scripts and symlinks that refer to the old `/work` directory.
Relative links within the saved tree and links to `/hive` keep working.

Keep `${XDG_STATE_HOME:-$HOME/.local/state}/csf-hive` private;
it contains the generated credentials. Use trusted test inputs only.
The regular OCI Sentry in the Bazel release contains the Gofer filesystem
client (`pkg/sentry/fsimpl/gofer`). The server (`runsc/gofer/fs`) runs in
a separate process. The Sentry also excludes the PostgreSQL client.

The trusted `hive-shell` sidecar runs the embedded ptrace Sentry, Gofer
server and PostgreSQL client in one process. It disables the inner seccomp
filter and relies on the outer stock kernel for isolation. Use the complete
Bazel release for this demo. The Go source export includes the Gofer server
dependency in `boot`.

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

## Noninteractive examples and benchmarks

The demo measures how long it takes to commit selected memory pages and
read them in a fresh kernel. The notebook estimates how much of the commit
time could overlap with the wait. The agent loop, robot safety proofs and
RL training are future work.

From a [built checkout](#setup), these commands run once and exit:

```sh
./demo/run fork hello.c     # compile and run demo/work/hello.c in our fork
./demo/run stock hello.c    # run the same source in stock
./demo/run compare          # two 1 MiB trials with PostgreSQL readback
./demo/run stack 40         # disconnect inside add_two(40), resume and return 42
```

The `stock` and `fork` examples mount the host `demo/work` directory at
`/src` and use rootless systrap. The debug shell seeds its own database
from the two C files on first use. All modes use a read-only `/usr`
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

Use a non-root account on Linux amd64 with 4 KiB pages, Bash 5, `jq`,
OpenSSL, `flock` and GNU tar. The debug shell needs a local Docker Engine
with Compose v2.26.0 or newer, OCI annotation support and stock `runsc`
registered as a runtime. We tested `release-20261230.0`. Check the
registration with `docker info --format '{{json .Runtimes}}'`. The demo
leaves the Docker configuration and installed runtime untouched.

The standalone modes need user namespaces and a merged `/usr`. Install
GCC for the standalone C examples and static libc for `compare`. From
a checkout, put stock `runsc` on `PATH`. The `compare` and `stack` commands
each start and remove a private PostgreSQL 17 cluster under the user's state
directory. Install `pgcrypto` and set `PG_BIN` to the PostgreSQL binary
directory if needed.

For the fork and benchmark examples, build once from the repository root:

```sh
make build DOCKER_BUILD=false TARGETS='//:release //runsc/boot:boot_test'
```

The checkout uses the complete `bazel-bin/release` fileset. The archive
has this fileset in `demo/fork/`. Only `compare` uses `demo/boot_test`.
The SQL stack example requires no gVisor build.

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
