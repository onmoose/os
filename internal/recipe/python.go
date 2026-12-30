package recipe

import (
	"bytes"
	"encoding/binary"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

type python struct {
	deps      map[string]bool
	pyproject bool // the dependencies come from pyproject.toml
	poetry    bool // they are Poetry's, which moose cannot read yet
	requires  string
}

// utf8Text reads a file that Windows may have written as UTF-16, as
// `pip freeze >` does there.
func utf8Text(b []byte) string {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(b, []byte{0xff, 0xfe}):
		order = binary.LittleEndian
	case bytes.HasPrefix(b, []byte{0xfe, 0xff}):
		order = binary.BigEndian
	default:
		return string(bytes.TrimPrefix(b, bom))
	}
	units := make([]uint16, (len(b)-2)/2)
	for i := range units {
		units[i] = order.Uint16(b[2+2*i:])
	}
	return string(utf16.Decode(units))
}

var requirement = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)`)

func (p *python) add(line string) {
	if m := requirement.FindStringSubmatch(line); m != nil {
		p.deps[strings.ReplaceAll(strings.ToLower(m[1]), "_", "-")] = true
	}
}

var (
	projectTable = regexp.MustCompile(`(?m)^\[project\][ \t\r]*$`)
	nextTable    = regexp.MustCompile(`(?m)^\[`)
	depsKey      = regexp.MustCompile(`(?m)^dependencies[ \t]*=[ \t]*\[`)
	requiresKey  = regexp.MustCompile(`(?m)^requires-python[ \t]*=[ \t]*["']([^"'\n]*)`)
	poetryTable  = regexp.MustCompile(`(?m)^\[tool\.poetry\.dependencies\]`)
)

// tomlStrings is the strings of a TOML array, from just after its "[".
func tomlStrings(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case ']':
			return out
		case '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case '"', '\'':
			end := strings.IndexByte(s[i+1:], c)
			if end < 0 {
				return out
			}
			out = append(out, s[i+1:i+1+end])
			i += end + 1
		}
	}
	return out
}

// readPython reads what a folder says it needs, nil when it is not a Python
// project.
func readPython(root *os.Root) (*python, error) {
	reqs, err := read(root, "requirements.txt")
	if err != nil {
		return nil, err
	}
	toml, err := read(root, "pyproject.toml")
	if err != nil {
		return nil, err
	}
	p := &python{deps: map[string]bool{}}
	// Only the [project] table is read, so no TOML library is needed.
	var table string
	if at := projectTable.FindIndex(toml); at != nil {
		table = string(toml[at[1]:])
		if end := nextTable.FindStringIndex(table); end != nil {
			table = table[:end[0]]
		}
	}
	if m := requiresKey.FindStringSubmatch(table); m != nil {
		p.requires = m[1]
	}
	if reqs != nil {
		for line := range strings.Lines(utf8Text(reqs)) {
			p.add(line)
		}
		return p, nil
	}
	if at := depsKey.FindStringIndex(table); at != nil {
		// An array can go past a line that starts with "[", so it is read from
		// the whole file.
		start := projectTable.FindIndex(toml)[1] + at[1]
		p.pyproject = true
		for _, d := range tomlStrings(string(toml[start:])) {
			p.add(d)
		}
		return p, nil
	}
	if poetryTable.Match(toml) {
		p.poetry = true
		return p, nil
	}
	// A pyproject.toml with only the settings of tools.
	return nil, nil
}

var (
	moduleName   = regexp.MustCompile(`^[A-Za-z_]\w*(\.[A-Za-z_]\w*)*$`)
	flaskObject  = regexp.MustCompile(`(?m)^([A-Za-z_]\w*)[ \t]*=[ \t]*Flask\(`)
	flaskFactory = regexp.MustCompile(`(?m)^def (create_app)\(`)
	apiObject    = regexp.MustCompile(`(?m)^([A-Za-z_]\w*)[ \t]*=[ \t]*FastAPI\(`)
	pythonApp    = regexp.MustCompile(`(?m)^(?:([A-Za-z_]\w*)[ \t]*=[ \t]*(?:Flask|FastAPI)\(|def create_app\()`)
	djangoModule = regexp.MustCompile(`DJANGO_SETTINGS_MODULE["'][ \t]*(?:,|\][ \t]*=)[ \t]*["']([^"'\n]*)["']`)
	wsgiSetting  = regexp.MustCompile(`(?m)^WSGI_APPLICATION[ \t]*=[ \t]*["']([^"'\n]*)["']`)
)

const maxPythonFiles = 200

// flaskFiles is where a Flask app is looked for, in order.
func flaskFiles(root *os.Root) []string {
	files := []string{"app.py", "main.py", "wsgi.py", "server.py", "web_app.py", "run.py"}
	entries, _ := fs.ReadDir(root.FS(), ".")
	for _, e := range entries {
		if len(files) == maxPythonFiles {
			break
		}
		if n := e.Name(); e.Type().IsRegular() && strings.HasSuffix(n, ".py") && !slices.Contains(files, n) {
			files = append(files, n)
		}
	}
	return append(files, "app/__init__.py")
}

// find is the module and the name of the first file that has re.
func find(root *os.Root, files []string, re *regexp.Regexp) (module, name string) {
	for _, f := range files {
		data, err := ReadPlainFile(root, f)
		if err != nil {
			continue
		}
		mod := strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(f, ".py"), "/__init__"), "/", ".")
		if m := re.FindSubmatch(data); m != nil && moduleName.MatchString(mod) {
			return mod, string(m[1])
		}
	}
	return "", ""
}

// django is the settings module and the WSGI app of a Django project.
func django(root *os.Root) (settings, target string, err error) {
	manage, err := read(root, "manage.py")
	if err != nil {
		return "", "", err
	}
	if m := djangoModule.FindSubmatch(manage); m != nil {
		settings = string(m[1])
	} else {
		// Some choose the module in code. The usual one is then the only
		// settings.py in a folder of the root.
		entries, _ := fs.ReadDir(root.FS(), ".")
		for _, e := range entries {
			if !e.IsDir() || !has(root, path.Join(e.Name(), "settings.py")) {
				continue
			}
			if settings != "" {
				return "", "", nil
			}
			settings = e.Name() + ".settings"
		}
	}
	if !moduleName.MatchString(settings) {
		return "", "", nil
	}
	file := strings.ReplaceAll(settings, ".", "/")
	data, err := ReadPlainFile(root, file+".py")
	if err != nil {
		data, _ = ReadPlainFile(root, path.Join(file, "__init__.py"))
	}
	wsgi := "wsgi.application"
	if pkg, _, ok := strings.Cut(settings, "."); ok {
		wsgi = pkg + "." + wsgi
	}
	if w := wsgiSetting.FindSubmatch(data); w != nil {
		wsgi = string(w[1])
	}
	i := strings.LastIndexByte(wsgi, '.')
	if i < 0 || !moduleName.MatchString(wsgi) {
		return "", "", nil
	}
	return settings, wsgi[:i] + ":" + wsgi[i+1:], nil
}

// app is the Python rules, false when none fits.
func (p *python) app(root *os.Root) (App, bool, error) {
	if p.poetry {
		return App{}, false, nil
	}
	a := App{Port: 8000, PyProject: p.pyproject, Python: p.version(root)}
	if p.deps["django"] && has(root, "manage.py") {
		settings, target, err := django(root)
		if err != nil || target == "" {
			return App{}, false, err
		}
		a.Kind, a.Settings, a.Module = Django, settings, target
		return a, true, nil
	}
	if p.deps["flask"] {
		files := flaskFiles(root)
		if mod, name := find(root, files, flaskObject); mod != "" {
			a.Kind, a.Module = Flask, mod+":"+name
			return a, true, nil
		}
		if mod, name := find(root, files, flaskFactory); mod != "" {
			a.Kind, a.Module = Flask, mod+":"+name+"()"
			return a, true, nil
		}
	}
	if p.deps["fastapi"] {
		if mod, name := find(root, []string{"main.py", "app.py", "app/main.py", "src/main.py"}, apiObject); mod != "" {
			a.Kind, a.Module = FastAPI, mod+":"+name
			return a, true, nil
		}
	}
	return App{}, false, nil
}

// defaultPython is not the newest: projects pin packages of a few years back,
// and many of those have no ready-made build for 3.13.
const defaultPython = "3.12"

var (
	pythonVersions = []string{"3.9", "3.10", "3.11", "3.12", "3.13", "3.14"}
	pythonNamed    = regexp.MustCompile(`^\s*(?:python-)?(3\.\d{1,2})(?:$|[.\s])`)
	pythonBelow    = regexp.MustCompile(`<(=?)\s*3\.(\d{1,2})`)
	pythonWant     = regexp.MustCompile(`(>=|~=|==)\s*(3\.\d{1,2})`)
)

func (p *python) version(root *os.Root) string {
	pinned, _ := ReadPlainFile(root, ".python-version")
	runtime, _ := ReadPlainFile(root, "runtime.txt")
	for _, file := range [][]byte{pinned, runtime} {
		if m := pythonNamed.FindSubmatch(file); m != nil {
			return pythonOr(string(m[1]))
		}
	}
	m := pythonWant.FindStringSubmatch(p.requires)
	if m == nil {
		return defaultPython
	}
	if m[1] == "==" {
		return pythonOr(m[2])
	}
	// The part after "3." is a number of its own.
	minor := func(v string) int { n, _ := strconv.Atoi(strings.TrimPrefix(v, "3.")); return n }
	var minors []int
	for _, v := range pythonVersions {
		minors = append(minors, minor(v))
	}
	return "3." + strconv.Itoa(inRange(minors, minor(defaultPython), minor(m[2]), upperBound(pythonBelow, p.requires)))
}

func pythonOr(v string) string {
	if slices.Contains(pythonVersions, v) {
		return v
	}
	return defaultPython
}
