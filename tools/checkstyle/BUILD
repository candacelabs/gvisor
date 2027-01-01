load("//tools:defs.bzl", "go_binary", "go_test")

package(
    default_applicable_licenses = ["//:license"],
    licenses = ["notice"],
)

go_binary(
    name = "checkstyle",
    srcs = ["main.go"],
)

go_test(
    name = "checkstyle_test",
    size = "small",
    srcs = [
        "main.go",
        "main_test.go",
    ],
    deps = [
        "@com_github_onsi_ginkgo_v2//:go_default_library",
        "@com_github_onsi_gomega//:go_default_library",
    ],
)
