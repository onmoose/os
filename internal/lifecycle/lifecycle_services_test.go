package lifecycle

// Managed-service provisioning (SERVICE_PROVISIONING.md # Tier 1): an app that
// declares `services.database: {type: postgres}` gets a per-app database+role in
// the shared Postgres instance, with credentials injected as
// MOOSE_SERVICE_DATABASE_*. Driven against the fake docker driver (whose
// RunOneOff default succeeds and ContainerHealth defaults to "healthy", so the
// readiness poll passes and the psql CREATE one-shot returns ok).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/onmoose/os/internal/store"
)

const dbManifest = `
id: dbapp
manifest_version: 1
name: DB App
version: "1.0"
compose_file: compose.yml
main_service: app
main_port: 8080
preferred_slugs: [dbapp]
services:
  database:
    type: postgres
    version: "15"
permissions:
  internet: false
  lan: false
`

const dbCompose = `
services:
  app:
    image: traefik/whoami:v1.10.3
    environment:
      POSTGRES_URL: ${MOOSE_SERVICE_DATABASE_DSN}
`

// installDBApp installs dbapp (manifest id overridable so two can coexist in one
// env) and returns the instance.
func installDBApp(t *testing.T, e *testEnv, id string) store.Instance {
	t.Helper()
	return installDBAppKind(t, e, id, "postgres", "15")
}

// installDBAppKind is installDBApp with the declared service type/version
// overridable, so the MySQL-family tests share the same fixture.
func installDBAppKind(t *testing.T, e *testEnv, id, kind, version string) store.Instance {
	t.Helper()
	man := strings.Replace(dbManifest, "id: dbapp", "id: "+id, 1)
	man = strings.Replace(man, "preferred_slugs: [dbapp]", "preferred_slugs: ["+id+"]", 1)
	man = strings.Replace(man, "type: postgres", "type: "+kind, 1)
	man = strings.Replace(man, `version: "15"`, `version: "`+version+`"`, 1)
	e.writeCatalogApp(t, id, dbCompose, man)
	e.docker.digests[testImage] = testDigest
	inst, err := e.m.Install(context.Background(), mustLoadApp(t, e.m, id),
		Owner{UserID: "u_admin", Username: "admin"}, store.ScopeHousehold, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("install %s: %v", id, err)
	}
	return inst
}

// hasCall reports whether any recorded docker call's flattened form contains sub.
func (f *fakeDocker) hasCall(sub string) bool {
	for _, c := range f.Calls() {
		if strings.Contains(c.String(), sub) {
			return true
		}
	}
	return false
}

func (f *fakeDocker) countMethod(name string) int {
	n := 0
	for _, m := range f.methods() {
		if m == name {
			n++
		}
	}
	return n
}

func TestInstallProvisionsPostgres(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBApp(t, e, "dbapp")

	// A shared Postgres-15 service instance was recorded and started.
	if _, err := e.store.GetServiceInstance("postgres", "15"); err != nil {
		t.Fatalf("service instance not recorded: %v", err)
	}
	if !e.docker.hasCall("ServiceUp(") {
		t.Fatalf("ServiceUp never called; calls: %v", e.docker.Calls())
	}

	// A per-app grant was persisted.
	grants, err := e.store.GetServiceGrants(inst.ID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %v, err %v", grants, err)
	}
	g := grants[0]
	if g.LogicalName != "database" || g.Kind != "postgres" || g.Version != "15" {
		t.Fatalf("grant = %+v", g)
	}

	// The brain issued CREATE ROLE / CREATE DATABASE via a one-shot psql container.
	if !e.docker.hasCall("CREATE DATABASE") {
		t.Fatalf("no provisioning psql call; calls: %v", e.docker.Calls())
	}

	// The .env carries the injected credential family.
	env := readInstanceEnv(t, e, inst.ID)
	dsn := envValue(env, "MOOSE_SERVICE_DATABASE_DSN")
	wantHost := "postgres-15.moose.internal"
	if !strings.HasPrefix(dsn, "postgres://") || !strings.Contains(dsn, wantHost) {
		t.Fatalf("DSN = %q, want postgres:// … %s", dsn, wantHost)
	}
	if got := envValue(env, "MOOSE_SERVICE_DATABASE_HOST"); got != wantHost {
		t.Fatalf("HOST = %q, want %q", got, wantHost)
	}
	if got := envValue(env, "MOOSE_SERVICE_DATABASE_NAME"); got != g.DBName {
		t.Fatalf("NAME = %q, want %q", got, g.DBName)
	}

	// The app service is attached to the service network in the override.
	override := readInstanceFile(t, e, inst.ID, "compose.override.yml")
	if !strings.Contains(override, "moose-svc-postgres-15") {
		t.Fatalf("override missing service network:\n%s", override)
	}
}

func TestSecondAppReusesServiceInstance(t *testing.T) {
	e := newTestEnv(t)
	installDBApp(t, e, "dbappa")
	upsAfterFirst := e.docker.countMethod("ServiceUp")
	installDBApp(t, e, "dbappb")

	// The shared Postgres instance is spun up once, not per app: the second
	// install finds the existing service_instances row and skips ServiceUp.
	if got := e.docker.countMethod("ServiceUp"); got != upsAfterFirst {
		t.Fatalf("ServiceUp called %d times total, want %d (reuse)", got, upsAfterFirst)
	}
}

func TestUninstallDropsServiceDB(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBApp(t, e, "dbapp")
	grants, _ := e.store.GetServiceGrants(inst.ID)
	dbName := grants[0].DBName

	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !e.docker.hasCall("DROP DATABASE") || !e.docker.hasCall(dbName) {
		t.Fatalf("uninstall did not drop %s; calls: %v", dbName, e.docker.Calls())
	}
}

func TestInstallProvisionsMySQLFamily(t *testing.T) {
	for _, tc := range []struct {
		kind, version, stem, client string
	}{
		// The version dot folds to a dash in every derived name (compose project
		// names reject dots); mariadb provisions via its own-named client binary.
		{"mysql", "8.0", "mysql-8-0", "mysql -uroot"},
		{"mariadb", "11.4", "mariadb-11-4", "mariadb -uroot"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			e := newTestEnv(t)
			inst := installDBAppKind(t, e, "dbapp", tc.kind, tc.version)

			if _, err := e.store.GetServiceInstance(tc.kind, tc.version); err != nil {
				t.Fatalf("service instance not recorded: %v", err)
			}
			if !e.docker.hasCall("ServiceUp(") {
				t.Fatalf("ServiceUp never called; calls: %v", e.docker.Calls())
			}

			grants, err := e.store.GetServiceGrants(inst.ID)
			if err != nil || len(grants) != 1 {
				t.Fatalf("grants = %v, err %v", grants, err)
			}
			g := grants[0]
			if g.Kind != tc.kind || g.Version != tc.version {
				t.Fatalf("grant = %+v", g)
			}

			// Provisioning ran the engine's own client with CREATE DATABASE +
			// CREATE USER + GRANT.
			if !e.docker.hasCall(tc.client) || !e.docker.hasCall("CREATE DATABASE") ||
				!e.docker.hasCall("CREATE USER") || !e.docker.hasCall("GRANT ALL PRIVILEGES") {
				t.Fatalf("no MySQL provisioning call; calls: %v", e.docker.Calls())
			}

			// The injected family carries the dot-folded host, port 3306, and a
			// mysql:// DSN for both engines (one wire protocol).
			env := readInstanceEnv(t, e, inst.ID)
			wantHost := tc.stem + ".moose.internal"
			if got := envValue(env, "MOOSE_SERVICE_DATABASE_HOST"); got != wantHost {
				t.Fatalf("HOST = %q, want %q", got, wantHost)
			}
			if got := envValue(env, "MOOSE_SERVICE_DATABASE_PORT"); got != "3306" {
				t.Fatalf("PORT = %q, want 3306", got)
			}
			dsn := envValue(env, "MOOSE_SERVICE_DATABASE_DSN")
			if !strings.HasPrefix(dsn, "mysql://") || !strings.Contains(dsn, wantHost+":3306/"+g.DBName) {
				t.Fatalf("DSN = %q, want mysql:// … %s:3306/%s", dsn, wantHost, g.DBName)
			}

			override := readInstanceFile(t, e, inst.ID, "compose.override.yml")
			if !strings.Contains(override, "moose-svc-"+tc.stem) {
				t.Fatalf("override missing service network:\n%s", override)
			}
		})
	}
}

func TestUninstallDropsMySQLDB(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBAppKind(t, e, "dbapp", "mysql", "8.0")
	grants, _ := e.store.GetServiceGrants(inst.ID)
	dbName := grants[0].DBName

	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !e.docker.hasCall("DROP DATABASE") || !e.docker.hasCall("DROP USER") || !e.docker.hasCall(dbName) {
		t.Fatalf("uninstall did not drop %s; calls: %v", dbName, e.docker.Calls())
	}
}

// TestInstallProvisionsValkeyViaRedisAlias proves the compatibility alias: an
// app that declares `type: redis, version: "7"` is provisioned on the Valkey
// engine (valkey/9): the grant stores the engine identity, the names key off
// valkey, and moose never spins up an upstream redis instance. The native
// `type: valkey` path is covered by TestInstallProvisionsValkeyNative.
func TestInstallProvisionsValkeyViaRedisAlias(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBAppKind(t, e, "cacheapp", "redis", "7")

	// redis 7 normalized to the Valkey engine: a shared valkey-9 instance was
	// recorded and started; no upstream redis-7 instance exists.
	if _, err := e.store.GetServiceInstance("valkey", "9"); err != nil {
		t.Fatalf("valkey service instance not recorded: %v", err)
	}
	if _, err := e.store.GetServiceInstance("redis", "7"); err == nil {
		t.Fatalf("an upstream redis-7 instance was recorded; redis must normalize to valkey")
	}
	if !e.docker.hasCall("ServiceUp(") {
		t.Fatalf("ServiceUp never called; calls: %v", e.docker.Calls())
	}

	// A per-app grant was persisted: an ACL user and the first free database
	// number. The grant stores the ENGINE identity, not the declared alias.
	grants, err := e.store.GetServiceGrants(inst.ID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %v, err %v", grants, err)
	}
	g := grants[0]
	if g.LogicalName != "database" || g.Kind != "valkey" || g.Version != "9" {
		t.Fatalf("grant = %+v, want kind=valkey version=9", g)
	}
	if g.RoleName == "" || g.DBName != "1" {
		t.Fatalf("grant role=%q dbname=%q, want a role on database 1", g.RoleName, g.DBName)
	}

	assertValkeyProvisioned(t, e, inst, g)
}

// TestInstallProvisionsValkeyNative is the native `type: valkey, version: "8"`
// path: the same engine behavior as the redis alias, declared directly.
func TestInstallProvisionsValkeyNative(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBAppKind(t, e, "cacheapp", "valkey", "8")

	if _, err := e.store.GetServiceInstance("valkey", "9"); err != nil {
		t.Fatalf("valkey service instance not recorded: %v", err)
	}
	if _, err := e.store.GetServiceInstance("valkey", "8"); err == nil {
		t.Fatal("a valkey-8 instance was started; new grants land on valkey 9")
	}
	grants, err := e.store.GetServiceGrants(inst.ID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %v, err %v", grants, err)
	}
	g := grants[0]
	if g.Kind != "valkey" || g.Version != "9" || g.DBName != "1" {
		t.Fatalf("grant = %+v, want kind=valkey version=9 on database 1", g)
	}
	assertValkeyProvisioned(t, e, inst, g)
}

// assertValkeyProvisioned checks the Valkey ACL provisioning + injected env that
// is identical whether the engine was reached via the redis alias or natively.
func assertValkeyProvisioned(t *testing.T, e *testEnv, inst store.Instance, g store.ServiceGrant) {
	t.Helper()
	// The brain emptied the app's database, then created the per-app ACL user
	// locked to it (no @admin, no FLUSHALL or SWAPDB; FLUSHDB stays, it only
	// reaches the app's own database), then ACL SAVE'd it.
	calls := e.oneOffs("valkey/valkey:9")
	flush, setuser := -1, -1
	for i, c := range calls {
		if strings.Contains(c, "-n "+g.DBName+" FLUSHDB") && flush < 0 {
			flush = i
		}
		if strings.Contains(c, "ACL SETUSER "+g.RoleName) {
			setuser = i
		}
	}
	if flush < 0 || setuser < 0 || flush > setuser {
		t.Fatalf("want FLUSHDB of database %s before ACL SETUSER; calls: %v", g.DBName, calls)
	}
	if !strings.Contains(calls[setuser], "+@all -@admin -flushall -swapdb -function|load -function|delete -function|flush -function|restore -client|tracking db="+g.DBName) {
		t.Fatalf("ACL SETUSER does not lock the user to database %s: %s", g.DBName, calls[setuser])
	}
	if !anyContains(calls, "ACL SAVE") {
		t.Fatalf("ACL not persisted (no ACL SAVE); calls: %v", calls)
	}

	// The injected family carries the valkey-9 host, port 6379, the database
	// number as NAME, and a redis:// DSN that selects it.
	env := readInstanceEnv(t, e, inst.ID)
	wantHost := "valkey-9.moose.internal"
	if got := envValue(env, "MOOSE_SERVICE_DATABASE_HOST"); got != wantHost {
		t.Fatalf("HOST = %q, want %q", got, wantHost)
	}
	if got := envValue(env, "MOOSE_SERVICE_DATABASE_PORT"); got != "6379" {
		t.Fatalf("PORT = %q, want 6379", got)
	}
	if got := envValue(env, "MOOSE_SERVICE_DATABASE_NAME"); got != g.DBName {
		t.Fatalf("NAME = %q, want %q", got, g.DBName)
	}
	dsn := envValue(env, "MOOSE_SERVICE_DATABASE_DSN")
	if !strings.HasPrefix(dsn, "redis://") || !strings.HasSuffix(dsn, wantHost+":6379/"+g.DBName) {
		t.Fatalf("DSN = %q, want redis:// … %s:6379/%s", dsn, wantHost, g.DBName)
	}

	override := readInstanceFile(t, e, inst.ID, "compose.override.yml")
	if !strings.Contains(override, "moose-svc-valkey-9") {
		t.Fatalf("override missing service network:\n%s", override)
	}
}

// TestRedisAndValkeyCoalesce is the heart of the alias decision: a redis-7 app
// and a valkey-8 app must share ONE engine instance (moose-svc-valkey-9), not
// two. Proves both normalize to valkey-9 *before* the lazy-spinup gate, so
// the second install reuses the existing service_instances row. Each app gets
// its own database in it.
func TestRedisAndValkeyCoalesce(t *testing.T) {
	e := newTestEnv(t)
	a := installDBAppKind(t, e, "cacheredis", "redis", "7")
	upsAfterFirst := e.docker.countMethod("ServiceUp")
	b := installDBAppKind(t, e, "cachevalkey", "valkey", "8")

	// The second install (declared as valkey:8) finds the instance the first
	// (declared as redis:7) already spun up — no second ServiceUp.
	if got := e.docker.countMethod("ServiceUp"); got != upsAfterFirst {
		t.Fatalf("ServiceUp called %d times total, want %d (redis-7 and valkey-8 must coalesce)", got, upsAfterFirst)
	}
	// Exactly one service instance exists, and it is the Valkey engine.
	instances, err := e.store.ListServiceInstances()
	if err != nil {
		t.Fatalf("list service instances: %v", err)
	}
	if len(instances) != 1 || instances[0].Kind != "valkey" || instances[0].Version != "9" {
		t.Fatalf("service instances = %+v, want exactly one valkey-9", instances)
	}
	ga, _ := e.store.GetServiceGrants(a.ID)
	gb, _ := e.store.GetServiceGrants(b.ID)
	if ga[0].DBName != "1" || gb[0].DBName != "2" {
		t.Fatalf("databases = %q and %q, want 1 and 2", ga[0].DBName, gb[0].DBName)
	}
}

// TestUninstallEmptiesTheValkeyDatabase is #675: uninstall drops the ACL user
// and empties the app's database, and the next install gets that number back.
func TestUninstallEmptiesTheValkeyDatabase(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBAppKind(t, e, "cacheapp", "redis", "7")
	grants, _ := e.store.GetServiceGrants(inst.ID)
	g := grants[0]

	before := len(e.oneOffs("valkey/valkey:9"))
	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	drop := e.oneOffs("valkey/valkey:9")[before:]
	if !anyContains(drop, "ACL DELUSER "+g.RoleName) || !anyContains(drop, "-n "+g.DBName+" FLUSHDB") {
		t.Fatalf("uninstall did not drop the user and empty database %s; calls: %v", g.DBName, drop)
	}

	again := installDBAppKind(t, e, "cacheapp", "redis", "7")
	grants, _ = e.store.GetServiceGrants(again.ID)
	if grants[0].DBName != g.DBName {
		t.Fatalf("reinstall got database %q, want the freed %q", grants[0].DBName, g.DBName)
	}
}

// legacyValkeyGrant turns an installed app's Valkey grant into one made before
// #675: on the valkey 8 instance, in the shared database 0 (no DBName).
func legacyValkeyGrant(t *testing.T, e *testEnv, id string) store.ServiceGrant {
	t.Helper()
	grants, err := e.store.GetServiceGrants(id)
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %v, err %v", grants, err)
	}
	g := grants[0]
	g.Version, g.DBName = "8", ""
	if err := e.store.SetServiceGrants(id, []store.ServiceGrant{g}); err != nil {
		t.Fatal(err)
	}
	return g
}

// A grant made before #675 has no database of its own, so uninstall drops the
// user and flushes nothing: database 0 holds other apps' keys.
func TestUninstallLegacyValkeyGrantFlushesNothing(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBAppKind(t, e, "cacheapp", "redis", "7")
	g := legacyValkeyGrant(t, e, inst.ID)

	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	legacy := e.oneOffs("valkey/valkey:8")
	if !anyContains(legacy, "ACL DELUSER "+g.RoleName) {
		t.Fatalf("uninstall did not drop the legacy user; calls: %v", legacy)
	}
	if anyContains(legacy, "FLUSHDB") {
		t.Fatalf("uninstall flushed the shared database 0; calls: %v", legacy)
	}
}

// An app installed before #675 keeps its grant on valkey 8 through an update
// that declares the same service: no move, and the new override still joins
// the valkey-8 network its .env points at.
func TestUpdateKeepsALegacyValkeyGrant(t *testing.T) {
	e := newTestEnv(t)
	const upCache = "services:\n  cache:\n    type: redis\n    version: \"7\"\n"
	inst := installUp(t, e, upCache)
	g := legacyValkeyGrant(t, e, inst.ID)
	e.publish(t, "2.0", upImage2, upDigest2, upCache)

	if err := e.m.Update(context.Background(), inst.ID, nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	grants, _ := e.store.GetServiceGrants(inst.ID)
	if len(grants) != 1 || grants[0] != g {
		t.Fatalf("grants after update = %+v, want the legacy grant %+v unchanged", grants, g)
	}
	override := readInstanceFile(t, e, inst.ID, "compose.override.yml")
	if !strings.Contains(override, "moose-svc-valkey-8") || strings.Contains(override, "moose-svc-valkey-9") {
		t.Fatalf("override does not join the legacy network only:\n%s", override)
	}
	if !strings.Contains(e.envFile(t, inst.ID), "MOOSE_SERVICE_CACHE_HOST=valkey-8.moose.internal") {
		t.Fatalf(".env does not point at valkey 8:\n%s", e.envFile(t, inst.ID))
	}
}

// An update that drops a managed service keeps the grant but not the
// network: the app loses access to the service it no longer declares.
func TestUpdateDropsTheNetworkOfARemovedService(t *testing.T) {
	e := newTestEnv(t)
	const upCache = "services:\n  cache:\n    type: redis\n    version: \"7\"\n"
	inst := installUp(t, e, upCache)
	e.publish(t, "2.0", upImage2, upDigest2, "")

	if err := e.m.Update(context.Background(), inst.ID, nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	override := readInstanceFile(t, e, inst.ID, "compose.override.yml")
	if strings.Contains(override, "moose-svc-valkey") {
		t.Fatalf("override still joins the dropped service's network:\n%s", override)
	}
}

// Two installs that run at once never get the same database: the number is
// held until the install ends, before its grant is in the store.
func TestAllocateValkeyDBHoldsTheNumber(t *testing.T) {
	e := newTestEnv(t)
	a, err := e.m.allocateValkeyDB("a", "9", "a_1234")
	if err != nil || a != 1 {
		t.Fatalf("first = %d %v, want 1", a, err)
	}
	b, err := e.m.allocateValkeyDB("b", "9", "b_1234")
	if err != nil || b != 2 {
		t.Fatalf("second = %d %v, want 2", b, err)
	}
	// The same instance asking again (a second Valkey service of one app)
	// gets another number, not the one it holds.
	a2, err := e.m.allocateValkeyDB("a", "9", "a_5678")
	if err != nil || a2 != 3 {
		t.Fatalf("second for a = %d %v, want 3", a2, err)
	}
	e.m.releaseMoveNames("a")
	c, err := e.m.allocateValkeyDB("c", "9", "c_1234")
	if err != nil || c != 1 {
		t.Fatalf("after a let go = %d %v, want 1", c, err)
	}
}

// Two installs of one app that run at once and draw the same user name must
// not both get it: uninstalling one would drop the other's user.
func TestAllocateValkeyDBHoldsTheUserName(t *testing.T) {
	e := newTestEnv(t)
	if _, err := e.m.allocateValkeyDB("a", "9", "app_1234"); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := e.m.allocateValkeyDB("b", "9", "app_1234"); err == nil {
		t.Fatal("a second install got a user name another install is making")
	}
	e.m.releaseMoveNames("a")
	if _, err := e.m.allocateValkeyDB("b", "9", "app_1234"); err != nil {
		t.Fatalf("after a let go: %v", err)
	}
}

// An app that declares two Valkey services gets two databases, so one
// service's FLUSHDB never empties the other's keys.
func TestTwoValkeyServicesGetTwoDatabases(t *testing.T) {
	e := newTestEnv(t)
	man := strings.Replace(dbManifest, "id: dbapp", "id: twocache", 1)
	man = strings.Replace(man, "preferred_slugs: [dbapp]", "preferred_slugs: [twocache]", 1)
	man = strings.Replace(man, "  database:\n    type: postgres\n    version: \"15\"\n",
		"  cache:\n    type: valkey\n    version: \"8\"\n  queue:\n    type: redis\n    version: \"7\"\n", 1)
	e.writeCatalogApp(t, "twocache", dbCompose, man)
	e.docker.digests[testImage] = testDigest
	inst, err := e.m.Install(context.Background(), mustLoadApp(t, e.m, "twocache"),
		Owner{UserID: "u_admin", Username: "admin"}, store.ScopeHousehold, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	grants, _ := e.store.GetServiceGrants(inst.ID)
	if len(grants) != 2 || grants[0].DBName == grants[1].DBName {
		t.Fatalf("grants = %+v, want two Valkey grants on two databases", grants)
	}
}

// Uninstall holds the app's database number until its FLUSHDB has run: an
// install that runs meanwhile must not get it, or that flush would wipe the
// new app's keys.
func TestUninstallHoldsTheNumberUntilTheFlush(t *testing.T) {
	e := newTestEnv(t)
	inst := installDBAppKind(t, e, "cacheapp", "redis", "7")
	grants, _ := e.store.GetServiceGrants(inst.ID)
	freed := grants[0].DBName

	var during int
	e.docker.runOneOff = func(_, _, _ string, args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "-n "+freed+" FLUSHDB") && during == 0 {
			db, err := e.m.allocateValkeyDB("other", valkeyEngineVersion, "other_1234")
			if err != nil {
				t.Errorf("allocate during the flush: %v", err)
			}
			during = db
		}
		return "", nil
	}
	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if during == 0 || strconv.Itoa(during) == freed {
		t.Fatalf("an install during the flush got database %d, want any but %s", during, freed)
	}
	e.m.releaseMoveNames("other")
	if db, _ := e.m.allocateValkeyDB("next", valkeyEngineVersion, "next_1234"); strconv.Itoa(db) != freed {
		t.Fatalf("after the uninstall ended got %d, want the freed %s", db, freed)
	}
}

// TestRedisProvisioningExecFailures forces each valkey-cli provisioning command
// to fail and asserts install surfaces the error (and rolls back). Targets the
// FLUSHDB and ACL substrings; readiness is a separate ContainerHealth poll
// (default "healthy"), so only the FLUSHDB / SETUSER / SAVE one-shot runs fail.
func TestRedisProvisioningExecFailures(t *testing.T) {
	for _, fail := range []string{"FLUSHDB", "ACL SETUSER", "ACL SAVE"} {
		t.Run(fail, func(t *testing.T) {
			e := newTestEnv(t)
			e.docker.runOneOff = func(_, _, _ string, args []string) (string, error) {
				if strings.Contains(strings.Join(args, " "), fail) {
					return "boom", fmt.Errorf("forced %s failure", fail)
				}
				return "", nil
			}
			man := strings.Replace(dbManifest, "id: dbapp", "id: cacheapp", 1)
			man = strings.Replace(man, "preferred_slugs: [dbapp]", "preferred_slugs: [cacheapp]", 1)
			man = strings.Replace(man, "type: postgres", "type: redis", 1)
			man = strings.Replace(man, `version: "15"`, `version: "7"`, 1)
			e.writeCatalogApp(t, "cacheapp", dbCompose, man)
			e.docker.digests[testImage] = testDigest
			if _, err := e.m.Install(context.Background(), mustLoadApp(t, e.m, "cacheapp"),
				Owner{UserID: "u_admin", Username: "admin"}, store.ScopeHousehold, nil, "", nil, nil, nil); err == nil {
				t.Fatalf("install succeeded despite %s failure", fail)
			}
			// Rollback is clean: no instance row survives the failed provisioning.
			if list, _ := e.store.List(); len(list) != 0 {
				t.Fatalf("instance row must be rolled back after %s failure, got %v", fail, list)
			}
		})
	}
}

// TestWaitServiceReadyTimesOut covers the readiness-poll failure path: when the
// service container never reports "healthy" (the per-engine compose healthcheck,
// read via ContainerHealth — faked as a stuck "starting"), waitServiceReady
// polls until its deadline and returns a "not ready" error rather than hanging.
func TestWaitServiceReadyTimesOut(t *testing.T) {
	e := newTestEnv(t)
	e.docker.containerHealth = "starting" // never becomes healthy
	e.m.serviceReadyWait = 20 * time.Millisecond
	e.m.healthPoll = time.Millisecond
	err := e.m.waitServiceReady(context.Background(), "postgres", "15")
	if err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("want a 'not ready' timeout error, got %v", err)
	}
}

// TestWaitServiceReadyAbortsOnContext covers two cancellation paths: (a) a
// failing health inspect keeps the poll going (transient, not fatal), and when
// the context is cancelled the wait returns context.Canceled rather than
// spinning to the deadline; (b) same with a healthy-but-not-yet-ready status
// ("starting"), confirming the select branch fires independently of inspect
// errors.
func TestWaitServiceReadyAbortsOnContext(t *testing.T) {
	t.Run("inspect error + cancelled ctx", func(t *testing.T) {
		e := newTestEnv(t)
		e.docker.containerHealthErr = fmt.Errorf("inspect boom")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.m.waitServiceReady(ctx, "postgres", "15"); err != context.Canceled {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	})
	t.Run("starting + cancelled ctx", func(t *testing.T) {
		e := newTestEnv(t)
		e.docker.containerHealth = "starting"
		e.m.healthPoll = time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.m.waitServiceReady(ctx, "postgres", "15"); err != context.Canceled {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	})
}

// TestPostgresComposePinsPGDATA guards the data bind against the image default
// moving underneath it. postgres 18 defaults PGDATA to
// /var/lib/postgresql/18/docker, so an unpinned 18 instance would bind ./data at
// a path the server never uses. The live proof that the cluster actually
// survives a container rebuild is TestLivePostgres18Persistence (dockerlive);
// this is the cheap always-on regression guard on the rendered template.
func TestPostgresComposePinsPGDATA(t *testing.T) {
	for _, version := range []string{"15", "16", "17", "18"} {
		compose := postgresServiceCompose(version)
		if !strings.Contains(compose, "PGDATA: /var/lib/postgresql/data") {
			t.Errorf("postgres %s: compose does not pin PGDATA:\n%s", version, compose)
		}
		if !strings.Contains(compose, "- ./data:/var/lib/postgresql/data") {
			t.Errorf("postgres %s: compose does not bind ./data at the pinned PGDATA:\n%s", version, compose)
		}
	}
}

func readInstanceEnv(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	return readInstanceFile(t, e, id, ".env")
}

func readInstanceFile(t *testing.T, e *testEnv, id, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.stateDir, "instances", id, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}
