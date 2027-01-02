load("@io_bazel_rules_go//extras:gomock.bzl", "gomock")
load("//tools:defs.bzl", "go_library", "go_test")

package(
    default_applicable_licenses = ["//:license"],
    licenses = ["notice"],
)

go_library(
    name = "tools",
    testonly = 1,
    srcs = [
        "ab.go",
        "absl.go",
        "fio.go",
        "hackbench.go",
        "hey.go",
        "iperf.go",
        "iperf3.go",
        "meminfo.go",
        "parser_util.go",
        "redis.go",
        "rubydev.go",
        "sysbench.go",
        "tools.go",
    ],
    importpath = "gvisor.dev/gvisor/test/benchmarks/tools",
    visibility = ["//:sandbox"],
)

gomock(
    name = "mock_reporter",
    testonly = True,
    out = "mock_reporter_test.go",
    library = ":tools",
    mock_names = {"metricReporter": "MockMetricReporter"},
    mockgen_tool = "@org_uber_go_mock//mockgen",
    package = "tools",
    source = "absl.go",
)

go_test(
    name = "tools_test",
    size = "small",
    srcs = [
        "ab_test.go",
        "absl_test.go",
        "fio_test.go",
        "hey_test.go",
        "iperf3_test.go",
        "iperf_test.go",
        "meminfo_test.go",
        "mock_reporter_test.go",
        "sysbench_test.go",
    ],
    embed = [":tools"],
    deps = [
        "@com_github_onsi_ginkgo_v2//:go_default_library",
        "@com_github_onsi_gomega//:go_default_library",
        "@org_uber_go_mock//gomock:go_default_library",
    ],
)
