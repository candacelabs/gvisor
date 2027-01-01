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

// Package hive binds a worker's memory and file operations to PostgreSQL.
package hive

import (
	"context"
	"fmt"
)

// Worker scopes the generated queries to one Sentry and its pinned revision.
type Worker struct {
	q    *Queries
	ctx  context.Context
	id   string
	opts OpenWorkerParams
}

// NewWorker opens a private workspace. Use a pgxpool.Pool for concurrent I/O.
// ctx governs file I/O and page faults for the worker's lifetime. Cancel it
// before waiting for a worker blocked on the database to exit.
func (q *Queries) NewWorker(ctx context.Context, opts OpenWorkerParams) (*Worker, error) {
	if ctx.Done() == nil {
		return nil, fmt.Errorf("worker I/O requires a cancellable context")
	}
	id, err := q.OpenWorker(ctx, opts)
	if err != nil {
		return nil, err
	}
	opts.FileNames, opts.Executables, opts.Symlinks = nil, nil, nil
	return &Worker{q: q, ctx: ctx, id: id, opts: opts}, nil
}

// ID identifies the worker's rows in PostgreSQL.
func (w *Worker) ID() string { return w.id }

// FileModes returns the selected paths and Git file kinds for the mount.
func (w *Worker) FileModes() (map[string]string, error) {
	rows, err := w.q.ListFiles(w.ctx, ListFilesParams{Repository: w.opts.Repository, Worker: w.id})
	if err != nil {
		return nil, err
	}
	modes := make(map[string]string, len(rows))
	for _, row := range rows {
		modes[row.Name] = row.Kind
	}
	return modes, nil
}

// MemoryRange returns the selected addresses and whether to restore them.
func (w *Worker) MemoryRange() (start, end uint64, restore bool) {
	return uint64(w.opts.MemoryStart), uint64(w.opts.MemoryEnd), w.opts.BaseCommit != ""
}

// ReadAt reads the indicated bytes from a workspace file.
func (w *Worker) ReadAt(name string, offset int64, length int32) ([]byte, error) {
	return w.q.ReadFile(w.ctx, ReadFileParams{
		Repository: w.opts.Repository, Worker: w.id, Name: name, FileOffset: offset, Length: length,
	})
}

// WriteAt writes the indicated bytes to a workspace file.
func (w *Worker) WriteAt(name string, offset int64, data []byte) error {
	_, err := w.q.WriteFile(w.ctx, WriteFileParams{
		Repository: w.opts.Repository, Worker: w.id, Name: name, FileOffset: offset, Data: data,
	})
	return err
}

// Size returns the logical file size.
func (w *Worker) Size(name string) (int64, error) {
	return w.q.FileSize(w.ctx, FileSizeParams{Repository: w.opts.Repository, Worker: w.id, Name: name})
}

// Truncate sets the logical file size.
func (w *Worker) Truncate(name string, size int64) error {
	_, err := w.q.TruncateFile(w.ctx, TruncateFileParams{
		Repository: w.opts.Repository, Worker: w.id, Name: name, Size: size,
	})
	return err
}

// ReadMemory returns one page of the pinned commit.
func (w *Worker) ReadMemory(addr uint64) ([]byte, error) {
	return w.q.ReadMemory(w.ctx, ReadMemoryParams{
		Repository: w.opts.Repository, Revision: w.opts.BaseCommit, Address: int64(addr),
	})
}

// WriteMemory stages a page for publication.
func (w *Worker) WriteMemory(ctx context.Context, addr uint64, page []byte) error {
	_, err := w.q.WriteMemory(ctx, WriteMemoryParams{
		Repository: w.opts.Repository, Worker: w.id, Address: int64(addr), Page: page,
	})
	return err
}

// Publish atomically advances ref from parent to the worker's complete image.
// An empty parent creates a new ref.
func (w *Worker) Publish(ctx context.Context, ref, parent string) (string, error) {
	return w.q.PublishVersion(ctx, PublishVersionParams{
		Repository: w.opts.Repository, Worker: w.id, RefName: ref, Parent: parent,
	})
}

// Close drops the worker's private rows. Published revisions remain readable.
func (w *Worker) Close(ctx context.Context) error {
	return w.q.CloseWorker(ctx, CloseWorkerParams{Repository: w.opts.Repository, Worker: w.id})
}
