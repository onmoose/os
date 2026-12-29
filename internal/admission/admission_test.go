package admission

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/onmoose/os/internal/manifest"
)

// TestCheckStructure is the table-driven core of the admission policy
// (APP_LIFECYCLE.md). Each row carries a compose snippet + the substrings the
// rejection message must contain (service name, field). validateSyntax is
// skipped here so the test stays hermetic — Check (with daemon) is exercised
// via integration lanes.
func TestCheckStructure(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr bool
		wantSub []string // substrings the error message must contain
	}{
		{
			name: "happy",
			yaml: `
services:
  web:
    image: nginx:1.27
`,
			wantErr: false,
		},
		{
			name: "ports rejected",
			yaml: `
services:
  web:
    image: nginx
    ports: ["8080:80"]
`,
			wantErr: true, wantSub: []string{`"web"`, "ports"},
		},
		{
			name: "privileged rejected",
			yaml: `
services:
  web:
    image: nginx
    privileged: true
`,
			wantErr: true, wantSub: []string{`"web"`, "privileged"},
		},
		{
			name: "cap_add rejected",
			yaml: `
services:
  web:
    image: nginx
    cap_add: [SYS_ADMIN]
`,
			wantErr: true, wantSub: []string{`"web"`, "cap_add"},
		},
		{
			name: "build rejected",
			yaml: `
services:
  web:
    image: nginx
    build: .
`,
			wantErr: true, wantSub: []string{`"web"`, "build"},
		},
		{
			name: "extends rejected",
			yaml: `
services:
  web:
    image: nginx
    extends:
      service: base
`,
			wantErr: true, wantSub: []string{`"web"`, "extends"},
		},
		{
			name: "deploy.replicas > 1 rejected",
			yaml: `
services:
  web:
    image: nginx
    deploy:
      replicas: 3
`,
			wantErr: true, wantSub: []string{`"web"`, "deploy.replicas"},
		},
		{
			name: "deploy.replicas 1 allowed",
			yaml: `
services:
  web:
    image: nginx
    deploy:
      replicas: 1
`,
			wantErr: false,
		},
		{
			name: "network_mode host rejected",
			yaml: `
services:
  web:
    image: nginx
    network_mode: host
`,
			wantErr: true, wantSub: []string{`"web"`, "network_mode"},
		},
		{
			name: "pid host rejected",
			yaml: `
services:
  web:
    image: nginx
    pid: host
`,
			wantErr: true, wantSub: []string{`"web"`, "pid"},
		},
		{
			name: "ipc host rejected",
			yaml: `
services:
  web:
    image: nginx
    ipc: host
`,
			wantErr: true, wantSub: []string{`"web"`, "ipc"},
		},
		{
			name: "userns_mode host rejected",
			yaml: `
services:
  web:
    image: nginx
    userns_mode: host
`,
			wantErr: true, wantSub: []string{`"web"`, "userns_mode"},
		},
		{
			name: "absolute bind path rejected",
			yaml: `
services:
  web:
    image: nginx
    volumes: ["/etc/passwd:/etc/passwd:ro"]
`,
			wantErr: true, wantSub: []string{`"web"`, "absolute"},
		},
		{
			name: "named volume rejected (short form)",
			yaml: `
services:
  web:
    image: nginx
    volumes: ["data:/var/data"]
`,
			wantErr: true, wantSub: []string{`"web"`, "named volume"},
		},
		{
			name: "named volume rejected (long form)",
			yaml: `
services:
  web:
    image: nginx
    volumes:
      - type: volume
        source: data
        target: /var/data
`,
			wantErr: true, wantSub: []string{`"web"`, "named volume"},
		},
		{
			name: "relative bind allowed",
			yaml: `
services:
  web:
    image: nginx
    volumes: ["./data:/var/data"]
`,
			wantErr: false,
		},
		{
			name:    "no services",
			yaml:    `services: {}`,
			wantErr: true, wantSub: []string{"no services"},
		},
		{
			name: "numeric user rejected (bare int)",
			yaml: `
services:
  web:
    image: nginx
    user: 1000
`,
			wantErr: true, wantSub: []string{`"web"`, "numeric user"},
		},
		{
			name: "numeric user rejected (quoted)",
			yaml: `
services:
  web:
    image: nginx
    user: "1000"
`,
			wantErr: true, wantSub: []string{`"web"`, "numeric user"},
		},
		{
			name: "numeric user rejected (uid:gid)",
			yaml: `
services:
  web:
    image: nginx
    user: "1000:1000"
`,
			wantErr: true, wantSub: []string{`"web"`, "numeric user"},
		},
		{
			name: "numeric user rejected (root)",
			yaml: `
services:
  web:
    image: nginx
    user: "0"
`,
			wantErr: true, wantSub: []string{`"web"`, "numeric user"},
		},
		{
			name: "numeric gid component rejected (name:gid)",
			yaml: `
services:
  web:
    image: nginx
    user: "www-data:33"
`,
			wantErr: true, wantSub: []string{`"web"`, "numeric user"},
		},
		{
			name: "named user allowed",
			yaml: `
services:
  web:
    image: nginx
    user: www-data
`,
			wantErr: false,
		},
		{
			name: "variable user allowed",
			yaml: `
services:
  web:
    image: nginx
    user: "${APP_UID}"
`,
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckStructure(context.Background(), []byte(tc.yaml))
			if tc.wantErr && err == nil {
				t.Fatalf("want rejection, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("want nil, got %v", err)
			}
			if err != nil {
				for _, sub := range tc.wantSub {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("error %q missing %q", err.Error(), sub)
					}
				}
			}
		})
	}
}

// TestCheckManifest covers the manifest-side rule: service_user is only for
// folderless apps — a folder app already has a managed non-root identity
// (APP_MANIFEST.md # B).
func TestCheckManifest(t *testing.T) {
	folders := []manifest.Folder{{Folder: "documents", Mode: "read"}}
	cases := []struct {
		name    string
		man     manifest.Manifest
		wantErr bool
	}{
		{name: "plain folderless", man: manifest.Manifest{}, wantErr: false},
		{name: "service_user folderless", man: manifest.Manifest{ServiceUser: true}, wantErr: false},
		{name: "folders without service_user", man: manifest.Manifest{
			Permissions: manifest.Permissions{Folders: folders}}, wantErr: false},
		{name: "service_user with folders rejected", man: manifest.Manifest{
			ServiceUser: true, Permissions: manifest.Permissions{Folders: folders}}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckManifest(&tc.man)
			if tc.wantErr && err == nil {
				t.Fatal("want rejection, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("want nil, got %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "service_user") {
				t.Errorf("error %q must name service_user", err.Error())
			}
		})
	}
}

// root_setup is folderless only: admission refuses it with every grant that
// puts the app in the host user namespace, and with service_user
// (APP_MANIFEST.md # B). Each refusal names root_setup and the grant.
func TestCheckManifestRootSetup(t *testing.T) {
	folders := []manifest.Folder{{Folder: "documents", Mode: "read"}}
	cases := []struct {
		name     string
		man      manifest.Manifest
		wantName string // "" means accepted
	}{
		{name: "folderless", man: manifest.Manifest{RootSetup: true}},
		{name: "with internet and lan", man: manifest.Manifest{RootSetup: true, Permissions: manifest.Permissions{Internet: true, LAN: true}}},
		{name: "with folders", man: manifest.Manifest{RootSetup: true, Permissions: manifest.Permissions{Folders: folders}}, wantName: "folders"},
		// extra_folders alone makes a folder app (#655).
		{name: "with extra_folders", man: manifest.Manifest{RootSetup: true, Permissions: manifest.Permissions{ExtraFolders: "read"}}, wantName: "folders"},
		{name: "with gpu", man: manifest.Manifest{RootSetup: true, Permissions: manifest.Permissions{GPU: true}}, wantName: "gpu: true"},
		{name: "with devices", man: manifest.Manifest{RootSetup: true, Permissions: manifest.Permissions{Devices: []string{"/dev/ttyUSB0"}}}, wantName: "devices"},
		{name: "with service_user", man: manifest.Manifest{RootSetup: true, ServiceUser: true}, wantName: "service_user"},
		// Breaks both rules: the refusal names root_setup, since removing
		// service_user alone would not fix it.
		{name: "with service_user and folders", man: manifest.Manifest{RootSetup: true, ServiceUser: true, Permissions: manifest.Permissions{Folders: folders}}, wantName: "folders"},
		// Without root_setup the same grants are fine.
		{name: "gpu alone", man: manifest.Manifest{Permissions: manifest.Permissions{GPU: true}}},
		{name: "devices alone", man: manifest.Manifest{Permissions: manifest.Permissions{Devices: []string{"/dev/ttyUSB0"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckManifest(&tc.man)
			if tc.wantName == "" {
				if err != nil {
					t.Fatalf("want nil, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("want rejection, got nil")
			}
			var ae *Error
			if !errors.As(err, &ae) {
				t.Errorf("want an *admission.Error, got %T", err)
			}
			if !strings.Contains(err.Error(), "root_setup") || !strings.Contains(err.Error(), tc.wantName) {
				t.Errorf("error %q must name root_setup and %q", err.Error(), tc.wantName)
			}
		})
	}
}

// image_user is folderless only, like root_setup, and it cannot sit with
// service_user or root_setup: each picks the runtime user its own way
// (APP_MANIFEST.md # B). Each refusal names image_user and the other field.
func TestCheckManifestImageUser(t *testing.T) {
	folders := []manifest.Folder{{Folder: "documents", Mode: "read"}}
	cases := []struct {
		name     string
		man      manifest.Manifest
		wantName string // "" means accepted
	}{
		{name: "folderless", man: manifest.Manifest{ImageUser: true}},
		{name: "with internet and lan", man: manifest.Manifest{ImageUser: true, Permissions: manifest.Permissions{Internet: true, LAN: true}}},
		{name: "with folders", man: manifest.Manifest{ImageUser: true, Permissions: manifest.Permissions{Folders: folders}}, wantName: "folders"},
		{name: "with gpu", man: manifest.Manifest{ImageUser: true, Permissions: manifest.Permissions{GPU: true}}, wantName: "gpu: true"},
		{name: "with devices", man: manifest.Manifest{ImageUser: true, Permissions: manifest.Permissions{Devices: []string{"/dev/ttyUSB0"}}}, wantName: "devices"},
		{name: "with service_user", man: manifest.Manifest{ImageUser: true, ServiceUser: true}, wantName: "service_user"},
		{name: "with root_setup", man: manifest.Manifest{ImageUser: true, RootSetup: true}, wantName: "root_setup"},
		{name: "with service_user and folders", man: manifest.Manifest{ImageUser: true, ServiceUser: true, Permissions: manifest.Permissions{Folders: folders}}, wantName: "folders"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckManifest(&tc.man)
			if tc.wantName == "" {
				if err != nil {
					t.Fatalf("want nil, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("want rejection, got nil")
			}
			var ae *Error
			if !errors.As(err, &ae) {
				t.Errorf("want an *admission.Error, got %T", err)
			}
			if !strings.Contains(err.Error(), "image_user") || !strings.Contains(err.Error(), tc.wantName) {
				t.Errorf("error %q must name image_user and %q", err.Error(), tc.wantName)
			}
		})
	}
}

// An image_user app's compose may not set user: on any service, by name or
// by number, since that replaces the image's own user. Without image_user the
// rule does not apply.
func TestCheckManifestCompose(t *testing.T) {
	const plain = "services:\n  app:\n    image: example/app:1\n  worker:\n    image: example/worker:1\n"
	const named = "services:\n  app:\n    image: example/app:1\n  worker:\n    image: example/worker:1\n    user: node\n"
	const numeric = "services:\n  app:\n    image: example/app:1\n    user: \"1001\"\n"
	if err := CheckManifestCompose(&manifest.Manifest{ImageUser: true}, []byte(plain)); err != nil {
		t.Fatalf("plain compose refused: %v", err)
	}
	for name, compose := range map[string]string{"named": named, "numeric": numeric} {
		err := CheckManifestCompose(&manifest.Manifest{ImageUser: true}, []byte(compose))
		var ae *Error
		if !errors.As(err, &ae) || !strings.Contains(err.Error(), "image_user") || !strings.Contains(err.Error(), "user:") {
			t.Errorf("%s: err = %v, want an admission error naming image_user and user:", name, err)
		}
	}
	if err := CheckManifestCompose(&manifest.Manifest{}, []byte(named)); err != nil {
		t.Errorf("named user without image_user refused: %v", err)
	}
}

// storage.data_volumes and storage.cache_volumes (APP_MANIFEST.md # C): a cache
// may sit inside a data folder; every other overlap, and every path that
// leaves the app's folder or names the brain's own files, is refused with a
// message that names the field and the entry.
func TestStoragePaths(t *testing.T) {
	cases := []struct {
		name      string
		data      []string
		cache     []string
		wantData  []string
		wantCache []string
		wantSub   []string // the refusal must contain these; nil means accepted
	}{
		{name: "none"},
		{name: "data with a nested cache", data: []string{"./data"}, cache: []string{"./data/cache", "./data/thumbs/"},
			wantData: []string{"data"}, wantCache: []string{"data/cache", "data/thumbs"}},
		{name: "folders next to data", data: []string{"./data", "./config"}, wantData: []string{"data", "config"}},
		{name: "cache with no data", cache: []string{"./data/nginx-cache"}, wantCache: []string{"data/nginx-cache"}},
		{name: "explicit empty lists", data: []string{}, cache: []string{}},
		{name: "absolute", data: []string{"/var/lib/x"}, wantSub: []string{"storage.data_volumes", "/var/lib/x", "absolute"}},
		{name: "variable", data: []string{"${MOOSE_DATA_DIR}/x"}, wantSub: []string{"variable"}},
		{name: "escapes", cache: []string{"./data/../../etc"}, wantSub: []string{"storage.cache_volumes", "leaves the app's folder"}},
		{name: "whole folder", data: []string{"./"}, wantSub: []string{"whole app folder"}},
		{name: "snapshots dir", data: []string{"./snapshots"}, wantSub: []string{"snapshots", "moose keeps"}},
		{name: "env file", data: []string{"./.env"}, wantSub: []string{".env"}},
		{name: "empty entry", data: []string{" "}, wantSub: []string{"is empty"}},
		{name: "same data twice", data: []string{"./data", "data/"}, wantSub: []string{"twice"}},
		{name: "data inside data", data: []string{"./data", "./data/db"}, wantSub: []string{"./data/db", "inside", "./data"}},
		{name: "cache inside cache", cache: []string{"./data/cache", "./data/cache/a"}, wantSub: []string{"storage.cache_volumes", "inside"}},
		{name: "same path in both", data: []string{"./data/x"}, cache: []string{"./data/x"}, wantSub: []string{"both"}},
		{name: "data inside cache", data: []string{"./data/cache/keep"}, cache: []string{"./data/cache"}, wantSub: []string{"inside cache_volumes"}},
		{name: "look-alike prefix is no overlap", data: []string{"./data"}, cache: []string{"./data2"},
			wantData: []string{"data"}, wantCache: []string{"data2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := manifest.Storage{DataVolumes: tc.data, CacheVolumes: tc.cache}
			data, cache, err := StoragePaths(st)
			if tc.wantSub != nil {
				var ae *Error
				if !errors.As(err, &ae) {
					t.Fatalf("want an admission.Error, got %v", err)
				}
				for _, sub := range tc.wantSub {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("error %q must contain %q", err.Error(), sub)
					}
				}
				// CheckManifest reports the same refusal.
				if err := CheckManifest(&manifest.Manifest{Storage: st}); err == nil {
					t.Error("CheckManifest accepted what StoragePaths refused")
				}
				return
			}
			if err != nil {
				t.Fatalf("want accepted, got %v", err)
			}
			if strings.Join(data, ",") != strings.Join(tc.wantData, ",") || strings.Join(cache, ",") != strings.Join(tc.wantCache, ",") {
				t.Errorf("got data %v cache %v, want %v %v", data, cache, tc.wantData, tc.wantCache)
			}
		})
	}
}

// Everything compose reads or mounts from the box must stay inside the app's
// own folder.
func TestCheckStructureHostPaths(t *testing.T) {
	svc := func(body string) string { return "services:\n  web:\n    image: nginx\n" + body }
	vol := func(v string) string { return svc("    volumes:\n      - " + v + "\n") }

	pass := map[string]string{
		"folder":                  vol(`./data:/d`),
		"nested folder":           vol(`./data/config:/d:ro`),
		"other folder":            vol(`./uploads:/d`),
		"dots that stay inside":   vol(`./data/x/../y:/d`),
		"name starting with dots": vol(`./data/..x:/d`),
		"long bind":               vol(`{type: bind, source: ./data, target: /d}`),
		"tmpfs":                   vol(`{type: tmpfs, target: /run}`),
		"variable in the target":  vol(`./data:${MOOSE_FOLDER_PHOTOS}`),
		"own env file":            svc("    env_file: .env\n"),
		"own env file, long":      svc("    env_file: [{path: ./.env, required: false}]\n"),
		"volumes_from a service":  svc("    volumes_from: [\"db:ro\"]\n"),
		"config with content":     svc("") + "configs:\n  c:\n    content: hello\n",
		"trailing marker":         svc("") + "---\n",
		"leading marker":          "---\n" + svc(""),
		"same source twice":       vol(`./data:/a`) + "  db:\n    image: pg\n    volumes: [\"./data/:/b\"]\n",
		"sibling sources":         vol(`./data/a:/a`) + "      - ./data/ab:/b\n",
		"own networks":            svc("    networks: [front, default]\n") + "networks:\n  front: {driver: bridge, internal: true, labels: {a: b}}\n  default:\n",
		"own alias":               svc("    networks: {front: {aliases: [api], priority: 1}}\n") + "networks: {front: {external: false}}\n",
		"own names":               svc("    container_name: web\n    hostname: web\n"),
		"no-new-privileges":       svc("    security_opt: [no-new-privileges, \"no-new-privileges:true\"]\n"),
		"resource limits":         svc("    deploy: {replicas: 1, resources: {limits: {memory: 1g, cpus: \"1\", pids: 100}, reservations: {memory: 1m}}}\n"),
		"top-level keys":          "version: \"3.9\"\nname: x\nx-a: {b: c}\n" + svc("    x-b: 1\n"),
		"standard tags":           svc("    command: !!str echo\n"),
		"merge key":               "x-a: &a {restart: always}\n" + svc("    <<: *a\n"),
		"plain keys": svc("    command: [a]\n    entrypoint: [b]\n    environment: {A: b}\n    working_dir: /w\n    labels: {a: b}\n" +
			"    healthcheck: {test: [CMD, x]}\n    depends_on: [db]\n    restart: always\n    init: true\n    tty: true\n    stdin_open: true\n" +
			"    stop_signal: SIGTERM\n    stop_grace_period: 10s\n    profiles: [a]\n    platform: linux/amd64\n    pull_policy: always\n" +
			"    expose: [\"80\"]\n    read_only: true\n    tmpfs: [/run]\n    shm_size: 1g\n    ulimits: {nofile: 100}\n    cap_drop: [ALL]\n" +
			"    mem_limit: 1g\n    mem_reservation: 1m\n    cpus: 1\n    pids_limit: 100\n"),
	}
	for name, y := range pass {
		if err := CheckStructure(context.Background(), []byte(y)); err != nil {
			t.Errorf("%s: unexpected rejection: %v", name, err)
		}
	}

	fail := map[string]struct{ yaml, want string }{
		"parent":                    {vol(`..:/d`), "leaves the app's folder"},
		"above the folder":          {vol(`../x:/d`), "leaves the app's folder"},
		"above after cleaning":      {vol(`./data/../../x:/d`), "leaves the app's folder"},
		"long form above":           {vol(`{type: bind, source: ../x, target: /d}`), "leaves the app's folder"},
		"long form, no type":        {vol(`{source: ./../x, target: /d}`), "leaves the app's folder"},
		"the folder itself":         {vol(`.:/d`), "whole app folder"},
		"the folder with slash":     {vol(`./:/d`), "whole app folder"},
		"cleans to the folder":      {vol(`./data/..:/d`), "whole app folder"},
		"empty long source":         {vol(`{type: bind, source: "", target: /d}`), "is empty"},
		"missing long source":       {vol(`{type: bind, target: /d}`), "is empty"},
		"moose's override":          {vol(`./compose.override.yml:/d`), "keeps for itself"},
		"moose's pins":              {vol(`./compose.pins.yml:/d`), "keeps for itself"},
		"a write in progress":       {vol(`./compose.yml.tmp:/d`), "keeps for itself"},
		"an older copy, writing":    {vol(`./.env.prev.old.tmp:/d`), "keeps for itself"},
		"moose's env":               {vol(`./.env:/d`), "keeps for itself"},
		"snapshots":                 {vol(`./snapshots/x:/d`), "keeps for itself"},
		"an update's older copy":    {vol(`./compose.yml.prev.old:/d`), "keeps for itself"},
		"variable":                  {vol(`${X}:/d`), "variable"},
		"variable without brace":    {vol(`$X:/d`), "variable"},
		"variable in the path":      {vol(`./data/${X}:/d`), "variable"},
		"variable long form":        {vol(`{type: bind, source: "./${X}", target: /d}`), "variable"},
		"variable type":             {vol(`{type: "${T}", source: x, target: /d}`), "variable"},
		"variable network mode":     {svc("    network_mode: ${X}\n"), "sets network_mode:"},
		"variable pid":              {svc("    pid: ${X}\n"), "sets pid:"},
		"env file outside":          {svc("    env_file: ../x.env\n"), "env_file"},
		"env file absolute":         {svc("    env_file: [/etc/x]\n"), "env_file"},
		"env file other":            {svc("    env_file: [.env, ./data/x.env]\n"), "env_file"},
		"env file variable":         {svc("    env_file: ${X}\n"), "env_file"},
		"env file long outside":     {svc("    env_file: [{path: ../x}]\n"), "env_file"},
		"volumes_from container":    {svc("    volumes_from: [\"container:x\"]\n"), "volumes_from"},
		"devices":                   {svc("    devices: [\"/dev/x:/dev/x\"]\n"), "permissions.devices"},
		"docker socket":             {svc("    use_api_socket: true\n"), "use_api_socket"},
		"privileged hook":           {svc("    pre_stop: [{command: id, privileged: true}]\n"), "sets pre_stop:"},
		"include":                   {svc("") + "include: [../x.yml]\n", "include"},
		"config file":               {svc("") + "configs:\n  c:\n    file: ./data/x\n", "file:"},
		"secret file":               {svc("") + "secrets:\n  s:\n    file: /etc/x\n", "sets secrets:"},
		"nested source":             {vol(`./data:/a`) + "      - ./data/sub:/b\n", "inside ./data"},
		"nested across services":    {vol(`./data/x/y:/a`) + "  db:\n    image: pg\n    volumes: [\"./data/x/:/b\"]\n", "inside ./data/x"},
		"nested long form":          {vol(`{type: bind, source: ./data/./sub, target: /b}`) + "      - ./data:/a\n", "inside ./data"},
		"external network":          {svc("") + "networks: {n: {external: true}}\n", "external"},
		"external default":          {svc("") + "networks: {default: {external: true}}\n", "external"},
		"named network":             {svc("") + "networks: {default: {name: x}}\n", "name:"},
		"network driver":            {svc("") + "networks: {n: {driver: host}}\n", "driver"},
		"network driver_opts":       {svc("") + "networks: {n: {driver_opts: {a: b}}}\n", "driver_opts"},
		"network ipam":              {svc("") + "networks: {n: {ipam: {}}}\n", "ipam"},
		"network variable":          {svc("") + "networks: {n: {internal: \"${X}\"}}\n", "variable"},
		"network list variable":     {svc("    networks: [\"${X}\"]\n"), "variable"},
		"fixed address":             {svc("    networks: {n: {ipv4_address: 10.0.0.2}}\n"), "ipv4_address"},
		"alias reserved":            {svc("    networks: {n: {aliases: [moose-x]}}\n"), "network alias"},
		"alias internal":            {svc("    networks: {n: {aliases: [a.Moose.Internal.]}}\n"), "network alias"},
		"alias variable":            {svc("    networks: {n: {aliases: [\"${X}\"]}}\n"), "variable"},
		"container name":            {svc("    container_name: moose-x\n"), "container_name"},
		"hostname":                  {svc("    hostname: MOOSE-x\n"), "hostname"},
		"domainname":                {svc("    domainname: moose.internal\n"), "domainname"},
		"service name":              {"services:\n  moose-x:\n    image: nginx\n", "service name"},
		"alias on the internet":     {svc("    networks: {n: {aliases: [example.com]}}\n"), "must not have a dot"},
		"container on the internet": {svc("    container_name: example.com\n"), "must not have a dot"},
		"real-time priority":        {svc("    ulimits: {rtprio: 99}\n"), "rtprio"},
		"a default in a source":     {svc("    volumes: [\"${DATA:-./data}:/x\"]\n"), "${DATA:-./data}:/x"},
		"seccomp":                   {svc("    security_opt: [\"seccomp:unconfined\"]\n"), "security_opt"},
		"new privileges on":         {svc("    security_opt: [\"no-new-privileges:false\"]\n"), "security_opt"},
		"host cgroup":               {svc("    cgroup: host\n"), "cgroup: host"},
		"host uts":                  {svc("    uts: host\n"), "uts: host"},
		"variable cgroup":           {svc("    cgroup: ${X}\n"), "sets cgroup:"},
		"cgroup parent":             {svc("    cgroup_parent: x\n"), "cgroup_parent"},
		"sysctls":                   {svc("    sysctls: {a.b: 1}\n"), "sysctls"},
		"gpus":                      {svc("    gpus: all\n"), "gpus"},
		"device reservation":        {svc("    deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}\n"), "sets devices:"},
		"label file":                {svc("    label_file: ./x\n"), "label_file"},
		"provider":                  {svc("    provider: {type: x}\n"), "provider"},
		"reset tag":                 {svc("    networks: [n]\n") + "networks: {n: {<<: !reset {internal: true}}}\n", "!reset"},
		"override tag":              {svc("    volumes: !override [\"./data:/d\"]\n"), "!override"},
		"tag in an extension":       {"x-a: !reset []\n" + svc(""), "!reset"},
		"tag in a second document":  {svc("") + "---\nx-a: !custom 1\n", "!custom"},
		"logging":                   {svc("    logging: {driver: syslog}\n"), "sets logging:"},
		"logging options":           {svc("    logging: {options: {max-size: 1m}}\n"), "sets logging:"},
		"hook with user":            {svc("    post_start: [{command: id, user: root}]\n"), "sets post_start:"},
		"runtime":                   {svc("    runtime: x\n"), "sets runtime: x"},
		"group_add":                 {svc("    group_add: [disk]\n"), "sets group_add:"},
		"device cgroup rules":       {svc("    device_cgroup_rules: [\"c 1:3 r\"]\n"), "sets device_cgroup_rules:"},
		"unknown key":               {svc("    something_new: 1\n"), "sets something_new: 1"},
		"unknown top key":           {svc("") + "models: {}\n", "sets models:"},
		"named volumes block":       {svc("") + "volumes: {a: {}}\n", "sets volumes:"},
		"config environment":        {svc("") + "configs: {c: {environment: A}}\n", "sets environment: A"},
		"service secrets":           {svc("    secrets: [a]\n"), "sets secrets:"},
		"deploy key":                {svc("    deploy: {restart_policy: {}}\n"), "sets restart_policy:"},
		"deploy limit key":          {svc("    deploy: {resources: {limits: {x: 1}}}\n"), "sets x: 1"},
		"replicas as text":          {svc("    deploy: {replicas: \"3\"}\n"), "deploy.replicas"},
		"volume type image":         {vol(`{type: image, source: x, target: /d}`), "volume of type"},
		"volume type cluster":       {vol(`{type: cluster, target: /d}`), "volume of type"},
		"volume bind setting":       {vol(`{type: bind, source: ./data, target: /d, bind: {propagation: rshared}}`), "sets propagation:"},
		"volume key":                {vol(`{type: bind, source: ./data, target: /d, volume: {}}`), "sets volume:"},
		"volume entry":              {vol(`5`), "cannot read"},
		"second document":           {svc("") + "---\n" + svc("    privileged: true\n"), "more than one YAML document"},
	}
	for name, tc := range fail {
		err := CheckStructure(context.Background(), []byte(tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a rejection containing %q", name, err, tc.want)
		}
	}
}

func TestCheckManifestComposeInternet(t *testing.T) {
	const own = "services:\n  web:\n    image: nginx\n    networks: [n]\nnetworks: {n: {internal: %s}}\n"
	man := &manifest.Manifest{}
	if err := CheckManifestCompose(man, fmt.Appendf(nil, own, "true")); err != nil {
		t.Errorf("internal network: %v", err)
	}
	if err := CheckManifestCompose(man, fmt.Appendf(nil, own, "false")); err == nil {
		t.Error("no internet permission: a network that is not internal must be refused")
	}
	if err := CheckManifestCompose(man, []byte("services:\n  web:\n    image: nginx\n    networks: [default]\n")); err == nil {
		t.Error("no internet permission: the default network must be refused")
	}
	man.Permissions.Internet = true
	if err := CheckManifestCompose(man, fmt.Appendf(nil, own, "false")); err != nil {
		t.Errorf("with internet: %v", err)
	}
}
