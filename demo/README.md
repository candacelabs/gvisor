# Try the Hive fork

From the repository root:

```sh
./demo/run                  # Bash in our fork; exit with Ctrl-D
./demo/run stock            # Bash in stock gVisor
./demo/run fork hello.c     # compile and run demo/work/hello.c in our fork
./demo/run stock hello.c    # run the same source in stock
./demo/run compare          # two 1 MiB trials with PostgreSQL readback
./demo/run stack 40         # disconnect inside add_two(40), resume and return 42
```

In either shell try `cc hello.c && ./a.out`. Edit `hello.c` and run the
command again. `/work` maps to `demo/work` on the host. Edits survive exit.
Both shells use rootless systrap with networking disabled, a read-only `/usr`
and an ordinary heap.

## Setup

Use Linux amd64 with user namespaces, Bash, jq, a merged `/usr` with GCC and
static libc, and stock `runsc` on `PATH`. The `compare` and `stack` commands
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
