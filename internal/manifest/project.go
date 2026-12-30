package manifest

// moose.yml is the optional file in the root of a user's own project (#688,
// APP_HOSTING.md # The contract). The project is not trusted: the file has a
// small type of its own, parsed strictly, with messages for the person who
// publishes. moose turns it into a manifest and a compose file (built.go).

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	// ProjectFile is the name of the file, in the project's root.
	ProjectFile = "moose.yml"
	// MaxProjectFile is the most moose reads of it, and of a Dockerfile.
	MaxProjectFile = 1 << 20

	maxProjectEntries = 100
)

// Project is what a moose.yml says. A project with no file gets DefaultProject.
type Project struct {
	Name       string // "" keeps the folder's name
	Port       int    // 0 is read from the image
	Dockerfile string // a path from the project's root
	// DockerfileSet says moose.yml names the Dockerfile.
	DockerfileSet bool
	Context       string // the folder the build sees, from the root
	Data          []string
	// Services are the databases, by the name moose.yml gives each.
	Services map[string]ServiceDep
	Secrets  []Secret
	Env      map[string]string
	Config   []ConfigField // Required is filled in
}

// DefaultProject is a project with no moose.yml.
func DefaultProject() *Project { return &Project{Dockerfile: "Dockerfile", Context: "."} }

// projectVersions is the version moose makes of each database. moose.yml names
// only the engine. An app keeps the version its database was made with.
var projectVersions = map[string]string{"postgres": "18", "mysql": "8.4", "mariadb": "11.4", "redis": "7", "valkey": "8"}

// IsRedis reports whether a service type is the redis one (moose runs Valkey).
func IsRedis(kind string) bool { return kind == "redis" || kind == "valkey" }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckSettingName checks a name for a value the user gives their app: an
// upper-case variable name that moose does not set itself.
func CheckSettingName(name string) error {
	switch {
	case !configEnvName.MatchString(name) || len(name) > 128:
		return fmt.Errorf("%q is not a name for a setting. Use capital letters, digits and _, such as API_KEY", name)
	case strings.HasPrefix(name, "MOOSE_") || reservedConfigEnv[name]:
		return fmt.Errorf("%s is set by moose or by the system, so it cannot be set here", name)
	}
	return nil
}

type stringList []string

func (l *stringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*l = stringList{n.Value}
		return nil
	}
	var s []string
	if err := n.Decode(&s); err != nil {
		return err
	}
	*l = s
	return nil
}

type projectWire struct {
	Moose      int               `yaml:"moose"`
	Name       string            `yaml:"name"`
	Port       int               `yaml:"port"`
	Dockerfile string            `yaml:"dockerfile"`
	Context    string            `yaml:"context"`
	Data       stringList        `yaml:"data"`
	Services   map[string]string `yaml:"services"`
	Secrets    []string          `yaml:"secrets"`
	Env        map[string]string `yaml:"env"`
	Config     []struct {
		AppEnv      string `yaml:"app_env"`
		Title       string `yaml:"title"`
		Description string `yaml:"description"`
		Secret      bool   `yaml:"secret"`
		Default     string `yaml:"default"`
		Required    *bool  `yaml:"required"`
	} `yaml:"config"`
}

// ParseProject reads a moose.yml. Its errors are for the person who publishes.
func ParseProject(data []byte) (*Project, error) {
	p, err := parseProject(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProjectFile, err)
	}
	return p, nil
}

func parseProject(data []byte) (*Project, error) {
	if len(data) > MaxProjectFile {
		return nil, errors.New("the file is bigger than 1 MB")
	}
	// Looked at as a tree first. An alias is refused, because a few of them can
	// grow into very much, and nothing here needs one.
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty. It needs at least the line `moose: 1`")
		}
		return nil, plainYAML(err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file must hold one document, with no `---` in it")
	}
	if hasAlias(&doc) {
		return nil, errors.New("moose does not read YAML aliases (`*name`)")
	}
	if len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
		for i := 0; i < len(doc.Content[0].Content); i += 2 {
			if k := doc.Content[0].Content[i].Value; k == "access" || k == "mount_source" {
				return nil, fmt.Errorf("moose cannot use `%s` yet. Remove it", k)
			}
		}
	}
	var w projectWire
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	if err := strict.Decode(&w); err != nil {
		return nil, plainYAML(err)
	}
	if w.Moose != 1 {
		return nil, errors.New("the file needs the line `moose: 1`")
	}

	p := DefaultProject()
	var err error
	if p.Name = strings.TrimSpace(w.Name); utf8.RuneCountInString(p.Name) > 60 || hasControl(p.Name) {
		return nil, errors.New("`name` can have up to 60 characters, on one line")
	}
	if p.Port = w.Port; p.Port < 0 || p.Port > 65535 {
		return nil, errors.New("`port` must be a number from 1 to 65535")
	}
	if w.Dockerfile != "" {
		if p.Dockerfile, err = projectPath("dockerfile", w.Dockerfile); err != nil {
			return nil, err
		}
		if p.Dockerfile == "." {
			return nil, errors.New("`dockerfile` must name a file")
		}
		p.DockerfileSet = true
	}
	if w.Context != "" {
		if p.Context, err = projectPath("context", w.Context); err != nil {
			return nil, err
		}
	}
	for _, d := range w.Data {
		clean := path.Clean(d)
		if !path.IsAbs(d) || clean == "/" || hasControl(d) || strings.ContainsAny(d, ":$") {
			return nil, fmt.Errorf("`data`: %q is not a folder moose can keep. Use a full path inside the app, such as /app/data", d)
		}
		p.Data = append(p.Data, clean)
	}

	// The same rules as a manifest has for these three.
	var m Manifest
	sql, redis := 0, 0
	for name, kind := range w.Services {
		version, ok := projectVersions[kind]
		if !ok {
			return nil, fmt.Errorf("`services`: %q is not a database moose has. Use postgres, mysql, mariadb or redis", kind)
		}
		if IsRedis(kind) {
			redis++
		} else {
			sql++
		}
		if m.Services == nil {
			m.Services = map[string]ServiceDep{}
		}
		m.Services[name] = ServiceDep{Type: kind, Version: version}
	}
	if sql > 1 || redis > 1 {
		return nil, errors.New("`services`: an app can have one SQL database and one redis")
	}
	for _, name := range w.Secrets {
		m.Secrets = append(m.Secrets, Secret{Name: name})
	}
	if len(w.Secrets) > maxProjectEntries || len(w.Env) > maxProjectEntries || len(w.Config) > maxProjectEntries || len(p.Data) > maxProjectEntries {
		return nil, fmt.Errorf("a list can have at most %d entries", maxProjectEntries)
	}
	if err := m.validateServices(); err != nil {
		return nil, err
	}
	if err := m.validateSecrets(); err != nil {
		return nil, err
	}
	p.Services, p.Secrets = m.Services, m.Secrets

	seen := map[string]bool{}
	for _, c := range w.Config {
		if err := CheckSettingName(c.AppEnv); err != nil {
			return nil, fmt.Errorf("`config`: %w", err)
		}
		if seen[c.AppEnv] {
			return nil, fmt.Errorf("`config`: %s is there twice", c.AppEnv)
		}
		seen[c.AppEnv] = true
		if c.Secret && c.Default != "" {
			return nil, fmt.Errorf("`config`: %s is a secret, so it cannot have a `default`", c.AppEnv)
		}
		if utf8.RuneCountInString(c.Title) > 100 || utf8.RuneCountInString(c.Description) > 500 {
			return nil, fmt.Errorf("`config`: the title or description of %s is too long", c.AppEnv)
		}
		p.Config = append(p.Config, ConfigField{
			AppEnv: c.AppEnv, Title: c.Title, Description: c.Description, Secret: c.Secret, Default: c.Default, Type: "text",
			Required: c.Default == "" && (c.Required == nil || *c.Required),
		})
	}

	for name, value := range w.Env {
		if !envName.MatchString(name) || strings.HasPrefix(name, "MOOSE_") || reservedConfigEnv[name] {
			return nil, fmt.Errorf("`env`: %q is not a name the project can set. moose and the system keep some names for themselves", name)
		}
		if strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("`env`: the value of %s has a zero byte", name)
		}
		if _, err := MapEnv(value, p.hasVar, func(s string) string { return s }); err != nil {
			return nil, fmt.Errorf("`env`: %s: %w", name, err)
		}
	}
	p.Env = w.Env
	return p, nil
}

// hasVar answers for a MOOSE_ variable this project's app has.
func (p *Project) hasVar(name string) (string, bool) {
	switch name {
	case "MOOSE_APP_URL", "MOOSE_DATA_DIR", "MOOSE_INSTANCE_ID":
		return "${" + name + "}", true
	}
	for _, s := range p.Secrets {
		if name == "MOOSE_SECRET_"+strings.ToUpper(s.Name) {
			return "${" + name + "}", true
		}
	}
	for key := range p.Services {
		rest, ok := strings.CutPrefix(name, "MOOSE_SERVICE_"+strings.ToUpper(key)+"_")
		if ok && slices.Contains([]string{"HOST", "PORT", "NAME", "USER", "PASSWORD", "DSN"}, rest) {
			return "${" + name + "}", true
		}
	}
	return "", false
}

// MapEnv rewrites an env value of a moose.yml. Each ${MOOSE_...} goes through
// ref, which says false for a variable the app does not have, and each other
// piece of text goes through lit. A "$" on its own is plain text.
func MapEnv(value string, ref func(name string) (string, bool), lit func(string) string) (string, error) {
	var out strings.Builder
	for {
		i := strings.IndexByte(value, '$')
		if i < 0 {
			out.WriteString(lit(value))
			return out.String(), nil
		}
		out.WriteString(lit(value[:i]))
		value = value[i:]
		if !strings.HasPrefix(value, "${") {
			if strings.HasPrefix(value, "$MOOSE_") {
				return "", errors.New("write a moose variable with braces, such as ${MOOSE_APP_URL}")
			}
			out.WriteString(lit("$"))
			value = value[1:]
			continue
		}
		end := strings.IndexByte(value, '}')
		if end < 0 {
			return "", errors.New("a `${` has no `}`")
		}
		to, ok := ref(value[2:end])
		if !ok {
			return "", errors.New("it names a variable the app does not have. It can use ${MOOSE_APP_URL}, ${MOOSE_DATA_DIR}, ${MOOSE_INSTANCE_ID}, and the ones of its own `secrets` and `services`")
		}
		out.WriteString(to)
		value = value[end+1:]
	}
}

// projectPath is a path inside the project.
func projectPath(field, p string) (string, error) {
	clean := path.Clean(p)
	if path.IsAbs(p) || clean == ".." || strings.HasPrefix(clean, "../") || hasControl(p) {
		return "", fmt.Errorf("`%s` must be a path inside the project", field)
	}
	return clean, nil
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

func hasAlias(n *yaml.Node) bool {
	return n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, hasAlias)
}

var (
	yamlValue = regexp.MustCompile("`[^`]*`")
	yamlField = regexp.MustCompile(`field (\S+) not found in type .*`)
)

// plainYAML keeps the line and drops the value and the Go names from a YAML
// error.
func plainYAML(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) || len(te.Errors) == 0 {
		return fmt.Errorf("the file is not valid YAML: %s", yamlValue.ReplaceAllString(strings.TrimPrefix(err.Error(), "yaml: "), "a value"))
	}
	msg := te.Errors[0]
	if m := yamlField.FindStringSubmatch(msg); m != nil {
		line, _, _ := strings.Cut(msg, ":")
		return fmt.Errorf("%s: moose does not know `%s`", line, m[1])
	}
	line, _, _ := strings.Cut(msg, ":")
	return fmt.Errorf("%s: this value has the wrong kind", line)
}
