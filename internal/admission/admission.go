// Package admission enforces the compose admission policy (APP_LIFECYCLE.md #
// admission policy) before any app is installed. It runs for BOTH doors:
// catalog CI runs the same checks at publish time, and the brain enforces them
// at install. Rejections name the exact offending service + field.
package admission

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/onmoose/os/internal/manifest"
)

// Error is a rejection with a stable, user-facing message naming the field.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func reject(format string, args ...any) error {
	return &Error{Message: fmt.Sprintf(format, args...)}
}

type rawService struct {
	Ports       []any  `yaml:"ports"`
	Privileged  bool   `yaml:"privileged"`
	CapAdd      []any  `yaml:"cap_add"`
	NetworkMode string `yaml:"network_mode"`
	Pid         string `yaml:"pid"`
	Ipc         string `yaml:"ipc"`
	UsernsMode  string `yaml:"userns_mode"`
	Build       any    `yaml:"build"`
	Volumes     []any  `yaml:"volumes"`
	Extends     any    `yaml:"extends"`
	User        any    `yaml:"user"` // string or bare YAML int
	Devices     []any  `yaml:"devices"`
	EnvFile     any    `yaml:"env_file"` // a path, or a list of paths or mappings
	VolumesFrom []any  `yaml:"volumes_from"`
	UseAPI      bool   `yaml:"use_api_socket"`
	PostStart   []hook `yaml:"post_start"`
	PreStop     []hook `yaml:"pre_stop"`

	ContainerName string `yaml:"container_name"`
	Hostname      string `yaml:"hostname"`
	Domainname    string `yaml:"domainname"`
	Networks      any    `yaml:"networks"` // a list of names, or a mapping
	SecurityOpt   []any  `yaml:"security_opt"`
	Cgroup        string `yaml:"cgroup"`
	CgroupParent  string `yaml:"cgroup_parent"`
	UTS           string `yaml:"uts"`
	Sysctls       any    `yaml:"sysctls"`
	GPUs          any    `yaml:"gpus"`
	LabelFile     any    `yaml:"label_file"`
	Provider      any    `yaml:"provider"`
	Deploy        struct {
		Replicas  *int `yaml:"replicas"`
		Resources struct {
			Reservations struct {
				Devices []any `yaml:"devices"`
			} `yaml:"reservations"`
		} `yaml:"resources"`
	} `yaml:"deploy"`
}

type hook struct {
	Privileged bool `yaml:"privileged"`
}

type composeDoc struct {
	Services map[string]rawService `yaml:"services"`
	Include  any                   `yaml:"include"`
	Configs  map[string]fileSource `yaml:"configs"`
	Secrets  map[string]fileSource `yaml:"secrets"`
	Networks map[string]network    `yaml:"networks"`
}

// network is a top-level networks entry, kept as written so that a key the
// rules do not know is refused.
type network map[string]any

// fileSource is a top-level configs or secrets entry. file: names a file on the
// box that compose mounts into the app.
type fileSource struct {
	File any `yaml:"file"`
}

// Check validates the compose syntax via `docker compose config` and then
// applies the structural rejection rules to the verbatim YAML. It inspects the
// raw (un-normalized) compose so relative bind paths aren't rewritten to
// absolute by compose's normalization.
func Check(ctx context.Context, composeBytes []byte) error {
	if err := validateSyntax(ctx, composeBytes); err != nil {
		return err
	}
	return CheckStructure(ctx, composeBytes)
}

// CheckManifest applies the manifest-side admission rules — declarations that
// are illegal regardless of the compose content. Door-symmetric like Check:
// lifecycle's shared install transaction runs it for both doors (a Door-2
// synthetic manifest never sets service_user, root_setup, image_user or the
// storage lists, so it passes trivially). `moose manifest check` runs it too, so catalog CI refuses
// the same manifests at publish time.
func CheckManifest(man *manifest.Manifest) error {
	// root_setup and image_user first: when a manifest also breaks the
	// service_user rule, removing service_user alone would not fix it, so name
	// the field that would.
	if man.RootSetup {
		if err := checkRootSetup(man); err != nil {
			return err
		}
	}
	if man.ImageUser {
		if err := checkImageUser(man); err != nil {
			return err
		}
	}
	if man.ServiceUser && man.Permissions.FolderApp() {
		return reject("manifest sets service_user: true together with a folders grant — a folder app already runs as a managed non-root identity (APP_MANIFEST.md # B); remove service_user")
	}
	if _, _, err := StoragePaths(man.Storage); err != nil {
		return err
	}
	return nil
}

// StoragePaths checks storage.data_volumes and storage.cache_volumes
// (APP_MANIFEST.md # C) and returns them clean, as paths relative to the
// instance dir. Each path must stay inside the app's folder and must not name
// a file moose keeps there (manifest.CleanStoragePath). A cache volume may sit
// inside a data volume, which is how a snapshot leaves a cache out of the data
// it keeps. Any other overlap is refused: the same path twice, a data volume
// inside another data volume, a cache volume inside another cache volume, a
// data volume inside a cache volume, or a cache volume that holds a data
// volume. The pre-update snapshot runs it too, on the manifest an instance was
// installed with, so a manifest from before this rule is checked before its
// data is kept.
func StoragePaths(st manifest.Storage) (data, cache []string, err error) {
	clean := func(field string, raw []string) ([]string, error) {
		out := make([]string, 0, len(raw))
		for _, r := range raw {
			p, err := manifest.CleanStoragePath(r)
			if err != nil {
				return nil, reject("storage.%s entry %q %s", field, r, err.Error())
			}
			out = append(out, p)
		}
		return out, nil
	}
	if data, err = clean("data_volumes", st.DataVolumes); err != nil {
		return nil, nil, err
	}
	if cache, err = clean("cache_volumes", st.CacheVolumes); err != nil {
		return nil, nil, err
	}
	// sameList refuses two entries of one list that are equal or nest.
	sameList := func(field string, list, raw []string) error {
		for i := range list {
			for j := range list {
				if i == j {
					continue
				}
				if list[i] == list[j] && i < j {
					return reject("storage.%s lists %q twice. List each folder once", field, raw[i])
				}
				if list[i] != list[j] && manifest.PathWithin(list[j], list[i]) {
					return reject("storage.%s entry %q is inside %q, which is already listed. List only %q", field, raw[j], raw[i], raw[i])
				}
			}
		}
		return nil
	}
	if err := sameList("data_volumes", data, st.DataVolumes); err != nil {
		return nil, nil, err
	}
	if err := sameList("cache_volumes", cache, st.CacheVolumes); err != nil {
		return nil, nil, err
	}
	for i, d := range data {
		for j, c := range cache {
			switch {
			case d == c:
				return nil, nil, reject("storage: %q is listed in both data_volumes and cache_volumes. A folder is either data to keep or a cache, not both", st.DataVolumes[i])
			case manifest.PathWithin(d, c):
				return nil, nil, reject("storage.data_volumes entry %q is inside cache_volumes entry %q. A cache may sit inside a data folder, not the other way round", st.DataVolumes[i], st.CacheVolumes[j])
			}
		}
	}
	return data, cache, nil
}

// checkRootSetup refuses root_setup: true together with a grant that puts the
// app in the host user namespace (folders, gpu, devices), or with service_user
// (APP_MANIFEST.md # B). root_setup gives capabilities back, and those are
// safe only inside a remapped namespace: in the host namespace they would be
// real root's powers (APP_ISOLATION.md # User-namespace tiers). service_user
// pins a non-root user, and root_setup removes the pin, so the two cannot
// both hold.
func checkRootSetup(man *manifest.Manifest) error {
	const why = "root_setup is for folderless apps only: it gives capabilities back, which is safe only in a remapped user namespace, and this grant runs the app in the host one (APP_MANIFEST.md # B). Remove root_setup, or package the image to start without root"
	switch {
	case man.Permissions.FolderApp():
		return reject("manifest sets root_setup: true together with a folders grant. %s", why)
	case man.Permissions.GPU:
		return reject("manifest sets root_setup: true together with gpu: true. %s", why)
	case len(man.Permissions.Devices) > 0:
		return reject("manifest sets root_setup: true together with devices. %s", why)
	case man.ServiceUser:
		return reject("manifest sets root_setup: true together with service_user: true. service_user pins a non-root user and root_setup removes that pin (APP_MANIFEST.md # B). Keep one of them")
	}
	return nil
}

// checkImageUser refuses image_user: true together with a grant that puts the
// app in the host user namespace (folders, gpu, devices), or with service_user
// or root_setup (APP_MANIFEST.md # B). image_user keeps the uid the image
// names, which is safe only inside a remapped user namespace: in the host one
// it is a real host uid and could be a real host account's. service_user and
// root_setup each pick the runtime user their own way, so only one of the
// three can hold.
func checkImageUser(man *manifest.Manifest) error {
	const why = "image_user is for folderless apps only: it keeps the user id the image names, which is safe only in a remapped user namespace, and this grant runs the app in the host one (APP_MANIFEST.md # B). Remove image_user, or package the image to run as the user moose gives it"
	switch {
	case man.Permissions.FolderApp():
		return reject("manifest sets image_user: true together with a folders grant. %s", why)
	case man.Permissions.GPU:
		return reject("manifest sets image_user: true together with gpu: true. %s", why)
	case len(man.Permissions.Devices) > 0:
		return reject("manifest sets image_user: true together with devices. %s", why)
	case man.ServiceUser:
		return reject("manifest sets image_user: true together with service_user: true. service_user pins a user moose picks, and image_user keeps the image's own (APP_MANIFEST.md # B). Keep one of them")
	case man.RootSetup:
		return reject("manifest sets image_user: true together with root_setup: true. root_setup gives capabilities back for root work at start, and image_user gives none (APP_MANIFEST.md # B). Keep one of them")
	}
	return nil
}

// CheckManifestCompose applies the admission rules that need the manifest and
// the compose together. An app with no internet permission may join only
// networks that are internal: true, since the brain makes only its own app
// network internal. The compose of an image_user app must not set user: on any
// service. That would replace the image's own user, and the brain gives the
// bind dirs to the image's user (APP_MANIFEST.md # B). CheckStructure already
// refuses a numeric user: for every app; this also catches a name.
// Door-symmetric, and `moose manifest check` runs it too, like CheckManifest.
func CheckManifestCompose(man *manifest.Manifest, composeBytes []byte) error {
	var doc composeDoc
	if err := yaml.Unmarshal(composeBytes, &doc); err != nil {
		return reject("compose is not valid YAML: %v", err)
	}
	for _, name := range sortedKeys(doc.Services) {
		svc := doc.Services[name]
		if !man.Permissions.Internet {
			nets, _ := serviceNetworks(svc.Networks)
			for _, n := range sortedKeys(nets) {
				if doc.Networks[n]["internal"] != true {
					return reject("service %q joins network %q, and the app has no internet permission — set internal: true on that network, or remove it", name, n)
				}
			}
		}
		if man.ImageUser && svc.User != nil {
			return reject("manifest sets image_user: true and service %q sets user: in the compose, so the image's own user would not apply. Remove user: from the compose (APP_MANIFEST.md # B)", name)
		}
	}
	return nil
}

// CheckStructure runs only the structural rejection rules — no daemon needed.
// Used by unit tests and as the admission seam in lifecycle tests, where
// shelling out to `docker compose config -q` would turn pure unit tests into
// flaky integration tests.
func CheckStructure(_ context.Context, composeBytes []byte) error {
	var doc composeDoc
	if err := yaml.Unmarshal(composeBytes, &doc); err != nil {
		return reject("compose is not valid YAML: %v", err)
	}
	if err := checkOneDocument(composeBytes); err != nil {
		return err
	}
	if len(doc.Services) == 0 {
		return reject("compose declares no services")
	}
	if doc.Include != nil {
		return reject("compose uses include: — apps must be self-contained in one compose file")
	}
	for _, top := range []struct {
		field   string
		entries map[string]fileSource
	}{{"configs", doc.Configs}, {"secrets", doc.Secrets}} {
		for _, k := range sortedKeys(top.entries) {
			if top.entries[k].File != nil {
				return reject("%s entry %q uses file: — apps cannot mount a file from the box this way; remove it", top.field, k)
			}
		}
	}
	for _, name := range sortedKeys(doc.Networks) {
		if err := checkNetwork(name, doc.Networks[name]); err != nil {
			return err
		}
	}
	// Iterate in sorted order so rejection messages are stable across runs;
	// without this, table-driven tests would be flaky on the "first failing
	// service" message.
	var binds []bind
	for _, name := range sortedKeys(doc.Services) {
		svcBinds, err := checkService(name, doc.Services[name])
		if err != nil {
			return err
		}
		binds = append(binds, svcBinds...)
	}
	return checkNestedBinds(binds)
}

// bind is one service's bind source, cleaned.
type bind struct{ service, src string }

// checkNestedBinds refuses a bind source inside another one, in the same
// service or across services. Services may bind the same source.
func checkNestedBinds(binds []bind) error {
	for _, in := range binds {
		for _, out := range binds {
			if in.src != out.src && manifest.PathWithin(in.src, out.src) {
				return reject("service %q binds ./%s, which is inside ./%s, bound by service %q — bind only one of the two", in.service, in.src, out.src, out.service)
			}
		}
	}
	return nil
}

// checkNetwork allows only a network of the app's own, with Docker's ordinary
// settings. name is the key in the top-level networks block.
func checkNetwork(name string, n network) error {
	for _, key := range sortedKeys(n) {
		val := n[key]
		switch {
		case strings.HasPrefix(key, "x-"):
			continue
		case strings.Contains(fmt.Sprint(val), "$"):
			return reject("network %q uses a variable in %s: — write the value itself", name, key)
		}
		switch key {
		case "internal", "labels", "attachable", "enable_ipv6":
		case "driver":
			if val != "bridge" && val != "" && val != nil {
				return reject("network %q sets driver: %v — only the default bridge driver is allowed", name, val)
			}
		case "external":
			if val != false {
				return reject("network %q is external: — an app may only use networks of its own", name)
			}
		default:
			return reject("network %q sets %s: — moose manages app networking; remove it", name, key)
		}
	}
	return nil
}

// serviceNetworks reads a service's networks: in the list or the mapping form,
// as name to settings.
func serviceNetworks(v any) (map[string]map[string]any, bool) {
	out := map[string]map[string]any{}
	switch t := v.(type) {
	case nil:
	case []any:
		for _, e := range t {
			name, ok := e.(string)
			if !ok {
				return nil, false
			}
			out[name] = nil
		}
	case map[string]any:
		for name, e := range t {
			settings, ok := e.(map[string]any)
			if !ok && e != nil {
				return nil, false
			}
			out[name] = settings
		}
	default:
		return nil, false
	}
	return out, true
}

// reservedName reports whether a DNS name is one moose uses for a container of
// its own or of another app.
func reservedName(name string) bool {
	n := strings.TrimRight(strings.ToLower(name), ".")
	return strings.HasPrefix(n, "moose-") || n == "moose.internal" || strings.HasSuffix(n, ".moose.internal")
}

// checkNames applies to every name a service is reached by: its own, its
// container_name, hostname, domainname and network aliases.
func checkNames(svc string, s rawService) error {
	nets, ok := serviceNetworks(s.Networks)
	if !ok {
		return reject("service %q has a networks: block that moose cannot read", svc)
	}
	names := []struct{ field, val string }{
		{"service name", svc}, {"container_name", s.ContainerName}, {"hostname", s.Hostname}, {"domainname", s.Domainname},
	}
	for _, net := range sortedKeys(nets) {
		if strings.Contains(net, "$") {
			return reject("service %q uses a variable in networks: — write the name itself", svc)
		}
		for _, key := range sortedKeys(nets[net]) {
			switch key {
			case "priority", "gw_priority":
			case "aliases":
				aliases, ok := nets[net][key].([]any)
				if !ok && nets[net][key] != nil {
					return reject("service %q has aliases: that are not a list", svc)
				}
				for _, a := range aliases {
					names = append(names, struct{ field, val string }{"network alias", fmt.Sprint(a)})
				}
			default:
				return reject("service %q sets %s: on network %q — moose manages app networking; remove it", svc, key, net)
			}
		}
	}
	for _, n := range names {
		if strings.Contains(n.val, "$") {
			return reject("service %q uses a variable in its %s — write the value itself", svc, n.field)
		}
		if reservedName(n.val) {
			return reject("service %q uses the %s %q, which moose keeps for itself — choose another name", svc, n.field, n.val)
		}
	}
	return nil
}

// checkIsolation refuses keys that give a service less isolation than moose's
// default.
func checkIsolation(name string, svc rawService) error {
	for _, o := range svc.SecurityOpt {
		if o != "no-new-privileges" && o != "no-new-privileges:true" {
			return reject("service %q sets security_opt: %v — only no-new-privileges is allowed", name, o)
		}
	}
	var field string
	switch {
	case svc.CgroupParent != "":
		field = "cgroup_parent"
	case svc.Sysctls != nil:
		field = "sysctls"
	case svc.GPUs != nil:
		field = "gpus (set permissions.gpu in the manifest)"
	case len(svc.Deploy.Resources.Reservations.Devices) > 0:
		field = "deploy.resources.reservations.devices (set the manifest's permissions)"
	case svc.LabelFile != nil:
		field = "label_file"
	case svc.Provider != nil:
		field = "provider"
	default:
		return nil
	}
	return reject("service %q sets %s — not allowed in the compose; remove it", name, field)
}

// checkOneDocument refuses a second YAML document. Compose merges every
// document of a file, and the rules here read only the first one. An empty
// document, as a trailing --- leaves, is fine.
func checkOneDocument(composeBytes []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(composeBytes))
	for i := 0; ; i++ {
		var doc any
		err := dec.Decode(&doc)
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return reject("compose is not valid YAML: %v", err)
		case i > 0 && doc != nil:
			return reject("compose holds more than one YAML document — keep it all in one, with no --- in the middle")
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func checkService(name string, svc rawService) ([]bind, error) {
	switch {
	case len(svc.Ports) > 0:
		return nil, reject("service %q declares host ports (ports:) — moose routes apps via Caddy on internal networks; remove the ports mapping", name)
	case svc.Privileged:
		return nil, reject("service %q sets privileged: true — Tier-3 apps run unprivileged; capability-needing apps belong in Tier 2", name)
	case len(svc.CapAdd) > 0:
		return nil, reject("service %q uses cap_add — Tier-3 apps get no added capabilities", name)
	case svc.Build != nil:
		return nil, reject("service %q declares build: — apps must ship a prebuilt image, not a Dockerfile", name)
	case svc.Extends != nil:
		return nil, reject("service %q uses extends: — apps must be self-contained in one compose file", name)
	case len(svc.Devices) > 0:
		return nil, reject("service %q declares devices: — remove it and list the device paths in the manifest's permissions.devices", name)
	case svc.UseAPI:
		return nil, reject("service %q sets use_api_socket: true — apps get no access to Docker", name)
	case svc.Deploy.Replicas != nil && *svc.Deploy.Replicas > 1:
		// moose is a single-node appliance: a second replica buys no
		// availability and Caddy routes to one upstream alias per instance.
		// The main service additionally has its container_name pinned for the
		// per-app Logs tail (APP_LIFECYCLE.md # Locked: override file contents),
		// which compose refuses to scale — so reject the unsupported config at
		// admission, naming the field, instead of failing opaquely at `up`.
		return nil, reject("service %q sets deploy.replicas: %d — moose is a single-node appliance and runs one replica per service; remove deploy.replicas", name, *svc.Deploy.Replicas)
	}
	for _, h := range append(append([]hook{}, svc.PostStart...), svc.PreStop...) {
		if h.Privileged {
			return nil, reject("service %q has a post_start or pre_stop hook with privileged: true — Tier-3 apps run unprivileged", name)
		}
	}
	// Compose fills a variable in after these checks, so the value here would
	// not be the value that runs.
	for _, f := range []struct{ field, val string }{
		{"network_mode", svc.NetworkMode}, {"pid", svc.Pid}, {"ipc", svc.Ipc}, {"userns_mode", svc.UsernsMode},
		{"cgroup", svc.Cgroup}, {"uts", svc.UTS},
	} {
		if strings.Contains(f.val, "$") {
			return nil, reject("service %q uses a variable in %s: — write the value itself", name, f.field)
		}
	}
	if m := svc.NetworkMode; m == "host" || m == "none" || strings.HasPrefix(m, "container:") {
		return nil, reject("service %q sets network_mode: %s — not allowed; moose manages app networking", name, m)
	}
	for _, ns := range []struct{ field, val string }{
		{"pid", svc.Pid}, {"ipc", svc.Ipc}, {"userns_mode", svc.UsernsMode},
		{"cgroup", svc.Cgroup}, {"uts", svc.UTS},
	} {
		if ns.val == "host" {
			return nil, reject("service %q sets %s: host — host namespace sharing is not allowed", name, ns.field)
		}
	}
	for _, check := range []func() error{
		func() error { return checkUser(name, svc.User) },
		func() error { return checkNames(name, svc) },
		func() error { return checkIsolation(name, svc) },
		func() error { return checkEnvFile(name, svc.EnvFile) },
	} {
		if err := check(); err != nil {
			return nil, err
		}
	}
	var binds []bind
	for _, v := range svc.Volumes {
		src, err := checkVolume(name, v)
		if err != nil {
			return nil, err
		}
		if src != "" {
			binds = append(binds, bind{name, src})
		}
	}
	for _, v := range svc.VolumesFrom {
		from, ok := v.(string)
		if !ok || strings.HasPrefix(from, "container:") || strings.Contains(from, "$") {
			return nil, reject("service %q uses volumes_from: %v — name only a service of this compose file", name, v)
		}
	}
	return binds, nil
}

// checkEnvFile allows only the app's own .env, which moose writes. A pasted
// compose ships no other file, and compose reads env_file from the box.
func checkEnvFile(svc string, v any) error {
	entries, ok := v.([]any)
	if !ok {
		if v == nil {
			return nil
		}
		entries = []any{v}
	}
	for _, e := range entries {
		if m, ok := e.(map[string]any); ok {
			e = m["path"]
		}
		if p, ok := e.(string); !ok || path.Clean(p) != ".env" {
			return reject("service %q reads env_file %v — only the app's own .env is allowed; put the settings under environment:", svc, e)
		}
	}
	return nil
}

// checkUser rejects a numeric `user:` (any numeric UID or GID component).
// A compose-named number is read in the HOST user namespace — moose runs no
// userns remap — so it could alias a real host principal: a system account,
// or a moose user in the 3000+ range (APP_ISOLATION.md # Runtime identity &
// data ownership). moose owns the runtime UID; the brain's override pins
// `user:` on every service regardless. A non-numeric name (`user: postgres`)
// is left alone — it resolves in the container's own /etc/passwd and the
// override wins anyway.
func checkUser(name string, u any) error {
	val, ok := u.(string)
	if !ok {
		if u == nil {
			return nil
		}
		// Bare YAML scalar like `user: 1000` (or 1000.5; any non-string is
		// numeric as far as compose's uid syntax is concerned).
		return reject("service %q sets a numeric user: (%v) — moose assigns every app's runtime UID; remove it (a folderless app that needs a non-root identity declares service_user: true in its manifest)", name, u)
	}
	for _, part := range strings.SplitN(val, ":", 2) {
		if part == "" {
			continue
		}
		if _, err := strconv.Atoi(part); err == nil {
			return reject("service %q sets a numeric user: (%q) — moose assigns every app's runtime UID; remove it (a folderless app that needs a non-root identity declares service_user: true in its manifest)", name, val)
		}
	}
	return nil
}

// checkVolume allows only bind mounts of a folder or file inside the app's own
// folder (./data/…). Absolute host paths, paths that leave the folder, the
// folder itself and named volumes are rejected (APP_MANIFEST.md: bind mounts
// only, no Docker named volumes for app data). A variable in the type or the
// source is rejected too: compose fills it in after this check. It returns the
// cleaned bind source, or "" for a mount that binds nothing.
func checkVolume(svc string, v any) (string, error) {
	switch t := v.(type) {
	case string:
		src, _, _ := strings.Cut(t, ":")
		return classifyBindSource(svc, src)
	case map[string]any:
		typ, _ := t["type"].(string)
		src, _ := t["source"].(string)
		if strings.Contains(typ, "$") {
			return "", reject("service %q uses a variable in a volume type: — write the value itself", svc)
		}
		if strings.Contains(src, "$") || typ == "bind" || isPath(src) {
			return classifyBindSource(svc, src)
		}
		if typ == "volume" || (typ == "" && src != "") {
			return "", reject("service %q mounts named volume %q — use a relative bind mount like ./data/%s instead", svc, src, src)
		}
		return "", nil
	default:
		return "", nil
	}
}

func classifyBindSource(svc, src string) (string, error) {
	switch {
	case strings.Contains(src, "$"):
		return "", reject("service %q binds %q, which uses a variable — write the path itself, like ./data/…", svc, src)
	case strings.HasPrefix(src, "/"):
		return "", reject("service %q binds absolute host path %q — only relative paths under the app's data dir (./data/…) are allowed", svc, src)
	case src == "" || isPath(src):
		// The same rule as a storage path: inside the app's folder, not the
		// folder itself, and not a file moose keeps there.
		clean, err := manifest.CleanStoragePath(src)
		if err != nil {
			return "", reject("service %q binds %q, which %v", svc, src, err)
		}
		return clean, nil
	default:
		return "", reject("service %q mounts named volume %q — use a relative bind mount like ./data/%s instead", svc, src, src)
	}
}

// isPath reports whether a volume source is a filesystem path (bind) rather
// than a named-volume reference. Compose treats sources starting with . or /
// as paths; everything else is a named volume.
func isPath(src string) bool {
	return strings.HasPrefix(src, "/") || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || src == "." || src == ".."
}

// validateSyntax shells out to `docker compose config -q`, which parses and
// validates the file (catching malformed compose before we write any state).
func validateSyntax(ctx context.Context, composeBytes []byte) error {
	dir, err := os.MkdirTemp("", "moose-admit-")
	if err != nil {
		return fmt.Errorf("admission tempdir: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(path, composeBytes, 0o600); err != nil {
		return fmt.Errorf("admission write: %w", err)
	}
	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", path, "config", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		return reject("invalid compose file: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
