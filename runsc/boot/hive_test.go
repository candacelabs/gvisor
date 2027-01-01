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
	"debug/elf"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/abi/linux"
	"gvisor.dev/gvisor/pkg/errors/linuxerr"
	"gvisor.dev/gvisor/pkg/gvisordetect"
	"gvisor.dev/gvisor/pkg/hive"
	"gvisor.dev/gvisor/pkg/sentry/control/controlapi"
	"gvisor.dev/gvisor/pkg/sentry/state"
	"gvisor.dev/gvisor/pkg/test/testutil"
	"gvisor.dev/gvisor/runsc/boot/sentryapi"
	"gvisor.dev/gvisor/runsc/config"
)

func TestHive(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Hive workers")
}

const hiveSpecTimeout = time.Minute

// hiveAcquireTracer reports when a worker starts acquiring a connection.
type hiveAcquireTracer struct {
	started chan struct{}
}

func (hiveAcquireTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (hiveAcquireTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t hiveAcquireTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	select {
	case t.started <- struct{}{}:
	default:
	}
	return ctx
}

func (hiveAcquireTracer) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

var _ = ginkgo.It("branches an anonymous mapping and its workspace across fresh Sentries", func(ctx ginkgo.SpecContext) {
	const (
		addr     = 0x40000000
		pageSize = 4096
	)
	if runtime.GOARCH != "amd64" || os.Getpagesize() != pageSize {
		ginkgo.Skip("nested Hive workers require amd64 with 4 KiB host pages")
	}
	dsn := os.Getenv("HIVE_TEST_DSN")
	if dsn == "" {
		ginkgo.Skip("HIVE_TEST_DSN must point to a disposable PostgreSQL database with the Hive schema")
	}
	nested, err := gvisordetect.RunningInGVisor()
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	if !nested {
		ginkgo.Skip("run the embedded Sentry under stock gVisor with --gvisor-marker-file")
	}
	pool, err := pgxpool.New(ctx, dsn)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	ginkgo.DeferCleanup(pool.Close)
	workerConfig := pool.Config()
	workerConfig.MaxConns = 1
	acquires := make(chan struct{}, 1)
	workerConfig.ConnConfig.Tracer = hiveAcquireTracer{started: acquires}
	workerPool, err := pgxpool.NewWithConfig(ctx, workerConfig)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	ginkgo.DeferCleanup(workerPool.Close)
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
	}, ginkgo.NodeTimeout(5*time.Second))
	q := hive.New(pool)
	workers := hive.New(workerPool)
	image := hive.OpenWorkerParams{
		Repository:  repo,
		MemoryStart: addr,
		MemoryEnd:   addr + 2*pageSize,
		FileNames:   []string{"data", "bin/tool", "tool", "script"},
		MaxFileSize: pageSize,
	}
	worker, err := testutil.FindFile("test/hive/worker")
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	root := filepath.Join(ginkgo.GinkgoTB().TempDir(), "root")
	gomega.Expect(os.Mkdir(root, 0755)).To(gomega.Succeed())
	gomega.Expect(testutil.Copy(worker, filepath.Join(root, "worker"))).To(gomega.Succeed())
	gomega.Expect(os.Mkdir(filepath.Join(root, "work"), 0755)).To(gomega.Succeed())
	gomega.Expect(os.WriteFile(filepath.Join(root, "work", "underlying-marker"), []byte("underlying"), 0444)).To(gomega.Succeed())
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
			opts.Executables = []string{"bin/tool", "script"}
			opts.Symlinks = []string{"tool"}
		}
		switch branch {
		case "s":
			opts.MaxFileSize = 65537
		case "x":
			opts.MemoryEnd += pageSize
		case "collision":
			exe, err := elf.Open(worker)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			opts.MemoryStart = int64(exe.Entry) &^ (pageSize - 1)
			opts.MemoryEnd = opts.MemoryStart + pageSize
			gomega.Expect(exe.Close()).To(gomega.Succeed())
		}
		lifetime, cancel := context.WithTimeout(ctx, hiveSpecTimeout)
		defer cancel()
		w, err := workers.NewWorker(lifetime, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.DeferCleanup(w.Close, ginkgo.NodeTimeout(5*time.Second))
		if parent == "" {
			gomega.Expect(w.WriteAt("tool", 0, []byte("bin/tool"))).To(gomega.Succeed())
			gomega.Expect(w.WriteAt("bin/tool", 0, []byte{0, 0xff})).To(gomega.Succeed())
			gomega.Expect(w.WriteAt("script", 0, []byte("#!/worker\nrestored\n"))).To(gomega.Succeed())
		}
		conf := testConfig()
		conf.Platform = "ptrace"
		conf.DirectFS = false
		conf.SignalUnkillablePolicy = config.SignalUnkillableLinux
		spec := testSpec()
		spec.Root.Path = root
		spec.Process.Cwd = "/work"
		spec.Process.Args = []string{"/worker", branch}
		if branch == "a" {
			spec.Process.Args[0] = "./script"
		}
		if branch == "s" {
			spec.Mounts = []specs.Mount{{Destination: "/work", Type: "tmpfs", Options: []string{"noexec"}}}
			admin := []string{"CAP_SYS_ADMIN"}
			spec.Process.Capabilities = &specs.LinuxCapabilities{Bounding: admin, Effective: admin, Permitted: admin}
		}
		stdin, send, err := os.Pipe()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer stdin.Close()
		defer send.Close()
		recv, stdout, err := os.Pipe()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer recv.Close()
		defer stdout.Close()
		defer context.AfterFunc(ctx, func() {
			send.Close()
			recv.Close()
		})()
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
		if branch == "collision" {
			gomega.Expect(l.run()).To(gomega.MatchError(gomega.ContainSubstring("file exists")))
			gomega.Expect(l.k.RootPIDNamespace().TaskWithID(1)).To(gomega.BeNil())
			return ""
		}
		if branch == "p" {
			gomega.Expect(l.ctrl.manager.Restore(&sentryapi.RestoreOpts{}, nil)).To(
				gomega.MatchError(gomega.ContainSubstring("cannot restore a checkpoint into a Hive worker")))
		}
		go func() { <-l.ctrl.manager.startResultChan }()
		gomega.Expect(l.Run()).To(gomega.Succeed())
		exit := make(chan linux.WaitStatus, 1)
		go func() {
			exit <- l.WaitExit()
			close(exit)
		}()
		exited := false
		defer func() {
			if !exited {
				cancel()
				l.k.Kill(linux.WaitStatusTerminationSignal(linux.SIGKILL))
				if l.k.IsPaused() {
					l.k.Unpause()
				}
				<-exit
			}
		}()
		waitExit := func() linux.WaitStatus {
			var status linux.WaitStatus
			gomega.Eventually(ctx, exit).Should(gomega.Receive(&status))
			exited = true
			return status
		}
		id := l.k.BootID()
		ginkgo.GinkgoWriter.Printf("worker %s: boot ID %s\n", branch, id)
		gomega.Expect(id).NotTo(gomega.BeEmpty())
		gomega.Expect(bootIDs).NotTo(gomega.HaveKey(id))
		bootIDs[id] = true
		wait := func(want string) {
			var b [1]byte
			_, err := io.ReadFull(recv, b[:])
			if err == io.EOF {
				ginkgo.Fail("worker closed stdout with status " + waitExit().String())
			}
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(string(b[:])).To(gomega.Equal(want))
		}
		wait("R")
		if branch == "x" {
			// A failed cold read during capture must report the database
			// error and leave the worker able to fault the page itself.
			_, err := l.CommitHive(ctx, ref, parent)
			gomega.Expect(err).To(gomega.MatchError(linuxerr.EFAULT))
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
			gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: ref})).To(gomega.Equal(parent))
		}
		if branch == "p" {
			gomega.Expect(l.saveWithOpts(&state.SaveOpts{}, &controlapi.SaveRestoreExecOpts{})).To(gomega.MatchError(errHiveCheckpoint))
			var save sentryapi.FSSaveArgs
			defer save.FilePayload.Close()
			for range 4 {
				f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
				save.Files = append(save.Files, f)
			}
			gomega.Expect(l.ctrl.manager.FSSave(&save, nil)).To(gomega.MatchError(errHiveCheckpoint))
		}
		if branch == "s" {
			// The worker already has an open descriptor and has read this byte.
			gomega.Expect(w.WriteAt("data", 1, []byte{'!'})).To(gomega.Succeed())
		}
		if branch == "c" {
			// A discarded page must be fetched and verified again.
			rows, err := pool.Exec(ctx, `UPDATE csf_hive_objects SET content = set_byte(content, 0, 0)
			    WHERE repository = $1 AND type = 'blob' AND content = $2`, repo, bytes.Repeat([]byte{'z'}, pageSize))
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(rows.RowsAffected()).To(gomega.Equal(int64(1)))
		}
		gomega.Expect(send.WriteString("1")).To(gomega.Equal(1))
		if branch == "x" || branch == "c" {
			status := waitExit()
			gomega.Expect(status.Signaled()).To(gomega.BeTrue(), "worker exited with %s", status)
			gomega.Expect(status.TerminationSignal()).To(gomega.Equal(linux.SIGBUS))
			return ""
		}
		wait("W")
		// Inspect the SQL row while the worker still has the file open.
		gomega.Expect(q.ReadFile(ctx, hive.ReadFileParams{
			Repository: repo, Worker: w.ID(), Name: "data", FileOffset: pageSize - 1, Length: 1,
		})).To(gomega.Equal([]byte(branch)))
		revision, err := l.CommitHive(ctx, ref, parent)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.GinkgoWriter.Printf("worker %s: revision %s\n", branch, revision)
		switch branch {
		case "b", "k":
			// Publish to a second ref while a transaction deletes it. The
			// publication must wait for the row until the ref changes or the
			// worker is canceled.
			const blockedRef = "refs/heads/blocked"
			gomega.Expect(q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: blockedRef, Revision: parent})).To(gomega.Equal(parent))
			staged := bytes.Repeat([]byte{'!'}, pageSize)
			gomega.Expect(w.WriteMemory(ctx, addr, staged)).To(gomega.Succeed())
			tx, err := pool.Begin(ctx)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			commitCtx, cancelCommit := context.WithCancel(ctx)
			var published chan error
			defer func() {
				cancelCommit()
				tx.Rollback(ctx)
				if published != nil {
					<-published
				}
			}()
			rows, err := tx.Exec(ctx, "DELETE FROM csf_hive_refs WHERE repository = $1 AND name = $2", repo, blockedRef)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(rows.RowsAffected()).To(gomega.Equal(int64(1)))
			published = make(chan error, 1)
			go func() {
				_, err := l.CommitHive(commitCtx, blockedRef, parent)
				published <- err
				close(published)
			}()
			gomega.Eventually(ctx, func(ctx context.Context) (bool, error) {
				var blocked bool
				err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks
					WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&blocked)
				return blocked, err
			}).Should(gomega.BeTrue(), "waiting for publication to block on the ref")
			gomega.Expect(l.k.IsPaused()).To(gomega.BeTrue())
			gomega.Expect(send.WriteString("2")).To(gomega.Equal(1))
			gomega.Expect(exit).NotTo(gomega.Receive(), "worker exited while publication was blocked")
			if branch == "k" {
				cancel()
			} else {
				gomega.Expect(tx.Commit(ctx)).To(gomega.Succeed())
			}
			var commitErr error
			gomega.Eventually(ctx, published).Should(gomega.Receive(&commitErr))
			if branch == "k" {
				gomega.Expect(commitErr).To(gomega.MatchError(context.Canceled))
				gomega.Expect(tx.Rollback(ctx)).To(gomega.Succeed())
				gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: blockedRef})).To(gomega.Equal(parent))
			} else {
				gomega.Expect(commitErr).To(gomega.MatchError(pgx.ErrNoRows))
			}
			var page []byte
			err = pool.QueryRow(ctx, `SELECT content FROM hive_working_entries
				WHERE repository = $1 AND worker = $2 AND parent = 'memory'
				  AND name = lpad(to_hex($3::bigint), 16, '0') FOR UPDATE`, repo, w.ID(), addr).Scan(&page)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(page).To(gomega.Equal(staged))
			gomega.Expect(l.k.IsPaused()).To(gomega.BeFalse())
		case "l":
			// Hold the only connection until the guest reports EIO and exits.
			conn, err := workerPool.Acquire(ctx)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			defer conn.Release()
			select {
			case <-acquires: // Discard the notification from before the guest read.
			default:
			}
			canceled := workerPool.Stat().CanceledAcquireCount()
			gomega.Expect(send.WriteString("2")).To(gomega.Equal(1))
			gomega.Eventually(ctx, acquires).Should(gomega.Receive())
			cancel()
			wait("E")
			gomega.Expect(workerPool.Stat().CanceledAcquireCount()).To(gomega.Equal(canceled + 1))
		default:
			gomega.Expect(send.WriteString("2")).To(gomega.Equal(1))
		}
		gomega.Expect(waitExit()).To(gomega.Equal(linux.WaitStatus(0)))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: ref})).To(gomega.Equal(revision))
		return revision
	}

	base := run("p", "")
	a := run("a", base)
	b := run("b", base)
	for branch, revision := range map[byte]string{'p': base, 'a': a, 'b': b} {
		page := bytes.Repeat([]byte{'p'}, pageSize)
		file := bytes.Clone(page)
		page[0], file[pageSize-1] = branch, branch
		gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: addr})).To(gomega.Equal(page))
		gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: addr + pageSize})).To(gomega.Equal(bytes.Repeat([]byte{'z'}, pageSize)))
		gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: "data"})).To(gomega.Equal(file))
	}
	run("collision", base)
	run("s", base)
	run("k", base)
	run("l", base)
	run("x", base)
	run("c", base)
}, ginkgo.SpecTimeout(hiveSpecTimeout))
