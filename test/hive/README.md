# Hive worker tests

These tests require an isolated PostgreSQL database. They create repositories
and deliberately corrupt one of their blobs. Never point them at a live Hive.

Use PostgreSQL 17 with `pgcrypto` available and sqlc 1.31.1. For an empty test
database, the reduced table declarations used by sqlc are sufficient. For a
disposable Hive with the object, ref and tree-index tables already installed,
skip `schema.sql`.

```sh
psql "$HIVE_TEST_DSN" -X -v ON_ERROR_STOP=1 -f pkg/hive/schema.sql
psql "$HIVE_TEST_DSN" -X -v ON_ERROR_STOP=1 -f pkg/hive/worker.sql
(cd pkg/hive && sqlc diff)
make test TARGETS='//test/hive:hive_test //runsc/boot:boot_test //pkg/sentry/mm/hivemem:hivemem_test' \
  OPTIONS='--test_env=HIVE_TEST_DSN --test_strategy=standalone --nocache_test_results --test_output=all'
```

`hive.New(pool).NewWorker(ctx, opts)` opens private rows for one worker.
`Loader.PrepareHive` installs its mount and selected pages before the root
task runs. The supervisor owns the pool and a cancellable worker context.
Keep the database socket and credentials outside the worker's root and
environment. The loader test uses gVisor's in-process test configuration;
run it inside stock gVisor for an outer sandbox.

The file list fixes the namespace. New images can mark paths as executable
or as relative symlinks. Child images inherit their selected paths' modes.
The memory range is half-open and uses 4096-byte pages. `Loader.CommitHive`
pauses the tasks and publishes the complete selection at the expected parent.
Fork a ref at that commit and open a fresh worker for each successor.
This restores data into a new process; registers, threads, descriptors and
other execution state are outside the image. After destroying the loader,
close the worker to release its private rows.
