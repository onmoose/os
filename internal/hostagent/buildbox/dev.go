//go:build unix

package buildbox

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/onmoose/os/internal/hostagent"
	"github.com/onmoose/os/internal/protocol"
)

// Dev is the dev loop's BuildHost: a real copy and a plain folder for the
// cache, with no memory limit, no swap, no firewall and no AppArmor profile.
// Only the fake host-agent wires it. Build only code you trust with it.
type Dev struct {
	Dir  string // an absolute folder under the dev state dir
	Home string // stands in for every user's home

	mu      sync.Mutex
	current string
}

func (d *Dev) Copy(req protocol.BuildCopyRequest) (out protocol.BuildCopyResponse, err error) {
	if !buildID.MatchString(req.BuildID) {
		return out, hostagent.ErrBadBuildID
	}
	src, err := os.OpenRoot(filepath.Join(d.Home, filepath.FromSlash(req.Path)))
	if err != nil {
		return out, hostagent.ErrNotADirectory
	}
	defer src.Close()
	dir := sourceDir(d.Dir, req.BuildID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return out, err
	}
	return copyInto(src, dir, os.Getuid(), os.Getgid())
}

func (d *Dev) Start(_ context.Context, req protocol.BuildStartRequest) (out protocol.BuildStartResponse, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.current != "" && d.current != req.BuildID {
		return out, hostagent.ErrBuildBusy
	}
	state := filepath.Join(d.Dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		return out, err
	}
	// The builder's user is 1000 in its container, which is not always the
	// person at the dev machine.
	if err := os.Chmod(state, 0o777); err != nil {
		return out, err
	}
	d.current = req.BuildID
	return protocol.BuildStartResponse{StateDir: state, AppArmorProfile: "unconfined"}, nil
}

func (d *Dev) Finish(_ context.Context, req protocol.BuildFinishRequest) (out protocol.BuildFinishResponse, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.current != "" && d.current != req.BuildID {
		return out, hostagent.ErrBuildBusy
	}
	d.current = ""
	return out, nil
}
