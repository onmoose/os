//go:build unix

// Package buildbox is the host side of building a user's own app (#727,
// docs/specs/APP_HOSTING.md # Publish a folder: the first slice). It copies the
// source folder out of a home, and it sets up what a build needs from the host:
// the build disk, the swap file and the memory slice. The brain runs the
// builder container itself, through the Docker socket proxy.
package buildbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/onmoose/os/internal/hostagent"
	"github.com/onmoose/os/internal/protocol"
)

// buildID is the shape of a build id. It becomes a folder name.
var buildID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)

// Limits bounds one copy.
type Limits struct {
	Bytes int64
	Files int
}

// DefaultLimits is what a box allows (APP_HOSTING.md # The host-agent calls).
var DefaultLimits = Limits{Bytes: 1 << 30, Files: 200_000}

// copyTree copies the folder src into dst, which must not exist, and gives
// every entry to uid:gid. src is an open root, so no name in it can lead
// outside the folder, even when a symlink is swapped in while the copy runs.
//
// Symlinks are copied as symlinks: BuildKit resolves them inside the copy only.
// Sockets, pipes and devices are left out. Setuid and setgid bits are dropped,
// and the owner may always read a copied file, so the builder can too.
//
// It stops when ctx ends. It counts while it copies and stops at the first entry over a limit, so a
// folder that grows during the copy cannot pass it either. The caller removes
// what a failed copy leaves in dst.
func copyTree(ctx context.Context, src *os.Root, dst string, uid, gid int, lim Limits) (files int, bytes int64, err error) {
	out, err := newRoot(dst)
	if err != nil {
		return 0, 0, err
	}
	defer out.Close()
	left := lim.Bytes
	err = fs.WalkDir(src.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err := errors.Join(err, ctx.Err()); err != nil {
			return err
		}
		if p != "." {
			if files++; files > lim.Files {
				return hostagent.ErrBuildTooBig
			}
		}
		switch {
		case d.IsDir():
			if p != "." {
				if err := out.Mkdir(p, 0o755); err != nil {
					return err
				}
			}
		case d.Type() == fs.ModeSymlink:
			target, err := src.Readlink(p)
			if err != nil {
				return err
			}
			if err := out.Symlink(target, p); err != nil {
				return err
			}
		case d.Type().IsRegular():
			n, err := copyFile(src, out, p, left)
			bytes += n
			left -= n
			if err != nil {
				return err
			}
		default:
			return nil // a socket, a pipe or a device
		}
		return out.Lchown(p, uid, gid)
	})
	return files, bytes, err
}

// newRoot makes dir and opens it as a root.
func newRoot(dir string) (*os.Root, error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

func copyFile(src, out *os.Root, p string, left int64) (int64, error) {
	// O_NONBLOCK: a pipe swapped in for the file must not hang the open.
	in, err := src.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("%q changed while it was copied", p)
	}
	f, err := out.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, io.LimitReader(in, left+1))
	if err == nil && n > left {
		err = hostagent.ErrBuildTooBig
	}
	if err == nil {
		err = f.Chmod(fi.Mode().Perm() | 0o400)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// sourceDir is where a build's copy of the source lives.
func sourceDir(dir, buildID string) string { return filepath.Join(dir, "src", buildID) }

// copyInto copies src to dir and gives it to uid:gid. A copy that fails leaves
// nothing behind, and one an earlier crash cut off is replaced.
func copyInto(ctx context.Context, src *os.Root, dir string, uid, gid int) (protocol.BuildCopyResponse, error) {
	if err := os.RemoveAll(dir); err != nil {
		return protocol.BuildCopyResponse{}, err
	}
	files, bytes, err := copyTree(ctx, src, dir, uid, gid, DefaultLimits)
	if err != nil {
		if rerr := os.RemoveAll(dir); rerr != nil {
			slog.Warn("build: remove a failed copy", "dir", dir, "err", rerr)
		}
		return protocol.BuildCopyResponse{}, err
	}
	return protocol.BuildCopyResponse{Dir: dir, Files: files, Bytes: bytes}, nil
}
