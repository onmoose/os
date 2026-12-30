package recipe

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"
)

// project makes a folder with these files. A name that ends in "/" is a folder.
func project(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if strings.HasSuffix(name, "/") {
			err = os.MkdirAll(p, 0o755)
		} else {
			err = os.WriteFile(p, []byte(content), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

type files = map[string]string

const (
	nextPkg = `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`
	manage  = `os.environ.setdefault("DJANGO_SETTINGS_MODULE", "shop.settings")`
)

func node(kind Kind, port int) App {
	return App{Dir: ".", Kind: kind, Port: port, Node: 24, PM: "npm"}
}

func py(kind Kind, module string) App {
	return App{Dir: ".", Kind: kind, Port: 8000, Python: "3.12", Module: module}
}

func with(a App, change func(*App)) App { change(&a); return a }

func TestDetect(t *testing.T) {
	built := func(a *App) { a.Build = true }
	next := func(a *App) { a.Build, a.Next = true, true }
	for name, c := range map[string]struct {
		files files
		want  App
		err   error
	}{
		"next": {files: files{"package.json": nextPkg}, want: with(node(Node, 3000), next)},
		"next with no start": {files: files{"package.json": `{"dependencies":{"next":"16"}}`},
			want: with(node(Node, 3000), func(a *App) { a.Next, a.NoStart = true, true })},
		"tanstack": {files: files{"package.json": `{"scripts":{"build":"vite build"},"dependencies":{"@tanstack/react-start":"1"},"devDependencies":{"vite":"7"}}`},
			want: with(node(Nitro, 3000), built)},
		"nuxt with a dev start":      {files: files{"package.json": `{"scripts":{"start":"vite"},"dependencies":{"nuxt":"4"}}`}, want: node(Nitro, 3000)},
		"nitro with a real start":    {files: files{"package.json": `{"scripts":{"start":"node s.js"},"dependencies":{"nitro":"3"}}`}, want: node(Node, 3000)},
		"a start script with a port": {files: files{"package.json": `{"scripts":{"start":"serve --port=4000"}}`}, want: node(Node, 4000)},
		"a port that is none":        {files: files{"package.json": `{"scripts":{"start":"serve -p 70000"}}`}, want: node(Node, 3000)},
		"vite-node is a server":      {files: files{"package.json": `{"scripts":{"start":"vite-node s.ts"}}`}, want: node(Node, 3000)},
		"vite": {files: files{"package.json": `{"scripts":{"build":"vite build","start":"vite"},"devDependencies":{"vite":"7"}}`, "index.html": ""},
			want: with(node(Vite, 8080), built)},
		"create react app": {files: files{"package.json": `{"scripts":{"build":"react-scripts build","start":"react-scripts start"},"dependencies":{"react-scripts":"5"}}`, "public/index.html": ""},
			want: with(node(Vite, 8080), built)},
		"django picks its settings in code": {files: files{"requirements.txt": "django", "manage.py": `os.environ.setdefault("DJANGO_SETTINGS_MODULE", module)`, "shop/settings.py": "", "shop/production.py": ""},
			want: with(py(Django, "shop.wsgi:application"), func(a *App) { a.Settings = "shop.settings" })},
		"django with two settings": {files: files{"requirements.txt": "django", "manage.py": "", "a/settings.py": "", "b/settings.py": ""}, err: ErrNeedStart},
		"vite with a server":       {files: files{"package.json": `{"dependencies":{"express":"5"},"devDependencies":{"vite":"7"}}`, "index.html": ""}, err: ErrNeedStart},
		"vite with remix":          {files: files{"package.json": `{"dependencies":{"@remix-run/node":"2","vite":"7"}}`, "index.html": ""}, err: ErrNeedStart},
		"only a dev start":         {files: files{"package.json": `{"scripts":{"start":"react-scripts start"}}`}, err: ErrNeedStart},
		"a byte order mark":        {files: files{"package.json": "\xef\xbb\xbf" + `{"scripts":{"start":"node ."}}`}, want: node(Node, 3000)},
		"prisma": {files: files{"package.json": `{"scripts":{"start":"node ."},"dependencies":{"@prisma/client":"7"}}`, "prisma/migrations/1/migration.sql": ""},
			want: with(node(Node, 3000), func(a *App) { a.Prisma, a.Migrate = true, true })},
		"prisma with no migrations": {files: files{"package.json": `{"scripts":{"start":"node ."},"devDependencies":{"prisma":"7"}}`},
			want: with(node(Node, 3000), func(a *App) { a.Prisma = true })},

		"django": {files: files{"manage.py": manage, "requirements.txt": "Django>=5\n", "shop/settings.py": `WSGI_APPLICATION = "shop.web.app"`},
			want: with(py(Django, "shop.web:app"), func(a *App) { a.Settings = "shop.settings" })},
		"django with no wsgi line": {files: files{"manage.py": manage, "requirements.txt": "django", "shop/settings/__init__.py": ""},
			want: with(py(Django, "shop.wsgi:application"), func(a *App) { a.Settings = "shop.settings" })},
		"django with a strange module": {files: files{"manage.py": `os.environ["DJANGO_SETTINGS_MODULE"] = "a; rm -rf /"`, "requirements.txt": "django"}, err: ErrNeedStart},
		"flask": {files: files{"requirements.txt": "Flask==3\ngunicorn\n", "web_app.py": "import x\nserver = Flask(__name__)\n"},
			want: py(Flask, "web_app:server")},
		"flask in another file":         {files: files{"requirements.txt": "flask", "site.py": "app = Flask(__name__)"}, want: py(Flask, "site:app")},
		"a flask factory":               {files: files{"requirements.txt": "flask", "app/__init__.py": "def create_app():\n  pass"}, want: py(Flask, "app:create_app()")},
		"a file name that is no module": {files: files{"requirements.txt": "flask", "a';id;'.py": "app = Flask(__name__)"}, err: ErrNeedStart},
		"flask-cors is not flask":       {files: files{"requirements.txt": "flask-cors", "app.py": "app = Flask(__name__)"}, err: ErrNeedStart},
		"fastapi":                       {files: files{"requirements.txt": "fastapi[standard]>=0.1", "app/main.py": "api = FastAPI()"}, want: py(FastAPI, "app.main:api")},
		"pyproject": {files: files{"pyproject.toml": "[project]\nrequires-python = \">=3.11\"\ndependencies = [\n  \"uvicorn[standard]\", # ]\n  'fastapi',\n]\n", "main.py": "app = FastAPI()"},
			want: with(py(FastAPI, "main:app"), func(a *App) { a.PyProject = true })},
		"poetry":                 {files: files{"pyproject.toml": "[tool.poetry.dependencies]\nflask = \"*\"\n", "app.py": "app = Flask(__name__)"}, err: ErrUnsupported},
		"a tool's pyproject":     {files: files{"pyproject.toml": "[tool.ruff]\n", "index.html": ""}, want: App{Dir: ".", Kind: HTML, Port: 8080}},
		"python with no rule":    {files: files{"requirements.txt": "requests", "index.html": ""}, err: ErrNeedStart},
		"python with a node app": {files: files{"requirements.txt": "requests", "package.json": nextPkg}, want: with(node(Node, 3000), next)},

		"html":     {files: files{"index.html": "", "style.css": ""}, want: App{Dir: ".", Kind: HTML, Port: 8080}},
		"nothing":  {files: files{"main.go": ""}, err: ErrUnsupported},
		"own file": {files: files{"Dockerfile": ""}, want: App{Dir: ".", Kind: Dockerfile}},

		"one subfolder": {files: files{"my-app/index.html": "", "docs/index.html": "", ".x/index.html": "", "test/package.json": "", "README.md": ""},
			want: App{Dir: "my-app", Kind: HTML, Port: 8080}},
		"a subfolder with its own Dockerfile": {files: files{"web/Dockerfile": ""}, want: App{Dir: "web", Kind: Dockerfile}},
		"two apps":                            {files: files{"frontend/package.json": nextPkg, "backend/requirements.txt": "flask"}, err: ErrUnsupported},
		"a strange folder name":               {files: files{"my app/index.html": ""}, err: ErrUnsupported},
		"python with pages to build":          {files: files{"requirements.txt": "flask", "app.py": "app = Flask(__name__)", "package.json": `{"scripts":{"build":"tailwindcss"}}`}, err: ErrUnsupported},
		"python with no requirements":         {files: files{"app.py": "app = Flask(__name__)", "pages/index.html": ""}, err: ErrUnsupported},
		"a script next to an app":             {files: files{"generate.py": "print()", "web/package.json": nextPkg}, want: with(node(Node, 3000), func(a *App) { a.Dir = "web"; next(a) })},
		"only templates":                      {files: files{"templates/index.html": "", "static/index.html": ""}, err: ErrUnsupported},
		"python with a frontend": {files: files{"requirements.txt": "flask", "app.py": "app = Flask(__name__)", "frontend/package.json": `{"scripts":{"build":"vite build"}}`},
			err: ErrUnsupported},
		"workspaces":                   {files: files{"package.json": `{"workspaces":["a"],"scripts":{"build":"x"}}`}, err: ErrUnsupported},
		"pnpm workspaces":              {files: files{"package.json": `{}`, "pnpm-workspace.yaml": "packages:\n - a\n"}, err: ErrUnsupported},
		"pnpm settings":                {files: files{"package.json": `{"scripts":{"start":"node ."}}`, "pnpm-workspace.yaml": "onlyBuiltDependencies: [x]\n"}, want: with(node(Node, 3000), func(a *App) {})},
		"workspaces with a root start": {files: files{"package.json": `{"workspaces":["a"],"scripts":{"start":"node ."}}`}, want: node(Node, 3000)},
	} {
		got, err := Detect(project(t, c.files), ".")
		if !errors.Is(err, c.err) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, %v\nwant %+v, %v", name, got, err, c.want, c.err)
		}
	}
	// The folder moose.yml names is where it starts.
	got, err := Detect(project(t, files{"web/site/index.html": "", "package.json": nextPkg}), "web")
	if err != nil || got.Dir != "web/site" || got.Kind != HTML {
		t.Errorf("under a context: %+v, %v", got, err)
	}
}

func TestVersionsAndManagers(t *testing.T) {
	for want, c := range map[int][]files{
		18: {{".nvmrc": "v18.20.1\n"}, {".node-version": "18"}, {"engines": "^18 || ^20"}},
		20: {{".nvmrc": "20", ".node-version": "22"}, {"engines": "20.x"}, {".nvmrc": "lts/*", ".node-version": "20.1.0"}},
		22: {{"engines": "~22.1"}, {"engines": ">= 20.9.0 <23"}, {"engines": ">=18 <=22"}},
		24: {{}, {"engines": ">=18"}, {".nvmrc": "16"}, {".nvmrc": "23"}, {"engines": "*"}, {".nvmrc": "99999"}},
		26: {{".nvmrc": "26"}, {"engines": ">=26"}, {"engines": ">=25"}},
	} {
		for _, f := range c {
			f["package.json"] = `{"scripts":{"start":"node ."},"engines":{"node":"` + f["engines"] + `"}}`
			delete(f, "engines")
			if a, err := Detect(project(t, f), "."); err != nil || a.Node != want {
				t.Errorf("node %v: %d, %v, want %d", f, a.Node, err, want)
			}
		}
	}
	for _, c := range []struct {
		field string
		locks files
		pm    string
		major int
		bun   bool
	}{
		{pm: "npm"},
		{locks: files{"pnpm-lock.yaml": "", "yarn.lock": "", "package-lock.json": "", "bun.lock": ""}, pm: "pnpm"},
		{locks: files{"yarn.lock": "", "package-lock.json": ""}, pm: "yarn"},
		{locks: files{"yarn.lock": "# yarn\n\n__metadata:\n  version: 8\n"}, pm: "yarn", major: 4},
		{locks: files{"package-lock.json": "", "bun.lockb": ""}, pm: "npm"},
		{locks: files{"bun.lockb": ""}, pm: "bun"},
		{locks: files{"bun.lock": ""}, pm: "bun"},
		{field: "pnpm@9.1.0+sha512.abc", locks: files{"yarn.lock": ""}, pm: "pnpm", major: 9},
		{field: "evil@1 && id", pm: "npm"},
	} {
		f := files{"package.json": `{"scripts":{"start":"node ."},"packageManager":"` + c.field + `"}`}
		for k, v := range c.locks {
			f[k] = v
		}
		if a, err := Detect(project(t, f), "."); err != nil || a.PM != c.pm || a.PMMajor != c.major || a.Bun != c.bun {
			t.Errorf("manager %+v: %+v, %v", c, a, err)
		}
	}
	for want, f := range map[string][]files{
		"3.9":  {{".python-version": "3.9.18\n"}},
		"3.10": {{"runtime.txt": "python-3.10.2"}, {".python-version": "3.10", "runtime.txt": "python-3.12"}},
		"3.11": {{"pyproject.toml": "[project]\nrequires-python = \">=3.9,<3.12\"\n"}, {"pyproject.toml": "[project]\nrequires-python = \"==3.11.*\"\n"}},
		"3.12": {{}, {".python-version": "3.8"}, {".python-version": "pypy"}, {"pyproject.toml": "[project]\nrequires-python = \">=3.9\"\n"}},
		"3.13": {{"pyproject.toml": "[project]\nrequires-python = \">=3.13,<4\"\n"}},
	} {
		for _, c := range f {
			c["requirements.txt"], c["app.py"] = "flask", "app = Flask(__name__)"
			if a, err := Detect(project(t, c), "."); err != nil || a.Python != want {
				t.Errorf("python %v: %s, %v, want %s", c, a.Python, err, want)
			}
		}
	}
	// As `pip freeze >` writes it on Windows.
	wide := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune("Flask==3.1\r\n")) {
		wide = binary.LittleEndian.AppendUint16(wide, u)
	}
	if a, err := Detect(project(t, files{"requirements.txt": string(wide), "app.py": "app = Flask(__name__)"}), "."); err != nil || a.Kind != Flask {
		t.Errorf("utf-16: %+v, %v", a, err)
	}
}

func TestDetectHostileProjects(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte(nextPkg), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(p string) error{
		"a link":   func(p string) error { return os.Symlink(outside, p) },
		"a pipe":   func(p string) error { return syscall.Mkfifo(p, 0o644) },
		"a folder": func(p string) error { return os.Mkdir(p, 0o755) },
		"too big": func(p string) error {
			return os.WriteFile(p, []byte(strings.Repeat(" ", 1<<20+1)), 0o644)
		},
		"broken": func(p string) error { return os.WriteFile(p, []byte("{"), 0o644) },
		"deep": func(p string) error {
			return os.WriteFile(p, []byte(strings.Repeat("[", 500_000)), 0o644)
		},
	} {
		for _, file := range []string{"package.json", "requirements.txt"} {
			if file == "requirements.txt" && (name == "broken" || name == "deep") {
				continue
			}
			root := project(t, files{"index.html": ""})
			if err := set(filepath.Join(root.Name(), file)); err != nil {
				t.Fatal(err)
			}
			var fe *FileError
			if a, err := Detect(root, "."); !errors.As(err, &fe) || fe.Name != file {
				t.Errorf("%s as %s: %+v, %v", name, file, a, err)
			}
		}
	}
	// A link to a folder is not a folder of the project.
	root := project(t, files{})
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(root.Name(), "web")); err != nil {
		t.Fatal(err)
	}
	if a, err := Detect(root, "."); !errors.Is(err, ErrUnsupported) {
		t.Errorf("a linked folder: %+v, %v", a, err)
	}
}
