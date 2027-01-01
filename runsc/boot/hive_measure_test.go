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

package boot

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/gvisordetect"
	"gvisor.dev/gvisor/pkg/hive"
	"gvisor.dev/gvisor/runsc/config"
)

// test/hive/demo/compare supplies the private database and the static C guest.
var _ = ginkgo.It("measures Hive across fresh Sentries", func(ctx ginkgo.SpecContext) {
	if os.Getenv("HIVE_PAGES") == "" || os.Getenv("HIVE_TEST_DSN") == "" {
		ginkgo.Skip("use test/hive/demo/run compare")
	}
	gomega.Expect(gvisordetect.RunningInGVisor()).To(gomega.BeTrue())
	rounds, err := strconv.Atoi(os.Getenv("HIVE_ROUNDS"))
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	gomega.Expect(rounds).To(gomega.BeNumerically(">=", 2))
	gomega.Expect(rounds).To(gomega.BeNumerically("<=", 255))
	pool, err := pgxpool.New(ctx, os.Getenv("HIVE_TEST_DSN")+" pool_max_conns=1")
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer pool.Close()
	lifetime, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	q := hive.New(pool)
	const base = 0x40000000
	const page = 4096
	want := func(k, round int) []byte {
		stamp := uint64(round)
		if round%2 != 0 {
			stamp = ^stamp
		}
		data := make([]byte, page)
		for j := 0; j < page; j += 8 {
			binary.LittleEndian.PutUint64(data[j:], (uint64(k)*0x0101010101010101)^stamp)
		}
		return data
	}
	run := func(n, round int, opts hive.OpenWorkerParams) string {
		ref := fmt.Sprintf("refs/heads/round-%d", round)
		parent, err := q.Fork(ctx, hive.ForkParams{Repository: opts.Repository, RefName: ref, Revision: opts.BaseCommit})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(parent).To(gomega.Equal(opts.BaseCommit))
		w, err := q.NewWorker(lifetime, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer func() { gomega.Expect(w.Close(ctx)).To(gomega.Succeed()) }()
		conf := testConfig()
		conf.Platform = "ptrace"
		conf.DirectFS = false
		conf.SignalUnkillablePolicy = config.SignalUnkillableLinux
		spec := testSpec()
		spec.Root.Path = "/bench"
		spec.Process.Args = []string{"/copy", strconv.Itoa(n), strconv.Itoa(round), "hive"}
		in, send, err := os.Pipe()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer send.Close()
		recv, out, err := os.Pipe()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer recv.Close()
		defer context.AfterFunc(ctx, func() { recv.Close(); send.Close() })()
		l, cleanup, err := createLoaderWithArgs(conf, spec, func(args *Args) {
			for i, f := range []*os.File{in, out} {
				gomega.Expect(unix.Dup3(int(f.Fd()), args.StdioFDs[i], unix.O_CLOEXEC)).To(gomega.Succeed())
			}
		})
		in.Close()
		out.Close()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer cleanup()
		defer l.Destroy()
		gomega.Expect(l.PrepareHive(w, "/work")).To(gomega.Succeed())
		go func() { <-l.ctrl.manager.startResultChan }()
		gomega.Expect(l.Run()).To(gomega.Succeed())
		var signal [1]byte
		_, err = io.ReadFull(recv, signal[:])
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(string(signal[:])).To(gomega.Equal("W"))
		start := time.Now()
		rev, err := l.CommitHive(ctx, ref, parent)
		publish := time.Since(start)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(send.WriteString("C")).To(gomega.Equal(1))
		// copy.c sends CLOCK_MONOTONIC intervals in ns and two sample bytes.
		var sample [7]uint64
		gomega.Expect(binary.Read(recv, binary.LittleEndian, &sample)).To(gomega.Succeed())
		gomega.Expect(l.WaitExit()).To(gomega.Equal(linux.WaitStatus(0)))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: opts.Repository, RefName: ref})).To(gomega.Equal(rev))
		fmt.Printf("sample,%d,%d,%s,%d,%d,%d,%d,%02x,%02x,%s,%s,%d,%d\n", n, round, l.k.BootID(),
			sample[0], sample[1], publish, sample[2], sample[3], sample[4], parent, rev, sample[5], sample[6])
		return rev
	}
	for _, size := range strings.Fields(os.Getenv("HIVE_PAGES")) {
		n, err := strconv.Atoi(size)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(n).To(gomega.BeNumerically(">", 0))
		gomega.Expect(n).To(gomega.BeNumerically("<=", 256))
		repo := strconv.Itoa(n)
		_, err = pool.Exec(ctx, `INSERT INTO csf_hive_repositories(name, created_at) VALUES ($1, now())`, repo)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		opts := hive.OpenWorkerParams{Repository: repo, MemoryStart: base, MemoryEnd: base + int64(n)*page}
		seed, err := q.NewWorker(lifetime, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		for i := range n {
			gomega.Expect(seed.WriteMemory(ctx, base+uint64(i)*page, want(i, 0))).To(gomega.Succeed())
		}
		opts.BaseCommit, err = q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: seed.ID(), RefName: "refs/heads/main"})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(seed.Close(ctx)).To(gomega.Succeed())
		for i := range rounds {
			opts.BaseCommit = run(n, i+1, opts)
		}
		for i := range n {
			data, err := q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: opts.BaseCommit, Address: base + int64(i)*page})
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(data).To(gomega.Equal(want(i, rounds)))
		}
	}
}, ginkgo.SpecTimeout(15*time.Minute))
