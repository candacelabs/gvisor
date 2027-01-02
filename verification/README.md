# Sentry resource limits

Run `./verification/check.sh` from the repository root on Linux (amd64)
with Docker and `jq`. The script runs Go 1.27.4 and
[Gobra v26.09](https://github.com/viperproject/gobra/releases/tag/v26.09)
in containers pinned by digest. They run as your UID and GID and require
read access to `verification` and `pkg/sentry`. The script checks the
verifier report for each required body. To inspect the input with local
Go 1.23 or later, run `GO111MODULE=off go run verification/extract.go`.

## Claims

*   [`LimitSet.Set`](../pkg/sentry/limits/limits.go) checks an existing entry.
    An unprivileged hard limit increase returns `EPERM`. Otherwise a soft
    limit above the requested hard limit returns `EINVAL`. Both errors return
    a zero `Limit` and preserve the map. Success returns the previous value
    and replaces only the requested entry. A missing key is inserted without
    either check and the previous value is zero.
*   `Get` returns the stored pair or two infinite limits for a missing key,
    including a lookup in a nil map. `GetCapped` returns the smaller of the
    soft limit and the supplied cap. Neither call changes the map.
*   `GetCopy` leaves the source map unchanged and returns a distinct limit
    set with its own initialized map. The copy has exactly the original keys
    and soft and hard limits. A nil source map produces an empty map.
    [`Task.Clone`](../pkg/sentry/kernel/task_clone.go) uses this copy when
    creating a new thread group.
*   The first guard in
    [`CopyInPollFDs`](../pkg/sentry/syscalls/linux/sys_poll.go) rejects a
    count above the soft `NumberOfFiles` limit or above 1,048,576. Equality
    with the smaller bound passes. Rejection returns `EINVAL` before the
    descriptor array allocation.
*   `pollAfterUpdates` composes `Set` with the poll guard. Start with an
    existing `NumberOfFiles` entry whose soft limit is at most its hard
    limit. After any sequence of unprivileged `Set` calls on that entry,
    every count that passes the guard is at most the **original hard limit**.
    The harness takes an arbitrary slice of requests, with the Go `int`
    bound on its length. Each iteration preserves the bound, even on error.
*   `pollInCopy` runs the same sequence on a `GetCopy` result. The original
    map stays unchanged. Its initial hard limit still bounds every count
    that passes the guard in the copy.
*   The guards in [`FDTable.NewFDAt`](../pkg/sentry/kernel/fd_table.go)
    check the destination **descriptor number**. A negative number returns
    `EBADF`. A nonnegative number at or above the kernel's `MaxFDLimit` or
    the context's soft `NumberOfFiles` limit returns `EMFILE`. Otherwise
    execution reaches the table lock. A nil limit set, a missing entry or
    an infinite soft limit leaves only the kernel bound. The guards preserve
    the limit map.

## Boundary

The proof requires exclusive access to the limit data. `Set` also requires
an initialized map. It models mutex operations as no-ops, errors as distinct
integers with zero for `nil`, and the thread group's limit set as a stable
pointer. It trusts the Go parser, the substitutions in
[extract.go](extract.go), Gobra's 64-bit Go model, Viper and Z3. The
extractor reads the current Go bodies and constants, checks that
`Task.ThreadGroup` and `ThreadGroup.Limits` return their fields, renames
the local `old` (a Gobra keyword) and represents the poll guard's two
outcomes as a boolean. For `GetCopy` it annotates the extracted range loop
with the ghost set of visited keys. The verifier checks integer overflow.

The proof starts with the supplied privilege flag and limit state. It excludes
the choice of credentials, `SetUnchecked` during startup, concurrent writers,
descriptor array allocation and copying, and the rest of the syscall.
`GetCopy` requires a non-nil receiver and assumes allocation succeeds. Its
contract covers the limit set copy; it does not verify thread group creation.

For `NewFDAt`, the proof takes the results of `MaxFDLimit.Load()` and
`limits.FromContext(ctx)` as inputs and assumes these lookups have no side
effects. It states the Go `int32` upper bound on `fd` explicitly. The
extractor keeps the code before `f.mu.Lock()` and represents each early
return by its error code. Zero marks reaching the lock.
The proof excludes installation, the state of existing handles and the
translation of `EMFILE` to `EBADF` in
[`dup3`](../pkg/sentry/syscalls/linux/sys_file.go).

For a negative control, change `>` to `>=` in the `nfds` guard in a scratch
checkout. Run the same command. Gobra must report a postcondition failure.
An extraction, parse or tool error does not count.

For `GetCopy`, change the returned struct's `data: copyData` to `data: l.data`
in that method. Gobra must reject the independent map postcondition.
Separately, changing the assignment to `copyData[k] = Limit{Cur: v.Cur, Max: v.Cur}`
must fail the loop invariant for copied values.

For `NewFDAt`, change `uint64(fd) >= lim.Cur` to `uint64(fd) > lim.Cur`
in a scratch checkout. Gobra must reject the `newFDAtGuard` postcondition
for nonnegative descriptors.
