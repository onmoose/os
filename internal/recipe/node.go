package recipe

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type packageJSON struct {
	scripts        map[string]string
	deps           map[string]bool // dependencies and devDependencies
	engine         string          // engines.node
	packageManager string
	workspaces     bool
}

var bom = []byte("\xef\xbb\xbf")

// readPackage reads the package.json of a folder, nil when there is none.
func readPackage(root *os.Root, dir ...string) (*packageJSON, error) {
	name := path.Join(append(dir, "package.json")...)
	data, err := read(root, name)
	if err != nil || data == nil {
		return nil, err
	}
	// Read loosely: npm itself takes values of other kinds here.
	var w map[string]any
	if err := json.Unmarshal(bytes.TrimPrefix(data, bom), &w); err != nil {
		return nil, &FileError{Name: name, Err: errors.New("is not valid JSON")}
	}
	object := func(v any) map[string]any { m, _ := v.(map[string]any); return m }
	text := func(v any) string { s, _ := v.(string); return s }
	p := &packageJSON{scripts: map[string]string{}, deps: map[string]bool{}, engine: text(object(w["engines"])["node"]),
		packageManager: text(w["packageManager"]), workspaces: w["workspaces"] != nil}
	for name, v := range object(w["scripts"]) {
		p.scripts[name] = strings.TrimSpace(text(v))
	}
	for _, key := range []string{"dependencies", "devDependencies"} {
		for name := range object(w[key]) {
			p.deps[name] = true
		}
	}
	// pnpm keeps other settings in this file too.
	if ws, err := ReadPlainFile(root, path.Join(append(dir, "pnpm-workspace.yaml")...)); err == nil && packagesKey.Match(ws) {
		p.workspaces = true
	}
	return p, nil
}

var (
	packagesKey = regexp.MustCompile(`(?m)^packages[ \t]*:`)
	// Commands that serve a page only while it is being written.
	devStart = regexp.MustCompile(`^(vite|react-scripts start|ng serve|webpack serve)(\s|$)`)
	portFlag = regexp.MustCompile(`(?:^|\s)(?:-p|--port)(?:\s+|=)(\d{1,5})(?:\s|$)`)
)

func (p *packageJSON) any(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return p.deps[n] })
}

var (
	nitroDeps  = []string{"@tanstack/react-start", "@tanstack/solid-start", "@tanstack/start", "nuxt", "nitro"}
	serverDeps = []string{"express", "fastify", "koa", "hono", "@nestjs/core", "@sveltejs/kit", "@react-router/dev", "astro"}
)

func (p *packageJSON) server() bool {
	if p.any(serverDeps...) || p.any(nitroDeps...) || p.any("next") {
		return true
	}
	for name := range p.deps {
		if strings.HasPrefix(name, "@remix-run/") {
			return true
		}
	}
	return false
}

// app is the Node rules, false when none fits.
func (p *packageJSON) app(root *os.Root) (App, bool) {
	start := p.scripts["start"]
	real := start != "" && !devStart.MatchString(start)
	a := App{Kind: Node, Port: 3000, Build: p.scripts["build"] != ""}
	switch {
	case p.any("next"):
		a.Next, a.NoStart = true, start == ""
	case p.any(nitroDeps...) && !real:
		a.Kind = Nitro
	case real:
	case (p.any("vite") && has(root, "index.html") || p.any("react-scripts") && a.Build) && !p.server():
		a.Kind, a.Port = Vite, staticPort
	default:
		return App{}, false
	}
	if a.Kind == Node {
		if m := portFlag.FindStringSubmatch(start); m != nil {
			if n, _ := strconv.Atoi(m[1]); n > 0 && n <= 65535 {
				a.Port = n
			}
		}
	}
	a.Node = p.nodeVersion(root)
	a.PM, a.PMMajor = p.manager(root)
	a.Bun = a.Kind == Node && strings.HasPrefix(start, "bun ")
	a.Prisma = p.any("prisma", "@prisma/client")
	if a.Prisma {
		fi, err := PlainPath(root, "prisma/migrations")
		a.Migrate = err == nil && fi.IsDir()
	}
	return a, true
}

const defaultNode = 24

var (
	nodeVersions = []int{18, 20, 22, 24, 26}
	// The first version of what a project asks for.
	nodeBelow = regexp.MustCompile(`<(=?)\s*v?(\d{1,3})`)
	nodeWant  = regexp.MustCompile(`^\s*(>=|\^|~|=)?\s*v?(\d{1,3})(?:$|[.\s|,<])`)
)

// upperBound is the first version that a range such as ">=20 <22" leaves out, 0
// when it has none.
func upperBound(re *regexp.Regexp, want string) int {
	m := re.FindStringSubmatch(want)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[2])
	if m[1] == "=" {
		n++
	}
	return n
}

// inRange is the default version when it is from low up to, not including,
// below, or else the version nearest to it that is.
func inRange(versions []int, def, low, below int) int {
	best := 0
	for _, v := range versions {
		if v < low || below > 0 && v >= below {
			continue
		}
		if v <= def || best == 0 {
			best = v
		}
	}
	return cmp.Or(best, def)
}

func (p *packageJSON) nodeVersion(root *os.Root) int {
	nvmrc, _ := ReadPlainFile(root, ".nvmrc")
	nodeFile, _ := ReadPlainFile(root, ".node-version")
	for _, want := range []string{string(nvmrc), string(nodeFile), p.engine} {
		m := nodeWant.FindStringSubmatch(want)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		if m[1] == ">=" {
			return inRange(nodeVersions, defaultNode, n, upperBound(nodeBelow, want))
		}
		if slices.Contains(nodeVersions, n) {
			return n
		}
		return defaultNode
	}
	return defaultNode
}

var managerField = regexp.MustCompile(`^(npm|pnpm|yarn|bun)@(\d{1,3})(?:$|[.+-])`)

// manager is the package manager, and its major version when the project names
// one. Many projects have several lock files, so the order matters.
func (p *packageJSON) manager(root *os.Root) (string, int) {
	if m := managerField.FindStringSubmatch(p.packageManager); m != nil {
		major, _ := strconv.Atoi(m[2])
		return m[1], major
	}
	for _, l := range []struct{ file, pm string }{
		{"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"package-lock.json", "npm"}, {"bun.lock", "bun"}, {"bun.lockb", "bun"},
	} {
		if !has(root, l.file) {
			continue
		}
		// Yarn 2 and later write this into their lock file.
		if l.pm == "yarn" && berryLock(root) {
			return l.pm, 4
		}
		return l.pm, 0
	}
	return "npm", 0
}

func berryLock(root *os.Root) bool {
	f, err := PlainPath(root, "yarn.lock")
	if err != nil || !f.Mode().IsRegular() {
		return false
	}
	r, err := root.Open("yarn.lock")
	if err != nil {
		return false
	}
	defer r.Close()
	head := make([]byte, 1024) // a lock file can be over 1 MB
	n, _ := r.Read(head)
	return bytes.Contains(head[:n], []byte("__metadata:"))
}
