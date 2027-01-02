# CSF Hive Kernel

CSF Hive Kernel is a [gVisor](https://github.com/gvisor/gvisor) fork from
Candace Labs. It saves a sandboxed program's selected files and memory pages
together in one PostgreSQL revision. A fresh sandbox can read that revision
or start a separate branch from it.

**For agentic workflows, we intend to run the agent loop inside the
PostgreSQL-backed kernel.** We want to find out whether the loop can save
its state, release the worker while it waits for a model response, and
resume on a new worker. Two workers could also start from the same robot
and simulator state, try different actions, and compare the outcomes.

Our long-term goal is to **prove that every action the kernel allows
preserves the safety properties of a robot model**. For a robot driven by
a language model, we want to constrain both the decisions its policy makes
and the actuator commands its controller sends, even as they learn.
Today we test persistence, isolation and specific kernel checks. The agent
loop, simulator, robot safety proofs and reinforcement learning are future work.

## Try it

Use a non-root account on Linux x86-64 with Docker, Compose v2.26.0 or newer
and stock `runsc` registered with Docker. Keep the host runtime unchanged.
See the [setup requirements](demo/README.md#setup) and
[preview release](https://github.com/candacelabs/gvisor/releases/tag/hive-20270101.3).

**Use disposable data.** The launcher runs preview `.3`. If the database
cannot report the saved workspace size, this preview can open an empty
workspace and save it on exit. The [source in this branch](demo/bashrc)
stops on that error.

```sh
curl -fsSL https://raw.githubusercontent.com/candacelabs/gvisor/c86e28165d126df4c317cbca2e09ae08d4163b35/demo/try | bash
```

At the `hive /src ›` prompt, compile a source file and leave a note:

```sh
cc hello.c && ./a.out
echo 'saved in my first revision' > note
exit
```

Run the same launch command again and type `cat note`. The first shell saved
the workspace on clean exit. The second runs in a fresh kernel. Open the
Grafana link printed at startup to see command timings, exit statuses,
executable paths and database activity.

## How the demo works

```text
Linux host · one Docker Engine
├── dis devcontainer · stock gVisor (systrap)
│   ├── PostgreSQL 17 (PID 1) · revisions and metrics
│   └── fork's runsc hive-shell
│       └── CSF Hive Kernel (ptrace) · Bash, GCC and your programs in /src
└── Grafana · read-only access to the metrics database
```

The two kernels have distinct boot IDs. This configuration starts no new VM.
The fork talks to PostgreSQL over a Unix socket. The inner guest has no
database socket or credentials. **Use trusted inputs only:** the demo disables
the inner seccomp filter and relies on the outer stock sandbox for isolation.
See the [startup sequence and isolation boundaries](demo/README.md#interactive-demo-topology).

In the current preview, `hello.c` and `copy.c` link to `/hive`, where the
kernel reads them from PostgreSQL. `/src` uses tmpfs for new files and
executables. A clean exit saves the workspace as `work.tar` (16 MiB limit)
in the same revision as the sources. Startup extracts the archive into
`/src`. A forced stop can lose unpublished changes.

### Proposed workspace storage

We want to make `/src` a virtual directory so a worker can open one file
without first unpacking the entire workspace.

| Operation | Storage |
| --- | --- |
| Idle workspace | PostgreSQL |
| `cd /src` | Virtual directory |
| `ls` | Database metadata |
| Read source | Requested bytes from PostgreSQL |
| Build | Temporary compiler outputs as needed |
| Save | PostgreSQL revision |

## What we have tested

- **State transfer.** The [worker tests](test/hive/README.md) select files
  and 4 KiB memory pages, publish them in one transaction and read them in a
  fresh kernel. The ordinary heap, CPU registers, threads, open descriptors
  and outstanding model requests are outside the saved state.
- **Cost.** In [24 trials per configuration](demo/README.md#benchmark-results),
  the median time to copy 1 MiB and receive the Hive commit reply was
  **90.88 ms**. A fresh kernel took **385.68 ms** to read and check the data.
  Both timings exclude startup and teardown. The [notebook](demo/Copy.ipynb)
  compares these measurements with stock gVisor and the plain fork.
- **Kernel checks.** [Gobra proofs](verification/README.md) cover resource
  limit updates and copies, the `poll` descriptor count check and the
  descriptor number checks in `FDTable.NewFDAt`. Each run extracts the
  relevant Go code from this checkout. See the [assumptions and limits](verification/README.md#boundary).

## Building

From the repository root, use the Docker-based Bazel wrapper to build the
complete runtime and the benchmark fixture:

```sh
make build TARGETS='//:release //runsc/boot:boot_test'
```

See the [demo setup](demo/README.md#setup) for local Bazel, PostgreSQL and
compiler requirements. The [C examples](demo/work) are editable. Follow the
[benchmark instructions](demo/README.md#one-c-function-three-runs) to repeat
the comparison.

## Testing

```sh
./verification/check.sh
make test TARGETS='//pkg/sentry/mm/hivemem:hivemem_test //pkg/sentry/platform/ptrace:ptrace_test'
```

Use a disposable PostgreSQL 17 database for the [Hive integration tests](test/hive/README.md).
They deliberately corrupt test data. See the [verification checklist](verification/CHECKLIST.md)
for the nested kernel and release checks.

## Upstream gVisor

gVisor is a Linux-compatible application kernel written in Go. Its Sentry
handles system calls from sandboxed applications. This fork extends the Sentry
and `runsc` for the Hive experiments.

[gVisor documentation](https://gvisor.dev/) · [Contributing](CONTRIBUTING.md) ·
[Security policy](SECURITY.md) · [License](LICENSE)
