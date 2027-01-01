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

// Package recursive_test checks that runsc under stock gVisor can host two
// independent worker kernels. Run with a static /usr/bin/busybox and stock
// /usr/local/bin/runsc. Set DEVELOPMENT_RELEASE to test an older launcher.
package recursive_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"gvisor.dev/gvisor/pkg/test/testutil"
)

func TestRecursive(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Nested runsc")
}

const identify = `
	test "$$" = 1
	test "$(/busybox hostname)" = "$0"
	test "$(/busybox cat /proc/gvisor/kernel_is_gvisor)" = gvisor
	test -f "/$0-only"
	echo "kernel $0 $(/busybox cat /proc/sys/kernel/random/boot_id)"
`

const worker = `
	test ! -e /stock-only
	test ! -e /development-only
	test ! -e "/$1-only"
	test ! -e /runtime
	read -r challenge
	echo "reply $0 $(echo "$0:$challenge" | /busybox sha256sum)"
`

const runsc = `
	runsc() {
		/runtime/runsc --root=/run/runsc --platform=ptrace --network=none \
			--ignore-cgroups --directfs=false --gvisor-marker-file \
			--gofer-network-namespace=new --signal-unkillable-policy=linux \
			--in-sandbox-cgroup=v2 "$@"
	}
`

// Hold both workers at a read until their parent has captured their states.
// Each pair of pipes connects one worker's stdin and stdout to the parent.
const development = `
	test ! -e /stock-only
	cd /tmp
	/busybox mkfifo in-a out-a in-b out-b
	runsc run --bundle=/worker-a worker-a <in-a >out-a &
	a=$!
	exec 3>in-a 4<out-a
	runsc run --bundle=/worker-b worker-b <in-b >out-b &
	b=$!
	exec 5>in-b 6<out-b
	read -r first <&4
	read -r second <&6
	echo "$first"
	echo "$second"
	runsc list --sandbox --format=json
	echo "$1" >&3
	echo "$2" >&5
	read -r first <&4
	read -r second <&6
	echo "$first"
	echo "$second"
	wait "$a"
	wait "$b"
`

// bundle builds a read-only root without the host mounts in the default spec.
func bundle(name, script string, args ...string) string {
	ginkgo.GinkgoHelper()
	spec := testutil.NewSpecWithArgs(append([]string{"/busybox", "sh", "-eu", "-c", identify + script, name}, args...)...)
	spec.Root.Path = "rootfs"
	spec.Hostname = name
	spec.Process.Env = []string{"PATH=/", "HOME=/tmp"}
	spec.Mounts = []specs.Mount{
		{Type: "proc", Destination: "/proc"},
		{Type: "sysfs", Destination: "/sys"},
		{Type: "tmpfs", Destination: "/dev"},
		{Type: "tmpfs", Destination: "/tmp"},
		{Type: "tmpfs", Destination: "/run"},
	}
	if strings.HasPrefix(name, "worker-") {
		spec.Process.Capabilities = nil
	} else {
		spec.Mounts = append(spec.Mounts, specs.Mount{Type: "cgroup", Destination: "/sys/fs/cgroup"})
	}
	dir, cleanup, err := testutil.SetupBundleDir(spec)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	ginkgo.DeferCleanup(cleanup)
	root := filepath.Join(dir, "rootfs")
	gomega.Expect(os.Mkdir(root, 0755)).To(gomega.Succeed())
	gomega.Expect(testutil.Copy("/usr/bin/busybox", filepath.Join(root, "busybox"))).To(gomega.Succeed())
	gomega.Expect(os.WriteFile(filepath.Join(root, name+"-only"), nil, 0644)).To(gomega.Succeed())
	return dir
}

var _ = ginkgo.It("runs sibling workers under the development kernel", func(ctx ginkgo.SpecContext) {
	if runtime.GOARCH != "amd64" {
		ginkgo.Skip("nested ptrace requires register sets that the arm64 Sentry does not support")
	}
	candidate, err := testutil.FindFile("release")
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	launcher := testutil.StringFromEnv("DEVELOPMENT_RELEASE", candidate)
	challenges := []string{testutil.RandomID("a"), testutil.RandomID("b")}
	dev := bundle("development", runsc+development, challenges...)
	stock := bundle("stock", runsc+`runsc run --bundle=/development development`)
	// Dereference the runfile symlinks before entering the stock sandbox.
	stage := func(parent, source string) {
		ginkgo.GinkgoHelper()
		cmd := exec.CommandContext(ctx, "cp", "-RL", source, filepath.Join(parent, "rootfs", "runtime"))
		out, err := cmd.CombinedOutput()
		gomega.Expect(err).NotTo(gomega.HaveOccurred(), "%s", out)
	}
	stage(dev, candidate)
	stage(stock, launcher)
	a := bundle("worker-a", worker, "worker-b")
	b := bundle("worker-b", worker, "worker-a")
	gomega.Expect(os.Rename(a, filepath.Join(dev, "rootfs", "worker-a"))).To(gomega.Succeed())
	gomega.Expect(os.Rename(b, filepath.Join(dev, "rootfs", "worker-b"))).To(gomega.Succeed())
	gomega.Expect(os.Rename(dev, filepath.Join(stock, "rootfs", "development"))).To(gomega.Succeed())

	state := filepath.Join(stock, "state")
	// The stock runtime must use its own sidecar binaries.
	ginkgo.GinkgoT().Setenv("GVISOR_SIDECAR_BINARIES_DIR", "")
	outer := testutil.StringFromEnv("STOCK_RUNSC", "/usr/local/bin/runsc")
	cmd := exec.CommandContext(ctx, outer, "--root="+state, "--rootless", "--platform=systrap",
		"--network=none", "--gofer-network-namespace=new", "--ignore-cgroups", "--gvisor-marker-file", "--directfs=false",
		"--in-sandbox-cgroup=v2", "--signal-unkillable-policy=linux", "--systrap-disable-syscall-patching",
		"run", "--bundle="+stock, "stock")
	cmd.Stderr = ginkgo.GinkgoWriter
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.Output()
	if err != nil {
		cleanup := exec.Command(outer, "--root="+state, "--rootless", "delete", "--force", "stock")
		cleanup.Stderr = ginkgo.GinkgoWriter
		_ = cleanup.Run()
	}
	ginkgo.GinkgoWriter.Write(out)
	gomega.Expect(err).NotTo(gomega.HaveOccurred(), "%s", out)
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	gomega.Expect(lines).To(gomega.HaveLen(7), "%s", out)
	ids := make(map[string]bool)
	for i, name := range []string{"stock", "development", "worker-a", "worker-b"} {
		id, ok := strings.CutPrefix(string(lines[i]), "kernel "+name+" ")
		gomega.Expect(ok).To(gomega.BeTrue(), "%s", lines[i])
		gomega.Expect(id).To(gomega.MatchRegexp(`^[a-f0-9-]{36}$`))
		ids[id] = true
	}
	gomega.Expect(ids).To(gomega.HaveLen(4), "%s", out)
	var workers []specs.State
	gomega.Expect(json.Unmarshal(lines[4], &workers)).To(gomega.Succeed())
	gomega.Expect(workers).To(gomega.HaveLen(2))
	for i, name := range []string{"worker-a", "worker-b"} {
		gomega.Expect(workers).To(gomega.ContainElement(gomega.HaveField("ID", name)))
		gomega.Expect(workers[i].Status).To(gomega.Equal(specs.StateRunning))
		gomega.Expect(workers[i].Pid).To(gomega.BeNumerically(">", 0))
		digest := sha256.Sum256([]byte(name + ":" + challenges[i] + "\n"))
		gomega.Expect(string(lines[5+i])).To(gomega.Equal(fmt.Sprintf("reply %s %x  -", name, digest)))
	}
	gomega.Expect(workers[0].Pid).NotTo(gomega.Equal(workers[1].Pid))
}, ginkgo.SpecTimeout(2*time.Minute))
