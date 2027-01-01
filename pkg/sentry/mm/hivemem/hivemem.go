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

// Package hivemem maps and captures Sentry memory backed by Hive pages.
package hivemem

import (
	"fmt"
	"math"

	"gvisor.dev/gvisor/pkg/context"
	"gvisor.dev/gvisor/pkg/errors/linuxerr"
	"gvisor.dev/gvisor/pkg/hostarch"
	"gvisor.dev/gvisor/pkg/safemem"
	"gvisor.dev/gvisor/pkg/sentry/memmap"
	"gvisor.dev/gvisor/pkg/sentry/mm"
	"gvisor.dev/gvisor/pkg/usermem"
)

const pageSize = 4096

// Map installs a private read/write mapping at addr without replacing any
// existing mapping. addr and length must describe a nonempty, 4 KiB-aligned
// range.
//
// read returns one immutable 4 KiB page from the mapped version, keyed by its
// original virtual address. It must remain valid while any alias exists,
// support concurrent calls across address spaces, and must not reenter MM,
// since it is called under MM locks.
func Map(ctx context.Context, m *mm.MemoryManager, addr hostarch.Addr, length uint64, read func(context.Context, uint64) ([]byte, error)) error {
	if _, err := checkedRange(m, addr, length); err != nil {
		return err
	}
	if read == nil {
		return linuxerr.EINVAL
	}
	_, err := m.MMap(ctx, memmap.MMapOpts{
		Addr:      addr,
		Length:    length,
		Fixed:     true,
		NoReplace: true,
		Private:   true,
		Perms:     hostarch.ReadWrite,
		MaxPerms:  hostarch.ReadWrite,
		Mappable:  &mapping{base: uint64(addr), length: length, read: read},
		Name:      "[hive]",
	})
	return err
}

// Capture passes each page in a nonempty, 4 KiB-aligned range to write in
// virtual address order, using the mapping's current read permissions. write
// must consume the page before returning because the buffer is reused. An
// error stops capture; earlier calls to write may have already succeeded.
// Writes and mapping changes must be quiesced for a consistent capture.
func Capture(ctx context.Context, m *mm.MemoryManager, addr hostarch.Addr, length uint64, write func(uint64, []byte) error) error {
	ar, err := checkedRange(m, addr, length)
	if err != nil {
		return err
	}
	if write == nil {
		return linuxerr.EINVAL
	}
	page := make([]byte, pageSize)
	for addr := ar.Start; addr < ar.End; addr += pageSize {
		n, err := m.CopyIn(ctx, addr, page, usermem.IOOpts{})
		if err != nil {
			return fmt.Errorf("capture page %#x: %w", uint64(addr), err)
		}
		if n != len(page) {
			return fmt.Errorf("short copy of page %#x: %w", uint64(addr), linuxerr.EFAULT)
		}
		if err := write(uint64(addr), page); err != nil {
			return fmt.Errorf("write Hive page %#x: %w", uint64(addr), err)
		}
	}
	return nil
}

func checkedRange(m *mm.MemoryManager, addr hostarch.Addr, length uint64) (hostarch.AddrRange, error) {
	if hostarch.PageSize != pageSize {
		return hostarch.AddrRange{}, fmt.Errorf("using Hive memory requires 4 KiB host pages: %w", linuxerr.EOPNOTSUPP)
	}
	if m == nil || length == 0 || length > math.MaxInt64 || !addr.IsPageAligned() || !hostarch.IsPageAligned(length) {
		return hostarch.AddrRange{}, linuxerr.EINVAL
	}
	ar, ok := m.CheckIORange(addr, int64(length))
	if !ok || ar.Start != addr {
		return hostarch.AddrRange{}, linuxerr.EFAULT
	}
	return ar, nil
}

type mapping struct {
	memmap.MappableNoHugepages
	base   uint64
	length uint64
	read   func(context.Context, uint64) ([]byte, error)
}

// AddMapping implements memmap.Mappable.AddMapping.
func (*mapping) AddMapping(context.Context, memmap.MappingSpace, hostarch.AddrRange, uint64, bool) error {
	return nil
}

// RemoveMapping implements memmap.Mappable.RemoveMapping.
func (*mapping) RemoveMapping(context.Context, memmap.MappingSpace, hostarch.AddrRange, uint64, bool) {
}

// CopyMapping implements memmap.Mappable.CopyMapping.
func (*mapping) CopyMapping(context.Context, memmap.MappingSpace, hostarch.AddrRange, hostarch.AddrRange, uint64, bool) error {
	return nil
}

// Translate implements memmap.Mappable.Translate. Hive pages are filled
// directly into private PMAs.
func (*mapping) Translate(context.Context, memmap.MappableRange, memmap.MappableRange, hostarch.AccessType) ([]memmap.Translation, error) {
	return nil, linuxerr.EOPNOTSUPP
}

// ReadPrivatePage fills a new private page from the pinned revision.
func (m *mapping) ReadPrivatePage(ctx context.Context, offset uint64, dst safemem.BlockSeq) error {
	if offset >= m.length {
		return linuxerr.EFAULT
	}
	addr := m.base + offset
	page, err := m.read(ctx, addr)
	if err != nil {
		return fmt.Errorf("read Hive page %#x: %w", addr, err)
	}
	if len(page) != pageSize {
		return fmt.Errorf("invalid Hive page %#x: contains %d bytes, want %d", addr, len(page), pageSize)
	}

	_, err = safemem.CopySeq(dst, safemem.BlockSeqOf(safemem.BlockFromSafeSlice(page)))
	return err
}

// InvalidateUnsavable implements memmap.Mappable.InvalidateUnsavable.
func (*mapping) InvalidateUnsavable(context.Context) error {
	return fmt.Errorf("cannot checkpoint Hive memory mappings: %w", linuxerr.EOPNOTSUPP)
}
