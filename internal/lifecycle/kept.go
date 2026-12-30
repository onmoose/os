package lifecycle

// What a built app keeps outside /moose/data: the folders its image names in
// VOLUME lines, and what moose can see it wrote elsewhere (APP_HOSTING.md #
// Data that would be lost).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/manifest"
)

// keptDir holds one folder per VOLUME path, in the instance dir. Not under
// data/: the app can write there, so it could put a link where a folder was,
// and Docker follows that link at the next start of the container.
const keptDir = "kept"

// atRiskTimeout bounds the whole look at an app, so its page gets an answer also
// when Docker is stuck.
const atRiskTimeout = 10 * time.Second

// maxKept is the most VOLUME paths one app can have.
const maxKept = 10

// dataPaths is what `data` in moose.yml adds to the kept paths. The data folder
// is kept already.
func dataPaths(data []string) ([]string, error) {
	var out []string
	for _, p := range data {
		if p == manifest.BuiltDataDir || strings.HasPrefix(p, manifest.BuiltDataDir+"/") {
			continue
		}
		if !builder.Keepable(p) {
			return nil, projectFailure(manifest.ProjectFile + ": `data`: moose cannot keep " + strconv.Quote(p) + ", because the system fills it again at each start")
		}
		out = append(out, p)
	}
	return out, nil
}

// keptPaths is the paths the app kept before and the ones the new version
// names, in its image and in moose.yml. They are not trusted. wrote says moose
// wrote the Dockerfile, so a message does not send the user to it.
func keptPaths(before, image []string, wrote bool) ([]string, error) {
	where, many := "the VOLUME lines of the Dockerfile, or from `data` in "+manifest.ProjectFile, "folders from VOLUME lines"
	if wrote {
		where, many = "`data` in "+manifest.ProjectFile, "folders of an app"
	}
	all := append(slices.Clone(before), image...)
	slices.Sort(all)
	all = slices.Compact(all)
	for _, p := range all {
		// ":" splits a compose volume, and compose fills in "$".
		if strings.ContainsFunc(p, func(r rune) bool { return r == ':' || r == '$' || unicode.IsControl(r) }) {
			return nil, &deployFailure{kind: DeployFailedBuild, msg: "moose cannot use the VOLUME line of the Dockerfile: the path " + strconv.Quote(p) + " has a character that is not allowed"}
		}
	}
	// A new path inside a folder with the app's data would be mounted over it,
	// and hide what is there.
	for _, p := range all {
		for _, old := range before {
			if manifest.PathWithin(p, old) && !slices.Contains(before, p) {
				return nil, &deployFailure{kind: DeployFailedBuild, msg: fmt.Sprintf("moose already keeps %s for this app, and this version names %s inside it, which would hide the files that are there. Remove %s from %s", old, p, p, where)}
			}
		}
	}
	if len(all) > maxKept {
		return nil, &deployFailure{kind: DeployFailedBuild, msg: fmt.Sprintf("moose keeps at most %d %s, and this app has %d, counting the ones from earlier versions", maxKept, many, len(all))}
	}
	return all, nil
}

// keptName is the folder of a path. The hash keeps two paths apart, and the
// words before it are for a person who looks.
func keptName(p string) string {
	words := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(p))
	words = strings.Trim(words[:min(len(words), 40)], "-")
	sum := sha256.Sum256([]byte(p))
	return words + "-" + hex.EncodeToString(sum[:16])
}

// emptyDir reports whether dir has nothing in it.
func emptyDir(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

// addKeptVolumes mounts a folder of the instance at each path, on service. It
// is a named volume bound to that folder and not a plain bind, so that Docker
// copies the image's files and their owners into it while it is empty. moose
// makes the folder and gives an empty one to the app's user: Docker replaces
// that with the image's owner when the image has the path, and leaves it when
// the image does not, as for a `data` path the app makes itself.
func (m *Manager) addKeptVolumes(id string, override, service map[string]any, iso isolation) error {
	root, err := filepath.Abs(filepath.Join(m.instanceDir(id), keptDir))
	if err != nil {
		return err
	}
	var mounts []string
	if have, ok := service["volumes"].([]string); ok {
		mounts = have
	}
	volumes := map[string]any{}
	own, err := iso.builtOwner()
	if err != nil {
		return err
	}
	for _, p := range iso.kept {
		name := keptName(p)
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create a kept folder: %w", err)
		}
		empty, err := emptyDir(dir)
		if err == nil && empty {
			err = m.chown(dir, own.uid, own.gid)
		}
		if err != nil {
			return fmt.Errorf("give a kept folder to the app's user: %w", err)
		}
		key := "kept-" + name
		mounts = append(mounts, key+":"+p)
		volumes[key] = map[string]any{
			"name":        "moose-" + id + "-" + key,
			"driver":      "local",
			"driver_opts": map[string]string{"type": "none", "o": "bind", "device": dir},
			"labels":      map[string]string{"moose.instance_id": id},
		}
	}
	service["volumes"] = mounts
	override["volumes"] = volumes
	return nil
}

// AtRisk is the folders in which a built app has written what looks like data
// and is not kept: the next publish loses it.
func (m *Manager) AtRisk(ctx context.Context, id string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, atRiskTimeout)
	defer cancel()
	inst, err := m.store.Get(id)
	if err != nil || inst.Unpublished() {
		return nil, err
	}
	app, err := m.store.GetBuiltApp(id)
	if err != nil {
		return nil, err
	}
	images, err := m.store.GetInstanceImages(id)
	if err != nil || len(images) == 0 {
		return nil, err
	}
	cfg, err := m.builder.Inspect(ctx, images[0].Digest)
	if err != nil {
		return nil, err
	}
	name, err := m.MainContainerName(id)
	if err != nil {
		return nil, err
	}
	diff, err := m.builder.Diff(ctx, name)
	if err != nil {
		return nil, err
	}
	return atRisk(diff, app.Volumes, cfg.WorkDir), nil
}

var (
	// System places. What an app writes there is not its users' data, except
	// inside its own WORKDIR (/usr/src/app is a common one).
	scratchRoots = []string{"/tmp", "/var/tmp", "/run", "/var/run", "/dev", "/proc", "/sys", "/var/cache", "/var/log", "/etc", "/usr"}
	scratchParts = []string{"__pycache__", ".cache", "cache", "node_modules", ".npm", "tmp"}
	scratchEnds  = []string{".pyc", ".log", ".pid", ".sock", ".lock", ".tmp"}
)

const maxAtRisk = 5

// atRisk reads the output of `docker diff` and returns the folders with what
// looks like data, the ones with the most entries first.
func atRisk(diff string, kept []string, workDir string) []string {
	within := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	if workDir == "/" {
		workDir = "" // else nothing would count as a system place
	}
	type change struct{ kind, path string }
	var changes []change
	parents := map[string]bool{}
	for line := range strings.Lines(diff) {
		kind, p, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok || !strings.HasPrefix(p, "/") {
			continue
		}
		changes = append(changes, change{kind, p})
		for d := path.Dir(p); d != "/" && !parents[d]; d = path.Dir(d) {
			parents[d] = true
		}
	}
	count := map[string]int{}
	for _, c := range changes {
		p := c.path
		switch {
		case c.kind != "A" && c.kind != "C", parents[p], p == workDir:
			continue
		case within(p, "/moose/data"), slices.ContainsFunc(kept, func(d string) bool { return within(p, d) }):
			continue
		case (workDir == "" || !within(p, workDir)) && slices.ContainsFunc(scratchRoots, func(d string) bool { return within(p, d) }):
			continue
		case slices.ContainsFunc(strings.Split(p, "/"), func(part string) bool { return slices.Contains(scratchParts, part) }):
			continue
		case slices.ContainsFunc(scratchEnds, func(end string) bool { return strings.HasSuffix(p, end) }):
			continue
		}
		dir := path.Dir(p)
		if dir == "/" {
			dir = p // "/" would take in every other folder
		}
		count[dir]++
	}
	// A folder inside another one is counted with it. The outer one comes
	// first in path order.
	var folders []string
	for _, d := range slices.Sorted(maps.Keys(count)) {
		i := slices.IndexFunc(folders, func(f string) bool { return within(d, f) })
		if i < 0 {
			folders = append(folders, d)
			continue
		}
		count[folders[i]] += count[d]
	}
	slices.SortStableFunc(folders, func(a, b string) int { return count[b] - count[a] })
	return folders[:min(len(folders), maxAtRisk)]
}
