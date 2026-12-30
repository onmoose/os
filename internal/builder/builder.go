// Package builder builds a user's own app from its Dockerfile (#727,
// docs/specs/APP_HOSTING.md # The build sandbox). It runs rootless BuildKit in a
// fresh container for each build, streams the image out of it into Docker, and
// says what the image is. host-agent prepares the host side first
// (internal/hostagent/buildbox); internal/lifecycle owns the deploy around it.
package builder

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Image is the BuildKit image, by digest: the brain starts nothing a tag could
// move. It is v0.35.2-rootless.
const Image = "moby/buildkit@sha256:0d706fe3ed5604c894881c3c2b15a15f786f90520c3e40d3954b93c03db52585"

const (
	network = "moose-build"
	// bridge is the name the firewall rules on the box match
	// (/etc/moose/build-sandbox/firewall.nft). Change both together.
	bridge = "br-moose-build"
	// label marks a builder container, so one that a stopped brain left behind
	// is found again.
	label = "moose.build"

	maxImage = 4 << 30
	// keepCacheMB is what BuildKit cleans its cache down to.
	keepCacheMB = 5000
)

// seccompProfile is Docker's default profile and the seven calls BuildKit needs
// (docs/dev/spikes/build-sandbox.md).
//
//go:embed seccomp.json
var seccompProfile []byte

// subIDs maps the builder's user namespace. A container under Docker's remap has
// only ids 0 to 65535, and the range in the image starts at 100000. These two
// leave out id 0 and the builder's own id, so a build has ids 0 to 65534.
const subIDs = "user:1:999\nuser:1001:64535\n"

// The ways a build fails that a user can act on. Anything else is a fault.
var (
	// ErrBuildFailed: a step of the Dockerfile failed. The log says which.
	ErrBuildFailed = errors.New("the build failed")
	// ErrDiskFull: the build disk ran out of room.
	ErrDiskFull = errors.New("the build disk is full")
)

// Builder runs builds on the box's Docker.
type Builder struct {
	dir string // holds the seccomp profile and the id map, at a path Docker sees too
}

// New is a Builder that keeps its two small files in dir, an absolute path that
// is the same for the brain and for the Docker daemon.
func New(dir string) *Builder { return &Builder{dir: dir} }

// Spec is one build.
type Spec struct {
	ID     string // names the container
	Source string // the copy of the app's folder, on the host
	// Context and Dockerfile are paths inside Source. "" is the root, and
	// "Dockerfile".
	Context    string
	Dockerfile string
	// Values are what the build is given, Hide the ones its log must not
	// show, and NoCache makes every step run again: a secret that
	// a step mounts is not in the cache key.
	Values  []Value
	Hide    []string
	NoCache bool
	// From host-agent (protocol.BuildStartResponse).
	StateDir        string
	CgroupParent    string
	AppArmorProfile string
}

// Result is a built image that Docker has loaded.
type Result struct {
	ImageID string
	// Bases are the images the build started from, with their digests, kept
	// with the deploy so a bad one can be traced.
	Bases []string
}

func container(id string) string { return "moose-build-" + id }

// Build builds spec and loads the image. Every line of the build goes to log.
// When ctx ends, the builder container is removed.
func (b *Builder) Build(ctx context.Context, spec Spec, log io.Writer) (Result, error) {
	if spec.AppArmorProfile == "" {
		return Result{}, errors.New("no AppArmor profile for the build")
	}
	seccomp, ids, err := b.files()
	if err != nil {
		return Result{}, err
	}
	if err := prepare(ctx); err != nil {
		return Result{}, err
	}
	args, env, err := runArgs(spec, seccomp, ids)
	if err != nil {
		return Result{}, err
	}

	name := container(spec.ID)
	remove(ctx, name) // left by a build that was cut off
	defer remove(ctx, name)

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	tail := &logTail{to: log, hide: Hide(spec.Hide)}
	run := exec.CommandContext(ctx, "docker", args...)
	run.Env = append(os.Environ(), env...)
	run.Stderr = tail
	stdout, err := run.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	load := exec.CommandContext(ctx, "docker", "load")
	stdin, err := load.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	var loaded bytes.Buffer
	load.Stdout, load.Stderr = &loaded, &loaded
	if err := run.Start(); err != nil {
		return Result{}, fmt.Errorf("start the builder: %w", err)
	}

	// Nothing is loaded before the first byte of an image, so a failed build
	// never starts docker load.
	image := bufio.NewReaderSize(stdout, 1<<16)
	_, peekErr := image.Peek(1)
	var id string
	var imageErr error
	if peekErr == nil {
		if err := load.Start(); err != nil {
			stop()
			_ = run.Wait()
			return Result{}, fmt.Errorf("start docker load: %w", err)
		}
		id, imageErr = cleanImage(image, stdin, maxImage)
		if imageErr != nil {
			// Docker must not take a tar that was cut off.
			_ = load.Process.Kill()
			stop()
		} else {
			// What is left after the tar's end, so the builder can exit.
			_, _ = io.Copy(io.Discard, image)
		}
		stdin.Close()
		loadErr := load.Wait()
		if imageErr == nil && loadErr != nil {
			imageErr = fmt.Errorf("load the image: %w: %s", loadErr, strings.TrimSpace(loaded.String()))
		}
	}
	runErr := run.Wait()
	tail.flush()
	switch {
	case imageErr != nil:
		return Result{}, imageErr
	case runErr != nil && ctx.Err() != nil:
		return Result{}, ctx.Err()
	case runErr != nil:
		return Result{}, buildError(runErr, tail.last)
	case peekErr != nil:
		return Result{}, errors.New("the builder made no image")
	}
	if !strings.Contains(loaded.String(), id) {
		return Result{}, fmt.Errorf("Docker loaded another image than %s: %s", id, strings.TrimSpace(loaded.String()))
	}
	return Result{ImageID: id, Bases: tail.bases}, nil
}

// buildError tells a failed Dockerfile step from a fault of the sandbox. docker
// run itself exits with 125 and up; buildctl with 1.
func buildError(err error, last []string) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() >= 125 && exit.ExitCode() < 128 {
		return fmt.Errorf("run the builder: %w: %s", err, strings.Join(last, " / "))
	}
	if slices.ContainsFunc(last, func(l string) bool { return strings.Contains(l, "no space left on device") }) {
		return ErrDiskFull
	}
	return ErrBuildFailed
}

func runArgs(spec Spec, seccomp, ids string) (args, env []string, err error) {
	values, env, err := valueFlags(spec.Values)
	if err != nil {
		return nil, nil, err
	}
	args = []string{"run", "--rm", "--name", container(spec.ID), "--label", label + "=true",
		// The image comes out on stdout, and Docker's log would keep a copy.
		"--log-driver", "none",
		"--network", network, "--pids-limit", "4096",
		// Apps have 1024 shares each, so they go first.
		"--cpu-shares", "256",
		"--cap-drop", "ALL", "--cap-add", "SETUID", "--cap-add", "SETGID",
		"--security-opt", "seccomp=" + seccomp,
		"--security-opt", "apparmor=" + spec.AppArmorProfile,
		"-v", ids + ":/etc/subuid:ro", "-v", ids + ":/etc/subgid:ro",
		"-v", spec.Source + ":/src:ro",
		"-v", spec.StateDir + ":/home/user/.local/share/buildkit",
		"-e", "BUILDKITD_FLAGS=--oci-worker-no-process-sandbox --oci-worker-gc --oci-worker-gc-keepstorage=" + strconv.Itoa(keepCacheMB),
		"--entrypoint", "sh",
	}
	if spec.CgroupParent != "" {
		args = append(args, "--cgroup-parent", spec.CgroupParent)
	}
	args = append(args, values...)
	args = append(args, Image, "-c", startScript, "build",
		"build", "--progress=plain", "--frontend", "dockerfile.v0",
		"--local", "context="+path.Join("/src", spec.Context),
		"--local", "dockerfile="+path.Join("/src", path.Dir(spec.Dockerfile)),
		"--opt", "filename="+path.Base(cmp.Or(spec.Dockerfile, "Dockerfile")),
		"--output", "type=docker")
	if spec.NoCache {
		args = append(args, "--no-cache")
	}
	return args, env, nil
}

// files writes the seccomp profile and the id map. The Docker CLI reads the
// first; the daemon mounts the second.
func (b *Builder) files() (seccomp, ids string, err error) {
	if err := os.MkdirAll(b.dir, 0o755); err != nil {
		return "", "", err
	}
	seccomp, ids = filepath.Join(b.dir, "seccomp.json"), filepath.Join(b.dir, "subid")
	if err := os.WriteFile(seccomp, seccompProfile, 0o644); err != nil {
		return "", "", err
	}
	return seccomp, ids, os.WriteFile(ids, []byte(subIDs), 0o644)
}

// prepare makes sure the builder's network and image are here.
func prepare(ctx context.Context) error {
	have, err := docker(ctx, "network", "inspect", "-f", `{{index .Options "com.docker.network.bridge.name"}} {{.EnableIPv6}}`, network)
	if err != nil {
		if out, err := docker(ctx, "network", "create", "--opt", "com.docker.network.bridge.name="+bridge, network); err != nil {
			return fmt.Errorf("make the build network: %w: %s", err, out)
		}
	} else if have != bridge+" false" {
		// The firewall matches the bridge by name. On another one a build
		// would have no firewall.
		return fmt.Errorf("the network %s is not the build network: %s", network, have)
	}
	if _, err := docker(ctx, "image", "inspect", "-f", "{{.Id}}", Image); err == nil {
		return nil
	}
	if out, err := docker(ctx, "pull", "-q", Image); err != nil {
		return fmt.Errorf("pull the builder: %w: %s", err, out)
	}
	return nil
}

func docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// remove removes a builder container, also when ctx has ended.
func remove(ctx context.Context, names ...string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	// -f on a container that is not there is not an error.
	if out, err := docker(ctx, append([]string{"rm", "-f", "-v"}, names...)...); err != nil {
		slog.Warn("build: remove the builder", "err", err, "output", out)
	}
}

// RemoveLeftovers removes every builder container. The brain calls it at its
// start, when no build can be running.
func (b *Builder) RemoveLeftovers(ctx context.Context) error {
	out, err := docker(ctx, "ps", "-aq", "--filter", "label="+label)
	if err != nil {
		return fmt.Errorf("list builders: %w: %s", err, out)
	}
	if ids := strings.Fields(out); len(ids) > 0 {
		remove(ctx, ids...)
	}
	return nil
}

// Config is what the box reads from a built image to run it.
type Config struct {
	User           string
	Ports          []int // the TCP ports it exposes
	HasHealthcheck bool
	// Volumes are the VOLUME paths moose can keep, cleaned and sorted. They
	// come from the image, so they are not trusted.
	Volumes []string
	WorkDir string // "" when the image sets none
}

// Inspect reads a built image's config.
func (b *Builder) Inspect(ctx context.Context, imageID string) (Config, error) {
	out, err := docker(ctx, "image", "inspect", "-f", "{{json .Config}}", imageID)
	if err != nil {
		return Config{}, fmt.Errorf("inspect the built image: %w: %s", err, out)
	}
	return parseConfig([]byte(out))
}

func parseConfig(raw []byte) (Config, error) {
	var c struct {
		User         string
		ExposedPorts map[string]struct{}
		Healthcheck  *struct{ Test []string }
		Volumes      map[string]struct{}
		WorkingDir   string
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("read the built image's config: %w", err)
	}
	cfg := Config{User: c.User}
	for p := range c.ExposedPorts {
		num, proto, _ := strings.Cut(p, "/")
		if n, err := strconv.Atoi(num); err == nil && n > 0 && n < 65536 && (proto == "tcp" || proto == "") {
			cfg.Ports = append(cfg.Ports, n)
		}
	}
	slices.Sort(cfg.Ports)
	for v := range c.Volumes {
		if p := path.Clean(v); Keepable(p) {
			cfg.Volumes = append(cfg.Volumes, p)
		}
	}
	slices.Sort(cfg.Volumes)
	cfg.Volumes = slices.Compact(cfg.Volumes)
	if path.IsAbs(c.WorkingDir) {
		cfg.WorkDir = path.Clean(c.WorkingDir)
	}
	cfg.HasHealthcheck = c.Healthcheck != nil && len(c.Healthcheck.Test) > 0 && c.Healthcheck.Test[0] != "NONE"
	return cfg, nil
}

// notKept are the places a VOLUME line cannot take over: moose's own data
// folder, and what the system fills again at each start.
var notKept = []string{"/moose/data", "/proc", "/sys", "/dev", "/run", "/tmp", "/var/run", "/var/tmp"}

// Keepable reports whether moose can keep the folder p of an app on its own.
func Keepable(p string) bool {
	return path.IsAbs(p) && p != "/" &&
		!slices.ContainsFunc(notKept, func(d string) bool { return p == d || strings.HasPrefix(p, d+"/") })
}

const (
	diffTimeout = 10 * time.Second
	maxDiff     = 4 << 20
)

// Diff is what `docker diff` says a container changed outside its volumes: one
// "A|C|D /path" per line. A very long answer is cut after its last whole line.
func (b *Builder) Diff(ctx context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, diffTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "diff", name)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	out, readErr := io.ReadAll(io.LimitReader(pipe, maxDiff+1))
	if len(out) > maxDiff {
		cancel()
		_ = cmd.Wait()
		return string(out[:bytes.LastIndexByte(out[:maxDiff], '\n')+1]), nil
	}
	if err := errors.Join(readErr, cmd.Wait()); err != nil {
		return "", fmt.Errorf("docker diff: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// Tag gives an image the brain's own name, so `docker images` says what it is
// and a prune of nameless images leaves it. Nothing is started by the name.
func (b *Builder) Tag(ctx context.Context, imageID, name string) error {
	if out, err := docker(ctx, "tag", imageID, name); err != nil {
		return fmt.Errorf("tag the built image: %w: %s", err, out)
	}
	return nil
}

// Logs returns the last lines a container wrote.
func (b *Builder) Logs(ctx context.Context, name string, lines int) (string, error) {
	return docker(ctx, "logs", "--tail", strconv.Itoa(lines), name)
}

// baseLine is BuildKit's own line for a FROM. What a step prints has a time
// after the number instead, so a step cannot fake one.
var baseLine = regexp.MustCompile(`^#\d+ \[[^\]]*\] FROM (\S+@sha256:[0-9a-f]{64})$`)

// logTail copies whole lines to a log, without the heartbeat's empty ones. It
// keeps the last lines and the base images.
type logTail struct {
	to    io.Writer
	hide  *strings.Replacer
	part  []byte
	last  []string
	bases []string
}

const maxLine = 4096

func (t *logTail) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			t.part = append(t.part, p...)
			if len(t.part) > maxLine {
				t.flush()
			}
			break
		}
		t.part = append(t.part, p[:i]...)
		t.flush()
		p = p[i+1:]
	}
	return n, nil
}

func (t *logTail) flush() {
	line := strings.TrimRight(string(t.part), "\r \t")
	t.part = t.part[:0]
	if line == "" {
		return
	}
	if t.hide != nil {
		line = t.hide.Replace(line)
	}
	if len(line) > maxLine {
		line = line[:maxLine]
	}
	if t.last = append(t.last, line); len(t.last) > 20 {
		t.last = t.last[1:]
	}
	if m := baseLine.FindStringSubmatch(line); m != nil && !slices.Contains(t.bases, m[1]) {
		t.bases = append(t.bases, m[1])
	}
	// A log that cannot be written must not stop the build.
	_, _ = io.WriteString(t.to, line+"\n")
}
