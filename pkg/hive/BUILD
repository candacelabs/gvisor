load("//tools:defs.bzl", "go_library")

package(
    default_applicable_licenses = ["//:license"],
    licenses = ["notice"],
)

go_library(
    name = "hive",
    srcs = [
        "db.go",
        "hive.go",
        "models.go",
        "publish.sql.go",
        "queries.sql.go",
    ],
    importpath = "gvisor.dev/gvisor/pkg/hive",
    visibility = ["//visibility:public"],
    deps = [
        "@com_github_jackc_pgx_v5//:go_default_library",
        "@com_github_jackc_pgx_v5//pgconn:go_default_library",
    ],
)
