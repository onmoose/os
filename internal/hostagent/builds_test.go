package hostagent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onmoose/os/internal/protocol"
)

type fakeBuilds struct{ err error }

func (f fakeBuilds) Copy(context.Context, protocol.BuildCopyRequest) (protocol.BuildCopyResponse, error) {
	return protocol.BuildCopyResponse{Dir: "/x", Files: 2, Bytes: 9}, f.err
}
func (f fakeBuilds) Start(context.Context, protocol.BuildStartRequest) (protocol.BuildStartResponse, error) {
	return protocol.BuildStartResponse{StateDir: "/s"}, f.err
}
func (f fakeBuilds) Finish(context.Context, protocol.BuildFinishRequest) (protocol.BuildFinishResponse, error) {
	return protocol.BuildFinishResponse{OutOfMemory: true}, f.err
}

func TestBuildOps(t *testing.T) {
	const copyOK = `{"build_id":"a-1","username":"ann","path":"Projects/site"}`
	for _, c := range []struct {
		name, path, body string
		host             BuildHost
		status           int
		want             string
	}{
		{"no build support", protocol.BuildCopyPath, copyOK, nil, 404, "builds-unsupported"},
		{"copy", protocol.BuildCopyPath, copyOK, fakeBuilds{}, 200, `"files":2`},
		{"start", protocol.BuildStartPath, `{"build_id":"a-1","user_id":"u"}`, fakeBuilds{}, 200, `"state_dir":"/s"`},
		{"finish", protocol.BuildFinishPath, `{"build_id":"a-1"}`, fakeBuilds{}, 200, `"out_of_memory":true`},
		{"path out of the home", protocol.BuildCopyPath, `{"build_id":"a-1","username":"ann","path":"../bob"}`, fakeBuilds{}, 400, "bad-path"},
		{"no user", protocol.BuildCopyPath, `{"build_id":"a-1","path":"Projects/site"}`, fakeBuilds{}, 400, "bad-request"},
		{"too big", protocol.BuildCopyPath, copyOK, fakeBuilds{ErrBuildTooBig}, 413, "too-big"},
		{"a link", protocol.BuildCopyPath, copyOK, fakeBuilds{fmt.Errorf("%w: x", ErrNotADirectory)}, 409, "not-a-directory"},
		{"unknown user", protocol.BuildCopyPath, copyOK, fakeBuilds{ErrUnknownUser}, 404, "unknown-user"},
		{"busy", protocol.BuildFinishPath, `{}`, fakeBuilds{ErrBuildBusy}, 409, "busy"},
		{"no sandbox", protocol.BuildStartPath, `{}`, fakeBuilds{fmt.Errorf("%w: x", ErrBuildNotReady)}, 503, "sandbox-not-ready"},
		{"no space", protocol.BuildStartPath, `{}`, fakeBuilds{&BuildNoSpaceError{Need: 16, Free: 3}}, 507, `"code":"no-space","message":"a build needs 0 MB free, and there are 0 MB","need_bytes":16,"free_bytes":3`},
		{"other", protocol.BuildFinishPath, `{}`, fakeBuilds{errors.New("secret detail")}, 500, "build-finish failed"},
	} {
		a := New(nil, NewFakePublisher(".local"))
		a.Builds = c.host
		mux := http.NewServeMux()
		a.Mount(mux)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", c.path, strings.NewReader(c.body)))
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s: %d %s, want %d with %s", c.name, w.Code, w.Body, c.status, c.want)
		}
	}
}
