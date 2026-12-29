//go:build linux

package buildbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/onmoose/os/internal/hostagent"
	"github.com/onmoose/os/internal/protocol"
)

// box is a Manager on a temp dir, with the commands recorded instead of run.
func box(t *testing.T) (*Manager, *[]string) {
	t.Helper()
	d := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	calls := &[]string{}
	m := New(filepath.Join(d, "build"))
	m.run = func(_ context.Context, name string, args ...string) error {
		*calls = append(*calls, name+" "+strings.Join(args, " "))
		return nil
	}
	m.free = func(string) (int64, error) { return 100 * gib, nil }
	m.chown = func(string, int, int) error { return nil }
	m.swapBytes = 4096
	m.RemapBase = func() (int, bool, error) { return 1000000, true, nil }
	m.profilesAt = write("profiles", "docker-default (enforce)\nmoose-builder (enforce)\n")
	m.meminfoAt = write("meminfo", "MemTotal:        4009876 kB\nMemFree: 1 kB\n")
	m.cgroupAt = d
	m.sliceUnitAt = filepath.Join(d, Slice)
	return m, calls
}

func has(calls []string, prefix string) bool {
	return slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

func TestStartAndFinish(t *testing.T) {
	m, calls := box(t)
	ctx := context.Background()
	s, err := m.Start(ctx, protocol.BuildStartRequest{BuildID: "trip-1", UserID: "u1", EmptyCache: false})
	if err != nil {
		t.Fatal(err)
	}
	if s.StateDir != filepath.Join(m.Dir, "state") || s.CgroupParent != Slice || s.AppArmorProfile != AppArmorProfile {
		t.Errorf("session = %+v", s)
	}
	for _, want := range []string{"nft list table inet moose_build", "mkfs.ext4", "mount -o loop,nosuid,nodev,discard", "swapon", "systemctl start " + Slice} {
		if !has(*calls, want) {
			t.Errorf("no call %q in %q", want, *calls)
		}
	}
	unit, _ := os.ReadFile(m.sliceUnitAt)
	if want := "[Slice]\nMemoryHigh=2147483648\nMemoryMax=3221225472\nMemorySwapMax=4294967296\n"; string(unit) != want {
		t.Errorf("slice on a 4 GB box = %q", unit)
	}
	if _, err := m.Finish(ctx, protocol.BuildFinishRequest{BuildID: "other-1"}); !errors.Is(err, hostagent.ErrBuildBusy) {
		t.Errorf("finish of another build = %v, want hostagent.ErrBuildBusy", err)
	}

	if err := os.WriteFile(filepath.Join(m.cgroupAt, "memory.events"), []byte("oom 2\noom_kill 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fin, err := m.Finish(ctx, protocol.BuildFinishRequest{BuildID: "trip-1"})
	if err != nil || !fin.OutOfMemory {
		t.Errorf("finish = %v, %v, want an out-of-memory kill", fin, err)
	}
	if _, err := os.Stat(m.swapFile()); !os.IsNotExist(err) {
		t.Errorf("the swap file is still there: %v", err)
	}
	if _, err := m.Finish(ctx, protocol.BuildFinishRequest{BuildID: "trip-1"}); err != nil {
		t.Errorf("a second finish = %v", err)
	}

	// A build whose finish got lost does not stop the next one.
	for _, id := range []string{"lost-1", "next-1"} {
		if _, err := m.Start(ctx, protocol.BuildStartRequest{BuildID: id, UserID: "u1"}); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	if _, err := m.Finish(ctx, protocol.BuildFinishRequest{BuildID: "lost-1"}); !errors.Is(err, hostagent.ErrBuildBusy) {
		t.Errorf("a late finish of the lost build = %v, want hostagent.ErrBuildBusy", err)
	}
	if _, err := m.Finish(ctx, protocol.BuildFinishRequest{BuildID: "next-1"}); err != nil {
		t.Errorf("finish of the next build = %v", err)
	}
}

// The cache stays for the same user, and goes for another one or when asked.
func TestCacheBelongsToOneUser(t *testing.T) {
	m, calls := box(t)
	ctx := context.Background()
	for _, c := range []struct {
		user  string
		empty bool
		fresh bool
	}{{"u1", false, true}, {"u1", false, false}, {"u2", false, true}, {"u2", true, true}} {
		*calls = nil
		if _, err := m.Start(ctx, protocol.BuildStartRequest{BuildID: "b", UserID: c.user, EmptyCache: c.empty}); err != nil {
			t.Fatal(err)
		}
		if got := has(*calls, "mkfs.ext4"); got != c.fresh {
			t.Errorf("user %s, empty %v: new disk = %v, want %v", c.user, c.empty, got, c.fresh)
		}
		if _, err := m.Finish(ctx, protocol.BuildFinishRequest{BuildID: "b"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartRefusesWithoutTheSandbox(t *testing.T) {
	ctx := context.Background()
	m, _ := box(t)
	for _, body := range []string{"docker-default (enforce)\n", "moose-builder (complain)\n", "not-moose-builder (enforce)\n"} {
		if err := os.WriteFile(m.profilesAt, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Start(ctx, protocol.BuildStartRequest{BuildID: "b", UserID: "u", EmptyCache: false}); !errors.Is(err, hostagent.ErrBuildNotReady) {
			t.Errorf("profiles %q: %v, want hostagent.ErrBuildNotReady", body, err)
		}
	}
	m, _ = box(t)
	m.run = func(_ context.Context, name string, _ ...string) error {
		if name == "nft" {
			return errors.New("no such table")
		}
		return nil
	}
	if _, err := m.Start(ctx, protocol.BuildStartRequest{BuildID: "b", UserID: "u", EmptyCache: false}); !errors.Is(err, hostagent.ErrBuildNotReady) {
		t.Errorf("no firewall: %v, want hostagent.ErrBuildNotReady", err)
	}
}

func TestStartNeedsRoom(t *testing.T) {
	m, calls := box(t)
	m.free = func(string) (int64, error) { return 15 * gib, nil }
	var no *hostagent.BuildNoSpaceError
	if _, err := m.Start(context.Background(), protocol.BuildStartRequest{BuildID: "b", UserID: "u", EmptyCache: false}); !errors.As(err, &no) || no.Need != 16*gib {
		t.Fatalf("start = %v, want 16 GB needed", err)
	}
	if has(*calls, "mkfs") || has(*calls, "swapon") {
		t.Errorf("it touched the disk: %q", *calls)
	}
}

// A step that fails half way leaves nothing behind, and the next build starts.
func TestStartFailureCleansUp(t *testing.T) {
	m, _ := box(t)
	ok := m.run
	m.run = func(ctx context.Context, name string, args ...string) error {
		if name == "swapon" {
			return errors.New("no")
		}
		return ok(ctx, name, args...)
	}
	if _, err := m.Start(context.Background(), protocol.BuildStartRequest{BuildID: "a", UserID: "u", EmptyCache: false}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(m.swapFile()); !os.IsNotExist(err) {
		t.Errorf("the swap file is still there")
	}
	m.run = ok
	if _, err := m.Start(context.Background(), protocol.BuildStartRequest{BuildID: "b", UserID: "u", EmptyCache: false}); err != nil {
		t.Errorf("the next build = %v", err)
	}
}

func TestBuildIDIsAName(t *testing.T) {
	m, _ := box(t)
	for _, id := range []string{"", "..", "a/b", "-x", "A"} {
		if _, err := m.Start(context.Background(), protocol.BuildStartRequest{BuildID: id, UserID: "u", EmptyCache: false}); !errors.Is(err, hostagent.ErrBadBuildID) {
			t.Errorf("start %q = %v", id, err)
		}
		if _, err := m.Copy(context.Background(), protocol.BuildCopyRequest{BuildID: id}); !errors.Is(err, hostagent.ErrBadBuildID) {
			t.Errorf("copy %q = %v", id, err)
		}
	}
}

func TestCopyTree(t *testing.T) {
	d := t.TempDir()
	secret := filepath.Join(d, "secret")
	src := filepath.Join(d, "app")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(secret, []byte("top secret"), 0o600))
	must(os.MkdirAll(filepath.Join(src, "sub", ".git"), 0o700))
	must(os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\n"), 0o600))
	must(os.WriteFile(filepath.Join(src, "sub", "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	must(os.Symlink(secret, filepath.Join(src, "out")))
	must(os.Symlink("..", filepath.Join(src, "sub", "up")))
	must(syscall.Mkfifo(filepath.Join(src, "pipe"), 0o600))
	root, err := os.OpenRoot(src)
	must(err)
	defer root.Close()

	dst := filepath.Join(d, "copy")
	files, bytes, err := copyTree(context.Background(), root, dst, os.Getuid(), os.Getgid(), DefaultLimits)
	must(err)
	if files != 7 || bytes != 23 {
		t.Errorf("counted %d entries, %d bytes", files, bytes)
	}
	// A link out of the folder is still a link: the secret was never read.
	if l, err := os.Readlink(filepath.Join(dst, "out")); err != nil || l != secret {
		t.Errorf("out = %q, %v", l, err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "pipe")); !os.IsNotExist(err) {
		t.Errorf("the pipe was copied: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dst, "sub", "run.sh")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("run.sh = %v, %v", fi, err)
	}

	for _, lim := range []Limits{{Bytes: 22, Files: 100}, {Bytes: 100, Files: 6}} {
		over := filepath.Join(t.TempDir(), "over")
		if _, _, err := copyTree(context.Background(), root, over, os.Getuid(), os.Getgid(), lim); !errors.Is(err, hostagent.ErrBuildTooBig) {
			t.Errorf("limits %+v = %v, want hostagent.ErrBuildTooBig", lim, err)
		}
	}
	if _, _, err := copyTree(context.Background(), root, filepath.Join(d, "exact"), os.Getuid(), os.Getgid(), Limits{Bytes: 23, Files: 7}); err != nil {
		t.Errorf("exactly at the limits = %v", err)
	}

	// A brain that stopped waiting never learns of the copy, so it goes.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gone := filepath.Join(d, "gone")
	if _, err := copyInto(ctx, root, gone, os.Getuid(), os.Getgid()); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled copy = %v", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("the cancelled copy is still there: %v", err)
	}
}
