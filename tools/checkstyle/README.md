# Go source measurements

Run `bazel run //tools/checkstyle -- -stats` at the repository root to
measure the working copies of tracked Go files. Stage new files first.
`make lint` checks the naming rules. After removing an exception, run
`bazel run //tools/checkstyle -- -update` and commit `baseline.json`.
Both commands reject new exceptions, including a replacement in the same
file. Line numbers can change. The key is the rule, path, receiver and name.

At the fork point (`40ea6580c3f7`), 2,815 Go files comprised 736 test files,
six generated files and 2,073 other source files. The scanner examines all
build tags. It counts `_test.go` first, then Go's generated code marker and
the older runtime options protobuf. It skips bodyless declarations such as
assembly entry points.

| Declarations with bodies | Functions | Methods | Exported | Comment starts with name |
| --- | ---: | ---: | ---: | ---: |
| Fork point | 6,384 | 16,174 | 13,605 | 12,980 |
| `pkg/bpf` | 38 | 33 | 43 | 43 |

Use mixed caps as in `RawInstruction`, `AddJumpLabels` and `decodeLdSize`.
All 71 declarations in `pkg/bpf` follow the no-underscore rule. Six declarations
elsewhere use underscores for ABI, register or test helper names. The package
itself omits the BPF prefix. Elsewhere, 12 declarations contain `BPF` and the `Bpf`
syscall is the sole exception to the spelling rule. Keep existing names;
use `BPF` as in `DataAsBPFInput`, or lowercase at the start of an unexported
name as in `ebpfLoad`. The regular expressions
apply to declared function and method names only.

The counts are observations at the last update. Only `Exceptions` limits
changes. Review edits to that field as changes to lint policy.

## Classic BPF decoder coverage

Run the executable part of the study with:

```sh
make test TARGETS=//pkg/bpf:bpf_test \
    OPTIONS="--nocache_test_results --test_output=all --test_arg=-ginkgo.v"
```

`TestDecoderCoverage` tries all 256 low-byte opcodes in a short program.
Each accepted program must run through `Exec` and `InstrumentedExec` with
the same return value. The test checks for a positive `TestDecode` example
by opcode value. This measures encodings, not all operands or paths.

At `5fab8e5fc630`, 45 of the 49 executable opcodes had examples. The test
generated Go rows for `0x28` (absolute halfword), `0x30` (absolute byte),
`0x40` (indirect word) and `0xb1` (masked byte). The complete table covers
49 of 49. `Ldx+Msh` remains a separate decoder-only example.

If coverage falls, the failure prints missing packet load rows for review.
Other opcodes require an independently written example. Add the examples
to `decodeTests` and rerun the command until no rows are missing.
