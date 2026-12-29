package lifecycle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmoose/os/internal/store"
)

// put writes a file of the project.
func (e *buildEnv) put(name, content string) {
	e.t.Helper()
	p := filepath.Join(e.b.home, "ann", "Projects/My Site", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func TestPublishWithAProjectFile(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", `moose: 1
name: Trip planner
port: 3000
dockerfile: web/Dockerfile.prod
context: web
secrets: [auth]
env:
  AUTH_SECRET: ${MOOSE_SECRET_AUTH}
  BASE_URL: ${MOOSE_APP_URL}/x
  WHERE: ${MOOSE_DATA_DIR}
  PRICE: pa$word
`)
	e.put("web/Dockerfile.prod", "ok")
	inst, d := e.first("unused")
	if d.State != store.DeployLive {
		t.Fatalf("deploy = %+v", d)
	}
	if got := e.app(inst.ID); got.Name != "Trip planner" {
		t.Errorf("name = %q", got.Name)
	}
	if s := e.b.specs[0]; s.Context != "web" || s.Dockerfile != "web/Dockerfile.prod" {
		t.Errorf("spec = %+v", s)
	}
	compose := e.file(inst.ID, "compose.yml")
	for _, want := range []string{"AUTH_SECRET: ${MOOSE_SECRET_AUTH}", "BASE_URL: ${MOOSE_APP_URL}/x", "WHERE: /moose/data", "PRICE: pa$$word"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose has no %q:\n%s", want, compose)
		}
	}
	if !strings.Contains(e.file(inst.ID, "manifest.yml"), "main_port: 3000") {
		t.Error("the port of moose.yml does not win over EXPOSE")
	}
	secrets, err := e.store.GetInstanceSecrets(inst.ID)
	if err != nil || len(secrets) != 1 || !strings.Contains(e.file(inst.ID, ".env"), "MOOSE_SECRET_AUTH="+secrets[0].Value) {
		t.Fatalf("secrets = %v, %v", secrets, err)
	}
	// The next publish keeps the value.
	if _, d := e.again(inst.ID, "unused", 0); d.State != store.DeployLive {
		t.Fatalf("second = %+v", d)
	}
	if again, _ := e.store.GetInstanceSecrets(inst.ID); len(again) != 1 || again[0].Value != secrets[0].Value {
		t.Errorf("the secret changed: %v", again)
	}
}

func TestProjectFilesAreNotTrusted(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("moose: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newBuildEnv(t)
	check := func(name, kind, want string, set func(dir string)) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
		set(dir)
		_, err := readSource(dir, "Projects/x")
		f, ok := err.(*deployFailure)
		if !ok || f.kind != kind || !strings.Contains(f.msg, want) || strings.Contains(f.msg, dir) {
			t.Errorf("%s: %v", name, err)
		}
	}
	link := func(to, name string) func(string) {
		return func(dir string) {
			_ = os.Remove(filepath.Join(dir, name))
			if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	file := func(content string) func(string) {
		return func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, "moose.yml"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	check("a moose.yml that links out", DeployFailedProject, "not a link", link(outside, "moose.yml"))
	check("a Dockerfile that links out", DeployFailedNoDockerfile, "not a link", link(outside, "Dockerfile"))
	check("a folder", DeployFailedProject, "plain file", func(dir string) { _ = os.Mkdir(filepath.Join(dir, "moose.yml"), 0o755) })
	check("too big", DeployFailedProject, "bigger than 1 MB", file(strings.Repeat("#", 1<<20+1)))
	check("a context that links out", DeployFailedProject, "not a folder", func(dir string) {
		file("moose: 1\ncontext: web\n")(dir)
		link(t.TempDir(), "web")(dir)
	})
	check("no Dockerfile", DeployFailedNoDockerfile, "There is no other", file("moose: 1\ndockerfile: other\n"))

	e.put("moose.yml", "moose: 1\nnope: 1\n")
	_, d := e.first("ok")
	if d.State != store.DeployFailed || d.FailedKind != DeployFailedProject || !strings.Contains(d.Message, "does not know `nope`") {
		t.Errorf("deploy = %+v", d)
	}
}

func TestDataPaths(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", "moose: 1\ndata: [/app/data, /moose/data/x]\n")
	inst, d := e.first("user 1000 vol=/store")
	if d.State != store.DeployLive {
		t.Fatalf("deploy = %+v", d)
	}
	app, err := e.store.GetBuiltApp(inst.ID)
	if err != nil || strings.Join(app.Volumes, " ") != "/app/data /store" {
		t.Fatalf("kept = %q, %v", app.Volumes, err)
	}
	// The empty folder is the app's user's from the start.
	dir := filepath.Join(e.m.instanceDir(inst.ID), keptDir, keptName("/app/data"))
	e.mu.Lock()
	own := e.chowned[dir]
	e.mu.Unlock()
	if want := "1001000:1000000"; own != want {
		t.Errorf("owner of the data folder = %q, want %q", own, want)
	}
	if !strings.Contains(e.file(inst.ID, "compose.override.yml"), ":/app/data") {
		t.Error("the path is not mounted")
	}
	// A publish without the line keeps the folder.
	e.put("moose.yml", "moose: 1\n")
	if _, d := e.again(inst.ID, "user 1000", 0); d.State != store.DeployLive {
		t.Fatalf("second = %+v", d)
	}
	if !strings.Contains(e.file(inst.ID, "compose.override.yml"), ":/app/data") {
		t.Error("the path is forgotten")
	}

	e.put("moose.yml", "moose: 1\ndata: /tmp/x\n")
	_, d = e.again(inst.ID, "ok", 0)
	if d.State != store.DeployFailed || d.FailedKind != DeployFailedProject || !strings.Contains(d.Message, "/tmp/x") {
		t.Errorf("third = %+v", d)
	}
}
