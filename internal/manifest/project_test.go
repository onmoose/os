package manifest

import (
	"strings"
	"testing"
)

const sampleProject = `moose: 1
name: Trip planner
port: 3000
dockerfile: apps/web/Dockerfile
context: .
data: /app/data
services:
  db: postgres
secrets: [auth]
env:
  POSTGRES_URL: ${MOOSE_SERVICE_DB_DSN}
  AUTH_SECRET: ${MOOSE_SECRET_AUTH}
  BASE_URL: ${MOOSE_APP_URL}
  PRICE: $5 and $$
  WORKERS: 4
config:
  - app_env: MAPS_API_KEY
    title: Maps API key
    secret: true
  - app_env: REGION
    default: eu
  - app_env: EXTRA
    required: false
`

func TestParseProject(t *testing.T) {
	p, err := ParseProject([]byte(sampleProject))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Trip planner" || p.Port != 3000 || p.Dockerfile != "apps/web/Dockerfile" || p.Context != "." {
		t.Errorf("project = %+v", p)
	}
	if len(p.Data) != 1 || p.Data[0] != "/app/data" || p.Env["WORKERS"] != "4" {
		t.Errorf("data = %q, env = %q", p.Data, p.Env)
	}
	if s := p.Services["db"]; s.Type != "postgres" || s.Version != "18" {
		t.Errorf("services = %+v", p.Services)
	}
	want := []bool{true, false, false}
	for i, c := range p.Config {
		if c.Required != want[i] {
			t.Errorf("%s required = %v", c.AppEnv, c.Required)
		}
	}
	if p, err := ParseProject([]byte("moose: 1\ndata: [/a, /b/]\n")); err != nil || len(p.Data) != 2 || p.Data[1] != "/b" || p.Dockerfile != "Dockerfile" {
		t.Errorf("a list of data = %+v, %v", p, err)
	}
}

func TestParseProjectRefuses(t *testing.T) {
	for name, c := range map[string]struct{ file, want string }{
		"empty":           {"", "empty"},
		"no version":      {"name: x\n", "moose: 1"},
		"unknown key":     {"moose: 1\nvolumes: []\n", "does not know `volumes`"},
		"unknown inner":   {"moose: 1\nconfig: [{app_env: A, role: x}]\n", "does not know `role`"},
		"access":          {"moose: 1\naccess: {public_paths: [/a]}\n", "`access` yet"},
		"mount source":    {"moose: 1\nmount_source: /app\n", "`mount_source` yet"},
		"alias":           {"moose: 1\nsecrets: &a [x]\nenv: *a\n", "aliases"},
		"two documents":   {"moose: 1\n---\nmoose: 1\n", "one document"},
		"not yaml":        {"moose: [\n", "not valid YAML"},
		"wrong kind":      {"moose: 1\nport: high\n", "line 2: this value has the wrong kind"},
		"port":            {"moose: 1\nport: 70000\n", "`port`"},
		"dockerfile out":  {"moose: 1\ndockerfile: ../Dockerfile\n", "inside the project"},
		"context root":    {"moose: 1\ncontext: /\n", "inside the project"},
		"data relative":   {"moose: 1\ndata: data\n", "full path"},
		"data root":       {"moose: 1\ndata: /\n", "full path"},
		"data colon":      {"moose: 1\ndata: /a:b\n", "full path"},
		"engine":          {"moose: 1\nservices: {db: oracle}\n", "not a database"},
		"two databases":   {"moose: 1\nservices: {a: postgres, b: mysql}\n", "one SQL database"},
		"service name":    {"moose: 1\nservices: {My-DB: postgres}\n", "snake_case"},
		"secret name":     {"moose: 1\nsecrets: [A]\n", "snake_case"},
		"env moose":       {"moose: 1\nenv: {MOOSE_APP_URL: x}\n", "can set"},
		"env reserved":    {"moose: 1\nenv: {PATH: x}\n", "can set"},
		"env foreign var": {"moose: 1\nenv: {A: '${HOME}'}\n", "does not have"},
		"env no secret":   {"moose: 1\nenv: {A: '${MOOSE_SECRET_AUTH}'}\n", "does not have"},
		"env no service":  {"moose: 1\nenv: {A: '${MOOSE_SERVICE_DB_DSN}'}\n", "does not have"},
		"env default":     {"moose: 1\nenv: {A: '${MOOSE_APP_URL:-x}'}\n", "does not have"},
		"env bare":        {"moose: 1\nenv: {A: $MOOSE_APP_URL}\n", "braces"},
		"env open":        {"moose: 1\nenv: {A: '${'}\n", "no `}`"},
		"config name":     {"moose: 1\nconfig: [{app_env: lower}]\n", "capital letters"},
		"config moose":    {"moose: 1\nconfig: [{app_env: MOOSE_X}]\n", "set by moose"},
		"config twice":    {"moose: 1\nconfig: [{app_env: A}, {app_env: A}]\n", "twice"},
		"secret default":  {"moose: 1\nconfig: [{app_env: A, secret: true, default: x}]\n", "cannot have a `default`"},
		"too big":         {"moose: 1\nname: " + strings.Repeat("a", MaxProjectFile), "bigger than 1 MB"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseProject([]byte(c.file))
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "moose.yml: ") {
				t.Errorf("error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestMapEnv(t *testing.T) {
	ref := func(n string) (string, bool) { return "<" + n + ">", true }
	got, err := MapEnv("a$b ${X} c$", ref, func(s string) string { return strings.ReplaceAll(s, "$", "$$") })
	if err != nil || got != "a$$b <X> c$$" {
		t.Errorf("= %q, %v", got, err)
	}
}
