// Copyright 2027 The gVisor Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package bazel_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"time"
)

// runABSLDev times commands inside a fresh Abseil container. Validation and
// the source edit happen outside the individual command timings.
func runABSLDev() error {
	durations := make(map[string]time.Duration)
	measure := func(name, program string, args ...string) (string, error) {
		start := time.Now()
		out, err := exec.Command(program, args...).CombinedOutput()
		durations[name] = time.Since(start)
		if err != nil {
			return "", fmt.Errorf("%s: %w\n%s", name, err, out)
		}
		return string(out), nil
	}
	bazel := func(name string, want map[string]int, args ...string) error {
		const log = "/tmp/actions.json"
		cmd := append([]string{"--host_jvm_args=-XX:ActiveProcessorCount=8"}, args...)
		cmd = append(cmd, "--jobs=8", "--spawn_strategy=local", "-c", "opt",
			"--host_cxxopt=-std=c++14", "--cxxopt=-std=c++14",
			"--execution_log_json_file="+log, "//absl/base:errno_saver_test")
		out, err := measure(name, "bazel", cmd...)
		if err != nil {
			return err
		}
		f, err := os.Open(log)
		if err != nil {
			return err
		}
		defer f.Close()
		// Bazel writes consecutive JSON objects, one per executed spawn.
		dec := json.NewDecoder(f)
		got := make(map[string]int)
		for {
			var action struct{ Mnemonic string }
			if err := dec.Decode(&action); err == io.EOF {
				break
			} else if err != nil {
				return fmt.Errorf("%s execution log: %w", name, err)
			}
			got[action.Mnemonic]++
		}
		if !maps.Equal(got, want) {
			return fmt.Errorf("%s: got actions %v, want %v\n%s", name, got, want, out)
		}
		return nil
	}
	checkBinary := func(test string) error {
		out, err := exec.Command("bazel-bin/absl/base/errno_saver_test").CombinedOutput()
		if err != nil {
			return fmt.Errorf("running %s: %w\n%s", test, err, out)
		}
		if !bytes.Contains(out, []byte("[       OK ] ErrnoSaverTest."+test+" ")) {
			return fmt.Errorf("expected %s to pass:\n%s", test, out)
		}
		return nil
	}

	if err := bazel("clean", map[string]int{"CppCompile": 18, "CppLink": 4}, "build"); err != nil {
		return err
	}
	if err := checkBinary("Works"); err != nil {
		return err
	}
	if err := bazel("noop", nil, "build"); err != nil {
		return err
	}
	if err := checkBinary("Works"); err != nil {
		return err
	}
	const source = "absl/base/internal/errno_saver_test.cc"
	const edited = "TEST(ErrnoSaverTest, RestoresErrno)"
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	data = bytes.Replace(data, []byte("TEST(ErrnoSaverTest, Works)"), []byte(edited), 1)
	if err := os.WriteFile(source, data, 0644); err != nil {
		return err
	}
	status, err := measure("git_status", "git", "status", "--porcelain", "-uno")
	if err != nil {
		return err
	}
	if status != " M "+source+"\n" {
		return fmt.Errorf("unexpected git status: %q", status)
	}
	matches, err := measure("git_grep", "git", "grep", "--threads=4", "-l", "-F", edited, "--", "absl/*.cc")
	if err != nil {
		return err
	}
	if matches != source+"\n" {
		return fmt.Errorf("unexpected git grep result: %q", matches)
	}
	if err := bazel("incremental", map[string]int{"CppCompile": 1, "CppLink": 1}, "build"); err != nil {
		return err
	}
	if err := checkBinary("RestoresErrno"); err != nil {
		return err
	}
	if err := bazel("test", map[string]int{"TestRunner": 1}, "test", "--nocache_test_results"); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(durations)
}
