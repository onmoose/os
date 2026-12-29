package builder

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestValuesAreNotInTheArguments(t *testing.T) {
	values := []Value{
		{Name: "REGION", Value: "eu-secret-1", Arg: true},
		{Name: "API_KEY", Value: "hunter2\nline two", Secret: true},
		{Name: "PATH", Value: "/nowhere-at-all", Arg: true, Secret: true},
	}
	args, env, err := runArgs(Spec{ID: "a-1", Source: "/s", Values: values, NoCache: true}, "/seccomp", "/ids")
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(args, "\x00")
	for _, v := range values {
		if strings.Contains(all, v.Value) {
			t.Errorf("%s is in the arguments", v.Name)
		}
		if !slices.Contains(env, "MOOSE_V_"+v.Name+"="+v.Value) {
			t.Errorf("%s is not in the CLI's environment", v.Name)
		}
	}
	for _, want := range []string{"-e\x00MOOSE_V_PATH", "MOOSE_BUILD_ARGS=REGION PATH", "MOOSE_BUILD_SECRETS=API_KEY PATH"} {
		if !strings.Contains(all, want) {
			t.Errorf("arguments have no %q", want)
		}
	}
	if args[len(args)-1] != "--no-cache" {
		t.Error("no --no-cache")
	}
	for _, bad := range []string{"A B", "A=B", "1A", "A;id", ""} {
		if _, _, err := valueFlags([]Value{{Name: bad}}); err == nil {
			t.Errorf("name %q was taken", bad)
		}
	}
}

// The script is run by a real shell, with a buildctl that writes down what it
// got: a value arrives as it is, and none of it runs.
func TestStartScript(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "got")
	fake := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\000' \"$a\"; done > " + out + "\n"
	if err := os.WriteFile(filepath.Join(dir, "buildctl-daemonless.sh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	value := "a b\n'\"$(touch " + dir + "/ran)`id` * $HOME\n\n"
	// The heartbeat at the top of the script would hold the test.
	_, script, _ := strings.Cut(startScript, "&\n")
	cmd := exec.Command("sh", "-c", script, "build", "build")
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "MOOSE_V_A=" + value, "MOOSE_V_B=x", "MOOSE_BUILD_ARGS=A B", "MOOSE_BUILD_SECRETS=B"}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"build", "--opt", "build-arg:A=" + value, "--opt", "build-arg:B=x", "--secret", "id=B,env=MOOSE_V_B"}
	if args := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00"); !slices.Equal(args, want) {
		t.Errorf("buildctl got %q", args)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("a value ran as shell")
	}
}

func TestHide(t *testing.T) {
	var b bytes.Buffer
	l := &logTail{to: &b, hide: Hide([]string{"hunter2", "hunter2-longer", "short", "first-line\nsecond-line"})}
	_, _ = l.Write([]byte("#1 RUN echo hunter2-longer hunter2 short second-line\n"))
	if got := b.String(); got != "#1 RUN echo *** *** short ***\n" || l.last[0] != strings.TrimSuffix(got, "\n") {
		t.Errorf("log = %q", got)
	}
	if Hide([]string{"abc"}) != nil {
		t.Error("a short value is hidden")
	}
}
