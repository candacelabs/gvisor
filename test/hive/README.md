# Hive worker tests

For the interactive shell, benchmarks and SQL stack, see the
[demo](../../demo/README.md).

Use an isolated PostgreSQL database. The tests modify tree indexes and corrupt
objects on purpose. Never point them at a live Hive.

Use a UTF-8 PostgreSQL 17 database with `pgcrypto` available, UTF-8 Git names
and sqlc 1.31.1. The 255-byte component limit counts UTF-8 bytes. For an empty
test database, the reduced table declarations used by sqlc are sufficient. For a
disposable Hive with the object, ref and tree-index tables already installed,
skip `schema.sql`. Use `HIVE_SETUP_DSN` to provision the schema. Export
`HIVE_TEST_DSN` for a separate non-superuser login. An unset test DSN skips the
database tests. Grant the test login `SELECT` on the views and `SELECT`,
`INSERT`, `UPDATE` and `DELETE` on the test tables. Row locks also require
`UPDATE` on `csf_hive_repositories` and `hive_workers`.

Run the loader test inside stock gVisor on amd64. It embeds a trusted ptrace
Sentry with its test seccomp filter disabled. For a stock systrap sandbox, use
`--gvisor-marker-file`, `--systrap-disable-syscall-patching` and
`--signal-unkillable-policy=linux`. The loader test skips without the marker.
For a host Unix socket, add `--host-uds=open`, bind the socket directory
read-only into the outer sandbox and set the DSN to its path there. The test
Sentry has the supervisor's database access. Keep the socket and DSN out of
the worker's root and environment.

The following commands use local Bazel in the test environment:

```sh
psql "${HIVE_SETUP_DSN:?set a disposable setup DSN}" -X -v ON_ERROR_STOP=1 -f pkg/hive/schema.sql
psql "${HIVE_SETUP_DSN:?set a disposable setup DSN}" -X -v ON_ERROR_STOP=1 -f pkg/hive/worker.sql
(cd pkg/hive && sqlc diff)
make test DOCKER_BUILD=false TARGETS='//test/hive:hive_test //runsc/boot:boot_test //pkg/sentry/mm/hivemem:hivemem_test' \
  OPTIONS='--test_env=HIVE_TEST_DSN --test_strategy=standalone --nocache_test_results --test_output=all'
```

## Worker lifetime

1.  For an imported commit, have Hive index its root tree before reading data.
    `Head` and `Fork` check the commit and root tree only.
2.  Call `hive.New(pool).NewWorker(ctx, opts)` with a `pgxpool.Pool` and a
    deadline for the worker's lifetime. The supervisor selects the files,
    the maximum logical size of each file and the half-open address range of
    4096-byte pages. A sparse write can allocate the full logical file in
    PostgreSQL. Choose the size limit accordingly.
3.  Call `Loader.PrepareHive` before `Run`. The mount covers an existing
    directory before working-directory and executable lookup. The file list
    fixes the namespace. New images can include immutable relative symlinks
    and executable scripts with an interpreter outside CSF. CSF does not
    support direct ELF mappings. Children inherit the selected files' modes.
4.  `Loader.CommitHive` pauses tasks and publishes the complete selection at
    the expected parent. Capture and publication share one transaction.
    Pause waits for in-flight I/O. The worker deadline bounds task SQL, and
    the commit context also bounds SQL during capture and publication.
    `Worker.Publish` requires a pool or a connection for its own transaction.
    Fork a ref at the returned commit and open a fresh worker per successor.
5.  Cancel the worker context before waiting for blocked I/O to stop. After
    `Destroy`, call `Worker.Close` with a fresh context to remove private rows.

Hive restores selected data into a new process. Registers, threads, descriptors
and other execution state are outside the image. The loader rejects ordinary
checkpoints, including filesystem-only saves, and restore for Hive workers.

Each cold page read checks the pinned memory tree and the requested blob.
The flat tree has one entry per page. Reading all N pages cold scans N²
entries. Resident pages need no database reads.

Use `READ COMMITTED` for worker queries. `Fork` and `PublishVersion` serialize
ref creation per repository and reject conflicting names such as `topic` and
`topic/child`. Other writers must follow the same rule if they share the ref
namespace.
