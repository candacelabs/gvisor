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

package ptrace

import (
	"testing"
	"unsafe"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/hostarch"
)

func TestStub(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Ptrace stub placement")
}

var _ = ginkgo.It("preserves an occupied top page and releases discarded probes", func() {
	page := uintptr(hostarch.PageSize)
	const flags = unix.MAP_ANONYMOUS | unix.MAP_PRIVATE
	// Keep a page mapped below the probe range so a larger concurrent
	// mapping by the Go runtime cannot extend into the released pages.
	guard, err := unix.MmapPtr(-1, 0, nil, 9*page, unix.PROT_READ|unix.PROT_WRITE, flags)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer unix.MunmapPtr(guard, page)
	base := unsafe.Add(guard, page)
	top := unsafe.Add(base, 7*page)
	defer unix.MunmapPtr(top, page)
	*(*byte)(top) = 42
	gomega.Expect(unix.MunmapPtr(base, 7*page)).To(gomega.Succeed())

	addr := mapStub(uintptr(base), uintptr(top)+page, page)
	defer unix.RawSyscall(unix.SYS_MUNMAP, addr, page, 0)
	gomega.Expect(*(*byte)(top)).To(gomega.Equal(byte(42)))
	gomega.Expect(addr).To(gomega.Equal(uintptr(top) - page))
	*(*byte)(unsafe.Add(base, 6*page)) = 1

	// Every page below the stub must be available in a single mapping.
	free, err := unix.MmapPtr(-1, 0, base, 6*page, unix.PROT_NONE, flags|unix.MAP_FIXED_NOREPLACE)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer unix.MunmapPtr(free, 6*page)
	gomega.Expect(free).To(gomega.Equal(base))
})
