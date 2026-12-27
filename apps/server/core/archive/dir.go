// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"strconv"
	"time"
)

// The other destination: a directory of the server, which may be a mounted network drive. The
// operator names it (PULSEWARD_ARCHIVE_DIR); organizations only choose to use it and never see or
// enter a path. os.Root keeps every access below it, also through symlinks.

// markerFile must be in the directory, put there by the operator: without its drive mounted a mount
// point is an ordinary directory, and the archive would silently fill the server's own disk.
const markerFile = ".pulseward-archive"

const hungAfter = 3 * time.Second // after the end of its context an operation counts as blocked

var (
	errNoDir  = &errUpload{"this Pulseward server has no archive directory (PULSEWARD_ARCHIVE_DIR)"}
	errHung   = &errUpload{"the archive directory does not respond: is its drive reachable?"}
	errMarker = &errUpload{"the archive directory has no file " + markerFile + ": its drive is not mounted, or the file was not created yet"}
)

// dirError keeps the server's paths out of what organizations see.
func dirError(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	} else if le, ok := errors.AsType[*os.LinkError](err); ok {
		err = le.Err
	}
	return &errUpload{"the archive directory: " + err.Error()}
}

func (m *Module) openDir() (*os.Root, error) {
	if m.dir == "" {
		return nil, errNoDir
	}
	root, err := os.OpenRoot(m.dir)
	if err != nil {
		return nil, dirError(err)
	}
	if _, err := root.Stat(markerFile); err != nil {
		root.Close()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errMarker
		}
		return nil, dirError(err)
	}
	return root, nil
}

// dirFile writes a file under a temporary name and renames it when it is complete.
type dirFile struct {
	ctx     context.Context
	root    *os.Root
	key     string
	attempt int // part of the temporary name, so that no two attempts write to the same file
	f       *os.File
	size    int64
}

func (d *dirFile) tmp(attempt int) string { return d.key + "." + strconv.Itoa(attempt) + ".tmp" }

func (d *dirFile) Write(p []byte) (int, error) {
	if err := d.ctx.Err(); err != nil {
		return 0, &errUpload{"the archive directory is too slow"}
	}
	if d.f == nil {
		if err := d.root.MkdirAll(path.Dir(d.key), 0o750); err != nil {
			return 0, dirError(err)
		}
		_ = d.root.Remove(d.tmp(d.attempt - 1)) // left behind if the server was killed
		_ = d.root.Remove(d.tmp(d.attempt))
		f, err := d.root.OpenFile(d.tmp(d.attempt), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
		if err != nil {
			return 0, dirError(err)
		}
		d.f = f
	}
	n, err := d.f.Write(p)
	d.size += int64(n)
	if err != nil {
		return n, dirError(err)
	}
	return n, nil
}

// finish reports success only once the data is on the disk: Pulseward deletes its own copy then.
func (d *dirFile) finish() error {
	if err := cmp.Or(d.f.Sync(), d.f.Close()); err != nil { // network drives report a full disk only here
		return dirError(err)
	}
	if d.ctx.Err() != nil {
		return &errUpload{"the archive directory is too slow"}
	}
	if err := d.root.Rename(d.tmp(d.attempt), d.key); err != nil {
		return dirError(err)
	}
	if parent, err := d.root.Open(path.Dir(d.key)); err == nil {
		_ = parent.Sync() // makes the rename durable; not every network drive can do it
		parent.Close()
	}
	return nil
}

func (d *dirFile) abort() {
	if d.f != nil {
		d.f.Close()
		_ = d.root.Remove(d.tmp(d.attempt))
	}
}

func (d *dirFile) written() int64 { return d.size }

// patient runs f, which uses the directory, and gives up waiting when ctx ends: file operations on an
// unreachable network drive block for as long as it is away and cannot be cancelled. Until such a
// call returns the next ones fail at once, so they do not pile up.
func (m *Module) patient(ctx context.Context, f func() error) error {
	if m.hung.Load() > 0 {
		return errHung
	}
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done: // it noticed by itself and cleaned up
		return err
	case <-time.After(hungAfter):
	}
	m.hung.Add(1)
	go func() {
		<-done
		m.hung.Add(-1)
	}()
	return errHung
}
