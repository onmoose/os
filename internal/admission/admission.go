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

// Check applies the structural rejection rules to the verbatim YAML, then
// validates the compose syntax via `docker compose config`. The rules come
// first, so Compose never opens a file that a refused compose names. They
// inspect the raw (un-normalized) compose so relative bind paths aren't
// rewritten to absolute by compose's normalization.
func Check(ctx context.Context, composeBytes []byte) error {
	if err := CheckStructure(ctx, composeBytes); err != nil {
		return err
	}
	return validateSyntax(ctx, composeBytes)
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
	doc, err := parseCompose(composeBytes)
	if err != nil {
		return err
	}
	services, networks := mapping(doc["services"]), mapping(doc["networks"])
	for _, name := range sortedKeys(services) {
		svc := mapping(services[name])
		if !man.Permissions.Internet {
			nets, _ := serviceNetworks(svc["networks"])
			for _, n := range sortedKeys(nets) {
				if mapping(networks[n])["internal"] != true {
					return reject("service %q joins network %q, and the app has no internet permission — set internal: true on that network, or remove it", name, n)
				}
			}
		}
		if man.ImageUser && svc["user"] != nil {
			return reject("manifest sets image_user: true and service %q sets user: in the compose, so the image's own user would not apply. Remove user: from the compose (APP_MANIFEST.md # B)", name)
		}
	}
	return nil
}

// The keys a compose may use. Admission refuses any other key, so a key that
// Compose adds later is refused until someone decides it is safe. A key belongs
// here when it changes nothing outside the app's containers, or when a rule
// below checks its value. x- keys are always allowed.
var (
	topKeys = keySet("services", "networks", "configs", "name", "version")

	serviceKeys = keySet(
		// What runs inside the container, and when.
		"image", "command", "entrypoint", "environment", "working_dir", "labels", "healthcheck",
		"depends_on", "restart", "init", "tty", "stdin_open", "stop_signal", "stop_grace_period",
		"profiles", "platform", "pull_policy", "expose", "configs",
		// The container's own memory, files and limits, or less than the default.
		"read_only", "tmpfs", "shm_size", "ulimits", "cap_drop", "mem_limit", "mem_reservation", "cpus", "pids_limit",
		// Checked below.
		"volumes", "volumes_from", "env_file", "networks", "container_name", "hostname", "domainname",
		"user", "security_opt", "deploy",
	)

	// A configs entry holds its text in the compose. file: and environment:
	// would read from the box.
	configKeys = keySet("content")

	volumeKeys      = keySet("type", "source", "target", "read_only", "consistency", "bind", "tmpfs")
	volumeBindKeys  = keySet("create_host_path")
	volumeTmpfsKeys = keySet("size", "mode")

	deployKeys   = keySet("replicas", "resources")
	resourceKeys = keySet("limits", "reservations")
	// Not rtprio, nice or rttime: with them an app can take the CPU from the
	// rest of the box.
	ulimitKeys = keySet("nofile", "nproc", "core", "stack", "memlock", "fsize", "data", "as", "cpu", "rss", "locks", "msgqueue", "sigpending")

	limitKeys       = keySet("cpus", "memory", "pids")
	reservationKeys = keySet("cpus", "memory")

	networkKeys        = keySet("driver", "internal", "labels", "attachable", "enable_ipv6", "external")
	serviceNetworkKeys = keySet("aliases", "priority", "gw_priority")
)

// What to do instead, for the refused keys people often paste.
var (
	topHints = map[string]string{
		"include": "apps must be self-contained in one compose file",
		"secrets": "use environment: instead",
		"volumes": "named volumes are not supported; use a bind mount like ./data/name and remove this block",
	}

	serviceHints = map[string]string{
		"ports":          "host ports are not allowed; moose routes apps via Caddy on internal networks, so remove the ports mapping",
		"privileged":     "apps run unprivileged; remove it",
		"cap_add":        "apps get no added capabilities; remove it",
		"build":          "apps must ship a prebuilt image, not a Dockerfile",
		"extends":        "apps must be self-contained in one compose file",
		"network_mode":   "moose manages app networking; remove it",
		"pid":            "namespace sharing is not allowed; remove it",
		"ipc":            "namespace sharing is not allowed; remove it",
		"userns_mode":    "namespace sharing is not allowed; remove it",
		"devices":        "list the device paths in the manifest's permissions.devices",
		"gpus":           "set permissions.gpu in the manifest",
		"use_api_socket": "apps get no access to Docker; remove it",
		"logging":        "moose keeps and shows app logs itself; remove it",
		"post_start":     "hooks are not supported; run the step in the entrypoint or in a one-off service",
		"pre_stop":       "hooks are not supported; run the step in the entrypoint",
		"secrets":        "use environment: instead",
	}
)

func keySet(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

// checkKeys refuses the first key of m that is not allowed. where names the
// block in the message.
func checkKeys(where string, m map[string]any, allowed map[string]bool, hints map[string]string) error {
	for _, key := range sortedKeys(m) {
		if allowed[key] || strings.HasPrefix(key, "x-") {
			continue
		}
		field := key + ":"
		switch v := m[key].(type) {
		case string, bool, int:
			field = fmt.Sprintf("%s: %v", key, v)
		}
		hint := hints[key]
		if hint == "" {
			hint = "moose does not allow this key; remove it"
		}
		return reject("%s sets %s — %s", where, field, hint)
	}
	return nil
}

// mapping returns v as a mapping, or an empty one.
func mapping(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// block is mapping for a value that must be a mapping or absent.
func block(where string, v any) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok && v != nil {
		return nil, reject("%s must be a mapping", where)
	}
	return m, nil
}

// list reads a value that must be a list or absent.
func list(where string, v any) ([]any, error) {
	l, ok := v.([]any)
	if !ok && v != nil {
		return nil, reject("%s must be a list", where)
	}
	return l, nil
}

// parseCompose reads the one YAML document of a compose file. It refuses what
// Compose would read differently from these rules: a second document, which
// Compose merges into the first, and a tag such as !reset or !override.
func parseCompose(composeBytes []byte) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(composeBytes))
	var doc map[string]any
	for i := 0; ; i++ {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return doc, nil
		}
		if err != nil {
			return nil, reject("compose is not valid YAML: %v", err)
		}
		if err := checkTags(&node); err != nil {
			return nil, err
		}
		var v any
		if err := node.Decode(&v); err != nil {
			return nil, reject("compose is not valid YAML: %v", err)
		}
		switch {
		case i == 0:
			if doc, err = block("compose", v); err != nil {
				return nil, err
			}
		case v != nil: // an empty document, as a trailing --- leaves, is fine
			return nil, reject("compose holds more than one YAML document — keep it all in one, with no --- in the middle")
		}
	}
}

func checkTags(n *yaml.Node) error {
	switch n.ShortTag() {
	case "", "!!str", "!!int", "!!bool", "!!null", "!!float", "!!map", "!!seq", "!!timestamp", "!!merge":
	default:
		return reject("compose uses the YAML tag %s on line %d — remove it", n.ShortTag(), n.Line)
	}
	for _, c := range n.Content {
		if err := checkTags(c); err != nil {
			return err
		}
	}
	return nil
}

// CheckStructure runs only the structural rejection rules — no daemon needed.
// Used by unit tests and as the admission seam in lifecycle tests, where
// shelling out to `docker compose config -q` would turn pure unit tests into
// flaky integration tests.
func CheckStructure(_ context.Context, composeBytes []byte) error {
	doc, err := parseCompose(composeBytes)
	if err != nil {
		return err
	}
	services, err := block("services", doc["services"])
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return reject("compose declares no services")
	}
	// Iterate in sorted order so rejection messages are stable across runs;
	// without this, table-driven tests would be flaky on the "first failing
	// service" message.
	var binds []bind
	for _, name := range sortedKeys(services) {
		svc, err := block("service "+strconv.Quote(name), services[name])
		if err != nil {
			return err
		}
		svcBinds, err := checkService(name, svc)
		if err != nil {
			return err
		}
		binds = append(binds, svcBinds...)
	}
	// The top level comes after the services, so a named volume is reported
	// where it is mounted before the volumes: block that declares it.
	if err := checkKeys("compose", doc, topKeys, topHints); err != nil {
		return err
	}
	for _, top := range []struct {
		field string
		check func(where string, m map[string]any) error
	}{
		{"configs", func(where string, m map[string]any) error { return checkKeys(where, m, configKeys, nil) }},
		{"networks", checkNetwork},
	} {
		entries, err := block(top.field, doc[top.field])
		if err != nil {
			return err
		}
		for _, name := range sortedKeys(entries) {
			where := fmt.Sprintf("%s entry %q", top.field, name)
			m, err := block(where, entries[name])
			if err != nil {
				return err
			}
			if err := top.check(where, m); err != nil {
				return err
			}
		}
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
// settings.
func checkNetwork(where string, n map[string]any) error {
	if err := checkKeys(where, n, networkKeys, map[string]string{
		"name": "an app may only use networks of its own",
	}); err != nil {
		return err
	}
	for _, key := range sortedKeys(n) {
		val := n[key]
		switch {
		case strings.HasPrefix(key, "x-"):
		case strings.Contains(fmt.Sprint(val), "$"):
			return reject("%s uses a variable in %s: — write the value itself", where, key)
		case key == "driver" && val != "bridge" && val != "" && val != nil:
			return reject("%s sets driver: %v — only the default bridge driver is allowed", where, val)
		case key == "external" && val != false:
			return reject("%s is external: — an app may only use networks of its own", where)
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
func checkNames(svc string, s map[string]any) error {
	nets, ok := serviceNetworks(s["networks"])
	if !ok {
		return reject("service %q has a networks: block that moose cannot read", svc)
	}
	type dnsName struct {
		field string
		val   any
	}
	names := []dnsName{{"service name", svc}}
	for _, field := range []string{"container_name", "hostname", "domainname"} {
		if v := s[field]; v != nil {
			names = append(names, dnsName{field, v})
		}
	}
	for _, net := range sortedKeys(nets) {
		if strings.Contains(net, "$") {
			return reject("service %q uses a variable in networks: — write the name itself", svc)
		}
		where := fmt.Sprintf("service %q, network %q,", svc, net)
		if err := checkKeys(where, nets[net], serviceNetworkKeys, nil); err != nil {
			return err
		}
		aliases, err := list(where+" aliases", nets[net]["aliases"])
		if err != nil {
			return err
		}
		for _, a := range aliases {
			names = append(names, dnsName{"network alias", a})
		}
	}
	for _, n := range names {
		val := fmt.Sprint(n.val)
		if strings.Contains(val, "$") {
			return reject("service %q uses a variable in its %s — write the value itself", svc, n.field)
		}
		// A name with a dot can be a real address on the internet, and moose's
		// own containers would then find the app there.
		if strings.Contains(val, ".") && !reservedName(val) {
			return reject("service %q uses the %s %q — a name must not have a dot", svc, n.field, val)
		}
		if reservedName(val) {
			return reject("service %q uses the %s %q, which moose keeps for itself — choose another name", svc, n.field, val)
		}
	}
	return nil
}

// checkDeploy allows one replica and memory and CPU settings.
func checkDeploy(svc string, v any) error {
	where := fmt.Sprintf("service %q, deploy,", svc)
	deploy, err := block(where, v)
	if err != nil {
		return err
	}
	if err := checkKeys(where, deploy, deployKeys, nil); err != nil {
		return err
	}
	if n := deploy["replicas"]; n != nil {
		// moose is a single-node appliance: a second replica buys no
		// availability and Caddy routes to one upstream alias per instance.
		// The main service also has its container_name pinned for the per-app
		// Logs tail (APP_LIFECYCLE.md # Locked: override file contents), which
		// compose refuses to scale.
		if i, ok := n.(int); !ok || i > 1 {
			return reject("service %q sets deploy.replicas: %v — moose is a single-node appliance and runs one replica per service; remove deploy.replicas", svc, n)
		}
	}
	resources, err := block(where+" resources", deploy["resources"])
	if err != nil {
		return err
	}
	if err := checkKeys(where+" resources", resources, resourceKeys, nil); err != nil {
		return err
	}
	for _, part := range []struct {
		field   string
		allowed map[string]bool
	}{{"limits", limitKeys}, {"reservations", reservationKeys}} {
		m, err := block(where+" resources."+part.field, resources[part.field])
		if err != nil {
			return err
		}
		if err := checkKeys(where+" resources."+part.field, m, part.allowed, map[string]string{
			"devices": "set permissions.gpu or permissions.devices in the manifest",
		}); err != nil {
			return err
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// checkService checks one service and returns its bind sources.
func checkService(name string, svc map[string]any) ([]bind, error) {
	where := fmt.Sprintf("service %q", name)
	if err := checkKeys(where, svc, serviceKeys, serviceHints); err != nil {
		return nil, err
	}
	if err := checkUser(name, svc["user"]); err != nil {
		return nil, err
	}
	if err := checkNames(name, svc); err != nil {
		return nil, err
	}
	if err := checkDeploy(name, svc["deploy"]); err != nil {
		return nil, err
	}
	ulimits, err := block(where+" ulimits", svc["ulimits"])
	if err != nil {
		return nil, err
	}
	if err := checkKeys(where+", ulimits,", ulimits, ulimitKeys, nil); err != nil {
		return nil, err
	}
	opts, err := list(where+" security_opt", svc["security_opt"])
	if err != nil {
		return nil, err
	}
	for _, o := range opts {
		if o != "no-new-privileges" && o != "no-new-privileges:true" {
			return nil, reject("service %q sets security_opt: %v — only no-new-privileges is allowed", name, o)
		}
	}
	froms, err := list(where+" volumes_from", svc["volumes_from"])
	if err != nil {
		return nil, err
	}
	for _, v := range froms {
		from, ok := v.(string)
		if !ok || strings.HasPrefix(from, "container:") || strings.Contains(from, "$") {
			return nil, reject("service %q uses volumes_from: %v — name only a service of this compose file", name, v)
		}
	}
	if err := checkEnvFile(name, svc["env_file"]); err != nil {
		return nil, err
	}
	volumes, err := list(where+" volumes", svc["volumes"])
	if err != nil {
		return nil, err
	}
	var binds []bind
	for _, v := range volumes {
		src, err := checkVolume(name, v)
		if err != nil {
			return nil, err
		}
		if src != "" {
			binds = append(binds, bind{name, src})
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
// folder (./data/…) and tmpfs mounts. Absolute host paths, paths that leave the
// folder, the folder itself and named volumes are rejected (APP_MANIFEST.md:
// bind mounts only, no Docker named volumes for app data). A variable in the
// type or the source is rejected too: compose fills it in after this check. It
// returns the cleaned bind source, or "" for a mount that binds nothing.
func checkVolume(svc string, v any) (string, error) {
	switch t := v.(type) {
	case string:
		src, _, _ := strings.Cut(t, ":")
		if strings.Contains(src, "$") {
			src = t // a default such as ${X:-./data} has a ":" of its own
		}
		return classifyBindSource(svc, src)
	case map[string]any:
		where := fmt.Sprintf("service %q, volume,", svc)
		if err := checkKeys(where, t, volumeKeys, nil); err != nil {
			return "", err
		}
		for _, sub := range []struct {
			key     string
			allowed map[string]bool
		}{{"bind", volumeBindKeys}, {"tmpfs", volumeTmpfsKeys}} {
			m, err := block(where+" "+sub.key, t[sub.key])
			if err != nil {
				return "", err
			}
			if err := checkKeys(where+" "+sub.key, m, sub.allowed, nil); err != nil {
				return "", err
			}
		}
		typ, _ := t["type"].(string)
		src, _ := t["source"].(string)
		switch {
		case strings.Contains(typ, "$"):
			return "", reject("service %q uses a variable in a volume type: — write the value itself", svc)
		case strings.Contains(src, "$") || typ == "bind" || isPath(src):
			return classifyBindSource(svc, src)
		case typ == "volume" || (typ == "" && src != ""):
			return "", reject("service %q mounts named volume %q — use a relative bind mount like ./data/%s instead", svc, src, src)
		case typ != "tmpfs" && typ != "":
			return "", reject("service %q uses a volume of type %q — use a bind mount or tmpfs", svc, typ)
		}
		return "", nil
	default:
		return "", reject("service %q has a volume entry moose cannot read: %v", svc, v)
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
	// env_file: .env is the .env moose writes at install. Compose fails on a
	// missing env file, so give it an empty one.
	if err := os.WriteFile(filepath.Join(dir, ".env"), nil, 0o600); err != nil {
		return fmt.Errorf("admission write: %w", err)
	}
	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", path, "config", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		return reject("invalid compose file: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
