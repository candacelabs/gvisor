load("@bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("//tools:defs.bzl", "cc_binary", "go_test")
load("//tools/bazeldefs:defs.bzl", "MUSL_PLATFORM_BY_ARCH")

package(
    default_applicable_licenses = ["//:license"],
    licenses = ["notice"],
)

cc_binary(
    name = "worker",
    testonly = 1,
    srcs = ["worker.cc"],
    linkopts = ["-static"],
    tags = ["manual"],
)

platform_transition_filegroup(
    name = "worker_static",
    testonly = 1,
    srcs = [":worker"],
    target_platform = select({arch: str(platform) for arch, platform in MUSL_PLATFORM_BY_ARCH.items()}),
    visibility = ["//runsc/boot:__pkg__"],
)

# Pass --test_env=HIVE_TEST_DSN for a local PostgreSQL with the Hive schema.
go_test(
    name = "hive_test",
    srcs = ["hive_test.go"],
    local = True,
    tags = ["external"],
    deps = [
        "//pkg/hive",
        "@com_github_jackc_pgx_v5//:go_default_library",
        "@com_github_onsi_ginkgo_v2//:go_default_library",
        "@com_github_onsi_gomega//:go_default_library",
    ],
)
