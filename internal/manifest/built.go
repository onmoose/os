package manifest

import (
	"maps"
	"slices"

	"gopkg.in/yaml.v3"
)

// Built is an app moose built from its owner's own files (#727, APP_HOSTING.md #
// The app it makes).
type Built struct {
	ID      string // the instance id
	Name    string
	Version string // the deploy number
	Image   string // the name of the built image; the override pins it by ID
	Port    int
	// RootStart says the image starts as root, so it needs the caps tier. An
	// image that names its own user runs as that user.
	RootStart bool
	// What the project's moose.yml adds. Env is already in compose's own
	// words, with every "$" that is plain text escaped.
	Env      map[string]string
	Secrets  []Secret
	Services map[string]ServiceDep
	// Config is the values this version is made with, by name. The values
	// themselves are not in the manifest.
	Config []ConfigField
}

// builtService is the one service of a built app.
const builtService = "app"

// BuiltDataDir is where a built app keeps its files. Every deploy keeps them.
const BuiltDataDir = "/moose/data"

// SynthesizeBuilt makes the manifest and the compose file of a built app, the way
// Synthesize does for a pasted compose.
func SynthesizeBuilt(b Built) (*Manifest, []byte, error) {
	compose, err := yaml.Marshal(map[string]any{"services": map[string]any{builtService: map[string]any{
		"image":       b.Image,
		"volumes":     []string{"./data:" + BuiltDataDir},
		"environment": builtEnv(b.Env),
	}}})
	if err != nil {
		return nil, nil, err
	}
	man, _, err := Synthesize(b.Name, compose, builtService, b.Port, Permissions{Internet: true})
	if err != nil {
		return nil, nil, err
	}
	man.ID, man.Version = BuiltID(b.ID), b.Version
	man.Secrets, man.Services = slices.Clone(b.Secrets), maps.Clone(b.Services)
	man.Config = slices.Clone(b.Config)
	man.RootSetup, man.ImageUser = b.RootStart, !b.RootStart
	// Public stays off until the app domain is on the Public Suffix List and
	// moose can take an app down (APP_HOSTING.md # Public URLs and the app
	// domain). Every deploy writes this again, so that change reaches an app
	// with its next publish.
	man.Access.OwnerOnly = true
	return man, compose, man.validate()
}

// builtEnv is the environment of a built app: the project's own, and what moose
// always gives. A project cannot name a MOOSE_ variable.
func builtEnv(project map[string]string) map[string]string {
	env := map[string]string{"MOOSE_APP_URL": "${MOOSE_APP_URL}", "MOOSE_DATA_DIR": BuiltDataDir}
	maps.Copy(env, project)
	return env
}

// BuiltID is the manifest id of a built app. No catalog app has it, so two
// folders with one name, or a store app with that name, never mix.
func BuiltID(instanceID string) string { return "built-" + instanceID }

// Slug is the slug a name gives, "" when it has no usable characters.
func Slug(name string) string { return slugify(name) }
