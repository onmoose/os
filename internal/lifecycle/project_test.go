package lifecycle

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/catalog"
	"github.com/onmoose/os/internal/recipe"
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

const withPostgres = "moose: 1\nservices: {db: postgres}\nenv: {POSTGRES_URL: '${MOOSE_SERVICE_DB_DSN}'}\n"

func (e *buildEnv) grants(id string) []store.ServiceGrant {
	e.t.Helper()
	g, err := e.store.GetServiceGrants(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return g
}

// dropped counts the database drops so far.
func (e *buildEnv) dropped() int {
	n := 0
	for _, c := range e.docker.Calls() {
		if c.method == "RunOneOff" && strings.Contains(c.String(), "DROP DATABASE IF EXISTS") {
			n++
		}
	}
	return n
}

func TestBuiltAppDatabase(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", withPostgres)
	inst, d := e.first("ok")
	if d.State != store.DeployLive {
		t.Fatalf("deploy = %+v", d)
	}
	id := inst.ID
	first := e.grants(id)
	if len(first) != 1 || first[0].LogicalName != "db" || first[0].Version != "18" {
		t.Fatalf("grants = %+v", first)
	}
	compose := e.file(id, "compose.yml")
	for _, want := range []string{"DATABASE_URL: ${MOOSE_SERVICE_DB_DSN}", "POSTGRES_URL: ${MOOSE_SERVICE_DB_DSN}"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose has no %q:\n%s", want, compose)
		}
	}
	const net = "moose-svc-postgres-18"
	connected := func(want bool) {
		t.Helper()
		if got := strings.Contains(e.file(id, "compose.override.yml"), net); got != want {
			t.Errorf("on the database's network = %v, want %v", got, want)
		}
	}
	connected(true)

	publish := func(yml string, state string) store.Deploy {
		t.Helper()
		e.put("moose.yml", yml)
		_, d := e.again(id, "ok", 0)
		if d.State != state {
			t.Fatalf("publish %q = %+v", yml, d)
		}
		return d
	}
	// Without the line the app is off the database, and the database stays.
	publish("moose: 1\n", store.DeployLive)
	connected(false)
	if g := e.grants(id); len(g) != 1 || g[0] != first[0] || e.dropped() != 0 {
		t.Fatalf("grants = %+v, drops = %d", g, e.dropped())
	}
	// Another name or another engine would leave the data behind.
	for yml, want := range map[string]string{
		"moose: 1\nservices: {main: postgres}\n": `named "db"`,
		"moose: 1\nservices: {db: mysql}\n":      "cannot become mysql",
	} {
		if d := publish(yml, store.DeployFailed); d.FailedKind != DeployFailedProject || !strings.Contains(d.Message, want) {
			t.Errorf("%q = %+v", yml, d)
		}
	}
	publish(withPostgres, store.DeployLive)
	connected(true)
	if g := e.grants(id); len(g) != 1 || g[0] != first[0] {
		t.Errorf("after it came back: %+v", g)
	}
}

func TestBuiltAppAddsADatabase(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("ok")
	id := inst.ID
	// A version that does not answer takes what it added with it.
	e.put("moose.yml", withPostgres)
	e.quiet(true)
	if _, d := e.again(id, "ok", 0); d.State != store.DeployFailed {
		t.Fatalf("broken = %+v", d)
	}
	if g := e.grants(id); len(g) != 0 || e.dropped() != 1 {
		t.Fatalf("after a failed publish: %+v, drops = %d", g, e.dropped())
	}
	e.quiet(false)
	if _, d := e.again(id, "ok", 0); d.State != store.DeployLive || len(e.grants(id)) != 1 {
		t.Fatalf("add = %+v, %+v", d, e.grants(id))
	}
	// Going back past it removes the database, as it does all newer data.
	if err := e.m.Rollback(context.Background(), id, nil); err != nil {
		t.Fatalf("go back: %v", err)
	}
	if g := e.grants(id); len(g) != 0 || e.dropped() != 2 {
		t.Errorf("after going back: %+v, drops = %d", g, e.dropped())
	}
}

func TestFirstPublishDropsItsDatabase(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", withPostgres)
	e.quiet(true)
	inst, d := e.first("ok")
	if d.State != store.DeployFailed || d.FailedKind != DeployFailedNoAnswer {
		t.Fatalf("deploy = %+v", d)
	}
	if g := e.grants(inst.ID); len(g) != 0 || e.dropped() != 1 {
		t.Errorf("grants = %+v, drops = %d", g, e.dropped())
	}
}

func (e *buildEnv) set(id string, set []store.InstanceConfig, remove ...string) {
	e.t.Helper()
	if err := e.store.ChangeBuiltSettings(id, set, remove); err != nil {
		e.t.Fatal(err)
	}
}

func TestBuiltSettingsReachTheAppWithAPublish(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", "moose: 1\nenv: {GREETING: hello, KEEP: from-env}\nconfig: [{app_env: REGION, default: eu}]\n")
	inst, _ := e.first("ok")
	id := inst.ID
	has := func(want, not []string) {
		t.Helper()
		override := e.file(id, "compose.override.yml")
		for _, w := range want {
			if !strings.Contains(override, w) {
				t.Errorf("override has no %q:\n%s", w, override)
			}
		}
		for _, n := range not {
			if strings.Contains(override, n) {
				t.Errorf("override has %q:\n%s", n, override)
			}
		}
	}
	has([]string{"REGION: eu"}, []string{"GREETING"})

	e.set(id, []store.InstanceConfig{{AppEnv: "GREETING", Value: "hi"}, {AppEnv: "API_KEY", Value: "k-one", Secret: true}})
	// Not at once.
	has(nil, []string{"k-one"})
	if _, d := e.again(id, "ok", 0); d.State != store.DeployLive {
		t.Fatalf("second = %+v", d)
	}
	has([]string{"GREETING: hi", "API_KEY: k-one", "REGION: eu"}, nil)

	// A version that does not answer leaves the values of the one that runs.
	e.set(id, []store.InstanceConfig{{AppEnv: "API_KEY", Value: "k-two", Secret: true}}, "GREETING")
	e.quiet(true)
	if _, d := e.again(id, "ok", 0); d.State != store.DeployFailed {
		t.Fatal("the broken publish went live")
	}
	e.quiet(false)
	has([]string{"GREETING: hi", "API_KEY: k-one"}, []string{"k-two"})
	check := func(want map[string]string) {
		t.Helper()
		cfg, err := e.store.GetInstanceConfig(id)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, c := range cfg {
			got[c.AppEnv] = c.Value
		}
		if !maps.Equal(got, want) {
			t.Errorf("values = %v, want %v", got, want)
		}
	}
	check(map[string]string{"GREETING": "hi", "API_KEY": "k-one", "REGION": "eu"})

	// And going back by hand brings the earlier values with it.
	if _, d := e.again(id, "ok", 0); d.State != store.DeployLive {
		t.Fatal("publish")
	}
	has([]string{"API_KEY: k-two"}, []string{"GREETING: hi"})
	if err := e.m.Rollback(context.Background(), id, nil); err != nil {
		t.Fatalf("go back: %v", err)
	}
	check(map[string]string{"GREETING": "hi", "API_KEY": "k-one", "REGION": "eu"})
	has([]string{"GREETING: hi", "API_KEY: k-one"}, []string{"k-two"})
}

func TestGoingBackKeepsTheEarlierValuesAfterManyFailures(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("ok")
	id := inst.ID
	e.set(id, []store.InstanceConfig{{AppEnv: "A", Value: "one"}})
	e.again(id, "ok", 0) // 2
	e.set(id, []store.InstanceConfig{{AppEnv: "A", Value: "two"}})
	e.again(id, "ok", 0) // 3
	for range keepDeploys + 1 {
		e.again(id, "fail", 0)
	}
	if v, err := e.store.GetDeploySettings(id, 2); err != nil || len(v) != 1 || v[0].Value != "one" {
		t.Fatalf("the earlier version's values: %v, %v", v, err)
	}
}

func TestBuildValues(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", `moose: 1
services: {db: postgres, cache: redis}
secrets: [auth]
env:
  GREETING: hello $5
  AUTH_SECRET: ${MOOSE_SECRET_AUTH}
  PG: ${MOOSE_SERVICE_DB_DSN}
  BASE: ${MOOSE_APP_URL}/x
config: [{app_env: API_KEY, secret: true}, {app_env: PUBLIC_KEY, secret: true, required: false}]
`)
	inst, _ := e.first("unused\n")
	id := inst.ID
	e.put("Dockerfile", "ok\n  arg PUBLIC_KEY OTHER=1\n")
	e.set(id, []store.InstanceConfig{{AppEnv: "API_KEY", Value: "sk-user-key"}, {AppEnv: "PUBLIC_KEY", Value: "pk-user-key"}, {AppEnv: "GREETING", Value: "mine"}})
	build := func() builder.Spec {
		t.Helper()
		if _, d := e.publish(id); d.State != store.DeployLive {
			t.Fatalf("deploy = %+v", d)
		}
		return e.b.specs[len(e.b.specs)-1]
	}
	spec := build()
	got := map[string]builder.Value{}
	for _, v := range spec.Values {
		got[v.Name] = v
	}
	url := e.m.URLOf(e.app(id))
	for name, want := range map[string]builder.Value{
		"GREETING":      {Value: "mine", Arg: true},
		"BASE":          {Value: url + "/x", Arg: true},
		"MOOSE_APP_URL": {Value: url, Arg: true},
		"AUTH_SECRET":   {Value: standInSecret, Arg: true},
		"PG":            {Value: "postgres://moose:moose@db.invalid:5432/moose", Arg: true},
		"DATABASE_URL":  {Value: "postgres://moose:moose@db.invalid:5432/moose", Arg: true},
		"REDIS_URL":     {Value: "redis://moose:moose@redis.invalid:6379/1", Arg: true},
		"API_KEY":       {Value: "sk-user-key", Secret: true},
		"PUBLIC_KEY":    {Value: "pk-user-key", Secret: true, Arg: true},
	} {
		want.Name = name
		if got[name] != want {
			t.Errorf("%s = %+v, want %+v", name, got[name], want)
		}
	}
	// Nothing moose made gets in.
	secrets, _ := e.store.GetInstanceSecrets(id)
	for _, v := range spec.Values {
		for _, g := range e.grants(id) {
			if strings.Contains(v.Value, g.Password) {
				t.Errorf("%s holds a database password", v.Name)
			}
		}
		if strings.Contains(v.Value, secrets[0].Value) {
			t.Errorf("%s holds a generated secret", v.Name)
		}
	}
	if !slices.Contains(spec.Hide, "sk-user-key") || !slices.Contains(spec.Hide, "pk-user-key") {
		t.Errorf("hide = %q", spec.Hide)
	}

	// A step that mounts a secret must not come from the cache, which other
	// apps of the user fill too. Every other build keeps the cache.
	if spec.NoCache {
		t.Error("no-cache without a secret mount")
	}
	e.put("Dockerfile", "ok\nRUN --mount=type=SECRET,id=API_KEY make")
	if !build().NoCache || !build().NoCache {
		t.Error("a secret mount was built from the cache")
	}
}

func TestBuildLogHidesSecretsOfTheApp(t *testing.T) {
	e := newBuildEnv(t)
	inst, _ := e.first("ok")
	id := inst.ID
	e.set(id, []store.InstanceConfig{{AppEnv: "API_KEY", Value: "sk-user-key", Secret: true}})
	e.put("moose.yml", "moose: 1\nsecrets: [auth]\nservices: {db: postgres}\n")
	e.again(id, "ok", 0)
	secrets, _ := e.store.GetInstanceSecrets(id)
	words := []string{"sk-user-key", secrets[0].Value, e.grants(id)[0].Password}
	e.b.appLogs = "crash: " + strings.Join(words, " ")
	e.quiet(true)
	_, d := e.again(id, "ok", 0)
	log, err := os.ReadFile(e.m.BuildLog(id, d.Number))
	if err != nil || !strings.Contains(string(log), "crash: *** *** ***") {
		t.Errorf("log = %s, %v", log, err)
	}
	for _, w := range words {
		if strings.Contains(string(log), w) || strings.Contains(d.Message, w) {
			t.Errorf("%q is in the log or the message", w)
		}
	}
}

// publish publishes the folder as it is now.
func (e *buildEnv) publish(id string) (store.Instance, store.Deploy) {
	e.t.Helper()
	d, err := e.m.PublishAgain(context.Background(), id, e.owner.UserID, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	d = e.wait(id, d.Number)
	return e.app(id), d
}

func TestNeedsInput(t *testing.T) {
	e := newBuildEnv(t)
	e.put("moose.yml", `moose: 1
services: {db: postgres}
env: {REGION: eu}
config:
  - {app_env: API_KEY, title: Maps key, description: From the maps site, secret: true}
  - {app_env: REGION}
  - {app_env: DATABASE_URL}
  - {app_env: MODE, default: fast}
  - {app_env: EXTRA, required: false}
`)
	inst, d := e.first("ok")
	id := inst.ID
	want := []store.MissingSetting{{Name: "API_KEY", Title: "Maps key", Description: "From the maps site", Secret: true}}
	if d.State != store.DeployNeedsInput || !slices.Equal(d.Missing, want) || d.FailedKind != "" {
		t.Fatalf("deploy = %+v", d)
	}
	// Before the build, and with nothing made.
	if len(e.b.built) != 0 || len(e.grants(id)) != 0 || inst.State != "failed" {
		t.Errorf("builds = %v, state = %s", e.b.built, inst.State)
	}
	e.set(id, []store.InstanceConfig{{AppEnv: "API_KEY", Value: "k-123456", Secret: true}})
	if _, d := e.publish(id); d.State != store.DeployLive || len(d.Missing) != 0 {
		t.Fatalf("with the value = %+v", d)
	}
	// Removed again: the version that runs stays.
	e.set(id, nil, "API_KEY")
	if inst, d := e.publish(id); d.State != store.DeployNeedsInput || inst.State != "running" || inst.Version != "2" {
		t.Errorf("removed = %+v, %+v", d, inst)
	}
}

func TestAddresses(t *testing.T) {
	e := newBuildEnv(t)
	// A store app, with a name of its own that its id does not say.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "claude-code"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"manifest.yml": "id: claude-code\nmanifest_version: 1\nname: Claude Code\nversion: \"1\"\ncompose_file: compose.yml\nmain_service: a\nmain_port: 80\npreferred_slugs: [claude]\n",
		"compose.yml":  "services: {a: {image: x}}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "claude-code", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.m.catalog = catalog.New(dir)
	e.first("ok") // takes my-site

	long := strings.Repeat("a", 39) + "-b"
	for name, want := range map[string]Address{
		"Trip Planner!": {Slug: "trip-planner", Free: true},
		"a--b":          {Slug: "a-b", Free: true},
		"My Site":       {Slug: "my-site", Reason: addressTaken, Suggestion: "my-site-2"},
		"claude":        {Slug: "claude", Reason: addressInStore, Suggestion: "claude-2"},
		"claude-code":   {Slug: "claude-code", Reason: addressInStore, Suggestion: "claude-code-2"},
		"admin":         {Slug: "admin", Reason: addressReserved, Suggestion: "admin-2"},
		"!!!":           {Slug: "", Reason: addressBad, Suggestion: "app-2"},
		long:            {Slug: strings.Repeat("a", 39), Free: true},
	} {
		got, err := e.m.CheckAddress(name)
		want.Domain = ".box1.apps.test"
		if err != nil || got != want {
			t.Errorf("%q = %+v, %v, want %+v", name, got, err, want)
		}
	}
	apps := func() int {
		all, err := e.store.List()
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	before := apps()
	for slug, want := range map[string]string{
		"my-site": addressTaken, "claude": addressInStore, "host": addressReserved,
		"Upper": addressBad, "a--b": addressBad, "-a": addressBad, "a-": addressBad, "a_b": addressBad,
		strings.Repeat("a", 41): addressBad,
	} {
		_, _, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", slug)
		var refused *AddressError
		if !errors.As(err, &refused) || refused.Reason != want {
			t.Errorf("%q = %v, want %q", slug, err, want)
		}
	}
	if apps() != before {
		t.Error("a refused address made an app")
	}
	made, d, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "picked")
	if err != nil || made.Slug != "picked" || made.Name != "My Site" {
		t.Fatalf("picked = %+v, %v", made, err)
	}
	e.wait(made.ID, d.Number)
	// The address moose makes itself does not take a store app's either.
	e.b.copyErr = errors.New("no copy")
	if inst, _, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/claude", ""); err != nil || inst.Slug != "claude-2" {
		t.Errorf("made by moose = %q, %v", inst.Slug, err)
	}
	e.b.copyErr = nil
	// Without a catalog only that rule is skipped.
	e.m.catalog = catalog.New(filepath.Join(dir, "nothing-here"))
	if a, err := e.m.CheckAddress("claude"); err != nil || !a.Free {
		t.Errorf("no catalog = %+v, %v", a, err)
	}
	if a, _ := e.m.CheckAddress("admin"); a.Free {
		t.Error("no catalog: a reserved name is free")
	}
}

// Of two publishes that pick one address at the same time, one gets it.
func TestAddressRace(t *testing.T) {
	e := newBuildEnv(t)
	e.write("ok")
	var wg sync.WaitGroup
	errs := make([]error, 8)
	ids := make([]string, len(errs))
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			inst, _, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "one")
			errs[i], ids[i] = err, inst.ID
		}()
	}
	wg.Wait()
	won := 0
	for i, err := range errs {
		var refused *AddressError
		switch {
		case err == nil:
			won++
			e.wait(ids[i], 1)
		case !errors.As(err, &refused) || refused.Reason != addressTaken:
			t.Errorf("loser = %v", err)
		}
	}
	if won != 1 {
		t.Errorf("%d apps got the address", won)
	}
}

func TestPublishWithNoDockerfile(t *testing.T) {
	e := newBuildEnv(t)
	e.put("web/package.json", `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`)
	e.put("web/.dockerignore", "dist\n")
	e.put("moose.yml", "moose: 1\nport: 4000\nenv: {GREETING: hello}\n")
	// What the project has under moose's name must not lead moose anywhere.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(e.b.home, "ann", "Projects/My Site", recipe.Dir)); err != nil {
		t.Fatal(err)
	}
	var written, ignore string
	e.b.onBuild = func(spec builder.Spec) {
		read := func(name string) string {
			p := filepath.Join(spec.Source, name)
			fi, err := os.Lstat(p)
			if err != nil || fi.Mode() != 0o644 {
				t.Errorf("%s: %v, %v", name, fi, err)
			}
			b, _ := os.ReadFile(p)
			return string(b)
		}
		written, ignore = read(spec.Dockerfile), read(spec.Dockerfile+".dockerignore")
	}
	inst, d, err := e.m.AppFromFolder(context.Background(), e.owner, "Projects/My Site", "")
	if err != nil {
		t.Fatal(err)
	}
	id := inst.ID
	if d = e.wait(id, d.Number); d.State != store.DeployLive {
		t.Fatalf("deploy = %+v", d)
	}
	spec := e.b.specs[0]
	if spec.Context != "web" || spec.Dockerfile != ".moose-build/Dockerfile" || spec.NoCache {
		t.Errorf("spec = %+v", spec)
	}
	for _, want := range []string{"ARG GREETING\n", "ARG MOOSE_APP_URL\n", "PORT=4000", "EXPOSE 4000"} {
		if !strings.Contains(written, want) {
			t.Errorf("no %q in:\n%s", want, written)
		}
	}
	if !strings.HasPrefix(ignore, "dist\n**/node_modules\n") {
		t.Errorf("ignore = %q", ignore)
	}
	if !strings.Contains(e.file(id, "manifest.yml"), "main_port: 4000") {
		t.Error("the port of moose.yml is not used")
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Errorf("moose wrote through the link: %v", es)
	}
	if _, err := os.Stat(filepath.Join(e.b.home, "ann", "Projects/My Site/web/Dockerfile")); err == nil {
		t.Error("moose wrote into the user's folder")
	}

	// A secret is only a mount, and its steps run again each time.
	e.set(id, []store.InstanceConfig{{AppEnv: "API_KEY", Value: "sk-user-key", Secret: true}})
	d2, err := e.m.PublishAgain(context.Background(), id, "u1", 5000)
	if err != nil {
		t.Fatal(err)
	}
	if d2 = e.wait(id, d2.Number); d2.State != store.DeployLive {
		t.Fatalf("second = %+v", d2)
	}
	spec = e.b.specs[1]
	i := slices.IndexFunc(spec.Values, func(v builder.Value) bool { return v.Name == "API_KEY" })
	if i < 0 || spec.Values[i].Arg || !spec.Values[i].Secret || !spec.NoCache {
		t.Errorf("spec = %+v", spec)
	}
	if !strings.Contains(written, "RUN --mount=type=secret,id=API_KEY,env=API_KEY npm ci") || strings.Contains(written, "ARG API_KEY") || strings.Contains(written, "sk-user-key") {
		t.Errorf("written:\n%s", written)
	}
	// The owner's port wins over moose.yml.
	if !strings.Contains(written, "EXPOSE 5000") || !strings.Contains(e.file(id, "manifest.yml"), "main_port: 5000") {
		t.Errorf("the owner's port:\n%s", written)
	}

	// The project's own Dockerfile wins from the next publish on.
	e.b.onBuild = nil
	e.put("Dockerfile", "ok\n")
	if _, d := e.publish(id); d.State != store.DeployLive {
		t.Fatalf("own = %+v", d)
	}
	if spec = e.b.specs[2]; spec.Dockerfile != "Dockerfile" || spec.Context != "." || spec.NoCache {
		t.Errorf("spec = %+v", spec)
	}
}

func TestPublishWithNoDockerfileFails(t *testing.T) {
	e := newBuildEnv(t)
	inst, d := e.first("fail")
	if d.FailedKind != DeployFailedBuild {
		t.Fatalf("own Dockerfile = %+v", d)
	}
	if err := os.Remove(filepath.Join(e.b.home, "ann", "Projects/My Site/Dockerfile")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pkg, kind, want string
	}{
		{`{"scripts":{}}`, DeployFailedNoDockerfile, "how to start"},
		{`{"workspaces":["a"]}`, DeployFailedNoDockerfile, "does not know how to run"},
		{`{`, DeployFailedProject, "package.json is not valid JSON"},
	} {
		e.put("package.json", c.pkg)
		_, d := e.publish(inst.ID)
		if d.FailedKind != c.kind || !strings.Contains(d.Message, c.want) || strings.Contains(d.Message, "Dockerfile") {
			t.Errorf("%s: %+v", c.pkg, d)
		}
	}
	// A failed step of moose's own file does not speak of a Dockerfile.
	e.put("package.json", `{"scripts":{"start":"node ."}}`)
	e.b.buildErr = builder.ErrBuildFailed
	if _, d := e.publish(inst.ID); d.FailedKind != DeployFailedBuild || strings.Contains(d.Message, "Dockerfile") {
		t.Errorf("build = %+v", d)
	}
	// moose guessed the port, so it asks for it when the app is silent there.
	e.b.buildErr = nil
	e.quiet(true)
	if _, d := e.publish(inst.ID); d.FailedKind != DeployFailedPort || !strings.Contains(d.Message, "3000") {
		t.Errorf("silent = %+v", d)
	}
}
