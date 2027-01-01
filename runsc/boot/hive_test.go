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
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/hive"
	"gvisor.dev/gvisor/pkg/sentry/control/controlapi"
	"gvisor.dev/gvisor/pkg/sentry/state"
	"gvisor.dev/gvisor/pkg/test/testutil"
	"gvisor.dev/gvisor/runsc/config"
)

func TestHive(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Hive workers")
}

var _ = ginkgo.It("branches an anonymous mapping and its workspace across fresh Sentries", func(ctx ginkgo.SpecContext) {
	dsn := os.Getenv("HIVE_TEST_DSN")
	if dsn == "" {
		ginkgo.Skip("HIVE_TEST_DSN must point to a disposable PostgreSQL database with the Hive schema")
	}
	pool, err := pgxpool.New(ctx, dsn)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	ginkgo.DeferCleanup(pool.Close)
	repo := testutil.RandomID("worker")
	_, err = pool.Exec(ctx, "INSERT INTO csf_hive_repositories (name, created_at) VALUES ($1, now())", repo)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	ginkgo.DeferCleanup(func(ctx ginkgo.SpecContext) error {
		_, err := pool.Exec(ctx, `WITH refs AS (DELETE FROM csf_hive_refs WHERE repository = $1),
		    paths AS (DELETE FROM csf_hive_tree_paths WHERE repository = $1),
		    indexes AS (DELETE FROM csf_hive_tree_indexes WHERE repository = $1),
		    objects AS (DELETE FROM csf_hive_objects WHERE repository = $1)
		    DELETE FROM csf_hive_repositories WHERE name = $1`, repo)
		return err
	})
	q := hive.New(pool)
	const addr = 0x40000000
	image := hive.OpenWorkerParams{
		Repository:  repo,
		MemoryStart: addr,
		MemoryEnd:   addr + 8192,
		FileNames:   []string{"data", "bin/tool", "tool"},
		MaxFileSize: 4096,
	}
	worker, err := testutil.FindFile("test/hive/worker")
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	root := filepath.Join(ginkgo.GinkgoTB().TempDir(), "root")
	gomega.Expect(os.Mkdir(root, 0755)).To(gomega.Succeed())
	gomega.Expect(testutil.Copy(worker, filepath.Join(root, "worker"))).To(gomega.Succeed())
	gomega.Expect(os.Mkdir(filepath.Join(root, "work"), 0755)).To(gomega.Succeed())
	// A regular file prevents the automatic /tmp mount in each worker.
	gomega.Expect(os.WriteFile(filepath.Join(root, "tmp"), nil, 0444)).To(gomega.Succeed())

	bootIDs := make(map[string]bool)
	run := func(branch, parent string) string {
		ginkgo.By("running worker " + branch)
		ref := "refs/heads/" + branch
		if parent != "" {
			gomega.Expect(q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: ref, Revision: parent})).To(gomega.Equal(parent))
		}
		opts := image
		opts.BaseCommit = parent
		if parent == "" {
			opts.Executables = []string{"bin/tool"}
			opts.Symlinks = []string{"tool"}
		}
		if branch == "x" {
			opts.MemoryEnd += 4096
		}
		lifetime, cancel := context.WithCancel(ctx)
		defer cancel()
		w, err := q.NewWorker(lifetime, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer func() { gomega.Expect(w.Close(ctx)).To(gomega.Succeed()) }()
		if parent == "" {
			gomega.Expect(w.WriteAt("tool", 0, []byte("bin/tool"))).To(gomega.Succeed())
			gomega.Expect(w.WriteAt("bin/tool", 0, []byte{0, 0xff})).To(gomega.Succeed())
		}
		conf := testConfig()
		conf.Platform = "ptrace"
		conf.DirectFS = false
		conf.SignalUnkillablePolicy = config.SignalUnkillableLinux
		spec := testSpec()
		spec.Root.Path = root
		spec.Process.Args = []string{"/worker", branch}
		stdin, send, err := os.Pipe()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer stdin.Close()
		defer send.Close()
		recv, stdout, err := os.Pipe()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer recv.Close()
		defer stdout.Close()
		defer context.AfterFunc(ctx, func() { recv.Close() })()
		l, cleanup, err := createLoaderWithArgs(conf, spec, func(args *Args) {
			for i, f := range []*os.File{stdin, stdout} {
				gomega.Expect(unix.Dup3(int(f.Fd()), args.StdioFDs[i], unix.O_CLOEXEC)).To(gomega.Succeed())
			}
		})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		stdin.Close()
		stdout.Close()
		defer cleanup()
		defer l.Destroy()
		gomega.Expect(l.PrepareHive(w, "/work")).To(gomega.Succeed())
		go func() { <-l.ctrl.manager.startResultChan }()
		gomega.Expect(l.Run()).To(gomega.Succeed())
		exited := false
		defer func() {
			if !exited {
				cancel()
				l.k.Kill(linux.WaitStatusTerminationSignal(linux.SIGKILL))
				l.WaitExit()
			}
		}()
		id := l.k.BootID()
		ginkgo.GinkgoWriter.Printf("worker %s: boot ID %s\n", branch, id)
		gomega.Expect(id).NotTo(gomega.BeEmpty())
		gomega.Expect(bootIDs).NotTo(gomega.HaveKey(id))
		bootIDs[id] = true
		wait := func(want string) {
			var b [1]byte
			_, err := io.ReadFull(recv, b[:])
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(string(b[:])).To(gomega.Equal(want))
		}
		wait("R")
		if branch == "p" {
			gomega.Expect(l.saveWithOpts(&state.SaveOpts{}, &controlapi.SaveRestoreExecOpts{})).To(
				gomega.MatchError(gomega.ContainSubstring("cannot checkpoint a Hive worker")))
		}
		if branch == "s" {
			// The worker already has an open descriptor and has read this byte.
			gomega.Expect(w.WriteAt("data", 1, []byte{'!'})).To(gomega.Succeed())
		}
		if branch == "c" {
			// A discarded page must be fetched and verified again.
			rows, err := pool.Exec(ctx, `UPDATE csf_hive_objects SET content = set_byte(content, 0, 0)
			    WHERE repository = $1 AND type = 'blob' AND content = $2`, repo, bytes.Repeat([]byte{'z'}, 4096))
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(rows.RowsAffected()).To(gomega.Equal(int64(1)))
		}
		gomega.Expect(send.WriteString("1")).To(gomega.Equal(1))
		if branch == "x" || branch == "c" {
			status := l.WaitExit()
			exited = true
			gomega.Expect(status.Signaled()).To(gomega.BeTrue(), "worker exited with %s", status)
			gomega.Expect(status.TerminationSignal()).To(gomega.Equal(linux.SIGBUS))
			return ""
		}
		wait("W")
		// Inspect the SQL row while the worker still has the file open.
		gomega.Expect(q.ReadFile(ctx, hive.ReadFileParams{
			Repository: repo, Worker: w.ID(), Name: "data", FileOffset: 4095, Length: 1,
		})).To(gomega.Equal([]byte(branch)))
		revision, err := l.CommitHive(ctx, ref, parent)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.GinkgoWriter.Printf("worker %s: revision %s\n", branch, revision)
		gomega.Expect(send.WriteString("2")).To(gomega.Equal(1))
		status := l.WaitExit()
		exited = true
		gomega.Expect(status).To(gomega.Equal(linux.WaitStatus(0)))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: ref})).To(gomega.Equal(revision))
		return revision
	}

	base := run("p", "")
	a := run("a", base)
	b := run("b", base)
	for branch, revision := range map[byte]string{'p': base, 'a': a, 'b': b} {
		page := bytes.Repeat([]byte{'p'}, 4096)
		file := bytes.Clone(page)
		page[0], file[4095] = branch, branch
		gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: addr})).To(gomega.Equal(page))
		gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: addr + 4096})).To(gomega.Equal(bytes.Repeat([]byte{'z'}, 4096)))
		gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: "data"})).To(gomega.Equal(file))
	}
	run("s", base)
	run("l", base)
	run("x", base)
	run("c", base)
}, ginkgo.SpecTimeout(time.Minute))
