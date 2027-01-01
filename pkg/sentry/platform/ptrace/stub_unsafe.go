// Copyright 2018 The gVisor Authors.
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
	"unsafe"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/hostarch"
	"gvisor.dev/gvisor/pkg/log"
	"gvisor.dev/gvisor/pkg/safecopy"
)

// stub is defined in arch-specific assembly.
func stub()

// addrOfStub returns the start address of stub.
//
// In Go 1.17+, Go references to assembly functions resolve to an ABIInternal
// wrapper function rather than the function itself. We must reference from
// assembly to get the ABI0 (i.e., primary) address.
func addrOfStub() uintptr

// stubCall calls the stub at the given address with the given pid.
func stubCall(addr, pid uintptr)

// stubInit copies the stub to its permanent location and makes it executable.
func stubInit() {
	src := addrOfStub()
	size := safecopy.FindEndAddress(src) - src
	length := hostarch.MustPageRoundUp(size)
	dst := mapStub(hostarch.PageSize, maximumUserAddress, length)
	copy(unsafe.Slice((*byte)(unsafe.Pointer(dst)), size), unsafe.Slice((*byte)(unsafe.Pointer(src)), size))
	if _, _, errno := unix.RawSyscall(unix.SYS_MPROTECT, dst, length, unix.PROT_EXEC|unix.PROT_READ); errno != 0 {
		panic("mprotect ptrace stub: " + errno.Error())
	}
	stubStart, stubEnd = dst, dst+length
}

// mapStub reserves a high, writable mapping in [low, limit) so the guest
// retains as much address space as possible. A host Sentry may impose a
// lower ceiling than linux.TaskSize. Bisect the range on a miss: scanning
// the gap one page at a time can require trillions of mmap calls.
//
// Occupied pages can also cause misses. Keep the highest successful probe
// mapped throughout the search; it need not be the highest free page.
//
// Preconditions: low, limit and length are page-aligned. low is nonzero.
func mapStub(low, limit, length uintptr) uintptr {
	if length == 0 || low >= limit || length > limit-low {
		panic("invalid ptrace stub length")
	}
	unmap := func(addr uintptr) {
		if _, _, errno := unix.RawSyscall(unix.SYS_MUNMAP, addr, length, 0); errno != 0 {
			panic("munmap ptrace stub: " + errno.Error())
		}
	}

	top := limit - length
	high := top
	var best uintptr
	for low <= high {
		hint := top
		prot := uintptr(unix.PROT_WRITE | unix.PROT_READ)
		if high < top {
			hint = low + hostarch.PageRoundDown((high-low)/2)
			// Avoid populating anonymous pages for discarded probes.
			prot = unix.PROT_NONE
		}
		addr, _, errno := unix.RawSyscall6(
			unix.SYS_MMAP,
			hint,
			length,
			prot,
			unix.MAP_PRIVATE|unix.MAP_ANONYMOUS|unix.MAP_FIXED_NOREPLACE,
			0 /* fd */, 0 /* offset */)
		if errno != 0 || addr != hint {
			// Older kernels can ignore MAP_FIXED_NOREPLACE.
			if errno == 0 {
				unmap(addr)
			} else if errno != unix.ENOMEM && errno != unix.EEXIST {
				panic("mmap ptrace stub: " + errno.Error())
			}
			high = hint - hostarch.PageSize
			continue
		}
		if best != 0 {
			unmap(best)
		}
		best = addr
		low = addr + length
	}
	if best == 0 {
		panic("unable to place ptrace stub")
	}
	if best != top {
		log.Warningf("PERF: ptrace stub placement required a search below the address space limit")
		if _, _, errno := unix.RawSyscall(unix.SYS_MPROTECT, best, length, unix.PROT_READ|unix.PROT_WRITE); errno != 0 {
			panic("mprotect ptrace stub: " + errno.Error())
		}
	}
	return best
}
