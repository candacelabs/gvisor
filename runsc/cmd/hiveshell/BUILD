load("//tools:defs.bzl", "go_binary")

package(
    default_applicable_licenses = ["//:license"],
    licenses = ["notice"],
)

filegroup(
    name = "go_export_sources",
    srcs = ["hive_shell.go"],
    visibility = ["//:__pkg__"],
)

go_binary(
    name = "runsc-hive-shell",
    srcs = ["hive_shell.go"],
    noasan = True,
    pure = True,
    static_gomaxprocs = 8,
    visibility = ["//:sandbox"],
    x_defs = {"gvisor.dev/gvisor/runsc/version.version": "{STABLE_VERSION}"},
    deps = [
        "//pkg/abi/linux",
        "//pkg/context",
        "//pkg/cpuid",
        "//pkg/hive",
        "//pkg/log",
        "//pkg/sentry/seccheck",
        "//pkg/sentry/seccheck/points:points_go_proto",
        "//runsc/boot:embedded",
        "//runsc/boot/sentryapi",
        "//runsc/cli",
        "//runsc/cmd/sentry/forwardcmd",
        "//runsc/cmd/util",
        "//runsc/config",
        "//runsc/flag",
        "//runsc/gvisorbinaries",
        "@com_github_google_subcommands//:go_default_library",
        "@com_github_jackc_pgx_v5//:go_default_library",
        "@com_github_jackc_pgx_v5//pgxpool:go_default_library",
        "@com_github_opencontainers_runtime_spec//specs-go:go_default_library",
        "@org_golang_x_sys//unix:go_default_library",
    ],
)
