//go:build linux

package buildbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/onmoose/os/internal/hostagent"
	"github.com/onmoose/os/internal/protocol"
)

const (
	gib = int64(1) << 30
	// diskSize is the build disk: BuildKit's state, which is the cache too.
	diskSize = 10 * gib
	// swapSize is on only while a build runs. Heavy builds need it
	// (docs/dev/spikes/build-sandbox.md # On the hosted image).
	swapSize = 4 * gib
	// imageRoom is kept free for the image the build makes.
	imageRoom = 2 * gib
	// copyRoom is what must be free before a folder is copied: the biggest
	// folder, and some room for the rest of the box.
	copyRoom = 3 * gib

	// Slice is the systemd slice that holds the builder container.
	Slice = "moosebuild.slice"
	// AppArmorProfile and FirewallTable are loaded at boot by
	// moose-build-sandbox.service.
	AppArmorProfile = "moose-builder"
	FirewallTable   = "moose_build"

	// builderID is the builder's user inside its container, the uid and gid of
	// `user` in the rootless BuildKit image.
	builderID = 1000
)

// Manager sets up one build at a time.
type Manager struct {
	Dir string // /var/lib/moose/build
	// OpenFolder opens a folder in a user's home without following a symlink on
	// the way to it, and RemapBase is Docker's remap range (usermgr).
	OpenFolder func(username, rel string) (*os.Root, error)
	RemapBase  func() (base int, ok bool, err error)

	mu      sync.Mutex
	current string // the build that holds the disk, "" for none

	// Seams for tests.
	run         func(ctx context.Context, name string, args ...string) error
	free        func(dir string) (int64, error)
	profilesAt  string
	meminfoAt   string
	cgroupAt    string
	chown       func(name string, uid, gid int) error
	swapBytes   int64
	sliceUnitAt string
}

// New is a Manager for a real box.
func New(dir string) *Manager {
	return &Manager{
		Dir: dir, run: run, free: freeBytes, chown: os.Chown, swapBytes: swapSize,
		profilesAt:  "/sys/kernel/security/apparmor/profiles",
		meminfoAt:   "/proc/meminfo",
		cgroupAt:    "/sys/fs/cgroup/" + Slice,
		sliceUnitAt: "/run/systemd/system/" + Slice,
	}
}

func run(ctx context.Context, name string, args ...string) error {
	if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

func (m *Manager) diskFile() string  { return filepath.Join(m.Dir, "state.img") }
func (m *Manager) diskMount() string { return filepath.Join(m.Dir, "state") }
func (m *Manager) ownerFile() string { return filepath.Join(m.Dir, "state.owner") }
func (m *Manager) swapFile() string  { return filepath.Join(m.Dir, "swap") }

// builder is the host id of the builder's user: remapped, or as it is on a
// daemon with no remap.
func (m *Manager) builder() (int, error) {
	base, ok, err := m.RemapBase()
	if err != nil {
		return 0, err
	}
	if !ok {
		base = 0
	}
	return base + builderID, nil
}

// Copy implements hostagent.BuildHost.
func (m *Manager) Copy(ctx context.Context, req protocol.BuildCopyRequest) (out protocol.BuildCopyResponse, err error) {
	if !buildID.MatchString(req.BuildID) {
		return out, hostagent.ErrBadBuildID
	}
	owner, err := m.builder()
	if err != nil {
		return out, err
	}
	src, err := m.OpenFolder(req.Username, req.Path)
	if err != nil {
		return out, err
	}
	defer src.Close()
	dir := sourceDir(m.Dir, req.BuildID)
	// Root only: the container gets the copy as a mount, not by this path.
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return out, err
	}
	free, err := m.free(m.Dir)
	if err != nil {
		return out, err
	}
	if free < copyRoom {
		return out, &hostagent.BuildNoSpaceError{Need: copyRoom, Free: free}
	}
	return copyInto(ctx, src, dir, owner, owner)
}

// Start implements hostagent.BuildHost. The cache belongs to one user at a
// time: when the user is not the one of the last build, or EmptyCache is set,
// the build disk is made again.
//
// The brain runs one build at a time, so a build that still holds the disk is
// one whose finish got lost. The new one takes over: refusing it would stop
// every build until host-agent restarts.
func (m *Manager) Start(ctx context.Context, req protocol.BuildStartRequest) (out protocol.BuildStartResponse, err error) {
	if !buildID.MatchString(req.BuildID) || req.UserID == "" {
		return out, hostagent.ErrBadBuildID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ready(ctx); err != nil {
		return out, err
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return out, err
	}
	// What a crash left behind goes first, and the build starts clean.
	if _, err := m.cleanup(ctx); err != nil {
		return out, err
	}
	m.current = ""
	if err := m.start(ctx, req.UserID, req.EmptyCache); err != nil {
		if _, cerr := m.cleanup(ctx); cerr != nil {
			slog.Error("build: clean up a failed start", "err", cerr)
		}
		return out, err
	}
	m.current = req.BuildID
	return protocol.BuildStartResponse{StateDir: m.diskMount(), CgroupParent: Slice, AppArmorProfile: AppArmorProfile}, nil
}

func (m *Manager) start(ctx context.Context, userID string, emptyCache bool) error {
	owner, err := os.ReadFile(m.ownerFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if emptyCache || string(owner) != userID {
		if err := m.removeDisk(); err != nil {
			return err
		}
	}
	// A full drive stops every app on the box, so the room for the whole build
	// is checked before it starts: the swap, what the sparse disk may still
	// grow, and the image.
	used, err := allocated(m.diskFile())
	if err != nil {
		return err
	}
	free, err := m.free(m.Dir)
	if err != nil {
		return err
	}
	if need := swapSize + max(diskSize-used, 0) + imageRoom; free < need {
		return &hostagent.BuildNoSpaceError{Need: need, Free: free}
	}
	if err := m.mountDisk(ctx, userID); err != nil {
		// A disk that does not mount is only a cache: make it again once.
		slog.Warn("build: the build disk does not mount, making it again", "err", err)
		if err := m.removeDisk(); err != nil {
			return err
		}
		if err := m.mountDisk(ctx, userID); err != nil {
			return err
		}
	}
	if err := m.swapOn(ctx); err != nil {
		return err
	}
	return m.startSlice(ctx)
}

// ready checks that the layers of the sandbox that boot loads are there.
func (m *Manager) ready(ctx context.Context) error {
	b, err := os.ReadFile(m.profilesAt)
	if err != nil {
		return fmt.Errorf("%w: read the AppArmor profiles: %v", hostagent.ErrBuildNotReady, err)
	}
	if !strings.Contains("\n"+string(b), "\n"+AppArmorProfile+" (enforce)") {
		return fmt.Errorf("%w: the AppArmor profile %s is not enforced", hostagent.ErrBuildNotReady, AppArmorProfile)
	}
	if err := m.run(ctx, "nft", "list", "table", "inet", FirewallTable); err != nil {
		return fmt.Errorf("%w: the firewall rules are not loaded: %v", hostagent.ErrBuildNotReady, err)
	}
	return nil
}

func (m *Manager) removeDisk() error {
	for _, p := range []string{m.diskFile(), m.ownerFile()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (m *Manager) mountDisk(ctx context.Context, userID string) error {
	if _, err := os.Stat(m.diskFile()); errors.Is(err, fs.ErrNotExist) {
		if err := makeFile(m.diskFile(), diskSize, false); err != nil {
			return err
		}
		if err := m.run(ctx, "mkfs.ext4", "-q", "-F", "-m", "0", m.diskFile()); err != nil {
			return err
		}
		if err := os.WriteFile(m.ownerFile(), []byte(userID), 0o600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(m.diskMount(), 0o700); err != nil {
		return err
	}
	// discard: what BuildKit deletes goes back to the box's own drive.
	if err := m.run(ctx, "mount", "-o", "loop,nosuid,nodev,discard", m.diskFile(), m.diskMount()); err != nil {
		return err
	}
	owner, err := m.builder()
	if err != nil {
		return err
	}
	return m.chown(m.diskMount(), owner, owner)
}

func (m *Manager) swapOn(ctx context.Context) error {
	if err := makeFile(m.swapFile(), m.swapBytes, true); err != nil {
		return err
	}
	if err := m.run(ctx, "mkswap", m.swapFile()); err != nil {
		return err
	}
	return m.run(ctx, "swapon", m.swapFile())
}

// makeFile makes an empty file of size bytes. A full one has all its blocks,
// which a swap file needs; the other kind is sparse.
func makeFile(p string, size int64, full bool) error {
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if full {
		err = syscall.Fallocate(int(f.Fd()), 0, 0, size)
	} else {
		err = f.Truncate(size)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// allocated is how much of the drive a file really takes, 0 when it is not
// there.
func allocated(p string) (int64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return 0, nil
		}
		return 0, err
	}
	return st.Blocks * 512, nil
}

// startSlice writes and starts the slice. The soft limit is half the box's
// memory: above it the kernel slows the build and moves it to swap. The hard
// limit is 1 GB above it.
func (m *Manager) startSlice(ctx context.Context) error {
	b, err := os.ReadFile(m.meminfoAt)
	if err != nil {
		return err
	}
	total, err := memTotal(string(b))
	if err != nil {
		return err
	}
	if err := os.WriteFile(m.sliceUnitAt, []byte(sliceUnit(total)), 0o644); err != nil {
		return err
	}
	if err := m.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return m.run(ctx, "systemctl", "start", Slice)
}

func sliceUnit(total int64) string {
	// MemTotal is a little under the size the box was sold with, because the
	// kernel keeps some. Round up to whole GBs, so a 4 GB box gives 2 GB.
	high := (total + gib - 1) / gib * gib / 2
	return fmt.Sprintf("[Slice]\nMemoryHigh=%d\nMemoryMax=%d\nMemorySwapMax=%d\n", high, high+gib, swapSize)
}

func memTotal(meminfo string) (int64, error) {
	for _, l := range strings.Split(meminfo, "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemTotal:" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			return kb << 10, err
		}
	}
	return 0, errors.New("no MemTotal in meminfo")
}

// Finish implements hostagent.BuildHost. The brain calls it after every build,
// and at its own start for a build a restart cut off. A host-agent that
// restarted during a build knows no current build, and lets the build run on
// until then.
func (m *Manager) Finish(ctx context.Context, req protocol.BuildFinishRequest) (out protocol.BuildFinishResponse, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current != "" && m.current != req.BuildID {
		return out, hostagent.ErrBuildBusy
	}
	oom, err := m.cleanup(ctx)
	if err != nil {
		return out, err
	}
	m.current = ""
	return protocol.BuildFinishResponse{OutOfMemory: oom}, nil
}

// cleanup puts the box back as it was before a build. Each step runs even when
// one before it failed.
func (m *Manager) cleanup(ctx context.Context) (oom bool, err error) {
	var errs []error
	oom = oomKilled(filepath.Join(m.cgroupAt, "memory.events"))
	if _, serr := os.Stat(m.sliceUnitAt); serr == nil {
		// Stopping the slice stops a builder that is still in it, so the disk
		// can be unmounted.
		errs = append(errs, m.run(ctx, "systemctl", "stop", Slice))
		if rerr := os.Remove(m.sliceUnitAt); rerr != nil {
			errs = append(errs, rerr)
		}
	}
	if _, serr := os.Stat(m.swapFile()); serr == nil {
		on, serr := listed("/proc/swaps", m.swapFile())
		if serr == nil && on {
			serr = m.run(ctx, "swapoff", m.swapFile())
		}
		if serr == nil {
			serr = os.Remove(m.swapFile())
		}
		errs = append(errs, serr)
	}
	if on, merr := listed("/proc/self/mounts", m.diskMount()); merr != nil {
		errs = append(errs, merr)
	} else if on {
		errs = append(errs, m.run(ctx, "umount", m.diskMount()))
	}
	return oom, errors.Join(errs...)
}

// listed reports whether a line of a /proc table has path as one of its first
// two fields.
func listed(table, path string) (bool, error) {
	b, err := os.ReadFile(table)
	if err != nil {
		return false, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && (f[0] == path || f[1] == path) {
			return true, nil
		}
	}
	return false, nil
}

// oomKilled reads the slice's count of processes the kernel killed for memory.
// The count goes up through the tree, so it holds the builder's kills after the
// builder is gone. No file means no slice, so no kill.
func oomKilled(events string) bool {
	b, err := os.ReadFile(events)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if n, ok := strings.CutPrefix(l, "oom_kill "); ok {
			return strings.TrimSpace(n) != "0"
		}
	}
	return false
}
