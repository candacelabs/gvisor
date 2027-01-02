# gVisor contribution checklist

From the repo root, substitute affected targets. Record commit, platform, commands,
results and skips. [Make](../README.md#building) uses Docker; `DOCKER_BUILD=false`
requires [local Bazel](../.bazelversion).

## Scope and evidence

- [ ] Set `base` to the target branch or commit. Check `git status -sb`,
  `git log --oneline "$base"..HEAD` and `git diff "$base"...HEAD`. State the
  reproducer, affected users, intended result and exclusions.
- [ ] [Build rules](../AGENTS.md#gvisor-code-conventions): match Go package and
  directory; use `//tools:defs.bzl`, explicit deps and `data` for `testutil.FindFile`.
  [Core/runsc](../CONTRIBUTING.md#coding-guidelines): static pure Go, allowed deps,
  `unsafe` only in `_unsafe.go`, no Sentry netpoller.
- [ ] Review [input bounds, overflow, host calls, permissions, seccomp and locks](../.gemini/styleguide.md#priorities).
  Test cleanup and fail closed. Require opt-in and a `SECURITY:` warning for
  weaker protection ([#18059](https://github.com/gvisor/gvisor/pull/18059)).
  Report vulnerabilities [privately](../SECURITY.md).
- [ ] Build and test affected paths: `make build TARGETS=//pkg/sentry/mm`
  and `make test TARGETS=//pkg/sentry/mm:mm_test OPTIONS=--nocache_test_results`.
  Confirm cases ran. For fixes show failure before and success after. Use Go
  tests for internals and real containers for lifecycle changes.
- [ ] **Linux behavior:** compare results, errno and edge cases in
  [black-box C++ tests](../.agents/skills/gvisor-kernel-development/SKILL.md#running-syscall-tests).
  Pass `make syscall-tests TARGETS=//test/syscalls:mmap_test_native` first, then
  `make syscall-tests TARGETS=//test/syscalls:mmap_test_runsc_systrap_shared`
  and affected variants. Justify the required [compatibility tag](../AGENTS.md#compatibility-in-practice)
  with a public workload or explain `COMPATIBILITY:SYNTHETIC`.
- [ ] **Performance risk**, including startup: alternate matched builds across
  relevant variants. Include a [broad benchmark](../test/benchmarks/README.md),
  e.g. `make run-benchmark RUNTIME="$runtime" BENCHMARKS_TARGETS=//test/benchmarks/base:startup_test`
  with registered runtimes. Attach raw `benchstat before.txt after.txt`, including
  unchanged results ([aim for 24 samples per side or p < 0.01](../.agents/skills/gvisor-performance/SKILL.md#benchmarking-methodology)).
- [ ] **Filesystem checkpoints:** bump `Manifest.version` or `MemoryFileMetadataProto.version`
  if readers need to distinguish formats or could misread data. HEAD must restore
  the [last 12 months](../AGENTS.md#filesystem-checkpoint-versioning) of checkpoints.
  Set `corpus` to the absolute path of the historical snapshots and run only
  the [restore test](../runsc/container/fscheckpoint_compat_test.go#L450-L475):

  ```bash
  make test TARGETS=//runsc/container:fscheckpoint_compat_test \
    OPTIONS="--sandbox_add_mount_pair=$corpus --test_env=FSCHECKPOINT_CORPUS_DIR=$corpus --test_arg=-test.run=TestFSCheckpointCompatibility"
  ```

## `runsc` commands, flags and runtime changes

- [ ] **Commands:** register in [maincli](../runsc/cli/maincli/maincli.go#L47-L113).
  Implement [`util.SubCommand`](../runsc/cmd/util/util.go#L32-L40) in `runsc/cmd`,
  including local `SetFlags`, `FetchSpec` (`"", nil, nil` without a container)
  and `Execute`. [Forward](../runsc/cmd/forward.go) Sentry-only work. Update BUILD, usage and user docs.
- [ ] **Global flags:** align [Config tag, `RegisterFlags`, default and `Validate`](../runsc/config/config.go#L38-L52).
  Use enums for switches ([no new booleans](../runsc/config/flags_test.go#L83-L113)).
  Test invalid inputs, unset vs explicit defaults, `NewFromFlags`/`ToFlags`,
  [idempotent `Set(String())`](../runsc/cli/maincli/maincli_test.go#L58-L60) and allowed/denied
  [OCI overrides](../runsc/config/flags.go#L227-L233). Preserve Docker/containerd behavior;
  move deprecated flags to `flags_graveyard.go` and verify warnings.
- [ ] Run `make test TARGETS="//runsc:version_test //runsc/cli/maincli:maincli_test //runsc/config:config_test //runsc/cmd:cmd_test"`.
  For dependency changes add `//runsc:runsc_deps_test` and `//runsc/cmd/sentry:gvisor_sentry_deps_test`.
- [ ] Keep the opaque [`//:release`](../BUILD#L45-L53) intact, including adjacent
  `gvisor-bin/`. Enforce [matching stamps](../runsc/config/config.go#L1829-L1841) even on custom tags.
  Use trusted commands only: [rootless `do`](../g3doc/user_guide/rootless.md) needs user
  namespaces, exposes host files and here skips cgroup limits and device rules.

```bash
out=$(mktemp -d)
make copy OPTIONS="-c opt" TARGETS=//:release DESTINATION="$out"
unset GVISOR_SIDECAR_BINARIES_DIR GVISOR_ENFORCE_RELEASE
r="$out/runsc"
"$r" --version                   # runsc version <stamp>, then spec: <version>
"$r" help                        # commands grouped as intended
"$r" help run                    # command usage and local flags
"$r" flags                       # global flags and defaults
"$r" features | jq -e '.ociVersionMax'  # matches the spec line
"$r" help syscalls --format=json | jq -e 'length > 0'  # forwarded to Sentry
"$r" --rootless --ignore-cgroups --network=none --gvisor-marker-file \
  --sidecar-release-enforcement-policy=ALWAYS do /bin/cat /proc/gvisor/kernel_is_gvisor  # gvisor
```

- [ ] Reject empty stamps and `VERSION_MISSING` ([#17169](https://github.com/gvisor/gvisor/pull/17169)).
  Check `runsc [global flags] command [local flags]`: clean stdout, errors on
  stderr, bad flags fail. Repeat the last command with `do /bin/sh -c 'exit 7'`;
  expect [status 7](../runsc/cli/cli.go#L312-L336).

## Upstream PR only

- [ ] Run the [presubmit checks](../AGENTS.md#git--github--pr-guidelines)
  and [test suite](../CONTRIBUTING.md#code-reviews). Record any skipped checks.
  Complete [adversarial review](../AGENTS.md#adversarial-review) unless exempt.
- [ ] Human contributors review all AI output and personally add [DCO `Signed-off-by`](../CONTRIBUTING.md#developer-certificate-of-origin)
  to each final commit before pushing for review (real name, author email). Never sign for others.
- [ ] Match `tools/buildkite/buildkite.py failed "$build" --logs` to the PR head;
  check failures and retries. [Fork PRs](../AGENTS.md#buildkite-ci-results) lack main-pipeline builds.
  Maintainers [squash merge](../CONTRIBUTING.md#code-reviews) using the PR title and body.

## Only when verifying a distribution

- [ ] In a clean checkout, set `tag` to the release and compare
  `git rev-parse HEAD "$tag^{commit}"` with `git ls-remote origin "refs/tags/$tag" "refs/tags/$tag^{}"`.
  Match HEAD and peeled tags to the approved SHA; `tools/workspace_status.sh` and
  `"$r" --version` must show the tag. No PR, merge or [publishing](../g3doc/release.md#daily-release) for verification.
- [ ] Check release status, notes, source, architectures, licenses and notices.
  Fetch tag-specific assets anonymously (`curl -qfsSLO "$url"`) in an empty directory.
  Require all `OK`: `sha256sum -c SHA256SUMS` and `sha512sum -c SHA512SUMS`
  ([mirror](../.github/workflows/release_mirror.yml#L113-L143)) or `sha512sum -c *.sha512` as supplied.
  Digests alone cannot authenticate a signer.
- [ ] Set `archives=$(mktemp -d)`; run `make release-tarball DESTINATION="$archives"`.
  Extract each `.tar.bz2` and `.tar.zstd` to a fresh `tree`. With matching build
  inputs, `diff -qr "$out" "$tree"` must be silent. Check [modes](../tools/release.bzl#L182-L188)
  and repeat CLI checks with `r="$tree/runsc"` on each [target architecture](https://github.com/gvisor/gvisor/pull/16490).

## Experimental Hive fork only

- [ ] Keep the fork's `pgx` dependency confined to Hive, its debug sidecar
  and tests. Run the normal `runsc` and OCI Sentry dependency checks.
- [ ] Run [worker tests](../test/hive/README.md) on Linux amd64, 4 KiB pages,
  disposable PostgreSQL 17. Check SQL and nested loader specs ran. Keep the trusted
  inner ptrace test (seccomp disabled) under stock systrap and credentials outside
  workers. Only selected pages/files transfer; ordinary and filesystem checkpoints must fail.
- [ ] For [nesting](../test/recursive/recursive_test.go), run `//test/recursive:recursive_test`
  with current and previous launchers (`DEVELOPMENT_RELEASE`): four boot IDs,
  two isolated running workers and two correct replies. See `git show -s 3bb3246`.
- [ ] For a [demo bundle](../demo/README.md#setup), compare its entire `demo/fork`
  and `demo/boot_test` with the matching builds. Run `./demo/run fork hello.c`
  and `./demo/run compare`; expect `hive-fork` and “Every byte verified”.
- [ ] In a disposable demo bundle, check that the benchmark socket
  accepts passwordless `worker_test` access only to `hivemm` and requires a
  password for `postgres`. Set conflicting `DOCKER_CONTEXT` and `DOCKER_HOST`
  values. Check that Docker, Compose and `dis` use the same local socket or
  that the launcher rejects a remote endpoint before starting containers.
  Make `stat /hive/work.tar` fail during shell startup. Check that no prompt
  appears and the saved revision stays unchanged.
- [ ] Run the [release's curl command](https://github.com/candacelabs/gvisor/releases/tag/hive-20270102.0)
  twice in a terminal. Check `dis` uses Docker's stock `runsc` and the fork
  has a different boot ID. Check PostgreSQL runs as PID 1 in `dis`, the
  data volume survives recreation, and only Grafana runs in Compose.
  Check that `/workspace` is read-only except for its socket directory.
  With a partially initialized test database, expect the launcher to stop
  before Grafana starts and leave the data volume intact.
  Check that `pwd` prints `/src`. Compile and run `hello.c`. Check `/src/a.out`
  and the SQL counters in Grafana. Interrupt `sleep` and check `$?` is 130.
  Edit a file in `/src`, exit from a different directory and confirm that
  the next session starts in `/src` with the file and executable intact.
  Reopen a `hive-20270101.3` volume. Verify relative links and the links to `/hive`.
  Check that absolute symlink targets keep their original path.
  Without a terminal, expect `Hello from hive-fork`. Check that bare `stock`
  and `fork` arguments return status 2 without opening a shell. For both
  modes, pipe input to a one-shot command and check the output, e.g.
  `printf 'test\n' | ./demo/try fork cat` must print `test`.
- [ ] For proof claims run `./verification/check.sh` and state the [limits, poll and FD scope](README.md#boundary).
