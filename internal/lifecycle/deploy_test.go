package lifecycle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/protocol"
	"github.com/onmoose/os/internal/store"
)

// fakeBuilds is the builder and host-agent's half of a build. Each build takes
// the content of the copied Dockerfile as its script: "fail", "user <name>",
// "ports <n>", "slow", "disk full once". "vol=<path>" words are its VOLUME lines.
type fakeBuilds struct {
	mu       sync.Mutex
	home     string
	dir      string
	n        int
	configs  map[string]builder.Config
	docker   *fakeDocker
	started  chan string // gets each build's id when set
	release  chan struct{}
	built    []string
	specs    []builder.Spec
	empties  int
	finish   []string
	copyErr  error
	startErr error
	oom      bool
	starting chan struct{} // when set, BuildStart says it began and waits for setUp
	setUp    chan struct{}
	diff     string
	diffErr  error
	appLogs  string             // what the app wrote, "app says hi" when empty
	onBuild  func(builder.Spec) // looks at the copy while it is there
	buildErr error
}

func (f *fakeBuilds) BuildCopy(_ context.Context, req protocol.BuildCopyRequest) (protocol.BuildCopyResponse, error) {
	if f.copyErr != nil {
		return protocol.BuildCopyResponse{}, f.copyErr
	}
	dir := filepath.Join(f.dir, req.BuildID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return protocol.BuildCopyResponse{}, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return protocol.BuildCopyResponse{}, err
	}
	// As host-agent does: everything, with links as links.
	from := filepath.Join(f.home, req.Username, req.Path)
	err := os.CopyFS(dir, os.DirFS(from))
	if errors.Is(err, os.ErrNotExist) {
		err = os.MkdirAll(dir, 0o755)
	}
	return protocol.BuildCopyResponse{Dir: dir}, err
}

func (f *fakeBuilds) BuildStart(_ context.Context, req protocol.BuildStartRequest) (protocol.BuildStartResponse, error) {
	if f.starting != nil {
		f.starting <- struct{}{}
		<-f.setUp
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.EmptyCache {
		f.empties++
	}
	return protocol.BuildStartResponse{StateDir: "/s", CgroupParent: "c", AppArmorProfile: "p"}, f.startErr
}

func (f *fakeBuilds) BuildFinish(_ context.Context, req protocol.BuildFinishRequest) (protocol.BuildFinishResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finish = append(f.finish, req.BuildID)
	return protocol.BuildFinishResponse{OutOfMemory: f.oom}, nil
}

func (f *fakeBuilds) Build(ctx context.Context, spec builder.Spec, log io.Writer) (builder.Result, error) {
	script, err := os.ReadFile(filepath.Join(spec.Source, spec.Dockerfile))
	if err != nil {
		return builder.Result{}, err
	}
	f.mu.Lock()
	f.n++
	id := fmt.Sprintf("sha256:%064d", f.n)
	f.built = append(f.built, spec.ID)
	f.specs = append(f.specs, spec)
	empties := f.empties
	f.mu.Unlock()
	if f.onBuild != nil {
		f.onBuild(spec)
	}
	if f.buildErr != nil {
		return builder.Result{}, f.buildErr
	}
	fmt.Fprintln(log, "building", spec.ID)
	if f.started != nil {
		f.started <- spec.ID
		select {
		case <-f.release:
		case <-ctx.Done():
			return builder.Result{}, ctx.Err()
		}
	}
	cfg := builder.Config{Ports: []int{8080}}
	user := ""
	switch words := strings.Fields(string(script)); words[0] {
	case "fail":
		return builder.Result{}, builder.ErrBuildFailed
	case "full":
		if empties == 0 {
			return builder.Result{}, builder.ErrDiskFull
		}
	case "user":
		user = words[1]
	case "noport":
		cfg.Ports = nil
	}
	cfg.User = user
	for _, w := range strings.Fields(string(script)) {
		if p, ok := strings.CutPrefix(w, "vol="); ok {
			cfg.Volumes = append(cfg.Volumes, p)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs[id] = cfg
	f.docker.mu.Lock()
	f.docker.loaded[id] = true
	f.docker.imageUsers[id] = user
	f.docker.mu.Unlock()
	return builder.Result{ImageID: id, Bases: []string{"nginx@sha256:x"}}, nil
}

func (f *fakeBuilds) Inspect(_ context.Context, id string) (builder.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.configs[id], nil
}
func (f *fakeBuilds) Tag(context.Context, string, string) error { return nil }
func (f *fakeBuilds) RemoveLeftovers(context.Context) error     { return nil }
func (f *fakeBuilds) Logs(context.Context, string, int) (string, error) {
	return cmp.Or(f.appLogs, "app says hi"), nil
}
func (f *fakeBuilds) Diff(context.Context, string) (string, error) { return f.diff, f.diffErr }

type buildEnv struct {
	*testEnv
	t       *testing.T
	b       *fakeBuilds
	owner   Owner
	mu      sync.Mutex
	silent  bool
	chowned map[string]string
	stop    context.CancelFunc
	done    chan struct{}
}

const upstreamBase = 1000000

func newBuildEnv(t *testing.T) *buildEnv {
	e := &buildEnv{testEnv: newTestEnv(t), t: t, chowned: map[string]string{}}
	base := upstreamBase
	e.host.remapBase, e.docker.usernsRemap = &base, true
	if e.docker.imageUsers == nil {
		e.docker.imageUsers = map[string]string{}
	}
	if e.docker.loaded == nil {
		e.docker.loaded = map[string]bool{}
	}
	e.docker.inspect = func(string, string) (bool, string, error) { return true, "none", nil }
	e.m.SetEnvironment(profile.Hosted, "box1")
	e.m.chown = func(p string, uid, gid int) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.chowned[p] = fmt.Sprintf("%d:%d", uid, gid)
		return nil
	}
	e.b = &fakeBuilds{home: t.TempDir(), dir: t.TempDir(), configs: map[string]builder.Config{}, docker: e.docker}
	e.owner = Owner{UserID: "u1", Username: "ann"}
	if err := e.store.CreateUser(store.User{ID: "u1", Username: "ann", DisplayName: "Ann", Role: store.RoleAdmin, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	e.m.EnableBuilds("apps.test", e.b, e.b, func(context.Context, string, string, string) (bool, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		return !e.silent, nil
	})
	e.run()
	t.Cleanup(func() { e.stop(); <-e.done })
	return e
}

func (e *buildEnv) run() {
	ctx, stop := context.WithCancel(context.Background())
	e.stop, e.done = stop, make(chan struct{})
	go func(done chan struct{}) { e.m.RunDeploys(ctx); close(done) }(e.done)
}

func (e *buildEnv) quiet(v bool) { e.mu.Lock(); e.silent = v; e.mu.Unlock() }

func (e *buildEnv) write(script string) {
	e.t.Helper()
	p := filepath.Join(e.b.home, "ann", "Projects/My Site")
	if err := os.MkdirAll(p, 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "Dockerfile"), []byte(script), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *buildEnv) wait(id string, number int) store.Deploy {
	e.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if d, err := e.store.GetDeploy(id, number); err == nil && d.Ended() {
			return d
		}
	}
	d, err := e.store.GetDeploy(id, number)
	e.t.Fatalf("deploy %d did not end: %+v, %v", number, d, err)
	return d
}

// first makes the app and waits for its first publish.
func (e *buildEnv) first(script string) (store.Instance, store.Deploy) {
	e.t.Helper()
	e.write(script)
	inst, d, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "")
	if err != nil {
		e.t.Fatal(err)
	}
	d = e.wait(inst.ID, d.Number)
	return e.app(inst.ID), d
}

func (e *buildEnv) again(id, script string, port int) (store.Instance, store.Deploy) {
	e.t.Helper()
	e.write(script)
	d, err := e.m.PublishAgain(context.Background(), id, "u1", port)
	if err != nil {
		e.t.Fatal(err)
	}
	d = e.wait(id, d.Number)
	return e.app(id), d
}

func (e *buildEnv) app(id string) store.Instance {
	e.t.Helper()
	inst, err := e.store.Get(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return inst
}

func (e *buildEnv) file(id, name string) string {
	b, _ := os.ReadFile(filepath.Join(e.m.instanceDir(id), name))
	return string(b)
}

func (e *buildEnv) left() []string {
	es, _ := os.ReadDir(e.b.dir)
	var out []string
	for _, x := range es {
		out = append(out, x.Name())
	}
	return out
}

func TestFirstPublish(t *testing.T) {
	e := newBuildEnv(t)
	inst, d := e.first("root")
	if d.State != store.DeployLive || d.ImageID == "" || len(d.Bases) != 1 {
		t.Fatalf("deploy = %+v", d)
	}
	if inst.State != "running" || inst.Version != "1" || inst.Name != "My Site" || inst.Slug != "my-site" ||
		inst.Scope != store.ScopePersonal || inst.Exposure != store.ExposureRestricted || inst.UsernsTier != store.UsernsTierCaps {
		t.Errorf("app = %+v", inst)
	}
	ov := e.file(inst.ID, "compose.override.yml")
	for _, want := range []string{"image: " + d.ImageID, "pull_policy: never", "cap_add:", "no-new-privileges:true"} {
		if !strings.Contains(ov, want) {
			t.Errorf("the override has no %q:\n%s", want, ov)
		}
	}
	if env := e.file(inst.ID, ".env"); !strings.Contains(env, "MOOSE_APP_URL=https://my-site.box1.apps.test") {
		t.Errorf(".env = %s", env)
	}
	if got := e.m.URLOf(inst); got != "https://my-site.box1.apps.test" {
		t.Errorf("url = %s", got)
	}
	if l := e.left(); len(l) != 0 {
		t.Errorf("copies left: %q", l)
	}
	if err := e.m.SetExposure(context.Background(), inst.ID, store.ExposurePublic); !errors.Is(err, ErrExposureLocked) {
		t.Errorf("make it public = %v", err)
	}
	if b, _ := os.ReadFile(e.m.BuildLog(inst.ID, 1)); !strings.Contains(string(b), "building") {
		t.Errorf("log = %q", b)
	}
}

// A first publish that fails keeps the app with its reason and nothing else, and
// the next publish starts clean.
// Two apps of one name made at the same moment are two apps, and the name an app
// is reached by fits in a DNS label.
func TestBuiltIDs(t *testing.T) {
	long := strings.Repeat("a-very-long-name-", 4)
	seen := map[string]bool{}
	for range 100 {
		id := newBuiltID(long)
		if name := "moose-" + id + "-app"; len(name) > 63 || seen[id] || strings.Contains(id, "--") || id != strings.ToLower(id) {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
}

func TestFirstPublishFails(t *testing.T) {
	e := newBuildEnv(t)
	ctx := context.Background()
	inst, d := e.first("fail")
	if d.State != store.DeployFailed || d.FailedKind != DeployFailedBuild || inst.State != "failed" || !inst.Unpublished() {
		t.Fatalf("a failed step: %+v, %+v", d, inst)
	}
	if err := e.m.Start(ctx, inst.ID); !errors.Is(err, ErrNotStartable) {
		t.Errorf("start = %v", err)
	}
	if err := os.Remove(filepath.Join(e.b.home, "ann", "Projects/My Site/Dockerfile")); err != nil {
		t.Fatal(err)
	}
	d2, err := e.m.PublishAgain(ctx, inst.ID, "u1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if d2 = e.wait(inst.ID, d2.Number); d2.FailedKind != DeployFailedNoDockerfile {
		t.Errorf("no Dockerfile: %+v", d2)
	}

	e.quiet(true)
	inst, d = e.again(inst.ID, "root", 0)
	if d.FailedKind != DeployFailedNoAnswer || !strings.Contains(d.Message, "8080") || inst.State != "failed" {
		t.Errorf("no answer: %+v, %s", d, inst.State)
	}
	if b, _ := os.ReadFile(e.m.BuildLog(inst.ID, d.Number)); !strings.Contains(string(b), "app says hi") {
		t.Errorf("the log has no lines of the app: %q", b)
	}
	if e.file(inst.ID, "compose.yml") != "" {
		t.Error("the instance dir is still there")
	}
	if imgs, _ := e.store.GetInstanceImages(inst.ID); len(imgs) != 0 {
		t.Errorf("pins left: %+v", imgs)
	}
	if !slices.ContainsFunc(e.docker.Calls(), func(c call) bool { return c.method == "RemoveImage" && c.args[0] == builtTagPrefix+inst.ID+":3" }) {
		t.Error("the built image was not removed")
	}
	// The startup pass has nothing to do for it, and does not fail over it.
	if err := e.m.Reconcile(ctx); err != nil {
		t.Errorf("reconcile = %v", err)
	}

	e.quiet(false)
	if inst, d = e.again(inst.ID, "root", 0); inst.State != "running" || inst.Version != "4" || d.State != store.DeployLive {
		t.Errorf("the good one: %+v, %+v", inst, d)
	}
}

func TestPortQuestion(t *testing.T) {
	e := newBuildEnv(t)
	inst, d := e.first("noport")
	if d.FailedKind != DeployFailedPort {
		t.Fatalf("deploy = %+v", d)
	}
	if _, err := e.m.PublishAgain(context.Background(), inst.ID, "u1", 70000); !errors.Is(err, ErrBadPort) {
		t.Errorf("a bad port = %v", err)
	}
	if inst, d = e.again(inst.ID, "noport", 3000); d.State != store.DeployLive || !strings.Contains(e.file(inst.ID, "manifest.yml"), "main_port: 3000") {
		t.Errorf("with the answer: %+v", d)
	}
	if _, d = e.again(inst.ID, "noport", 0); d.State != store.DeployLive {
		t.Errorf("the answer is not kept: %+v", d)
	}
	// An EXPOSE line that comes later puts a wrong answer right.
	if inst, d = e.again(inst.ID, "root", 0); d.State != store.DeployLive || !strings.Contains(e.file(inst.ID, "manifest.yml"), "main_port: 8080") {
		t.Errorf("with an EXPOSE line: %+v", d)
	}
	if a, err := e.store.GetBuiltApp(inst.ID); err != nil || a.Port != 0 {
		t.Errorf("the old answer is still there: %+v, %v", a, err)
	}
}

// host-agent does the whole setup of a build, also when it is cancelled
// meanwhile. The build must be finished then, or the host keeps the disk.
func TestCancelDuringSetup(t *testing.T) {
	e := newBuildEnv(t)
	e.b.starting, e.b.setUp = make(chan struct{}), make(chan struct{})
	e.write("root")
	inst, _, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "")
	if err != nil {
		t.Fatal(err)
	}
	<-e.b.starting
	if err := e.m.CancelDeploy(inst.ID, 1); err != nil {
		t.Fatal(err)
	}
	close(e.b.setUp)
	if d := e.wait(inst.ID, 1); d.State != store.DeployCancelled {
		t.Errorf("deploy = %+v", d)
	}
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	if !slices.Equal(e.b.finish, []string{inst.ID + "-1"}) || len(e.b.built) != 0 {
		t.Errorf("finished %q, built %q", e.b.finish, e.b.built)
	}
}

// A publish made while the brain starts is copied twice: by its request and by
// the recovery. The second must leave the copy a build reads alone.
func TestSecondCopyLeavesTheFirstAlone(t *testing.T) {
	e := newBuildEnv(t)
	e.b.started, e.b.release = make(chan string, 9), make(chan struct{})
	e.write("root")
	inst, d, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "")
	if err != nil {
		t.Fatal(err)
	}
	<-e.b.started
	e.m.copySource(d)
	if l := e.left(); len(l) != 1 {
		t.Errorf("copies during the build: %q", l)
	}
	close(e.b.release)
	if d := e.wait(inst.ID, 1); d.State != store.DeployLive {
		t.Errorf("deploy = %+v", d)
	}
}

// A setup that fails on the host is finished too.
func TestFailedSetupIsFinished(t *testing.T) {
	e := newBuildEnv(t)
	e.b.startErr = errors.New("no")
	inst, d := e.first("root")
	if d.FailedKind != DeployFailedMoose {
		t.Errorf("deploy = %+v", d)
	}
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	if !slices.Equal(e.b.finish, []string{inst.ID + "-1"}) {
		t.Errorf("finished %q", e.b.finish)
	}
}

func TestPublishAgain(t *testing.T) {
	e := newBuildEnv(t)
	inst, first := e.first("root")
	id := inst.ID
	data := filepath.Join(e.m.instanceDir(id), "data", "db")
	if err := os.WriteFile(data, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst, second := e.again(id, "root", 0)
	if inst.Version != "2" || inst.State != "running" || inst.LastUpdate.From != "1" {
		t.Fatalf("app = %+v", inst)
	}
	if !strings.Contains(e.file(id, "compose.override.yml"), second.ImageID) || e.file(id, "data/db") != "mine" {
		t.Error("the new image or the data is wrong")
	}
	// Each deploy has its own tag: Docker keeps an image that has two when it is
	// removed by its ID.
	tag := func(d store.Deploy) string { return fmt.Sprintf("%s%s:%d", builtTagPrefix, id, d.Number) }
	removed := func(d store.Deploy) bool {
		return slices.ContainsFunc(e.docker.Calls(), func(c call) bool { return c.method == "RemoveImage" && c.args[0] == tag(d) })
	}
	if removed(first) {
		t.Error("the one old version is gone")
	}
	inst, third := e.again(id, "root", 0)
	if !removed(first) || removed(second) {
		t.Error("want exactly one old version kept")
	}
	es, _ := os.ReadDir(e.m.snapshotsDir(id))
	for _, x := range es {
		if !strings.HasPrefix(x.Name(), "pre-update-2.") {
			t.Errorf("an older copy of the data is still there: %s", x.Name())
		}
	}
	// The rollback button works as for any app.
	if err := e.m.Rollback(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if inst = e.app(id); inst.Version != "2" || !strings.Contains(e.file(id, "compose.override.yml"), second.ImageID) {
		t.Errorf("after the rollback: %+v", inst)
	}
	e.wantReclaimed(t, tag(third))
}

// A broken new version puts the old one and its data back, and an app that did
// not run before stays as it was.
func TestPublishAgainBroken(t *testing.T) {
	e := newBuildEnv(t)
	ctx := context.Background()
	inst, first := e.first("root")
	id := inst.ID
	if err := os.WriteFile(filepath.Join(e.m.instanceDir(id), "data", "db"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(when, state string) {
		t.Helper()
		inst := e.app(id)
		if inst.State != state || inst.Version != "1" || !strings.Contains(e.file(id, "compose.override.yml"), first.ImageID) || e.file(id, "data/db") != "mine" {
			t.Errorf("%s: %+v", when, inst)
		}
		if inst.UpdateFailure.Version != "" {
			t.Errorf("%s: an update failure on the row: %+v", when, inst.UpdateFailure)
		}
	}
	e.quiet(true)
	if _, d := e.again(id, "root", 0); d.FailedKind != DeployFailedNoAnswer {
		t.Errorf("deploy = %+v", d)
	}
	check("a silent version", "running")
	if _, d := e.again(id, "fail", 0); d.FailedKind != DeployFailedBuild {
		t.Errorf("deploy = %+v", d)
	}
	check("a failed build", "running")
	if err := e.m.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, d := e.again(id, "root", 0)
	check("a silent version of a stopped app", "stopped")
	e.wantReclaimed(t, fmt.Sprintf("%s%s:%d", builtTagPrefix, id, d.Number))
	e.quiet(false)
	if inst, _ := e.again(id, "root", 0); inst.State != "running" || inst.Version != "5" {
		t.Errorf("a good version of a stopped app: %+v", inst)
	}
}

// A new USER line moves the app to another tier, with its data. When the new
// version is broken, the tier goes back.
func TestPublishAgainChangesUser(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("root")
	id := inst.ID
	db := filepath.Join(e.m.instanceDir(id), "data", "db")
	if err := os.WriteFile(db, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	owner := func() string { e.mu.Lock(); defer e.mu.Unlock(); return e.chowned[db] }
	e.quiet(true)
	if inst, _ = e.again(id, "user 1000:1000", 0); inst.UsernsTier != store.UsernsTierCaps {
		t.Errorf("tier after a broken version = %s", inst.UsernsTier)
	}
	e.quiet(false)
	if inst, _ = e.again(id, "user 1000:1000", 0); inst.UsernsTier != store.UsernsTierImage || owner() != "1001000:1001000" {
		t.Errorf("tier = %s, owner = %s", inst.UsernsTier, owner())
	}
	if ov := e.file(id, "compose.override.yml"); strings.Contains(ov, "cap_add") || strings.Contains(ov, "user:") {
		t.Errorf("override = %s", ov)
	}
	if inst, _ = e.again(id, "user 2000:2000", 0); owner() != "1002000:1002000" {
		t.Errorf("another user in the same tier: owner = %s", owner())
	}
	if inst, _ = e.again(id, "root", 0); inst.UsernsTier != store.UsernsTierCaps || owner() != "1000000:1000000" {
		t.Errorf("back to root: tier = %s, owner = %s", inst.UsernsTier, owner())
	}
}

// During a build, only the newest waiting publish of an app is built, and a
// build that runs can be cancelled.
func TestQueueAndCancel(t *testing.T) {
	e := newBuildEnv(t)
	ctx := context.Background()
	e.b.started, e.b.release = make(chan string, 9), make(chan struct{})
	e.write("root")
	inst, _, err := e.m.AppFromFolder(ctx, e.owner, "Projects/My Site", "")
	if err != nil {
		t.Fatal(err)
	}
	id := inst.ID
	<-e.b.started
	for range 2 {
		d, err := e.m.PublishAgain(ctx, id, "u1", 0)
		if err != nil {
			t.Fatal(err)
		}
		for d.State == store.DeployCopying {
			time.Sleep(time.Millisecond)
			d, _ = e.store.GetDeploy(id, d.Number)
		}
	}
	if d, _ := e.store.GetDeploy(id, 2); d.State != store.DeployReplaced {
		t.Errorf("deploy 2 = %s", d.State)
	}
	if err := e.m.CancelDeploy(id, 1); err != nil {
		t.Fatal(err)
	}
	if d := e.wait(id, 1); d.State != store.DeployCancelled {
		t.Errorf("deploy 1 = %+v", d)
	}
	if s := e.app(id).State; s != "building" {
		t.Errorf("state with one more on its way = %s", s)
	}
	if got := <-e.b.started; got != id+"-3" {
		t.Errorf("built %s", got)
	}
	close(e.b.release)
	if d := e.wait(id, 3); d.State != store.DeployLive {
		t.Errorf("deploy 3 = %+v", d)
	}
	if err := e.m.CancelDeploy(id, 3); !errors.Is(err, ErrDeployOver) {
		t.Errorf("cancel a finished one = %v", err)
	}
	if l := e.left(); len(l) != 0 {
		t.Errorf("copies left: %q", l)
	}
}

// A brain that stops in the middle of a build builds it again from its copy.
func TestRestartDuringBuild(t *testing.T) {
	e := newBuildEnv(t)
	e.b.started, e.b.release = make(chan string, 9), make(chan struct{})
	e.write("root")
	inst, _, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "")
	if err != nil {
		t.Fatal(err)
	}
	restart := func() { <-e.b.started; e.stop(); <-e.done; e.run() }
	restart()
	<-e.b.started
	e.b.release <- struct{}{}
	if d := e.wait(inst.ID, 1); d.State != store.DeployLive || d.Restarts != 1 {
		t.Errorf("after one restart: %+v", d)
	}
	if _, err := e.m.PublishAgain(context.Background(), inst.ID, "u1", 0); err != nil {
		t.Fatal(err)
	}
	restart()
	restart()
	if d := e.wait(inst.ID, 2); d.FailedKind != DeployFailedInterrupted {
		t.Errorf("after two restarts: %+v", d)
	}
	if a := e.app(inst.ID); a.State != "running" || a.Version != "1" {
		t.Errorf("app = %+v", a)
	}
}

func TestUninstallDuringBuild(t *testing.T) {
	e := newBuildEnv(t)
	e.b.started, e.b.release = make(chan string, 9), make(chan struct{})
	e.write("root")
	inst, _, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "")
	if err != nil {
		t.Fatal(err)
	}
	<-e.b.started
	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatal(err)
	}
	e.stop()
	<-e.done
	if _, err := e.store.Get(inst.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("app = %v", err)
	}
	if l := e.left(); len(l) != 0 {
		t.Errorf("copies left: %q", l)
	}
	if _, err := os.Stat(e.m.instanceDir(inst.ID)); !os.IsNotExist(err) {
		t.Errorf("the instance dir came back: %v", err)
	}
}

func TestBuildFailures(t *testing.T) {
	e := newBuildEnv(t)
	inst, d := e.first("full")
	if d.State != store.DeployLive || e.b.empties != 1 {
		t.Errorf("a full build disk: %+v, emptied %d times", d, e.b.empties)
	}
	e.b.oom = true
	if _, d = e.again(inst.ID, "fail", 0); d.FailedKind != DeployFailedMemory {
		t.Errorf("out of memory: %+v", d)
	}
	e.b.oom = false
	if _, d = e.again(inst.ID, "user nobody-here", 0); d.FailedKind != DeployFailedBuild || !strings.Contains(d.Message, "nobody-here") {
		t.Errorf("an unknown USER: %+v", d)
	}
	// The image of the running version is gone: say so, and pull nothing.
	if err := e.m.Stop(context.Background(), inst.ID); err != nil {
		t.Fatal(err)
	}
	e.docker.mu.Lock()
	clear(e.docker.loaded)
	e.docker.mu.Unlock()
	if err := e.m.Start(context.Background(), inst.ID); !errors.Is(err, ErrBuiltImageMissing) {
		t.Errorf("start with no image = %v", err)
	}
	if e.docker.called("Pull") {
		t.Error("it tried to pull a built image")
	}
}

func TestBuildsOff(t *testing.T) {
	e := newTestEnv(t)
	e.m.SetEnvironment(profile.Hosted, "box1")
	e.m.EnableBuilds(profile.AppDomain, nil, nil, nil)
	if e.m.BuildsOn() {
		t.Error("app hosting is on with no app domain")
	}
	if _, _, err := e.m.AppFromFolder(context.Background(), Owner{}, "Projects/x", ""); !errors.Is(err, ErrBuildsOff) {
		t.Errorf("make an app = %v", err)
	}
	e.m.EnableBuilds("apps.test", &fakeBuilds{}, &fakeBuilds{}, nil)
	e.m.SetEnvironment(profile.Appliance, "")
	if e.m.BuildsOn() {
		t.Error("app hosting is on on the appliance")
	}
}

// A build after a restart goes on in the same log, so a page that follows it
// does not lose its place.
func TestBuildLogGoesOnAfterARestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "1.log")
	for i, line := range []string{"first try\n", "second try\n"} {
		l, err := newBuildLog(p, i > 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(l, line); err != nil {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(p); !strings.HasPrefix(string(b), "first try\n") || !strings.HasSuffix(string(b), "second try\n") {
		t.Errorf("log = %q", b)
	}
}

// A build that takes the last free space of the drive is stopped: a full drive
// stops every app.
func TestBuildStopsBeforeTheDriveIsFull(t *testing.T) {
	old := diskPoll
	diskPoll = time.Millisecond
	t.Cleanup(func() { diskPoll = old })
	e := newBuildEnv(t)
	e.m.diskSpace = func(string) (uint64, uint64, error) { return diskFloor - 1, 1 << 40, nil }
	e.b.started, e.b.release = make(chan string, 1), make(chan struct{})
	inst, d := e.first("root")
	if d.FailedKind != DeployFailedNoSpace || inst.State != "failed" {
		t.Errorf("deploy = %+v, app %s", d, inst.State)
	}
	if !slices.Equal(e.b.finish, []string{inst.ID + "-1"}) {
		t.Errorf("finished %q", e.b.finish)
	}
}

func TestBuildLogKeepsTheEnd(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x", "1.log")
	l, err := newBuildLog(p, false)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 1023) + "\n"
	for range 3000 {
		if _, err := io.WriteString(l, line); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(l, "why it failed\n"); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if len(b) > maxBuildLog+300<<10 || !strings.HasSuffix(string(b), "why it failed\n") {
		t.Errorf("%d bytes, ends with %q", len(b), b[len(b)-20:])
	}
}
