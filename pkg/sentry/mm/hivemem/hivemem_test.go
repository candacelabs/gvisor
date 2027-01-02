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

package hivemem_test

import (
	"bytes"
	"testing"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/errors/linuxerr"
	"gvisor.dev/gvisor/pkg/hostarch"
	"gvisor.dev/gvisor/pkg/sentry/arch"
	"gvisor.dev/gvisor/pkg/sentry/contexttest"
	"gvisor.dev/gvisor/pkg/sentry/limits"
	"gvisor.dev/gvisor/pkg/sentry/memmap"
	"gvisor.dev/gvisor/pkg/sentry/mm"
	"gvisor.dev/gvisor/pkg/sentry/mm/hivemem"
	"gvisor.dev/gvisor/pkg/sentry/pgalloc"
	"gvisor.dev/gvisor/pkg/sentry/platform"
	"gvisor.dev/gvisor/pkg/usermem"
)

func TestHiveMemory(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Hive memory")
}

var _ = ginkgo.Describe("Hive memory mappings", func() {
	const pageSize = 4096

	var (
		ctx   context.Context
		m     *mm.MemoryManager
		base  hostarch.Addr
		reads []uint64
	)
	read := func(_ context.Context, addr uint64) ([]byte, error) {
		reads = append(reads, addr)
		return bytes.Repeat([]byte{byte((addr-uint64(base))/pageSize + 1)}, pageSize), nil
	}
	readPage := func(m *mm.MemoryManager, addr hostarch.Addr) []byte {
		ginkgo.GinkgoHelper()
		page := make([]byte, pageSize)
		gomega.Expect(m.CopyIn(ctx, addr, page, usermem.IOOpts{})).To(gomega.Equal(pageSize))
		return page
	}

	ginkgo.BeforeEach(func() {
		if hostarch.PageSize != pageSize {
			ginkgo.Skip("Hive memory requires 4 KiB host pages")
		}
		ctx = contexttest.RootContext(ginkgo.GinkgoTB())
		mf := pgalloc.MemoryFileFromContext(ctx)
		ginkgo.DeferCleanup(mf.Destroy)
		var err error
		m, err = mm.NewMemoryManager(platform.FromContext(ctx), mf)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.DeferCleanup(m.DecUsers, ctx)
		layout, err := m.SetMmapLayout(&arch.Context64{}, limits.FromContext(ctx))
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		base = layout.MinAddr + 0x10000
		reads = nil
	})

	ginkgo.It("reads only faulted pages even with eager locking for new maps", func() {
		gomega.Expect(m.MLockAll(ctx, mm.MLockAllOpts{Future: true, Mode: memmap.MLockEager})).To(gomega.Succeed())
		gomega.Expect(hivemem.Map(ctx, m, base, 3*pageSize, read)).To(gomega.Succeed())
		gomega.Expect(reads).To(gomega.BeEmpty())
		gomega.Expect(m.InvalidateUnsavable(ctx, make(map[memmap.Mappable]struct{}))).To(
			gomega.MatchError(gomega.ContainSubstring("cannot checkpoint Hive memory mappings")),
		)

		gomega.Expect(m.HandleUserFault(ctx, base+pageSize+1, hostarch.Read, 0)).To(gomega.Succeed())
		gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(base) + pageSize}))
		gomega.Expect(m.ResidentSetSize()).To(gomega.Equal(uint64(pageSize)))
	})

	ginkgo.It("reads the page again after MADV_DONTNEED", func() {
		gomega.Expect(hivemem.Map(ctx, m, base, pageSize, read)).To(gomega.Succeed())
		gomega.Expect(m.CopyOut(ctx, base+10, []byte{42}, usermem.IOOpts{})).To(gomega.Equal(1))
		want := bytes.Repeat([]byte{1}, pageSize)
		want[10] = 42
		gomega.Expect(readPage(m, base)).To(gomega.Equal(want))
		gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(base)}))

		gomega.Expect(m.Decommit(base, pageSize)).To(gomega.Succeed())
		gomega.Expect(m.ResidentSetSize()).To(gomega.BeZero())
		gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(base)}))
		gomega.Expect(readPage(m, base)).To(gomega.Equal(bytes.Repeat([]byte{1}, pageSize)))
		gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(base), uint64(base)}))
	})

	ginkgo.It("inherits a read-faulted page copy-on-write across fork", func() {
		gomega.Expect(hivemem.Map(ctx, m, base, pageSize, read)).To(gomega.Succeed())
		original := bytes.Repeat([]byte{1}, pageSize)
		gomega.Expect(readPage(m, base)).To(gomega.Equal(original))

		child, err := m.Fork(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.DeferCleanup(child.DecUsers, ctx)
		gomega.Expect(child.ResidentSetSize()).To(gomega.Equal(uint64(pageSize)))
		gomega.Expect(readPage(child, base)).To(gomega.Equal(original))

		gomega.Expect(child.CopyOut(ctx, base+10, []byte{42}, usermem.IOOpts{})).To(gomega.Equal(1))
		want := bytes.Clone(original)
		want[10] = 42
		gomega.Expect(readPage(child, base)).To(gomega.Equal(want))
		gomega.Expect(readPage(m, base)).To(gomega.Equal(original))
		gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(base)}))
	})

	ginkgo.It("uses the original page address when a mapping moves before its first access", func() {
		gomega.Expect(hivemem.Map(ctx, m, base, 2*pageSize, read)).To(gomega.Succeed())
		original, moved := base+pageSize, base+3*pageSize
		addr, err := m.MRemap(ctx, original, pageSize, pageSize, mm.MRemapOpts{Move: mm.MRemapMustMove, NewAddr: moved})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(addr).To(gomega.Equal(moved))
		gomega.Expect(reads).To(gomega.BeEmpty())

		gomega.Expect(readPage(m, moved)).To(gomega.Equal(bytes.Repeat([]byte{2}, pageSize)))
		gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(original)}))
	})

	ginkgo.DescribeTable("keeps only complete pages before a read error",
		func(badPage []byte, readErr error) {
			badAddr := base + pageSize
			gomega.Expect(hivemem.Map(ctx, m, base, 3*pageSize, func(ctx context.Context, addr uint64) ([]byte, error) {
				if addr == uint64(badAddr) {
					reads = append(reads, addr)
					return badPage, readErr
				}
				return read(ctx, addr)
			})).To(gomega.Succeed())

			buf := make([]byte, 3*pageSize)
			n, err := m.CopyIn(ctx, base, buf, usermem.IOOpts{})
			gomega.Expect(err).To(gomega.MatchError(linuxerr.EFAULT))
			gomega.Expect(n).To(gomega.Equal(pageSize))
			gomega.Expect(buf[:n]).To(gomega.Equal(bytes.Repeat([]byte{1}, pageSize)))
			gomega.Expect(m.ResidentSetSize()).To(gomega.Equal(uint64(pageSize)))
			gomega.Expect(reads).To(gomega.Equal([]uint64{uint64(base), uint64(badAddr)}))

			gomega.Expect(m.HandleUserFault(ctx, badAddr, hostarch.Read, 0)).To(gomega.BeAssignableToTypeOf(&memmap.BusError{}))
		},
		ginkgo.Entry("missing", []byte(nil), linuxerr.ENOENT),
		ginkgo.Entry("corrupt", []byte(nil), linuxerr.EIO),
		ginkgo.Entry("wrong size", []byte{1}, nil),
	)

	ginkgo.It("captures anonymous memory and refuses to overwrite it", func() {
		_, err := m.MMap(ctx, memmap.MMapOpts{
			Addr:     base,
			Length:   2 * pageSize,
			Fixed:    true,
			Private:  true,
			Perms:    hostarch.ReadWrite,
			MaxPerms: hostarch.ReadWrite,
		})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		n, err := m.CopyOut(ctx, base+pageSize-1, []byte{0x12, 0x34}, usermem.IOOpts{})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(n).To(gomega.Equal(2))
		gomega.Expect(hivemem.Map(ctx, m, base, pageSize, read)).To(gomega.MatchError(linuxerr.EEXIST))
		gomega.Expect(reads).To(gomega.BeEmpty())

		pages := make(map[uint64][]byte)
		write := func(addr uint64, page []byte) error {
			pages[addr] = bytes.Clone(page)
			return nil
		}
		gomega.Expect(hivemem.Capture(ctx, m, base, 2*pageSize, write)).To(gomega.Succeed())
		first, second := make([]byte, pageSize), make([]byte, pageSize)
		first[pageSize-1], second[0] = 0x12, 0x34
		gomega.Expect(pages).To(gomega.Equal(map[uint64][]byte{uint64(base): first, uint64(base) + pageSize: second}))

		gomega.Expect(m.MProtect(base+pageSize, pageSize, hostarch.NoAccess, false)).To(gomega.Succeed())
		clear(pages)
		gomega.Expect(hivemem.Capture(ctx, m, base, 2*pageSize, write)).To(gomega.MatchError(gomega.ContainSubstring("capture page")))
		gomega.Expect(pages).To(gomega.Equal(map[uint64][]byte{uint64(base): first}))
	})
})
