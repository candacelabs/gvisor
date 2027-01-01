# Hive worker tests

Use an isolated PostgreSQL database. The tests modify tree indexes and corrupt
objects on purpose. Never point them at a live Hive.

Use PostgreSQL 17 with `pgcrypto` available and sqlc 1.31.1. For an empty test
database, the reduced table declarations used by sqlc are sufficient. For a
disposable Hive with the object, ref and tree-index tables already installed,
skip `schema.sql`. Set and export `HIVE_TEST_DSN` in the environment that runs
Bazel. The commands below use local Bazel so that the tests can reach the
database socket. An unset DSN skips the database tests.

```sh
psql "$HIVE_TEST_DSN" -X -v ON_ERROR_STOP=1 -f pkg/hive/schema.sql
psql "$HIVE_TEST_DSN" -X -v ON_ERROR_STOP=1 -f pkg/hive/worker.sql
(cd pkg/hive && sqlc diff)
make test DOCKER_BUILD=false TARGETS='//test/hive:hive_test //runsc/boot:boot_test //pkg/sentry/mm/hivemem:hivemem_test' \
  OPTIONS='--test_env=HIVE_TEST_DSN --test_strategy=standalone --nocache_test_results --test_output=all'
```

The loader test runs a trusted in-process Sentry with its test seccomp filter
disabled. Run it inside stock gVisor for isolation. Only the supervisor needs
the socket and DSN. Keep both out of the worker's root and environment.
The test Sentry has the supervisor's database access. Use a disposable
database dedicated to the test.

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
    Fork a ref at the returned commit and open a fresh worker per successor.
5.  Cancel the worker context before waiting for blocked I/O to stop. After
    `Destroy`, call `Worker.Close` with a fresh context to remove private rows.

Hive restores selected data into a new process. Registers, threads, descriptors
and other execution state are outside the image. The loader rejects ordinary
checkpoint and restore for Hive workers.
