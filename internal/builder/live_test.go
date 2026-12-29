//go:build dockerlive

package builder

// Real builds on this machine's Docker, with no AppArmor profile, memory limit
// or firewall: those are the hosted image's, and CI / Build sandbox tests them.
//
//	go test ./internal/builder/ -tags dockerlive -run TestLive -v

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLive(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(dir, "state")
	must(os.Mkdir(state, 0o755))
	must(os.Chmod(state, 0o777))
	t.Cleanup(func() {
		// Its files belong to the builder's mapped users.
		_ = exec.Command("docker", "run", "--rm", "--user", "0", "--entrypoint", "sh", "-v", state+":/s", Image, "-c", "rm -rf /s/*").Run()
	})
	source := func(name, dockerfile string) string {
		p := filepath.Join(dir, name)
		must(os.Mkdir(p, 0o755))
		must(os.WriteFile(filepath.Join(p, "Dockerfile"), []byte(dockerfile), 0o644))
		must(os.WriteFile(filepath.Join(p, "index.html"), []byte("hello from a folder"), 0o644))
		return p
	}
	b := New(filepath.Join(dir, "files"))
	spec := func(id, src string) Spec {
		return Spec{ID: id, Source: src, StateDir: state, AppArmorProfile: "unconfined"}
	}
	gone := func(id string) {
		t.Helper()
		if out, _ := exec.Command("docker", "ps", "-aq", "--filter", "name="+container(id)).Output(); len(out) > 0 {
			t.Errorf("the builder of %s is still there", id)
		}
	}

	var log bytes.Buffer
	res, err := b.Build(ctx, spec("live-ok", source("ok", "FROM nginx:1.29-alpine\nCOPY index.html /usr/share/nginx/html/\n")), &log)
	if err != nil {
		t.Fatalf("build: %v\n%s", err, log.String())
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", res.ImageID).Run() })
	gone("live-ok")
	if len(res.Bases) != 1 || !strings.HasPrefix(res.Bases[0], "docker.io/library/nginx:1.29-alpine@sha256:") {
		t.Errorf("bases = %q\n%s", res.Bases, log.String())
	}
	cfg, err := b.Inspect(ctx, res.ImageID)
	if err != nil || len(cfg.Ports) != 1 || cfg.Ports[0] != 80 || cfg.User != "" {
		t.Errorf("config = %+v, %v", cfg, err)
	}
	must(b.Tag(ctx, res.ImageID, "moose-build/live:1"))
	out, err := exec.Command("docker", "run", "--rm", "--entrypoint", "cat", res.ImageID, "/usr/share/nginx/html/index.html").Output()
	if err != nil || string(out) != "hello from a folder" {
		t.Errorf("the image has %q, %v", out, err)
	}

	log.Reset()
	if _, err := b.Build(ctx, spec("live-bad", source("bad", "FROM nginx:1.29-alpine\nRUN echo why it broke && exit 7\n")), &log); !errors.Is(err, ErrBuildFailed) {
		t.Errorf("a failing step = %v", err)
	}
	if !strings.Contains(log.String(), "why it broke") {
		t.Errorf("the log does not say why:\n%s", log.String())
	}

	// A build that is stopped goes away at once, container included.
	short, cancel := context.WithCancel(ctx)
	slow := source("slow", "FROM nginx:1.29-alpine\nRUN echo now sleeping && sleep 100\n")
	start := time.Now()
	stopAt := &onText{text: "now sleeping", do: cancel}
	if _, err := b.Build(short, spec("live-stop", slow), stopAt); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped build = %v", err)
	}
	if d := time.Since(start); d > 45*time.Second {
		t.Errorf("stopping took %s", d)
	}
	gone("live-stop")
}

type onText struct {
	text string
	do   func()
}

func (o *onText) Write(p []byte) (int, error) {
	if strings.Contains(string(p), " "+o.text) {
		o.do()
	}
	return len(p), nil
}
