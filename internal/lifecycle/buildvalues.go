package lifecycle

// What a build is given (#688, APP_HOSTING.md # Import a project # Settings):
// every value the app will have, because many projects build values into their
// pages or refuse to build without them. What moose made itself stays out: a
// database's address and a generated secret are stand-ins of the same shape.

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/manifest"
)

const (
	// standInSecret is what a build gets for a secret moose generates.
	standInSecret = "moose-build-placeholder-not-a-real-secret-0000"
	// A value goes to the builder as one environment variable and one
	// argument, and Linux bounds both.
	maxBuildValue  = 64 << 10
	maxBuildValues = 512 << 10
)

// standIns answers for the MOOSE_ variables of a project's env at build time.
// The builder cannot reach a database, so its address leads nowhere.
func standIns(services map[string]manifest.ServiceDep, id, appURL string) func(string) (string, bool) {
	vars := map[string]string{"MOOSE_APP_URL": appURL, "MOOSE_DATA_DIR": manifest.BuiltDataDir, "MOOSE_INSTANCE_ID": id}
	for name, dep := range services {
		kind, _ := normalizeEngine(dep.Type, dep.Version)
		host, db := "db.invalid", "moose"
		if kind == "valkey" {
			host, db = "redis.invalid", "1"
		}
		port := strconv.Itoa(servicePort[kind])
		prefix := "MOOSE_SERVICE_" + strings.ToUpper(name) + "_"
		maps.Copy(vars, map[string]string{
			prefix + "HOST": host, prefix + "PORT": port, prefix + "NAME": db,
			prefix + "USER": "moose", prefix + "PASSWORD": "moose",
			prefix + "DSN": serviceDSNScheme[kind] + "://moose:moose@" + host + ":" + port + "/" + db,
		})
	}
	return func(name string) (string, bool) {
		if v, ok := vars[name]; ok {
			return v, true
		}
		if strings.HasPrefix(name, "MOOSE_SECRET_") {
			return standInSecret, true
		}
		return "", false
	}
}

var argLine = regexp.MustCompile(`(?im)^[ \t]*ARG[ \t]+(.+)$`)

// argNames is the names a Dockerfile has ARG lines for. A line it misses only
// means that a secret is not there as a build argument.
func argNames(dockerfile []byte) map[string]bool {
	out := map[string]bool{}
	for _, m := range argLine.FindAllSubmatch(dockerfile, -1) {
		for _, f := range strings.Fields(string(m[1])) {
			name, _, _ := strings.Cut(f, "=")
			out[name] = true
		}
	}
	return out
}

// buildValues is what the build of src is given. A value of the user's wins
// over one of `env`, as it does in the running app. A secret one is a BuildKit
// secret, and a build argument too only when the Dockerfile asks for it by
// name.
func buildValues(src source, id, appURL string) ([]builder.Value, error) {
	ref := standIns(src.Services, id, appURL)
	all := map[string]builder.Value{}
	for name, value := range appEnv(src.Env, src.Services) {
		v, err := manifest.MapEnv(value, ref, func(s string) string { return s })
		if err != nil {
			return nil, projectFailure(manifest.ProjectFile + ": `env`: " + name + ": " + err.Error())
		}
		all[name] = builder.Value{Name: name, Value: v, Arg: true}
	}
	all["MOOSE_APP_URL"] = builder.Value{Name: "MOOSE_APP_URL", Value: appURL, Arg: true}
	asked := argNames(src.dockerfile)
	for _, v := range src.values {
		all[v.AppEnv] = builder.Value{Name: v.AppEnv, Value: v.Value, Arg: !v.Secret || asked[v.AppEnv], Secret: v.Secret}
	}
	var out []builder.Value
	total := 0
	for _, name := range slices.Sorted(maps.Keys(all)) {
		v := all[name]
		if total += len(v.Value); len(v.Value) > maxBuildValue || total > maxBuildValues {
			return nil, projectFailure("The settings and the `env` of " + manifest.ProjectFile + " are too big to give to the build. " + name + " takes it over the limit")
		}
		out = append(out, v)
	}
	return out, nil
}

// secretValues is the secret ones, for the log to hide.
func secretValues(values []builder.Value) []string {
	var out []string
	for _, v := range values {
		if v.Secret {
			out = append(out, v.Value)
		}
	}
	return out
}

// mountsSecret reports whether a Dockerfile may mount a secret in a step. The
// value of one is not in BuildKit's cache key, and the apps of one user share
// the cache. So such a step could come from the cache with an older secret, or
// with one of another app. Its build runs every step again. A secret that is a
// build argument is in the key.
func mountsSecret(dockerfile []byte) bool {
	d := bytes.ToLower(dockerfile)
	return bytes.Contains(d, []byte("--mount")) && bytes.Contains(d, []byte("secret"))
}
