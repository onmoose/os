package hostagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/onmoose/os/internal/protocol"
)

// Errors a BuildHost returns that the brain tells apart.
var (
	// ErrBuildTooBig: the source folder is over the copy's size or file limit.
	ErrBuildTooBig = errors.New("the folder is too big")
	// ErrBuildNotReady: a layer of the build sandbox is not loaded on this box.
	// A build never runs without it.
	ErrBuildNotReady = errors.New("the build sandbox is not ready")
	// ErrBuildBusy: another build holds the build disk.
	ErrBuildBusy = errors.New("another build is running")
	// ErrBadBuildID: the id is not one the brain makes.
	ErrBadBuildID = errors.New("bad build id")
)

// BuildNoSpaceError means the drive has too little room for a build.
type BuildNoSpaceError struct{ Need, Free int64 }

func (e *BuildNoSpaceError) Error() string {
	return fmt.Sprintf("a build needs %d MB free, and there are %d MB", e.Need>>20, e.Free>>20)
}

// BuildHost is a consumer-side interface for the host side of building a user's
// own app (#727). buildbox.Manager is the real one, on hosted only;
// buildbox.Dev is the dev loop's. Nil means this box cannot build.
type BuildHost interface {
	Copy(ctx context.Context, req protocol.BuildCopyRequest) (protocol.BuildCopyResponse, error)
	Start(ctx context.Context, req protocol.BuildStartRequest) (protocol.BuildStartResponse, error)
	Finish(ctx context.Context, req protocol.BuildFinishRequest) (protocol.BuildFinishResponse, error)
}

func (a *Agent) buildCopy(w http.ResponseWriter, r *http.Request) {
	var req protocol.BuildCopyRequest
	if !a.buildRequest(w, r, &req) {
		return
	}
	if err := ValidUserFolderPath(req.Path); err != nil {
		writeErr(w, http.StatusBadRequest, "bad-path", err.Error())
		return
	}
	if req.Username == "" {
		writeErr(w, http.StatusBadRequest, "bad-request", "username is required")
		return
	}
	// A brain that stopped waiting does not know the copy, so it must not stay.
	out, err := a.Builds.Copy(r.Context(), req)
	if err != nil {
		buildError(w, "build-copy", err)
		return
	}
	slog.Info("build-copy", "username", req.Username, "dir", req.Path, "count", out.Files)
	writeJSON(w, http.StatusOK, out)
}

func (a *Agent) buildStart(w http.ResponseWriter, r *http.Request) {
	var req protocol.BuildStartRequest
	if !a.buildRequest(w, r, &req) {
		return
	}
	// Not the request's context: a caller that goes away must not stop the
	// setup half way.
	out, err := a.Builds.Start(context.WithoutCancel(r.Context()), req)
	if err != nil {
		buildError(w, "build-start", err)
		return
	}
	slog.Info("build-start", "user_id", req.UserID)
	writeJSON(w, http.StatusOK, out)
}

func (a *Agent) buildFinish(w http.ResponseWriter, r *http.Request) {
	var req protocol.BuildFinishRequest
	if !a.buildRequest(w, r, &req) {
		return
	}
	out, err := a.Builds.Finish(context.WithoutCancel(r.Context()), req)
	if err != nil {
		buildError(w, "build-finish", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *Agent) buildRequest(w http.ResponseWriter, r *http.Request, req any) bool {
	if a.Builds == nil {
		writeErr(w, http.StatusNotFound, "builds-unsupported", "this box cannot build apps")
		return false
	}
	return decode(w, r, req)
}

func buildError(w http.ResponseWriter, op string, err error) {
	var room *BuildNoSpaceError
	switch {
	case errors.As(err, &room):
		slog.Warn(op+": not enough free space", "err", err)
		writeJSON(w, http.StatusInsufficientStorage, protocol.BuildNoSpace{
			Error:     protocol.Error{Code: "no-space", Message: err.Error()},
			NeedBytes: room.Need, FreeBytes: room.Free,
		})
	case errors.Is(err, ErrBuildTooBig):
		writeErr(w, http.StatusRequestEntityTooLarge, "too-big", err.Error())
	case errors.Is(err, ErrUnknownUser):
		writeErr(w, http.StatusNotFound, "unknown-user", "user not found")
	case errors.Is(err, ErrNotADirectory):
		slog.Warn(op+": the source is not a real folder", "err", err)
		writeErr(w, http.StatusConflict, "not-a-directory", "a file or link is in the way of the folder")
	case errors.Is(err, ErrBuildBusy):
		writeErr(w, http.StatusConflict, "busy", err.Error())
	case errors.Is(err, ErrBadBuildID):
		writeErr(w, http.StatusBadRequest, "bad-request", err.Error())
	case errors.Is(err, ErrBuildNotReady):
		slog.Error(op+": the sandbox is not loaded", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "sandbox-not-ready", "the build sandbox is not loaded")
	default:
		slog.Error(op, "err", err)
		writeErr(w, http.StatusInternalServerError, op+"-failed", op+" failed")
	}
}
