package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/onmoose/os/internal/store"
)

type keptOverride struct {
	Services map[string]struct{ Volumes []string }
	Volumes  map[string]struct {
		Name, Driver string
		DriverOpts   map[string]string `yaml:"driver_opts"`
		Labels       map[string]string
	}
}

func (e *buildEnv) override(id string) (ov keptOverride) {
	e.t.Helper()
	if err := yaml.Unmarshal([]byte(e.file(id, "compose.override.yml")), &ov); err != nil {
		e.t.Fatal(err)
	}
	return ov
}

func (e *buildEnv) kept(id string) []string {
	e.t.Helper()
	a, err := e.store.GetBuiltApp(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return a.Volumes
}

// keptFile is a file an app wrote in the folder of a VOLUME path.
func (e *buildEnv) keptFile(id, path string) string {
	return filepath.Join(e.m.instanceDir(id), keptDir, keptName(path), "own")
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(p string) string { b, _ := os.ReadFile(p); return string(b) }

func rollback(t *testing.T, e *buildEnv, id string) {
	t.Helper()
	if err := e.m.Rollback(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
}

func TestKeptVolumes(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("root vol=/srv/d")
	id := inst.ID

	key := "kept-" + keptName("/srv/d")
	dir := filepath.Join(e.m.instanceDir(id), keptDir, keptName("/srv/d"))
	ov := e.override(id)
	v := ov.Volumes[key]
	if !slices.Equal(ov.Services["app"].Volumes, []string{key + ":/srv/d"}) || v.Name != "moose-"+id+"-"+key || v.Driver != "local" ||
		v.DriverOpts["type"] != "none" || v.DriverOpts["o"] != "bind" || v.DriverOpts["device"] != dir || v.Labels["moose.instance_id"] != id {
		t.Errorf("override = %+v", ov)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Errorf("the folder: %v", err)
	}
	e.mu.Lock()
	if owner := e.chowned[dir]; owner != "1000000:1000000" {
		t.Errorf("an empty folder was given to %q, not to the app's user", owner)
	}
	e.mu.Unlock()
	man, err := e.m.loadInstanceManifest(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.restampConfigEnv(id, man); err != nil {
		t.Fatal(err)
	}
	if got := e.override(id); len(got.Volumes) != 1 || len(got.Services["app"].Volumes) != 1 {
		t.Errorf("after a restamp = %+v", got)
	}

	// A version without the VOLUME line keeps the folder, and going back puts
	// what was in it back: the snapshot has it.
	own := e.keptFile(id, "/srv/d")
	write(t, own, "v1")
	e.again(id, "root", 0)
	if ov := e.override(id); ov.Volumes[key].Name == "" || !slices.Equal(e.kept(id), []string{"/srv/d"}) {
		t.Errorf("without the line: %+v, %q", ov, e.kept(id))
	}
	snap, err := readSnapshot(e.m.snapshotsDir(id), snapshotBase("1"))
	if err != nil || !slices.Contains(snap.Data, keptDir) {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	write(t, own, "changed")
	rollback(t, e, id)
	if read(own) != "v1" {
		t.Errorf("after going back = %q", read(own))
	}

	// A path of a version that does not get good is not remembered.
	e.quiet(true)
	e.again(id, "root vol=/new", 0)
	e.quiet(false)
	if !slices.Equal(e.kept(id), []string{"/srv/d"}) || len(e.override(id).Volumes) != 1 || read(own) != "v1" {
		t.Errorf("after a failed publish: %q, %+v", e.kept(id), e.override(id))
	}
	e.again(id, "root vol=/new", 0)
	if !slices.Equal(e.kept(id), []string{"/new", "/srv/d"}) {
		t.Errorf("kept = %q", e.kept(id))
	}
	// Going back forgets the path that version added, and its files.
	write(t, e.keptFile(id, "/new"), "v")
	rollback(t, e, id)
	if !slices.Equal(e.kept(id), []string{"/srv/d"}) || len(e.override(id).Volumes) != 1 || read(e.keptFile(id, "/new")) != "" {
		t.Errorf("after going back: %q, %+v", e.kept(id), e.override(id))
	}

	if err := e.m.Uninstall(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(e.docker.Calls(), func(c call) bool { return c.method == "RemoveVolumes" && c.args[0] == id }) {
		t.Error("the volumes were not removed")
	}
	if _, err := os.Stat(e.m.instanceDir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the app's folder is still there: %v", err)
	}
}

// Going back to a version from before the first VOLUME line removes what was
// written since, though the snapshot had no kept folder at all.
func TestKeptVolumeAddedLater(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("root")
	id := inst.ID
	e.again(id, "root vol=/srv/d", 0)
	own := e.keptFile(id, "/srv/d")
	write(t, own, "v2")
	rollback(t, e, id)
	if read(own) != "" || len(e.kept(id)) != 0 || len(e.override(id).Volumes) != 0 {
		t.Errorf("after going back: %q, %q", read(own), e.kept(id))
	}
}

func TestKeptVolumesChangeOwner(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("root vol=/srv/d")
	id := inst.ID
	own := e.keptFile(id, "/srv/d")
	write(t, own, "mine")
	e.again(id, "user 1000:1000", 0)
	e.mu.Lock()
	defer e.mu.Unlock()
	if got := e.chowned[own]; got != "1001000:1001000" {
		t.Errorf("owner = %q", got)
	}
}

func TestKeptPathsRefused(t *testing.T) {
	var many strings.Builder
	for _, c := range "abcdefghijk" {
		many.WriteString(" vol=/" + string(c))
	}
	for _, script := range []string{"root vol=/a:/etc", "root vol=/a$HOME", "root vol=/a\x01b", "root" + many.String()} {
		e := newBuildEnv(t)
		inst, d := e.first(script)
		if d.State != store.DeployFailed || !strings.Contains(d.Message, "VOLUME") || inst.State != "failed" {
			t.Errorf("%q: %+v", script, d)
		}
	}
}

func TestKeptName(t *testing.T) {
	seen := map[string]string{}
	long := "/" + strings.Repeat("a", 300)
	for _, p := range []string{"/a/b-c", "/a-b/c", "/A-b/c", "/..", "/ü", long, long + "b"} {
		n := keptName(p)
		if old, ok := seen[n]; ok {
			t.Errorf("%q and %q share %q", p, old, n)
		}
		seen[n] = p
		if n != keptName(p) || len(n) > 73 || strings.Trim(n, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			t.Errorf("%q = %q", p, n)
		}
	}
}

// The lists are `docker diff` of small apps, cut down.
func TestAtRisk(t *testing.T) {
	for name, c := range map[string]struct {
		diff, workDir string
		kept, want    []string
	}{
		"a Flask app": {workDir: "/app", diff: `C /app
A /app/app.log
A /app/__pycache__
A /app/__pycache__/app.cpython-313.pyc
A /app/app.db
A /app/uploads
A /app/uploads/photo.jpg
C /tmp
A /tmp/tmp3grcf3w4
C /usr
C /usr/local
C /usr/local/lib
A /usr/local/lib/x.py
A /moose
A /moose/data
A /moose/data/db
`, want: []string{"/app"}},
		"caches only": {workDir: "/app", diff: `C /app
A /app/.next
A /app/.next/cache
A /app/.next/cache/images
A /app/.next/cache/images/a.webp
C /root
A /root/.cache
A /root/.cache/x
`, want: nil},
		"a folder of its own": {diff: `C /srv
A /srv/memos
A /srv/memos/memos_prod.db
A /srv/memos/memos_prod.db-shm
A /srv/memos/memos_prod.db-wal
C /run
A /run/x.sock
C /etc
C /etc/ssl/certs/ca-certificates.crt
`, want: []string{"/srv/memos"}},
		"a work dir under /usr": {workDir: "/usr/src/app", diff: `C /usr
C /usr/src
C /usr/src/app
A /usr/src/app/db.json
A /usr/lib/x
`, want: []string{"/usr/src/app"}},
		"a work dir of /":                  {workDir: "/", diff: "A /etc/x\nA /data.db\n", want: []string{"/data.db"}},
		"the work dir alone":               {workDir: "/app", diff: "C /app\nD /app/gone\n", want: nil},
		"a changed file and a deleted one": {workDir: "/app", diff: "C /app\nC /app/seed.db\nD /opt/old.json\n", want: []string{"/app"}},
		"kept paths":                       {kept: []string{"/srv/d"}, diff: "A /srv\nA /srv/d\nA /srv/d/x\nA /srv/data\nA /srv/data/y\n", want: []string{"/srv/data"}},
		"the most first, at most 5": {diff: "A /a/1\nA /b/1\nA /b/2\nA /c/1\nA /d/1\nA /e/1\nA /f/1\nA /f/2\nA /f/3\n",
			want: []string{"/f", "/b", "/a", "/c", "/d"}},
		"whole parts only": {diff: "A /srv/cachet/a\nA /srv/tmpl/b.logs\n", want: []string{"/srv/cachet", "/srv/tmpl"}},
		"nothing":          {diff: "", want: nil},
	} {
		if got := atRisk(c.diff, c.kept, c.workDir); !slices.Equal(got, c.want) {
			t.Errorf("%s = %q, want %q", name, got, c.want)
		}
	}
}

func TestAppAtRisk(t *testing.T) {
	e := newBuildEnv(t)
	ctx := context.Background()
	inst, _ := e.first("root vol=/srv/d")
	e.b.diff = "A /srv\nA /srv/d\nA /opt\nA /opt/app.db\n"
	if got, err := e.m.AtRisk(ctx, inst.ID); err != nil || !slices.Equal(got, []string{"/opt"}) {
		t.Errorf("at risk = %q, %v", got, err)
	}
	e.b.diffErr = errors.New("no such container")
	if got, err := e.m.AtRisk(ctx, inst.ID); err == nil || got != nil {
		t.Errorf("a diff that fails = %q, %v", got, err)
	}
}

// A later version may not mount a new folder over data the app has.
func TestKeptPathInsideAKeptOne(t *testing.T) {
	if got, err := keptPaths([]string{"/store"}, []string{"/store", "/store/uploads"}, false); err == nil {
		t.Errorf("a new folder over the data = %q", got)
	}
	for _, ok := range [][2][]string{
		{nil, {"/store", "/store/uploads"}},
		{{"/store", "/store/uploads"}, {"/store/uploads"}},
		{{"/store/uploads"}, {"/store"}},
		{{"/store"}, {"/store2"}},
	} {
		if _, err := keptPaths(ok[0], ok[1], false); err != nil {
			t.Errorf("%q then %q: %v", ok[0], ok[1], err)
		}
	}
}
