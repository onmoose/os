package lifecycle

// What a user's own project says about itself (#688, APP_HOSTING.md # The
// contract): its moose.yml and its Dockerfile. The project is not trusted, so
// they are read through an os.Root, as plain files of at most 1 MB, and never
// through a link (internal/recipe).

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/recipe"
	"github.com/onmoose/os/internal/store"
)

// source is what the copy of a project says.
type source struct {
	*manifest.Project
	dockerfile []byte
	// app is set when the project has no Dockerfile. dockerfile is then empty
	// until writeDockerfile.
	app *recipe.App
	// values is set when the build starts (deployValues).
	values []store.InstanceConfig
}

func projectFailure(msg string) error { return &deployFailure{kind: DeployFailedProject, msg: msg} }

// readSource reads the copy at dir. folder is its name for the messages. A
// project with no Dockerfile gets src.app, which says what moose writes.
func readSource(dir, folder string) (source, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return source{}, mooseFault(err)
	}
	defer root.Close()

	s := source{Project: manifest.DefaultProject()}
	data, err := recipe.ReadPlainFile(root, manifest.ProjectFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return source{}, projectFailure(manifest.ProjectFile + " " + plainFileError(err))
	default:
		if s.Project, err = manifest.ParseProject(data); err != nil {
			return source{}, projectFailure(err.Error())
		}
	}
	if s.Context != "." {
		if fi, err := recipe.PlainPath(root, s.Context); err != nil || !fi.IsDir() {
			return source{}, projectFailure(fmt.Sprintf("%s: `context` names %q, which is not a folder in the project", manifest.ProjectFile, s.Context))
		}
	}
	// A Dockerfile that moose.yml names, or one in the root, wins over the rules.
	if _, err := root.Lstat(s.Dockerfile); !s.DockerfileSet && errors.Is(err, fs.ErrNotExist) {
		app, err := recipe.Detect(root, s.Context)
		if err != nil {
			return source{}, detectFailure(err, folder)
		}
		s.Context = app.Dir
		if app.Kind != recipe.Dockerfile {
			s.app = &app
			return s, nil
		}
		s.Dockerfile = path.Join(app.Dir, s.Dockerfile)
	}
	s.dockerfile, err = recipe.ReadPlainFile(root, s.Dockerfile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return source{}, &deployFailure{kind: DeployFailedNoDockerfile, msg: "There is no " + s.Dockerfile + " in " + folder + ". A Dockerfile tells moose how to build and run the app"}
	case err != nil:
		return source{}, &deployFailure{kind: DeployFailedNoDockerfile, msg: s.Dockerfile + " " + plainFileError(err)}
	}
	return s, nil
}

// detectFailure words why moose cannot write a Dockerfile for a project.
func detectFailure(err error, folder string) error {
	var fe *recipe.FileError
	switch {
	case errors.Is(err, recipe.ErrNeedStart):
		return &deployFailure{kind: DeployFailedNoDockerfile, msg: "moose cannot tell how to start the app in " + folder + " yet"}
	case errors.Is(err, recipe.ErrUnsupported):
		return &deployFailure{kind: DeployFailedNoDockerfile, msg: "moose does not know how to run what is in " + folder + " yet. It can run one app made with Node, one made with Python (Django, Flask or FastAPI), or plain web pages"}
	case errors.As(err, &fe):
		return projectFailure(fe.Name + " " + plainFileError(fe.Err))
	}
	return mooseFault(err)
}

// writeDockerfile writes moose's Dockerfile for src into the copy at dir, never
// into the user's folder, and makes src build from it. The project may have put
// anything under that name, so it is removed first, and every step stays inside
// the copy.
func writeDockerfile(dir string, src *source, values []builder.Value) error {
	var args, secrets []string
	for _, v := range values {
		if v.Arg {
			args = append(args, v.Name)
		}
		if v.Secret {
			secrets = append(secrets, v.Name)
		}
	}
	text, err := src.app.Dockerfile(args, secrets)
	if err != nil {
		return mooseFault(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return mooseFault(err)
	}
	defer root.Close()
	own, err := recipe.ReadPlainFile(root, path.Join(src.Context, ".dockerignore"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return projectFailure(".dockerignore " + plainFileError(err))
	}
	if err := root.RemoveAll(recipe.Dir); err != nil {
		return mooseFault(err)
	}
	if err := root.Mkdir(recipe.Dir, 0o755); err != nil {
		return mooseFault(err)
	}
	// The builder is another user, so the modes must not follow the umask.
	if err := root.Chmod(recipe.Dir, 0o755); err != nil {
		return mooseFault(err)
	}
	name := path.Join(recipe.Dir, "Dockerfile")
	for file, data := range map[string][]byte{name: text, name + ".dockerignore": src.app.Ignore(own)} {
		if err := root.WriteFile(file, data, 0o644); err != nil {
			return mooseFault(err)
		}
		if err := root.Chmod(file, 0o644); err != nil {
			return mooseFault(err)
		}
	}
	src.Dockerfile, src.dockerfile = name, text
	return nil
}

// plainFileError words why a file could not be read, with no path of the box.
func plainFileError(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return "cannot be read"
	}
	return err.Error()
}

// composeEnv is the env of a project as the generated compose file has it: the
// moose variables are left for compose to fill in, and every other "$" is
// escaped.
func composeEnv(env map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(env))
	for name, value := range env {
		v, err := manifest.MapEnv(value,
			func(ref string) (string, bool) {
				// The .env file has the data folder's path on the host.
				if ref == "MOOSE_DATA_DIR" {
					return manifest.BuiltDataDir, true
				}
				return "${" + ref + "}", true
			},
			func(s string) string { return strings.ReplaceAll(s, "$", "$$") })
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", name, err)
		}
		out[name] = v
	}
	return out, nil
}

// builtServices is the databases a publish asks for, each with the version the
// app's database already has. grants are the app's databases, also the ones an
// earlier version used and this one does not: those are kept, and connected
// again when their name comes back.
func builtServices(declared map[string]manifest.ServiceDep, grants []store.ServiceGrant) (map[string]manifest.ServiceDep, error) {
	// moose runs Valkey for redis, so a grant says valkey.
	engine := func(kind string) string {
		if manifest.IsRedis(kind) {
			return "redis"
		}
		return kind
	}
	out := map[string]manifest.ServiceDep{}
	for _, name := range sortedServiceKeys(declared) {
		dep := declared[name]
		i := slices.IndexFunc(grants, func(g store.ServiceGrant) bool { return g.LogicalName == name })
		switch {
		case i >= 0 && engine(grants[i].Kind) != engine(dep.Type):
			return nil, projectFailure(fmt.Sprintf("%s: `services`: %q is this app's %s database, and it cannot become %s. Give the new one another name",
				manifest.ProjectFile, name, engine(grants[i].Kind), engine(dep.Type)))
		case i >= 0:
			if !manifest.IsRedis(dep.Type) {
				dep.Version = grants[i].Version
			}
		default:
			// A new name for an engine the app has would start it empty.
			for _, g := range grants {
				if engine(g.Kind) == engine(dep.Type) {
					return nil, projectFailure(fmt.Sprintf("%s: `services`: this app's %s database is named %q, not %q. Keep the name, or the app would start with an empty database",
						manifest.ProjectFile, engine(g.Kind), g.LogicalName, name))
				}
			}
		}
		out[name] = dep
	}
	return out, nil
}

// appEnv is the env of a built app: the project's own, and the usual names for
// the address of each database, unless the project sets them.
func appEnv(env map[string]string, services map[string]manifest.ServiceDep) map[string]string {
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	for name, dep := range services {
		usual := "DATABASE_URL"
		if manifest.IsRedis(dep.Type) {
			usual = "REDIS_URL"
		}
		if _, ok := out[usual]; !ok {
			out[usual] = "${MOOSE_SERVICE_" + strings.ToUpper(name) + "_DSN}"
		}
	}
	return out
}

// deployValues is the values a publish is made with: what the owner typed, and
// the defaults of moose.yml for what they did not. Each goes to the app under
// its own name, where it wins over `env`.
func deployValues(src source, typed []store.InstanceConfig) []store.InstanceConfig {
	declared := map[string]manifest.ConfigField{}
	for _, f := range src.Config {
		declared[f.AppEnv] = f
	}
	var out []store.InstanceConfig
	have := map[string]bool{}
	for _, v := range typed {
		v.Secret = v.Secret || declared[v.AppEnv].Secret
		out, have[v.AppEnv] = append(out, v), true
	}
	for _, f := range src.Config {
		if f.Default != "" && !have[f.AppEnv] {
			out = append(out, store.InstanceConfig{AppEnv: f.AppEnv, Value: f.Default})
		}
	}
	slices.SortFunc(out, func(a, b store.InstanceConfig) int { return strings.Compare(a.AppEnv, b.AppEnv) })
	return out
}

// configFields is how the manifest of a built app names its values.
func configFields(values []store.InstanceConfig) []manifest.ConfigField {
	var out []manifest.ConfigField
	for _, v := range values {
		out = append(out, manifest.ConfigField{AppEnv: v.AppEnv, Title: v.AppEnv, Description: v.AppEnv, Secret: v.Secret, Type: "text"})
	}
	return out
}

// valuesBack makes instance_config the values of the earlier version again, on
// the way back to it.
func (m *Manager) valuesBack(id, version string) error {
	n, err := strconv.Atoi(version)
	if err != nil {
		return fmt.Errorf("read the earlier version %q: %w", version, err)
	}
	values, err := m.store.GetDeploySettings(id, n)
	if errors.Is(err, store.ErrNotFound) {
		slog.Warn("the values of the earlier version are gone", "instance_id", id, "version", version)
		values, err = nil, nil
	}
	if err != nil {
		return err
	}
	return m.store.SetInstanceConfig(id, values)
}

// needsInput ends a publish before its build: the app needs values that only
// the owner has.
type needsInput struct{ missing []store.MissingSetting }

func (e *needsInput) Error() string { return "some settings have no value" }

// checkInput says which required entries of `config` have no value, from the
// owner or from `env`.
func checkInput(src source, typed []store.InstanceConfig) error {
	have := appEnv(src.Env, src.Services)
	for _, v := range typed {
		have[v.AppEnv] = v.Value
	}
	var missing []store.MissingSetting
	for _, f := range src.Config {
		if _, ok := have[f.AppEnv]; f.Required && !ok {
			missing = append(missing, store.MissingSetting{Name: f.AppEnv, Title: f.Title, Description: f.Description, Secret: f.Secret})
		}
	}
	if missing != nil {
		return &needsInput{missing}
	}
	return nil
}
