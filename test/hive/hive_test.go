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

package hive_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"gvisor.dev/gvisor/pkg/hive"
)

func TestHive(t *testing.T) {
	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Hive PostgreSQL integration")
}

const (
	mainRef    = "refs/heads/main"
	forkRef    = "refs/heads/fork"
	pageSize   = 4096
	pageAddr   = int64(0x3000)
	secondAddr = pageAddr + pageSize
	stateFile  = "state"
	dbTimeout  = 15 * time.Second
)

func connect(ctx context.Context, dsn string) *pgx.Conn {
	ginkgo.GinkgoTB().Helper()
	conn, err := pgx.Connect(ctx, dsn)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	ginkgo.DeferCleanup(conn.Close, ginkgo.NodeTimeout(dbTimeout))
	return conn
}

// cancelOnPublish cancels the worker when PublishVersion returns a new
// ref target. Track attempts separately because pgx can reject a canceled
// query before sending it.
type cancelOnPublish struct {
	cancel           context.CancelFunc
	publishing       bool
	publishStarted   bool
	publishSucceeded bool
	commitStarted    bool
}

func (t *cancelOnPublish) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.publishing = strings.HasPrefix(data.SQL, "-- name: PublishVersion ")
	if t.publishing {
		t.publishStarted = true
	} else if strings.EqualFold(data.SQL, "commit") {
		t.commitStarted = true
	}
	return ctx
}

func (t *cancelOnPublish) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if t.publishing && data.Err == nil && data.CommandTag.RowsAffected() == 1 {
		t.publishSucceeded = true
		t.cancel()
	}
}

// commitWhenBlocked runs op on another connection and commits tx only after
// PostgreSQL confirms that op is waiting for a lock held by tx.
func commitWhenBlocked(ctx context.Context, tx pgx.Tx, other *pgx.Conn, op func() error) error {
	ginkgo.GinkgoTB().Helper()
	pid := other.PgConn().PID()
	result := make(chan error, 1)
	go func() {
		result <- op()
		close(result)
	}()
	defer func() {
		tx.Rollback(ctx)
		<-result
	}()
	gomega.Eventually(ctx, func() (bool, error) {
		var blocked bool
		err := tx.QueryRow(ctx, `SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))`, pid).Scan(&blocked)
		return blocked, err
	}).Should(gomega.BeTrue())
	gomega.Expect(tx.Commit(ctx)).To(gomega.Succeed())
	return <-result
}

func objectCounts(ctx context.Context, conn *pgx.Conn, repo string) (objects, blobs int) {
	ginkgo.GinkgoTB().Helper()
	err := conn.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE type = 'blob')
		FROM csf_hive_objects WHERE repository = $1`, repo).Scan(&objects, &blobs)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return objects, blobs
}

func openWorker(ctx context.Context, q *hive.Queries, repo, base string, pages int64, files ...string) string {
	ginkgo.GinkgoTB().Helper()
	worker, err := q.OpenWorker(ctx, hive.OpenWorkerParams{
		Repository: repo, BaseCommit: base, FileNames: files, MaxFileSize: pageSize,
		MemoryStart: pageAddr, MemoryEnd: pageAddr + pages*pageSize,
	})
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return worker
}

var _ = ginkgo.Describe("Hive snapshots", func() {
	var dsn, repo string
	var conn *pgx.Conn

	ginkgo.BeforeEach(func(ctx ginkgo.SpecContext) {
		dsn = os.Getenv("HIVE_TEST_DSN")
		if dsn == "" {
			ginkgo.Skip("HIVE_TEST_DSN is unset; a disposable PostgreSQL database with the Hive schema is required")
		}
		conn = connect(ctx, dsn)
		repo = "hive-test-" + strings.ToLower(rand.Text())
		_, err := conn.Exec(ctx, "INSERT INTO csf_hive_repositories (name, created_at) VALUES ($1, now())", repo)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		ginkgo.DeferCleanup(func(ctx ginkgo.SpecContext) error {
			return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				for _, query := range []string{
					"DELETE FROM csf_hive_tree_paths WHERE repository = $1",
					"DELETE FROM csf_hive_tree_indexes WHERE repository = $1",
					"DELETE FROM csf_hive_refs WHERE repository = $1",
					"DELETE FROM csf_hive_objects WHERE repository = $1",
					"DELETE FROM csf_hive_repositories WHERE name = $1",
				} {
					if _, err := tx.Exec(ctx, query, repo); err != nil {
						return err
					}
				}
				return nil
			})
		}, ginkgo.NodeTimeout(dbTimeout))
	}, ginkgo.NodeTimeout(dbTimeout))

	ginkgo.It("shares a blob between a memory page and a file with the same bytes", func(ctx ginkgo.SpecContext) {
		page := bytes.Repeat([]byte{0xa5}, pageSize)
		q := hive.New(conn)
		worker := openWorker(ctx, q, repo, "", 1, stateFile)
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: pageAddr, Page: page})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: worker, Name: stateFile, Data: page})).To(gomega.Equal(stateFile))
		revision, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(revision).NotTo(gomega.BeEmpty())

		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})).To(gomega.Equal(revision))
		gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: pageAddr})).To(gomega.Equal(page))
		gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: stateFile})).To(gomega.Equal(page))
		_, blobs := objectCounts(ctx, conn, repo)
		gomega.Expect(blobs).To(gomega.Equal(1))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("keeps divergent heads and their pinned ancestor readable after reconnecting", func(ctx ginkgo.SpecContext) {
		writer := connect(ctx, dsn)
		q := hive.New(writer)
		basePage := bytes.Repeat([]byte{0xa5}, pageSize)
		secondPage := bytes.Repeat([]byte{0x22}, pageSize)
		baseFile := []byte("original state")
		extraFile := []byte("retained on the fork")
		baseWorker := openWorker(ctx, q, repo, "", 2, stateFile, "extra")
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: baseWorker, Address: pageAddr, Page: basePage})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: baseWorker, Address: secondAddr, Page: secondPage})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: baseWorker, Name: stateFile, Data: baseFile})).To(gomega.Equal(stateFile))
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: baseWorker, Name: "extra", Data: extraFile})).To(gomega.Equal("extra"))
		base, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: baseWorker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: forkRef, Revision: base})).To(gomega.Equal(base))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: forkRef})).To(gomega.Equal(base))

		mainWorker := openWorker(ctx, q, repo, base, 1, stateFile)
		forkWorker := openWorker(ctx, q, repo, base, 2, stateFile, "extra")
		mainPage := bytes.Repeat([]byte{0x5a}, pageSize)
		forkFile := []byte("forked version")
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: mainWorker, Address: pageAddr, Page: mainPage})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: forkWorker, Address: pageAddr, Page: basePage})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: forkWorker, Address: secondAddr, Page: secondPage})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: forkWorker, Name: stateFile, Data: forkFile})).To(gomega.Equal(stateFile))
		main, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: mainWorker, RefName: mainRef, Parent: base})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		before, _ := objectCounts(ctx, conn, repo)
		for _, parent := range []string{base, main} {
			_, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: forkWorker, RefName: mainRef, Parent: parent})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "worker based on %s, requested parent %s", base, parent)
		}
		after, _ := objectCounts(ctx, conn, repo)
		gomega.Expect(after).To(gomega.Equal(before), "a stale writer must not leave objects")
		fork, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: forkWorker, RefName: forkRef, Parent: base})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		_, err = q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: mainRef, Revision: fork})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		gomega.Expect(writer.Close(ctx)).To(gomega.Succeed())

		q = hive.New(connect(ctx, dsn))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})).To(gomega.Equal(main))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: forkRef})).To(gomega.Equal(fork))
		for _, image := range []struct {
			revision   string
			page, file []byte
		}{
			{base, basePage, baseFile},
			{main, mainPage, baseFile},
			{fork, basePage, forkFile},
		} {
			gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: image.revision, Address: pageAddr})).To(gomega.Equal(image.page), "revision %s", image.revision)
			gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: image.revision, Name: stateFile})).To(gomega.Equal(image.file), "revision %s", image.revision)
		}
		for _, revision := range []string{base, fork} {
			gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: secondAddr})).To(gomega.Equal(secondPage))
			gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: "extra"})).To(gomega.Equal(extraFile))
		}
		_, err = q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: main, Address: secondAddr})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: main, Name: "extra"})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("advances a ref for only one of two concurrent writers with the same parent", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		baseWorker := openWorker(ctx, q, repo, "", 0, stateFile)
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: baseWorker, Name: stateFile, Data: []byte{0}})).To(gomega.Equal(stateFile))
		parent, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: baseWorker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		var workers [2]string
		for i := range workers {
			workers[i] = openWorker(ctx, q, repo, parent, 0, stateFile)
			gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: workers[i], Name: stateFile, Data: []byte{byte(i + 1)}})).To(gomega.Equal(stateFile))
		}
		writers := []*pgx.Conn{connect(ctx, dsn), connect(ctx, dsn)}
		type result struct {
			revision string
			data     []byte
			err      error
		}
		results := make(chan result, 2)
		start := make(chan struct{})
		for i, worker := range workers {
			go func() {
				<-start
				revision, err := hive.New(writers[i]).PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef, Parent: parent})
				results <- result{revision, []byte{byte(i + 1)}, err}
			}()
		}
		close(start)

		winner, loser := <-results, <-results
		if winner.err != nil {
			winner, loser = loser, winner
		}
		gomega.Expect(winner.err).NotTo(gomega.HaveOccurred())
		gomega.Expect(loser.err).To(gomega.MatchError(pgx.ErrNoRows))
		gomega.Expect(winner.revision).NotTo(gomega.Equal(parent))
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})).To(gomega.Equal(winner.revision))
		gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: winner.revision, Name: stateFile})).To(gomega.Equal(winner.data))
		_, blobs := objectCounts(ctx, conn, repo)
		gomega.Expect(blobs).To(gomega.Equal(2), "only the parent and winning writer's blobs should persist")
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("enforces the worker's page range and requires complete memory before publishing", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		thirdAddr := secondAddr + pageSize
		worker := openWorker(ctx, q, repo, "", 3)
		for _, page := range []struct {
			addr int64
			size int
		}{
			{pageAddr - pageSize, pageSize},
			{thirdAddr + pageSize, pageSize},
			{pageAddr + 1, pageSize},
			{pageAddr, pageSize - 1},
			{pageAddr, pageSize + 1},
		} {
			_, err := q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: page.addr, Page: make([]byte, page.size)})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "address %#x, size %d", page.addr, page.size)
		}
		page := bytes.Repeat([]byte{0xa5}, pageSize)
		for _, addr := range []int64{pageAddr, thirdAddr} {
			gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: addr, Page: page})).NotTo(gomega.BeEmpty())
		}
		publish := hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef}
		_, err := q.PublishVersion(ctx, publish)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		objects, _ := objectCounts(ctx, conn, repo)
		gomega.Expect(objects).To(gomega.BeZero())

		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: secondAddr, Page: page})).NotTo(gomega.BeEmpty())
		revision, err := q.PublishVersion(ctx, publish)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		for _, addr := range []int64{pageAddr, secondAddr, thirdAddr} {
			gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: addr})).To(gomega.Equal(page))
		}
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("keeps file offsets, holes, and size limits in the worker", func(ctx ginkgo.SpecContext) {
		const maxSize = 8
		q := hive.New(conn)
		_, err := q.OpenWorker(ctx, hive.OpenWorkerParams{Repository: repo, MaxFileSize: 536870910})
		gomega.Expect(err).To(gomega.HaveOccurred())
		worker, err := q.OpenWorker(ctx, hive.OpenWorkerParams{
			Repository: repo, FileNames: []string{stateFile}, MaxFileSize: maxSize,
			MemoryStart: pageAddr, MemoryEnd: pageAddr,
		})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		peer := openWorker(ctx, q, repo, "", 0, stateFile)
		size := hive.FileSizeParams{Repository: repo, Worker: worker, Name: stateFile}
		gomega.Expect(q.FileSize(ctx, size)).To(gomega.BeZero())

		write := hive.WriteFileParams{Repository: repo, Worker: worker, Name: stateFile, FileOffset: 6, Data: []byte("ab")}
		gomega.Expect(q.WriteFile(ctx, write)).To(gomega.Equal(stateFile))
		gomega.Expect(q.FileSize(ctx, size)).To(gomega.Equal(int64(maxSize)))
		read := hive.ReadFileParams{Repository: repo, Worker: worker, Name: stateFile, FileOffset: 5, Length: 2}
		gomega.Expect(q.ReadFile(ctx, read)).To(gomega.Equal([]byte{0, 'a'}))
		read.FileOffset = 1 << 40
		gomega.Expect(q.ReadFile(ctx, read)).To(gomega.BeEmpty())
		read.FileOffset = -1
		_, err = q.ReadFile(ctx, read)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		for _, offset := range []int64{-1, 7, 1 << 40} {
			write.FileOffset = offset
			_, err := q.WriteFile(ctx, write)
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "offset %d", offset)
		}

		truncate := hive.TruncateFileParams{Repository: repo, Worker: worker, Name: stateFile}
		for _, invalidSize := range []int64{-1, maxSize + 1, 1 << 40} {
			truncate.Size = invalidSize
			_, err := q.TruncateFile(ctx, truncate)
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "size %d", invalidSize)
		}
		truncate.Size = 7
		gomega.Expect(q.TruncateFile(ctx, truncate)).To(gomega.Equal(stateFile))
		gomega.Expect(q.FileSize(ctx, size)).To(gomega.Equal(int64(7)))
		truncate.Size = maxSize
		gomega.Expect(q.TruncateFile(ctx, truncate)).To(gomega.Equal(stateFile))
		read.FileOffset, read.Length = 0, maxSize
		gomega.Expect(q.ReadFile(ctx, read)).To(gomega.Equal([]byte{0, 0, 0, 0, 0, 0, 'a', 0}))

		gomega.Expect(q.CloseWorker(ctx, hive.CloseWorkerParams{Repository: repo, Worker: worker})).To(gomega.Succeed())
		_, err = q.ReadFile(ctx, read)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		size.Worker = peer
		gomega.Expect(q.FileSize(ctx, size)).To(gomega.BeZero())
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("publishes Git-ordered nested trees and reopens files with their modes", func(ctx ginkgo.SpecContext) {
		const (
			program        = "src/bin/build"
			programContent = "#!/bin/sh\n"
			link           = "src/bin/current"
		)
		files := []struct {
			name, kind, content string
		}{
			{"src0", "regular", "after"},
			{link, "symlink", "build"},
			{"src.c", "regular", "before"},
			{program, "executable", programContent},
		}
		var names []string
		var kinds []hive.ListFilesRow
		for _, file := range files {
			names = append(names, file.name)
			kinds = append(kinds, hive.ListFilesRow{Name: file.name, Kind: file.kind})
		}

		q := hive.New(conn)
		opts := hive.OpenWorkerParams{
			Repository: repo, FileNames: names, Executables: []string{program}, Symlinks: []string{link},
			MaxFileSize: pageSize, MemoryStart: pageAddr, MemoryEnd: pageAddr,
		}
		worker, err := q.OpenWorker(ctx, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		for _, file := range files {
			gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{
				Repository: repo, Worker: worker, Name: file.name, Data: []byte(file.content),
			})).To(gomega.Equal(file.name))
		}
		revision, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(q.CloseWorker(ctx, hive.CloseWorkerParams{Repository: repo, Worker: worker})).To(gomega.Succeed())

		readObject := func(id, kind string) []byte {
			ginkgo.GinkgoTB().Helper()
			var content []byte
			err := conn.QueryRow(ctx, `
				SELECT content FROM csf_hive_objects
				WHERE repository = $1 AND hash = $2 AND type = $3`, repo, id, kind).Scan(&content)
			gomega.Expect(err).NotTo(gomega.HaveOccurred(), "read %s %s", kind, id)
			return content
		}
		treeIDs := func(id string, headers ...string) []string {
			ginkgo.GinkgoTB().Helper()
			tree := readObject(id, "tree")
			var ids []string
			for _, header := range headers {
				gomega.Expect(string(tree)).To(gomega.HavePrefix(header), "tree %s", id)
				entrySize := len(header) + 20 // A raw Git object ID follows the header.
				gomega.Expect(len(tree)).To(gomega.BeNumerically(">=", entrySize), "entry %q in tree %s", header, id)
				ids = append(ids, hex.EncodeToString(tree[len(header):entrySize]))
				tree = tree[entrySize:]
			}
			gomega.Expect(tree).To(gomega.BeEmpty(), "unexpected entries in tree %s", id)
			return ids
		}

		header, _, found := strings.Cut(string(readObject(revision, "commit")), "\n")
		gomega.Expect(found).To(gomega.BeTrue(), "commit %s has no complete tree header", revision)
		gomega.Expect(header).To(gomega.MatchRegexp(`^tree [0-9a-f]{40}$`))
		rootID := strings.TrimPrefix(header, "tree ")
		rootEntries := treeIDs(rootID, "40000 files\x00", "40000 memory\x00")
		gomega.Expect(readObject(rootEntries[1], "tree")).To(gomega.BeEmpty())
		// Git compares directory names as if they ended in '/'.
		fileEntries := treeIDs(rootEntries[0], "100644 src.c\x00", "40000 src\x00", "100644 src0\x00")
		srcEntries := treeIDs(fileEntries[1], "40000 bin\x00")
		binEntries := treeIDs(srcEntries[0], "100755 build\x00", "120000 current\x00")
		gomega.Expect(readObject(binEntries[0], "blob")).To(gomega.Equal([]byte(programContent)))

		opts.BaseCommit = revision
		opts.Executables, opts.Symlinks = nil, nil
		child, err := q.OpenWorker(ctx, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(q.ListFiles(ctx, hive.ListFilesParams{Repository: repo, Worker: child})).To(gomega.ConsistOf(kinds))
		_, err = q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: child, Name: link, Data: []byte("other")})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		for _, file := range files {
			gomega.Expect(q.ReadVersionFile(ctx, hive.ReadVersionFileParams{
				Repository: repo, Revision: revision, Name: file.name,
			})).To(gomega.Equal([]byte(file.content)), "published file %q", file.name)
			gomega.Expect(q.ReadFile(ctx, hive.ReadFileParams{
				Repository: repo, Worker: child, Name: file.name, Length: pageSize,
			})).To(gomega.Equal([]byte(file.content)), "reopened file %q", file.name)
		}

		ginkgo.By("checking the intermediate directory even when its index and blobs are intact")
		tx, err := conn.Begin(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer tx.Rollback(ctx)
		// Rename "current" without changing the "build" record or tree size.
		mutated := bytes.Replace(readObject(srcEntries[0], "tree"), []byte("120000 current\x00"), []byte("120000 renamed\x00"), 1)
		_, err = tx.Exec(ctx, `UPDATE csf_hive_objects SET content = $3
			WHERE repository = $1 AND hash = $2`, repo, srcEntries[0], mutated)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		_, err = q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: program})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		gomega.Expect(tx.Rollback(ctx)).To(gomega.Succeed())

		ginkgo.By("rejecting a reopen when the index changes the executable's mode")
		mutation, err := conn.Exec(ctx, `
			UPDATE csf_hive_tree_paths SET kind = 'regular'
			WHERE repository = $1 AND tree = $2 AND parent || '/' || name = 'files/' || $3::text
			  AND kind = 'executable'`, repo, rootID, program)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(mutation.RowsAffected()).To(gomega.Equal(int64(1)))
		_, err = q.OpenWorker(ctx, opts)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("parses whole tree records even when names contain mode prefixes and IDs contain NULs", func(ctx ginkgo.SpecContext) {
		name := "100644 " + strings.Repeat("x", 248)
		record := append([]byte("100755 "+name+"\x00"), make([]byte, 20)...)
		tree := append(bytes.Clone(record), []byte("100644 next\x00")...)
		tree = append(tree, bytes.Repeat([]byte{0xff}, 20)...)
		var names []string
		err := conn.QueryRow(ctx, `SELECT array_agg(name ORDER BY name) FROM hive_tree_entries($1)`, tree).Scan(&names)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(names).To(gomega.Equal([]string{name, "next"}))
		for _, malformed := range [][]byte{tree[:len(tree)-1], append(bytes.Clone(record), record...), append(bytes.Clone(record), 'x')} {
			var count int
			err := conn.QueryRow(ctx, `SELECT count(*) FROM hive_tree_entries($1)`, malformed).Scan(&count)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(count).To(gomega.BeZero())
		}
		for _, invalid := range []string{"", ".", "..", "a/b", strings.Repeat("x", 256)} {
			sibling := append([]byte("100644 "+invalid+"\x00"), make([]byte, 20)...)
			err := conn.QueryRow(ctx, `SELECT array_agg(name) FROM hive_tree_entries($1)`, append(sibling, record...)).Scan(&names)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(names).To(gomega.Equal([]string{name}))
		}
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("rejects invalid paths and file-directory collisions", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		for _, paths := range [][]string{
			{"/src/file"},
			{"src/../file"},
			{"src/./file"},
			{"src//file"},
			{"src/.git/config"},
			{"src/bin", "src/bin/build"},
		} {
			worker, err := q.OpenWorker(ctx, hive.OpenWorkerParams{
				Repository: repo, FileNames: paths, MaxFileSize: pageSize,
				MemoryStart: pageAddr, MemoryEnd: pageAddr,
			})
			if err == nil {
				_, err = q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
			}
			gomega.Expect(err).To(gomega.HaveOccurred(), "paths %q", paths)
		}
		_, err := q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		objects, _ := objectCounts(ctx, conn, repo)
		gomega.Expect(objects).To(gomega.BeZero())
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("refuses to read or reuse a blob whose content changed without changing its size", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		page := bytes.Repeat([]byte{0xa5}, pageSize)
		worker := openWorker(ctx, q, repo, "", 1, stateFile)
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: pageAddr, Page: page})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: worker, Name: stateFile, Data: page})).To(gomega.Equal(stateFile))
		base, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		before, _ := objectCounts(ctx, conn, repo)
		reuse := openWorker(ctx, q, repo, base, 1, stateFile)
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: reuse, Address: pageAddr, Page: page})).NotTo(gomega.BeEmpty())
		gomega.Expect(q.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: reuse, Name: stateFile, Data: []byte("unpublished edit")})).To(gomega.Equal(stateFile))

		corrupt := bytes.Clone(page)
		corrupt[0] ^= 0xff
		mutation, err := conn.Exec(ctx, `
			UPDATE csf_hive_objects SET content = $2
			WHERE repository = $1 AND type = 'blob' AND content = $3`, repo, corrupt, page)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(mutation.RowsAffected()).To(gomega.Equal(int64(1)))

		_, err = q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: base, Address: pageAddr})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: base, Name: stateFile})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: reuse, RefName: mainRef, Parent: base})
		gomega.Expect(err).To(gomega.HaveOccurred())
		gomega.Expect(q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})).To(gomega.Equal(base))
		after, _ := objectCounts(ctx, conn, repo)
		gomega.Expect(after).To(gomega.Equal(before))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("rejects a memory read when the index points at a different valid blob of the same size", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		page := bytes.Repeat([]byte{0xa5}, pageSize)
		otherPage := bytes.Repeat([]byte{0x5a}, pageSize)
		worker := openWorker(ctx, q, repo, "", 2)
		name, err := q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: pageAddr, Page: page})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: secondAddr, Page: otherPage})).NotTo(gomega.BeEmpty())
		revision, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		read := hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: pageAddr}
		gomega.Expect(q.ReadMemory(ctx, read)).To(gomega.Equal(page))
		gomega.Expect(q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: secondAddr})).To(gomega.Equal(otherPage))
		mutation, err := conn.Exec(ctx, `
			UPDATE csf_hive_tree_paths AS path SET blob = replacement.hash
			FROM csf_hive_objects AS replacement
			WHERE path.repository = $1 AND path.parent = 'memory' AND path.name = $2
			  AND replacement.repository = path.repository AND replacement.type = 'blob'
			  AND replacement.content = $3 AND replacement.size = path.size AND replacement.hash <> path.blob`,
			repo, name, otherPage)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(mutation.RowsAffected()).To(gomega.Equal(int64(1)))
		_, err = q.ReadMemory(ctx, read)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("rolls back the staged prefix on a failed capture or ref update", func(ctx ginkgo.SpecContext) {
		q := hive.New(connect(ctx, dsn))
		opts := hive.OpenWorkerParams{Repository: repo, MemoryStart: pageAddr, MemoryEnd: secondAddr + pageSize}
		_, err := q.NewWorker(context.Background(), opts)
		gomega.Expect(err).To(gomega.HaveOccurred())
		lifetime, cancel := context.WithTimeout(ctx, dbTimeout)
		defer cancel()
		w, err := q.NewWorker(lifetime, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		tx, err := conn.Begin(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer tx.Rollback(ctx)
		nested, err := hive.New(tx).NewWorker(lifetime, opts)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		_, err = nested.Publish(ctx, mainRef, "", nil)
		gomega.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("top-level transaction")))
		gomega.Expect(tx.Rollback(ctx)).To(gomega.Succeed())
		original := bytes.Repeat([]byte{42}, pageSize)
		edit := bytes.Repeat([]byte{99}, pageSize)
		for _, addr := range []int64{pageAddr, secondAddr} {
			gomega.Expect(w.WriteMemory(ctx, uint64(addr), original)).To(gomega.Succeed())
		}
		base, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: w.ID(), RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		// A new ref can succeed even though the first ref already exists.
		// The previous capture must not supply its missing second page.
		_, err = w.Publish(ctx, forkRef, "", func(_ func(uint64) ([]byte, error), write func(uint64, []byte) error) error {
			return write(uint64(pageAddr), edit)
		})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = q.Head(ctx, hive.HeadParams{Repository: repo, RefName: forkRef})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		for _, last := range [][]byte{edit[:1], edit, nil} {
			commitCtx, cancelCommit := context.WithCancel(ctx)
			_, err := w.Publish(commitCtx, mainRef, "", func(_ func(uint64) ([]byte, error), write func(uint64, []byte) error) error {
				if err := write(uint64(pageAddr), edit); err != nil {
					return err
				}
				if last == nil {
					cancelCommit()
					return nil
				}
				return write(uint64(secondAddr), last)
			})
			cancelCommit()
			if last == nil {
				gomega.Expect(err).To(gomega.MatchError(context.Canceled))
			} else {
				gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
			}
			var unchanged int
			err = conn.QueryRow(ctx, `SELECT count(*) FROM hive_working_entries
				WHERE repository = $1 AND worker = $2 AND parent = 'memory' AND content = $3`, repo, w.ID(), original).Scan(&unchanged)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(unchanged).To(gomega.Equal(2))
			gomega.Expect(hive.New(conn).Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})).To(gomega.Equal(base))
		}
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.DescribeTable("stops publication when the worker is canceled", func(ctx ginkgo.SpecContext, afterPublish bool) {
		lifetime, cancel := context.WithTimeout(ctx, dbTimeout)
		defer cancel()
		cfg, err := pgx.ParseConfig(dsn)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		trace := &cancelOnPublish{cancel: cancel}
		cfg.Tracer = trace
		writer, err := pgx.ConnectConfig(ctx, cfg)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer writer.Close(ctx)
		w, err := hive.New(writer).NewWorker(lifetime, hive.OpenWorkerParams{Repository: repo})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		_, err = w.Publish(ctx, mainRef, "", func(_ func(uint64) ([]byte, error), _ func(uint64, []byte) error) error {
			if !afterPublish {
				cancel()
			}
			return nil
		})
		// Wait for the writer's transaction to finish before checking
		// the outcome or letting cleanup remove the repository.
		q := hive.New(conn)
		gomega.Expect(q.LockWorker(ctx, hive.LockWorkerParams{Repository: repo, Worker: w.ID()})).To(gomega.Equal(w.ID()))
		gomega.Expect(trace.publishStarted).To(gomega.Equal(afterPublish))
		gomega.Expect(trace.publishSucceeded).To(gomega.Equal(afterPublish))
		gomega.Expect(trace.commitStarted).To(gomega.BeFalse())
		gomega.Expect(err).To(gomega.MatchError(context.Canceled))
		_, err = q.Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	},
		ginkgo.Entry("after capture", false, ginkgo.SpecTimeout(dbTimeout)),
		ginkgo.Entry("after the ref update", true, ginkgo.SpecTimeout(dbTimeout)),
	)

	ginkgo.It("repairs missing paths on republication and rejects conflicting paths", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		worker := openWorker(ctx, q, repo, "", 0, stateFile)
		publish := hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef}
		base, err := q.PublishVersion(ctx, publish)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		remove, err := conn.Exec(ctx, `DELETE FROM csf_hive_tree_paths WHERE repository = $1 AND parent = 'files'`, repo)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(remove.RowsAffected()).To(gomega.Equal(int64(1)))
		publish.RefName = forkRef
		gomega.Expect(q.PublishVersion(ctx, publish)).To(gomega.Equal(base))
		_, err = q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: base, Name: stateFile})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		_, err = conn.Exec(ctx, `UPDATE csf_hive_tree_paths SET kind = 'executable' WHERE repository = $1 AND parent = 'files'`, repo)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		publish.RefName = "refs/heads/conflict"
		_, err = q.PublishVersion(ctx, publish)
		gomega.Expect(err).To(gomega.HaveOccurred())
		_, err = q.Head(ctx, hive.HeadParams{Repository: repo, RefName: publish.RefName})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = conn.Exec(ctx, `UPDATE csf_hive_tree_paths SET name = 'extra', kind = 'regular'
			WHERE repository = $1 AND parent = 'files'`, repo)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		_, err = q.PublishVersion(ctx, publish)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("does not borrow a page from a concurrent capture of the same worker", func(ctx ginkgo.SpecContext) {
		other := connect(ctx, dsn)
		// Publish must request a fresh snapshot after the lock wait even
		// when this connection defaults to a transaction-wide snapshot.
		_, err := other.Exec(ctx, "SET default_transaction_isolation = 'repeatable read'")
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		lifetime, cancel := context.WithTimeout(ctx, dbTimeout)
		defer cancel()
		w, err := hive.New(other).NewWorker(lifetime, hive.OpenWorkerParams{
			Repository: repo, MemoryStart: pageAddr, MemoryEnd: secondAddr + pageSize,
		})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		tx, err := conn.Begin(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer tx.Rollback(ctx)
		q := hive.New(tx)
		gomega.Expect(q.LockWorker(ctx, hive.LockWorkerParams{Repository: repo, Worker: w.ID()})).To(gomega.Equal(w.ID()))
		page := make([]byte, pageSize)
		for _, addr := range []int64{pageAddr, secondAddr} {
			gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: w.ID(), Address: addr, Page: page})).NotTo(gomega.BeEmpty())
		}
		err = commitWhenBlocked(ctx, tx, other, func() error {
			_, err := w.Publish(ctx, mainRef, "", func(_ func(uint64) ([]byte, error), write func(uint64, []byte) error) error {
				return write(uint64(pageAddr), page)
			})
			return err
		})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = hive.New(conn).Head(ctx, hive.HeadParams{Repository: repo, RefName: mainRef})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("checks for a conflicting ref after a concurrent creator commits", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		worker := openWorker(ctx, q, repo, "", 0)
		revision, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		other := connect(ctx, dsn)
		tx, err := conn.Begin(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		defer tx.Rollback(ctx)
		gomega.Expect(hive.New(tx).Fork(ctx, hive.ForkParams{Repository: repo, RefName: forkRef, Revision: revision})).To(gomega.Equal(revision))
		err = commitWhenBlocked(ctx, tx, other, func() error {
			_, err := hive.New(other).Fork(ctx, hive.ForkParams{Repository: repo, RefName: forkRef + "/child", Revision: revision})
			return err
		})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("rejects invalid Git refs and reserved symlinks", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		worker := openWorker(ctx, q, repo, "", 0)
		publish := hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef}
		base, err := q.PublishVersion(ctx, publish)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		for _, ref := range []string{"refs/heads", mainRef + "/child"} {
			publish.RefName = ref
			_, err := q.PublishVersion(ctx, publish)
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), ref)
			_, err = q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: ref, Revision: base})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), ref)
		}
		for _, name := range []string{"feature one", "a..b", "dir/.hidden", "topic.lock", "a@{b", "dir//file", "topic\\"} {
			publish.RefName = "refs/heads/" + name
			_, err := q.PublishVersion(ctx, publish)
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), name)
			_, err = q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: publish.RefName, Revision: base})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), name)
		}
		names := []string{"src/.gitmodules"}
		_, err = q.OpenWorker(ctx, hive.OpenWorkerParams{Repository: repo, FileNames: names, Symlinks: names, MaxFileSize: pageSize})
		gomega.Expect(err).To(gomega.HaveOccurred())
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("keeps a rolled-back publication invisible outside its transaction", func(ctx ginkgo.SpecContext) {
		tx, err := connect(ctx, dsn).Begin(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		writer, reader := hive.New(tx), hive.New(conn)
		data := []byte("uncommitted state")
		worker := openWorker(ctx, writer, repo, "", 0, stateFile)
		gomega.Expect(writer.WriteFile(ctx, hive.WriteFileParams{Repository: repo, Worker: worker, Name: stateFile, Data: data})).To(gomega.Equal(stateFile))
		revision, err := writer.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		head := hive.HeadParams{Repository: repo, RefName: mainRef}
		read := hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: stateFile}
		gomega.Expect(writer.Head(ctx, head)).To(gomega.Equal(revision))
		gomega.Expect(writer.ReadVersionFile(ctx, read)).To(gomega.Equal(data))
		_, err = reader.Head(ctx, head)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = reader.ReadVersionFile(ctx, read)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))

		gomega.Expect(tx.Rollback(ctx)).To(gomega.Succeed())
		_, err = reader.Head(ctx, head)
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		objects, _ := objectCounts(ctx, conn, repo)
		gomega.Expect(objects).To(gomega.BeZero())
	}, ginkgo.SpecTimeout(dbTimeout))

	ginkgo.It("returns errors for invalid and missing reads and cannot fork a missing revision", func(ctx ginkgo.SpecContext) {
		q := hive.New(conn)
		worker := openWorker(ctx, q, repo, "", 1, stateFile)
		gomega.Expect(q.WriteMemory(ctx, hive.WriteMemoryParams{Repository: repo, Worker: worker, Address: pageAddr, Page: make([]byte, pageSize)})).NotTo(gomega.BeEmpty())
		revision, err := q.PublishVersion(ctx, hive.PublishVersionParams{Repository: repo, Worker: worker, RefName: mainRef})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		for _, addr := range []int64{pageAddr + 1, secondAddr} {
			_, err := q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: revision, Address: addr})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "address %#x", addr)
		}
		for _, name := range []string{"../" + stateFile, "absent"} {
			_, err := q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: revision, Name: name})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "file %q", name)
		}
		missingRevision := strings.Repeat("f", len(revision))
		for _, id := range []string{"invalid revision", missingRevision} {
			_, err := q.ReadMemory(ctx, hive.ReadMemoryParams{Repository: repo, Revision: id, Address: pageAddr})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "revision %q", id)
			_, err = q.ReadVersionFile(ctx, hive.ReadVersionFileParams{Repository: repo, Revision: id, Name: stateFile})
			gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows), "revision %q", id)
		}
		_, err = q.Fork(ctx, hive.ForkParams{Repository: repo, RefName: forkRef, Revision: missingRevision})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
		_, err = q.Head(ctx, hive.HeadParams{Repository: repo, RefName: forkRef})
		gomega.Expect(err).To(gomega.MatchError(pgx.ErrNoRows))
	}, ginkgo.SpecTimeout(dbTimeout))
})
