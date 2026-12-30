package recipe

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
)

// Kind is how a project runs.
type Kind string

const (
	// Dockerfile is a project that brings its own, in the folder moose uses.
	Dockerfile Kind = "dockerfile"
	Node       Kind = "node"
	Nitro      Kind = "nitro"
	// Vite is a project whose build makes plain files, also one of Create React
	// App.
	Vite    Kind = "vite"
	HTML    Kind = "html"
	Flask   Kind = "flask"
	FastAPI Kind = "fastapi"
	Django  Kind = "django"
)

// App is what Detect found out about a project.
type App struct {
	Dir  string // the build context: "." or a folder, from the project's root
	Kind Kind
	Port int

	// Node, Nitro and Vite.
	Node            int
	PM              string // npm, pnpm, yarn or bun
	PMMajor         int    // 0 when the project does not say
	Build           bool   // there is a `build` script
	Next            bool   // Next.js, which can be built with no `build` script
	NoStart         bool   // Next.js with no `start` script
	Prisma, Migrate bool
	Bun             bool // the start script calls bun
	Python          string
	Module          string // what the Python server runs, such as app:app
	Settings        string // Django's settings module
	PyProject       bool   // the dependencies are in pyproject.toml
}

var (
	// ErrNeedStart: a Node or Python project that fits no rule.
	ErrNeedStart = errors.New("moose does not know how to start the project")
	// ErrUnsupported: moose cannot run this kind of project.
	ErrUnsupported = errors.New("moose cannot run this kind of project")
)

// Static reports whether the app is files behind moose's own web server, which
// always listens on the same port.
func (a App) Static() bool { return a.Kind == Vite || a.Kind == HTML }

const staticPort = 8080

// folderName is a subfolder moose takes as the build context. The name goes on
// to the builder, so it is kept to plain characters.
var folderName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

var skipped = []string{"node_modules", "docs", "examples", "test", "templates", "static"}

var markers = []string{"package.json", "requirements.txt", "pyproject.toml", "index.html", "Dockerfile"}

func marked(root *os.Root, dir string) bool {
	return slices.ContainsFunc(markers, func(m string) bool { return has(root, path.Join(dir, m)) })
}

// folder is dir, or the one folder below it that has a project.
func folder(root *os.Root, dir string) (string, error) {
	if marked(root, dir) {
		return dir, nil
	}
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return "", err
	}
	top, err := root.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer top.Close()
	// A Python app that does not say what it needs. A folder of it is not the
	// app.
	if mod, _ := find(top, flaskFiles(top), pythonApp); mod != "" || has(top, "manage.py") {
		return dir, nil
	}
	var found []string
	for _, e := range entries {
		// IsDir is false for a link to a folder.
		if !e.IsDir() || !folderName.MatchString(e.Name()) || slices.Contains(skipped, e.Name()) {
			continue
		}
		if sub := path.Join(dir, e.Name()); marked(root, sub) {
			found = append(found, sub)
		}
	}
	if len(found) != 1 {
		return "", ErrUnsupported
	}
	return found[0], nil
}

// Detect says how to run the project in the folder dir of root. dir is "." or a
// checked path inside the project. The first rule that fits wins.
func Detect(root *os.Root, dir string) (App, error) {
	dir, err := folder(root, dir)
	if err != nil {
		return App{}, err
	}
	sub, err := root.OpenRoot(dir)
	if err != nil {
		return App{}, err
	}
	defer sub.Close()
	if has(sub, "Dockerfile") {
		return App{Dir: dir, Kind: Dockerfile}, nil
	}
	pkg, err := readPackage(sub)
	if err != nil {
		return App{}, err
	}
	if pkg != nil && pkg.workspaces && pkg.scripts["start"] == "" {
		return App{}, ErrUnsupported
	}
	py, err := readPython(sub)
	if err != nil {
		return App{}, err
	}
	if py != nil {
		// A frontend of its own next to the backend: each project joins the two
		// in its own way.
		for _, f := range []string{"frontend", "client", "web", "ui"} {
			p, err := readPackage(sub, f)
			if err != nil {
				return App{}, err
			}
			if p != nil && p.scripts["build"] != "" {
				return App{}, ErrUnsupported
			}
		}
		a, ok, err := py.app(sub)
		if err != nil {
			return App{}, err
		}
		if ok {
			// Its pages need a build of their own, which the Python image
			// cannot do.
			if pkg != nil && pkg.scripts["build"] != "" {
				return App{}, ErrUnsupported
			}
			a.Dir = dir
			return a, nil
		}
		if py.poetry && pkg == nil {
			return App{}, ErrUnsupported
		}
	}
	if pkg != nil {
		if a, ok := pkg.app(sub); ok {
			a.Dir = dir
			return a, nil
		}
	}
	switch {
	case pkg != nil || py != nil && !py.poetry:
		return App{}, ErrNeedStart
	case has(sub, "index.html"):
		return App{Dir: dir, Kind: HTML, Port: staticPort}, nil
	}
	return App{}, ErrUnsupported
}
