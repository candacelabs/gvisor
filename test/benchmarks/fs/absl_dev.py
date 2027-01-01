# Copyright 2027 The gVisor Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Time a developer workflow in a fresh benchmarks/absl container."""

from collections import Counter
import json
from pathlib import Path
import subprocess
import time


def main():
  durations = {}
  source = Path("absl/base/internal/errno_saver_test.cc")
  log = Path("/tmp/actions.json")

  def measure(name, *command):
    start = time.monotonic_ns()
    result = subprocess.run(
        command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True
    )
    durations[name] = time.monotonic_ns() - start
    if result.returncode:
      raise RuntimeError(f"{name} exited {result.returncode}:\n{result.stdout}")
    return result.stdout

  def bazel(name, expected, *args):
    output = measure(
        name, "bazel", "--host_jvm_args=-XX:ActiveProcessorCount=8", *args,
        "--jobs=8", "--spawn_strategy=local", "-c", "opt",
        "--host_cxxopt=-std=c++14", "--cxxopt=-std=c++14",
        f"--execution_log_json_file={log}", "//absl/base:errno_saver_test",
    )
    # Bazel writes consecutive JSON objects, one per executed spawn.
    data = log.read_text()
    actions = Counter()
    decoder = json.JSONDecoder()
    while data:
      action, end = decoder.raw_decode(data)
      actions[action["mnemonic"]] += 1
      data = data[end:].lstrip()
    if actions != expected:
      raise RuntimeError(f"{name}: got {actions}, want {expected}\n{output}")

  def check_binary(test):
    output = subprocess.check_output(
        ["bazel-bin/absl/base/errno_saver_test"], text=True
    )
    if f"[       OK ] ErrnoSaverTest.{test} " not in output:
      raise RuntimeError(f"Expected {test} to pass:\n{output}")

  # The Abseil image pins Bazel and the source tree. Check that each build
  # does the same work across runtimes, including a no-op with no spawns.
  bazel("clean", {"CppCompile": 18, "CppLink": 4}, "build")
  check_binary("Works")
  bazel("noop", {}, "build")
  check_binary("Works")

  edited = "TEST(ErrnoSaverTest, RestoresErrno)"
  source.write_text(
      source.read_text().replace("TEST(ErrnoSaverTest, Works)", edited)
  )
  status = measure("git_status", "git", "status", "--porcelain", "-uno")
  if status != f" M {source}\n":
    raise RuntimeError(f"Unexpected git status: {status!r}")
  matches = measure(
      "git_grep", "git", "grep", "--threads=4", "-l", "-F", edited,
      "--", "absl/*.cc",
  )
  if matches != f"{source}\n":
    raise RuntimeError(f"Unexpected git grep result: {matches!r}")

  bazel("incremental", {"CppCompile": 1, "CppLink": 1}, "build")
  check_binary("RestoresErrno")
  bazel("test", {"TestRunner": 1}, "test", "--nocache_test_results")
  print(json.dumps(durations))


if __name__ == "__main__":
  main()
