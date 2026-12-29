package lifecycle

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
	"gopkg.in/yaml.v3"
)

// What a person typed reaches the app as they typed it, through the override
// (settings) and through the .env (the mail account). Compose itself reads both
// here.
func TestTypedValuesReachTheApp(t *testing.T) {
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		t.Skip("docker compose is not here")
	}
	for _, want := range []string{"plain", "pa$word", "${HOME}", "a$$b", "$", `it's "q"`, `back\slash\$x\n`, "a #b", "#x", " lead", "`id`", "a=b"} {
		e := newTestEnv(t)
		dir := t.TempDir()
		if err := e.store.Create(store.Instance{ID: "a", ManifestID: "a", Slug: "a", State: "running", Scope: store.ScopeHousehold}); err != nil {
			t.Fatal(err)
		}
		if err := e.store.SetInstanceConfig("a", []store.InstanceConfig{{AppEnv: "KEY", Value: want}}); err != nil {
			t.Fatal(err)
		}
		env, err := e.m.configEnvByService("a", &manifest.Manifest{MainService: "app", Config: []manifest.ConfigField{{AppEnv: "KEY"}}})
		if err != nil {
			t.Fatal(err)
		}
		env["app"]["MAIL"] = "${MOOSE_MAIL_PASSWORD}"
		raw, err := yaml.Marshal(map[string]any{"services": map[string]any{"app": map[string]any{"image": "x", "environment": env["app"]}}})
		if err != nil {
			t.Fatal(err)
		}
		lines := mailEnvLines(store.MailProvider{Password: want})
		if err := os.WriteFile(filepath.Join(dir, "compose.yml"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(lines[3]+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("docker", "compose", "config", "--format", "json")
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%q: %v", want, err)
		}
		var got struct {
			Services map[string]struct{ Environment map[string]string }
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		// config writes a "$" back as "$$".
		for _, k := range []string{"KEY", "MAIL"} {
			if v := unescape(got.Services["app"].Environment[k]); v != want {
				t.Errorf("%s: typed %q, the app gets %q", k, want, v)
			}
		}
	}
}

func unescape(s string) string {
	var out []byte
	for i := 0; i < len(s); i++ {
		out = append(out, s[i])
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '$' {
			i++
		}
	}
	return string(out)
}
