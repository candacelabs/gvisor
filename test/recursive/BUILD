load("//tools:defs.bzl", "go_test", "local_test_tags")

package(
    default_applicable_licenses = ["//:license"],
    licenses = ["notice"],
)

go_test(
    name = "recursive_test",
    size = "medium",
    srcs = ["recursive_test.go"],
    data = ["//:release"],
    local = True,
    tags = [
        "exclusive",
        "external",
        "manual",
    ] + local_test_tags,
    deps = [
        "//pkg/test/testutil",
        "@com_github_onsi_ginkgo_v2//:go_default_library",
        "@com_github_onsi_gomega//:go_default_library",
        "@com_github_opencontainers_runtime_spec//specs-go:go_default_library",
    ],
)
