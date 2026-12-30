package hostclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/onmoose/os/internal/protocol"
)

// Errors of the build ops (#727) that the brain has its own words for.
var (
	// ErrBuildsUnsupported: this host-agent cannot build, because it is older
	// than the op or not a hosted one.
	ErrBuildsUnsupported = errors.New("host-agent cannot build apps")
	// ErrBuildFolderTooBig: the source folder is over the limit.
	ErrBuildFolderTooBig = errors.New("the folder is too big to build")
	// ErrBuildFolderGone: the source is not there, or is a file or a link.
	ErrBuildFolderGone = errors.New("the folder is not there")
)

// BuildNoSpaceError: the drive has too little room for a build.
type BuildNoSpaceError struct{ Need, Free int64 }

func (e *BuildNoSpaceError) Error() string {
	return fmt.Sprintf("a build needs %d bytes free, and there are %d", e.Need, e.Free)
}

// BuildCopy copies a folder in a user's home for one build.
func (c *Client) BuildCopy(ctx context.Context, req protocol.BuildCopyRequest) (out protocol.BuildCopyResponse, err error) {
	err = c.build(ctx, protocol.BuildCopyPath, req, &out)
	return out, err
}

// BuildStart gets the host ready for one build.
func (c *Client) BuildStart(ctx context.Context, req protocol.BuildStartRequest) (out protocol.BuildStartResponse, err error) {
	err = c.build(ctx, protocol.BuildStartPath, req, &out)
	return out, err
}

// BuildFinish ends a build.
func (c *Client) BuildFinish(ctx context.Context, req protocol.BuildFinishRequest) (out protocol.BuildFinishResponse, err error) {
	err = c.build(ctx, protocol.BuildFinishPath, req, &out)
	return out, err
}

// build sends one build op. It uses the client with no timeout: a big folder
// takes longer to copy than the 30 seconds of the other calls. The caller's
// context bounds it.
func (c *Client) build(ctx context.Context, path string, req, out any) error {
	resp, err := (&Client{http: c.stream}).request(ctx, "POST", path, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	var e protocol.BuildNoSpace
	_ = json.NewDecoder(resp.Body).Decode(&e) // an old host-agent's 404 has no JSON
	switch {
	case e.Code == "unknown-user":
		return ErrUnknownUser
	case resp.StatusCode == http.StatusNotFound:
		return ErrBuildsUnsupported
	case e.Code == "too-big":
		return ErrBuildFolderTooBig
	case e.Code == "not-a-directory":
		return ErrBuildFolderGone
	case e.Code == "no-space":
		return &BuildNoSpaceError{Need: e.NeedBytes, Free: e.FreeBytes}
	}
	return fmt.Errorf("host-agent %s: %s (%s, %d)", path, e.Message, e.Code, resp.StatusCode)
}
