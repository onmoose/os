package lifecycle

// The app update transaction (APP_LIFECYCLE.md # update + rollback,
// UPDATES.md # 4, #631). It moves one instance to the catalog's new version
// and, when the new version fails, puts the old version back on its old data.
//
// The order of the steps is set by what the pre-update snapshot needs
// (snapshot.go): the app must be stopped while its data is copied, and the
// snapshot reads the manifest on disk to find the data volumes. So:
//
//  1. Under the instance's lock and one of the global install/update slots,
//     load and classify the new version, and admit it. Nothing has changed.
//  2. Write the row `updating`, then pull the new images while the old
//     version still runs (the downtime is only the switch). For an app in the
//     image tier, read the new images' users and refuse a change.
//  3. Keep the previous generation: copies of manifest.yml, compose.yml,
//     compose.override.yml and .env as <name>.prev, and the image pins in
//     instance_images_prev.
//  4. Stop the old version, then take the snapshot of its data.
//  5. Write the new manifest, compose, pins, secrets, managed services,
//     override and .env, then `compose up -d` and wait for it to be healthy.
//  6. Healthy: flip the route and write version, name and `running` in one
//     store write.
//
// A failure before step 4 leaves the old version running and changes nothing
// but the failure record. A failure after it rolls back: stop, restore the
// snapshot, put the previous generation back, start the old version. A good
// rollback ends in `running` with the failure recorded on the row; a rollback
// that cannot bring the old version back ends in `update_failed`.
//
// Progress is written to update.json in the instance dir, so a brain that
// stops in the middle knows on its next start how far the update got and
// puts the old version back (recoverUpdates, called by Reconcile).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/onmoose/os/internal/admission"
	"github.com/onmoose/os/internal/catalog"
	"github.com/onmoose/os/internal/events"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/protocol"
	"github.com/onmoose/os/internal/store"

	"gopkg.in/yaml.v3"
)

// updateHealthMargin is how long past the app's start period an update waits
// for the new version to become healthy, so a slow app is not rolled back for
// being slow (UPDATES.md # 4 step 6). With the default start period of 60s the
// budget is 120s, the same as install.
const updateHealthMargin = 60 * time.Second

// ErrNoUpdate is returned when the catalog has no other version of the app:
// the app is on the catalog's version, it is a Door-2 app (no catalog entry),
// or the catalog no longer lists it.
var ErrNoUpdate = errors.New("there is no update for this app")

// ErrUpdateNotRunning is returned for an app that is not running. An update
// starts from a running app, so the box can tell a good update from a broken
// one by its health.
var ErrUpdateNotRunning = errors.New("start the app before you update it")

// ErrImageUserChange refuses an update of an app in the image tier whose new
// image runs as another user: the owner of its data follows that user
// (APP_ISOLATION.md # User-namespace tiers).
var ErrImageUserChange = errors.New("this version of the app runs as a different user inside its container, so its data would need a new owner. To use it, uninstall the app and install it again")

// updateFiles are the files of the current generation an update keeps a copy
// of, as <name>.prev, next to the current ones (APP_LIFECYCLE.md # on-disk
// layout per instance).
var updateFiles = []string{"manifest.yml", "compose.yml", "compose.override.yml", ".env"}

const updateRecordFile = "update.json"

// prevRecordFile is the record of the last good update, kept with the
// previous generation: what the update added, so a rollback by hand can drop
// it again (#634, rollback.go). olderSuffix marks the copy of an older
// previous generation that an update keeps while it runs, and puts back when
// it does not go through.
const (
	prevRecordFile = "update.prev.json"
	olderSuffix    = ".old"
)

// updateRecord is how far an update got, in update.json. It is written before
// each step that changes something a rollback must undo.
type updateRecord struct {
	From string `json:"from"` // the version the instance ran
	To   string `json:"to"`   // the version it moves to
	// PrevKept: the .prev copies and the previous pins are complete.
	PrevKept bool `json:"prev_kept,omitempty"`
	// SnapshotTaken: the snapshot of From is complete; a rollback restores it.
	SnapshotTaken bool `json:"snapshot_taken,omitempty"`
	// PrevVolumes is a built app's kept paths before this publish. Going back
	// forgets the paths the version added, as it restores what was in them.
	PrevVolumes *[]string `json:"prev_volumes,omitempty"`
	// Writing: the new files may be on disk; a rollback puts the .prev copies
	// and the previous pins back.
	Writing bool `json:"writing,omitempty"`
	// AddedServices and AddedSecrets are what the new version added; a
	// rollback drops them.
	AddedServices []string `json:"added_services,omitempty"`
	AddedSecrets  []string `json:"added_secrets,omitempty"`
	// MovedServices are the managed databases the new version moved to
	// another major version (#635, servicemove.go). A rollback drops the
	// database on the new major and points the app back at the old one.
	MovedServices []movedService `json:"moved_services,omitempty"`
	// AddedConfig is the config fields the new version adds that got their
	// default, by app_env.
	AddedConfig []string `json:"added_config,omitempty"`
	// NetworkRemade: the app's own network was made again for the new
	// version's internet permission; a rollback makes it again for the old
	// one (#633).
	NetworkRemade bool `json:"network_remade,omitempty"`
	// NewImages are the new version's pins; DroppedImages the previous
	// generation this update replaced. Both are removed from the image store
	// when nothing uses them any more.
	NewImages     []store.InstanceImage `json:"new_images,omitempty"`
	DroppedImages []store.InstanceImage `json:"dropped_images,omitempty"`
	// OlderKept: the previous generation from before this update is kept as
	// <name>.prev.old, and DroppedImages are its pins. An update that does
	// not go through puts it back, so the rollback by hand to it still works
	// (#634).
	OlderKept bool `json:"older_kept,omitempty"`
	// Rollback: this record is a rollback by hand to From, not an update
	// (#634). A brain that stops in the middle finishes it at the next start.
	Rollback bool `json:"rollback,omitempty"`
	// Was is the state a built app had before a publish that did not start from
	// `running` ("stopped" or "failed", #727). An undo puts the app back in it
	// and starts nothing. Empty means running, as for every store app.
	Was string `json:"was,omitempty"`
	// PrevTier is the tier a built app had, when the new image needs another
	// one. An undo puts it back; the snapshot has the old owners of the data.
	PrevTier string `json:"prev_tier,omitempty"`
	// UndoDone: the undo finished, and the previous generation may already
	// hold the older copy again. A brain that stops after this must not run
	// the undo again, or it would copy that older version over the current
	// files; it only finishes the record.
	UndoDone bool `json:"undo_done,omitempty"`
}

// was is the state the app goes back to when this update does not go through.
func (r updateRecord) was() string {
	if r.Was == "" {
		return "running"
	}
	return r.Was
}

// updateHealthBudget is how long an update waits for the new version: its
// health_probe start_period (the default when it declares none) plus the
// margin, and never less than healthWait.
func (m *Manager) updateHealthBudget(man *manifest.Manifest) time.Duration {
	sp := m.defaultStartPeriod
	if man.HealthProbe != nil && man.HealthProbe.StartPeriod > 0 {
		sp = man.HealthProbe.StartPeriod
	}
	return max(m.healthWait, sp+m.updateMargin)
}

// Update moves an instance to the catalog's version of its app
// (APP_LIFECYCLE.md # update + rollback). See the file comment for the steps.
// It returns an error the dashboard can show as it is: plain words, with the
// detail in the log.
func (m *Manager) Update(ctx context.Context, id string, progress func(step string)) error {
	step := func(s string) {
		if progress != nil {
			progress(s)
		}
	}
	defer m.lockInstance(id)()
	release, err := m.acquireHeavy(ctx)
	if err != nil {
		return err
	}
	defer release()
	// The names a database move holds go when the update has ended,
	// rollback included (#635).
	defer m.releaseMoveNames(id)

	inst, err := m.store.Get(id)
	if err != nil {
		return err
	}
	if inst.State != "running" {
		return ErrUpdateNotRunning
	}
	if inst.Version == manifest.CustomVersion || inst.Built() {
		return ErrNoUpdate
	}

	// 1. Load, classify and admit the new version. Nothing changes here.
	step("checking_update")
	entry, err := m.catalogEntry(inst.ManifestID)
	if errors.Is(err, catalog.ErrNotFound) {
		m.setUpdateCheck(inst, store.UpdateCheck{})
		return ErrNoUpdate
	}
	if err != nil {
		slog.Warn("update: read the catalog entry", "instance_id", id, "manifest_id", inst.ManifestID, "err", err)
		return errors.New("moose could not read the app store. Try again later")
	}
	if entry.Version == inst.Version {
		m.setUpdateCheck(inst, store.UpdateCheck{})
		return ErrNoUpdate
	}
	newMan, newCompose, err := m.catalogLoad(ctx, inst.ManifestID)
	if errors.Is(err, manifest.ErrUnsupportedManifestVersion) {
		check := needsNewerMoose(entry.Version)
		m.setUpdateCheck(inst, check)
		return errors.New(check.Reason)
	}
	if err != nil {
		slog.Warn("update: load the new version", "instance_id", id, "manifest_id", inst.ManifestID, "err", err)
		return errors.New("moose could not download the new version from the app store. Try again later")
	}
	if newMan.Version == inst.Version {
		m.setUpdateCheck(inst, store.UpdateCheck{})
		return ErrNoUpdate
	}
	oldMan, err := m.loadInstanceManifest(id)
	if err != nil {
		return fmt.Errorf("read the app's manifest: %w", err)
	}
	oldCompose, err := os.ReadFile(m.composeFile(id))
	if err != nil {
		return fmt.Errorf("read the app's compose file: %w", err)
	}
	wk, base, err := m.hostIdentity(ctx)
	if err != nil {
		return err
	}
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		return err
	}
	cfg, err := m.store.GetInstanceConfig(id)
	if err != nil {
		return err
	}
	sources, err := m.instanceFolderSources(id)
	if err != nil {
		return fmt.Errorf("read the app's folders: %w", err)
	}
	// The class is worked out again here, under the lock, with the manifest
	// this update applies: an update that asks for more access than the
	// owner allowed is never applied, whoever starts it (#633).
	check := classifyUpdate(inst, oldMan, newMan, grants, cfg, base, sources, m.placementProfile())
	m.setUpdateCheck(inst, check)
	if check.Status != store.UpdateAvailable {
		slog.Info("update refused", "instance_id", id, "version", inst.Version, "new_version", newMan.Version, "update_class", check.Status)
		return errors.New(check.Reason)
	}
	if err := m.admitUpdate(ctx, newMan, newCompose); err != nil {
		slog.Warn("update refused by admission", "instance_id", id, "new_version", newMan.Version, "err", err)
		m.recordUpdateFailure(inst, newMan.Version, store.UpdateFailedRefused, "The new version did not pass moose's safety checks: "+err.Error())
		return fmt.Errorf("the new version did not pass moose's safety checks: %w", err)
	}

	// 2. The row says updating from here, then the pull, with the old
	// version still running.
	if err := m.store.SetState(id, "updating"); err != nil {
		return fmt.Errorf("set state updating: %w", err)
	}
	inst.State = "updating"
	m.emitState(inst, "running")
	rec := updateRecord{From: inst.Version, To: newMan.Version}
	if err := m.writeUpdateRecord(id, rec); err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not start the update", err)
		return errors.New("moose could not start the update")
	}
	slog.Info("app update started", "instance_id", id, "name", inst.Name, "version", inst.Version, "new_version", newMan.Version)

	step("resolving_digests")
	pins, err := resolveImages(ctx, m.docker, newMan, newCompose, m.offlineInstall)
	if err != nil {
		const msg = "moose could not download the new version of the app. The old version is still running"
		m.endBeforeStop(inst, rec, store.UpdateFailedPull, msg, err)
		return errors.New(msg)
	}
	rec.NewImages = toInstanceImages(pins)
	oldPins, err := m.store.GetInstanceImages(id)
	if err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not read the app's images", err)
		return errors.New("moose could not read the app's images")
	}

	var newIDs map[string]imageIDs
	if inst.UsernsTier == store.UsernsTierImage && base > 0 {
		newIDs, err = m.checkImageUsersKept(ctx, inst, oldCompose, newCompose, oldPins, pins, base)
		if err != nil {
			if errors.Is(err, ErrImageUserChange) {
				m.setUpdateCheck(inst, store.UpdateCheck{Version: newMan.Version, Status: store.UpdateBlocked, Reason: ErrImageUserChange.Error()})
			}
			m.endBeforeStop(inst, rec, store.UpdateFailedRefused, plainOr(err, "moose could not read who the new version runs as"), err)
			return errors.New(plainOr(err, "moose could not read who the new version runs as"))
		}
	}
	iso, err := m.updateIsolation(ctx, inst, oldMan, newMan, wk, base, newIDs)
	if err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedRefused, plainOr(err, "moose could not prepare the new version"), err)
		return errors.New(plainOr(err, "moose could not prepare the new version"))
	}

	return m.applyGeneration(ctx, inst, oldMan, generation{man: newMan, compose: newCompose, pins: pins, iso: iso, base: base}, rec, step)
}

// generation is a new version of an installed app, with its images here and
// everything decided: what applyGeneration puts in place of the running one.
type generation struct {
	man     *manifest.Manifest
	compose []byte
	pins    []servicePin
	iso     isolation
	base    int // Docker's remap base
	// reown gives the app's data to the new version's user. Only a built app
	// may change it (deploy.go).
	reown bool
	// config is the values a built app's new version is made with. A store
	// app's values stay as they are.
	config []store.InstanceConfig
	// unready is called when the new version does not start or does not get
	// ready, while its containers are still there. nil for a store app.
	unready func(error)
}

// applyGeneration is steps 3 to 6 of an update, for an app of either kind: a
// store app (Update) and one built from its owner's files (deploy.go). The row
// is in `updating` and rec is written; the caller holds the instance's lock.
func (m *Manager) applyGeneration(ctx context.Context, inst store.Instance, oldMan *manifest.Manifest, gen generation, rec updateRecord, step func(string)) error {
	id := inst.ID
	newMan, newCompose, pins, iso, base := gen.man, gen.compose, gen.pins, gen.iso, gen.base
	oldPins, err := m.store.GetInstanceImages(id)
	if err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not read the app's images", err)
		return errors.New("moose could not read the app's images")
	}

	// 3. Keep the previous generation.
	step("keeping_previous")
	if rec.DroppedImages, err = m.store.GetInstancePrevImages(id); err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not keep a copy of the old version", err)
		return errors.New("moose could not keep a copy of the old version")
	}
	if len(rec.DroppedImages) > 0 {
		// The generation before this one is what a person can roll back to.
		// Keep it until this update succeeds, so a failed update does not
		// take the way back away (#634).
		kept, err := m.keepOlder(id)
		if err != nil {
			m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not keep a copy of the old version", err)
			return errors.New("moose could not keep a copy of the old version")
		}
		if kept {
			rec.OlderKept = true
			if err := m.writeUpdateRecord(id, rec); err != nil {
				m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not keep a copy of the old version", err)
				return errors.New("moose could not keep a copy of the old version")
			}
		}
	}
	if err := m.keepPrevious(id, oldPins); err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not keep a copy of the old version", err)
		return errors.New("moose could not keep a copy of the old version")
	}
	rec.PrevKept = true
	if err := m.writeUpdateRecord(id, rec); err != nil {
		m.endBeforeStop(inst, rec, store.UpdateFailedStart, "moose could not keep a copy of the old version", err)
		return errors.New("moose could not keep a copy of the old version")
	}

	// 4. Stop the old version, then copy its data.
	step("stopping")
	host := m.routeHost(inst)
	if err := m.caddy.AddSplashRoute(ctx, id, host, oldMan.Name, "updating"); err != nil {
		// A version that locks a public app to Only me must never start
		// behind the old public route: without the splash, the new
		// containers could answer anyone until the gated route goes in
		// (#660). Stop here, with the old version still running.
		if m.ownerOnly(newMan) && inst.Exposure != store.ExposureRestricted {
			const msg = "moose could not close the app while it updates, so it did not update the app. The old version is still running"
			m.endBeforeStop(inst, rec, store.UpdateFailedStart, msg, err)
			return errors.New(msg)
		}
		slog.Warn("update: caddy splash flip failed (continuing)", "instance_id", id, "host", host, "err", err)
	}
	if out, err := m.docker.ComposeStop(ctx, m.instanceDir(id), "moose-"+id); err != nil {
		return m.restartAfterStop(ctx, inst, oldMan, rec, store.UpdateFailedStart,
			"moose could not stop the old version, so it did not update the app", fmt.Errorf("compose stop: %w\n%s", err, out))
	}
	step("taking_snapshot")
	snap, err := m.TakeSnapshot(ctx, id)
	if err != nil {
		msg := "moose could not keep a copy of the app's data, so it did not update the app"
		if errors.Is(err, ErrSnapshotNoSpace) {
			msg = "There is not enough free space on the drive to keep a copy of the app's data, so moose did not update the app. Free up some space and try again"
		}
		return m.restartAfterStop(ctx, inst, oldMan, rec, store.UpdateFailedSnapshot, msg, err)
	}
	rec.SnapshotTaken = true
	if inst.UsernsTier != iso.tier {
		rec.PrevTier = inst.UsernsTier
	}
	rec.Writing = true // set before the first new file is written
	if err := m.writeUpdateRecord(id, rec); err != nil {
		rec.Writing = false
		return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart, "moose could not prepare the new version", err)
	}

	// 5. Write the new generation and start it.
	step("writing_instance_dir")
	if inst.Built() {
		if err := m.store.SetInstanceConfig(id, gen.config); err != nil {
			return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart, "moose could not give the new version its values", err)
		}
	}
	if gen.reown {
		if err := m.reownData(ctx, inst, iso); err != nil {
			return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart, "moose could not give the app's data to the new version", err)
		}
	}
	if err := m.writeNewGeneration(ctx, inst, newMan, newCompose, pins, iso, base, snap, &rec, step); err != nil {
		msg := "moose could not set up the new version"
		var me *serviceMoveError
		if errors.As(err, &me) {
			msg = me.plain
		}
		var refusal *folderRefusal
		if errors.As(err, &refusal) {
			msg = refusal.msg
		}
		return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart, msg, err)
	}
	step("compose_up")
	budget := m.updateHealthBudget(newMan)
	upCtx, cancelUp := context.WithTimeout(ctx, budget)
	out, upErr := m.docker.ComposeUp(upCtx, m.instanceDir(id), "moose-"+id)
	cancelUp()
	if upErr != nil {
		if gen.unready != nil {
			gen.unready(upErr)
		}
		return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart,
			fmt.Sprintf("The new version (%s) did not start", newMan.Version), fmt.Errorf("compose up: %w\n%s", upErr, out))
	}
	m.connectCaddy(ctx, id)
	step("waiting_healthy")
	if err := m.waitReady(ctx, inst, newMan, budget); err != nil {
		if gen.unready != nil {
			gen.unready(err)
		}
		msg := fmt.Sprintf("The new version (%s) did not become healthy", newMan.Version)
		var no *notAnswering
		if errors.As(err, &no) {
			msg = no.Error()
		}
		return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedHealth, msg, err)
	}

	// 6. Healthy: the route, then the row in one write.
	step("flipping_route")
	// A version that locks the access mode puts a public app back to Only me
	// (#660). The route builder gates it anyway; the row is written so the
	// dashboard and the probe read the same mode.
	if m.ownerOnly(newMan) && inst.Exposure != store.ExposureRestricted {
		if err := m.store.SetInstanceExposure(id, store.ExposureRestricted); err != nil {
			slog.Warn("update: could not set the app back to Only me (the route is gated anyway)", "instance_id", id, "err", err)
		} else {
			inst.Exposure = store.ExposureRestricted
			slog.Info("app exposure set", "instance_id", id, "slug", inst.Slug, "exposure", store.ExposureRestricted)
		}
	}
	upstream := fmt.Sprintf("moose-%s-%s:%d", id, newMan.MainService, newMan.MainPort)
	if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, newMan, host, upstream)); err != nil {
		slog.Warn("update: caddy upstream flip failed (continuing)", "instance_id", id, "host", host, "upstream", upstream, "err", err)
	}
	// The 7 days of the rollback by hand start when the copy of the data was
	// taken, so the button and the snapshot go at the same time (#634).
	last := store.LastUpdate{From: rec.From, At: snap.CreatedAt}
	if inst.Built() {
		if err := m.store.SetBuiltAppVolumes(id, iso.kept); err != nil {
			return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart, "moose could not record the update", err)
		}
	}
	if err := m.store.FinishInstanceUpdate(id, newMan.Version, newMan.Name, last); err != nil {
		// The row cannot say the new version runs, so the brain would not
		// know what it runs. Put the old version back, as on any failure.
		return m.rollbackUpdate(ctx, inst, oldMan, rec, store.UpdateFailedStart, "moose could not record the update", err)
	}
	m.keepGoodRecord(id, rec)
	m.reclaimImages(ctx, id, rec.DroppedImages)
	// Whoever started it, the failures and the wait for a yes of this
	// version are over (#634).
	m.notify(func(u UpdateNotifier) { u.AppUpdateDone(id, newMan.Version) })
	prev := inst.State
	inst.State, inst.Version, inst.Name = "running", newMan.Version, newMan.Name
	m.emitState(inst, prev)
	m.publishUpdateChanged(id)
	slog.Info("app updated", "instance_id", id, "name", newMan.Name, "version", rec.From, "new_version", newMan.Version)
	return nil
}

// plainOr is err's text when err is one of the brain's plain sentences for
// the user, and msg otherwise (a raw error stays in the log).
func plainOr(err error, msg string) string {
	for _, plain := range []error{ErrImageUserChange, ErrNoGPU} {
		if errors.Is(err, plain) {
			return plain.Error()
		}
	}
	return msg
}

// admitUpdate runs the install's checks on the new version: the compose
// admission and the manifest checks, the same for both doors.
func (m *Manager) admitUpdate(ctx context.Context, man *manifest.Manifest, composeBytes []byte) error {
	if err := validateConfigServices(man, composeBytes); err != nil {
		return err
	}
	if err := m.admit(ctx, composeBytes); err != nil {
		return err
	}
	if err := admission.CheckManifest(man); err != nil {
		return err
	}
	return admission.CheckManifestCompose(man, composeBytes)
}

// checkImageUsersKept reads the users the old and the new images run as and
// refuses the update when a bind dir both versions use would need a new
// owner (APP_ISOLATION.md # User-namespace tiers). It returns the new users,
// which give the bind dirs of the new version their owners.
func (m *Manager) checkImageUsersKept(ctx context.Context, inst store.Instance, oldCompose, newCompose []byte, oldPins []store.InstanceImage, newPins []servicePin, base int) (map[string]imageIDs, error) {
	old := make([]servicePin, len(oldPins))
	for i, p := range oldPins {
		old[i] = servicePin{Service: p.Service, Image: p.Image, Digest: p.Digest, ref: storedRef(p)}
	}
	oldIDs, err := m.resolveImageUsers(ctx, inst.ID, old)
	if err != nil {
		return nil, fmt.Errorf("read the old image users: %w", err)
	}
	newIDs, err := m.resolveImageUsers(ctx, inst.ID, newPins)
	if err != nil {
		return nil, err
	}
	owners := func(compose []byte, ids map[string]imageIDs) (map[string]hostOwner, error) {
		dirs, err := bindDirsByService(compose)
		if err != nil {
			return nil, err
		}
		it := isolation{tier: store.UsernsTierImage, remapBase: base, imageIDs: ids}
		return it.bindDirOwners(dirs)
	}
	before, err := owners(oldCompose, oldIDs)
	if err != nil {
		return nil, fmt.Errorf("old bind dir owners: %w", err)
	}
	after, err := owners(newCompose, newIDs)
	if err != nil {
		return nil, err
	}
	for dir, own := range after {
		if was, ok := before[dir]; ok && was != own {
			slog.Warn("update refused: the image user of a bind dir changes", "instance_id", inst.ID, "dir", dir,
				"uid", own.uid, "gid", own.gid)
			return nil, ErrImageUserChange
		}
	}
	return newIDs, nil
}

// updateIsolation is the isolation the new version's override is written
// with. The tier is the instance's, fixed at install. The identity follows
// the same rules as install, from what the instance already has: its
// allocated service identity, its owner's home, and the folder sources the
// installer elected, read back from the old override (mountsFromOverride).
func (m *Manager) updateIsolation(ctx context.Context, inst store.Instance, oldMan, man *manifest.Manifest, wk protocol.WellKnownIdentityResponse, base int, ids map[string]imageIDs) (isolation, error) {
	iso := isolation{uid: os.Geteuid(), gid: os.Getegid(), sharedBase: m.sharedRoot, tier: inst.UsernsTier, remapBase: base, imageIDs: ids}
	if man.Permissions.GPU {
		g, err := m.host.SystemGPU(ctx)
		if err != nil {
			return iso, fmt.Errorf("query host GPU capability: %w", err)
		}
		if !g.Present {
			return iso, ErrNoGPU
		}
		if g.RenderGID <= 0 {
			return iso, fmt.Errorf("host reported a GPU with no render group (render_gid=%d)", g.RenderGID)
		}
		iso.gpu = g
	}
	switch {
	case man.Permissions.FolderApp():
		override, err := os.ReadFile(filepath.Join(m.instanceDir(inst.ID), "compose.override.yml"))
		if err != nil {
			return iso, fmt.Errorf("read the override: %w", err)
		}
		mounts, err := mountsFromOverride(override, man, inst.Scope, m.sharedRoot)
		if err != nil {
			return iso, err
		}
		iso.sharedGID, iso.mounts = wk.MooseSharedGID, mounts
		if inst.Scope == store.ScopeHousehold {
			iso.uid, iso.gid = wk.MooseAppUID, wk.MooseAppGID
		} else {
			owner, err := m.store.GetUser(inst.OwnerUserID)
			if err != nil {
				return iso, fmt.Errorf("read the app's owner: %w", err)
			}
			rh, err := m.host.ResolveHome(ctx, owner.Username)
			if err != nil {
				return iso, fmt.Errorf("resolve owner home: %w", err)
			}
			iso.uid, iso.gid, iso.home = rh.UID, rh.GID, rh.HomePath
		}
	case man.ServiceUser:
		// classifyUpdate refuses a version that turns service_user on or off,
		// so the instance has its identity from install.
		if inst.ServiceUID == 0 {
			return iso, ErrTierChange
		}
		iso.uid, iso.gid = inst.ServiceUID, inst.ServiceGID
	}
	return iso, nil
}

// folderBinds reads back the folder binds an install wrote: each
// `<host path>:/moose/<folder>:<mode>` volume of an override, by folder, with
// the host path as it is and its source (shared when it is under sharedBase).
// The extra folders, `<host path>:/moose/extra/<Name>:<mode>`, come back in a
// list of their own, in the order the override has them.
func folderBinds(override []byte, sharedBase string) (map[string]FolderMount, []FolderMount, error) {
	var doc struct {
		Services map[string]struct {
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(override, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse the override: %w", err)
	}
	names := make([]string, 0, len(doc.Services))
	for name := range doc.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	out := map[string]FolderMount{}
	var extras []FolderMount
	seenExtra := map[string]bool{}
	for _, name := range names {
		for _, v := range doc.Services[name].Volumes {
			i := strings.LastIndex(v, ":")
			if i < 0 {
				continue
			}
			rest := v[:i]
			j := strings.LastIndex(rest, ":")
			if j < 0 {
				continue
			}
			src, dest := rest[:j], rest[j+1:]
			source := sourcePersonal
			if src == sharedBase || strings.HasPrefix(src, sharedBase+"/") {
				source = sourceShared
			}
			if extra, ok := strings.CutPrefix(dest, extraDir+"/"); ok {
				if !seenExtra[extra] {
					seenExtra[extra] = true
					extras = append(extras, FolderMount{Extra: extra, Source: source, hostPath: src})
				}
				continue
			}
			folder, ok := strings.CutPrefix(dest, "/moose/")
			if _, seen := out[folder]; !ok || seen || strings.Contains(folder, "/") {
				continue
			}
			out[folder] = FolderMount{Folder: folder, Source: source, hostPath: src}
		}
	}
	return out, extras, nil
}

// mountsFromOverride is the folder binds of the new version, in the order the
// new manifest declares its folders, then the extra folders. A folder the old
// override binds keeps its host path as it is, so the folder the user chose
// never moves in an update (#655, UPDATES.md # What an allowed update turns
// on). A folder with no bind is one the new version adds, or an optional one
// the user skipped:
//
//   - When it is optional in the new version, it stays off. The owner can add
//     it from the app's page.
//   - When it is required, it gets its suggestion (SuggestedFolderPath) from
//     the install's default source: the owner's own folder for a personal
//     app, the household's shared folder for a household app. This asks for
//     more access, so only an update the owner allowed gets here (#633,
//     widenedAccess).
//
// The extra folders are kept while the new version still declares
// extra_folders, and dropped when it does not. The mode comes from the new
// manifest when the override is written.
func mountsFromOverride(override []byte, man *manifest.Manifest, scope, sharedBase string) ([]FolderMount, error) {
	binds, extras, err := folderBinds(override, sharedBase)
	if err != nil {
		return nil, err
	}
	out := make([]FolderMount, 0, len(man.Permissions.Folders)+len(extras))
	for _, f := range man.Permissions.Folders {
		if b, ok := binds[f.Folder]; ok {
			out = append(out, b)
			continue
		}
		if f.Optional {
			continue
		}
		out = append(out, FolderMount{Folder: f.Folder, Source: defaultFolderSource(scope), Path: SuggestedFolderPath(f)})
	}
	if man.Permissions.ExtraFolders != "" {
		out = append(out, extras...)
	}
	return out, nil
}

// writeNewGeneration writes everything the new version runs from: manifest
// and compose, the image pins, the defaults of the config fields it adds, the
// secrets it adds, the managed services it adds, the bind dirs, the override
// and the .env. A managed database the new version wants on a newer major is
// moved there first, from the snapshot's dump (#635). rec is saved before a
// database is moved, a service is provisioned or a secret stored, so a
// rollback knows what to undo.
func (m *Manager) writeNewGeneration(ctx context.Context, inst store.Instance, man *manifest.Manifest, composeBytes []byte, pins []servicePin, iso isolation, base int, snap Snapshot, rec *updateRecord, step func(string)) error {
	id := inst.ID
	if err := m.writeInstanceDir(id, man, composeBytes); err != nil {
		return fmt.Errorf("instance dir: %w", err)
	}
	if err := m.store.SetInstanceImages(id, toInstanceImages(pins)); err != nil {
		return fmt.Errorf("persist digests: %w", err)
	}

	// A config field the new version adds gets its default, as the install
	// form prefills it. A field with no default and no value is left empty:
	// classifyUpdate refused a required one.
	cfg, err := m.store.GetInstanceConfig(id)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	hasValue := map[string]bool{}
	for _, c := range cfg {
		hasValue[c.AppEnv] = true
	}
	var defaults []store.InstanceConfig
	for _, f := range man.Config {
		if f.Default != "" && !hasValue[f.AppEnv] {
			defaults = append(defaults, store.InstanceConfig{AppEnv: f.AppEnv, Value: f.Default, Secret: f.Secret})
			rec.AddedConfig = append(rec.AddedConfig, f.AppEnv)
		}
	}
	if len(defaults) > 0 {
		if err := m.writeUpdateRecord(id, *rec); err != nil {
			return err
		}
		if err := m.store.SetInstanceConfig(id, append(cfg, defaults...)); err != nil {
			return fmt.Errorf("persist config: %w", err)
		}
	}

	// New declared secrets are generated; the ones the instance has are kept
	// as they are, so a token-signing secret never changes under the app.
	secrets, err := m.store.GetInstanceSecrets(id)
	if err != nil {
		return fmt.Errorf("load secrets: %w", err)
	}
	have := map[string]bool{}
	for _, s := range secrets {
		have[s.Name] = true
	}
	var missing []manifest.Secret
	for _, d := range man.Secrets {
		if !have[d.Name] {
			missing = append(missing, d)
			rec.AddedSecrets = append(rec.AddedSecrets, d.Name)
		}
	}
	if len(missing) > 0 {
		if err := m.writeUpdateRecord(id, *rec); err != nil {
			return err
		}
		added, err := generateSecrets(missing)
		if err != nil {
			return fmt.Errorf("generate secrets: %w", err)
		}
		if err := m.store.SetInstanceSecrets(id, append(secrets, added...)); err != nil {
			return fmt.Errorf("persist secrets: %w", err)
		}
	}

	// A managed database the new version wants on a newer major is moved
	// there (#635). classifyUpdate refused another engine and an older major.
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		return fmt.Errorf("load service grants: %w", err)
	}
	moves, err := serviceMoves(grants, man)
	if err != nil {
		return err
	}
	if len(moves) > 0 {
		step("moving_databases")
		if err := m.moveServices(ctx, id, moves, snap, base, rec); err != nil {
			return err
		}
		if grants, err = m.store.GetServiceGrants(id); err != nil {
			return fmt.Errorf("load service grants: %w", err)
		}
	}

	// A managed service the old version did not have is provisioned, as at
	// install.
	granted := map[string]bool{}
	for _, g := range grants {
		granted[g.LogicalName] = true
	}
	newServices := map[string]manifest.ServiceDep{}
	for name, dep := range man.Services {
		if !granted[name] {
			newServices[name] = dep
			rec.AddedServices = append(rec.AddedServices, name)
		}
	}
	if len(newServices) > 0 {
		step("provisioning_services")
		sort.Strings(rec.AddedServices)
		if err := m.writeUpdateRecord(id, *rec); err != nil {
			return err
		}
		added, err := m.provisionServices(ctx, id, man.ID, newServices, base)
		if err != nil {
			return fmt.Errorf("provision services: %w", err)
		}
		if err := m.store.SetServiceGrants(id, append(grants, added...)); err != nil {
			m.dropServiceGrants(context.Background(), id, added)
			return fmt.Errorf("persist service grants: %w", err)
		}
	}

	step("generating_override")
	if err := m.prepareBindDirs(id, composeBytes, iso); err != nil {
		return err
	}
	// A folder bind that is not the old one (a new required folder, or a
	// skipped one that became required) is made ready the way install does it.
	var fresh []FolderMount
	for _, mt := range iso.mounts {
		if mt.hostPath == "" {
			fresh = append(fresh, mt)
		}
	}
	if len(fresh) > 0 {
		var owner Owner
		if inst.Scope == store.ScopePersonal {
			u, err := m.store.GetUser(inst.OwnerUserID)
			if err != nil {
				return fmt.Errorf("read the app's owner: %w", err)
			}
			owner = Owner{UserID: u.ID, Username: u.Username}
		}
		if err := m.prepareFolderSources(ctx, id, owner, iso, fresh); err != nil {
			return err
		}
	}
	lim, err := m.store.GetResourceLimits(id)
	if err != nil {
		return fmt.Errorf("get resource limits: %w", err)
	}
	if err := m.writeOverride(id, man, composeBytes, pins, iso, lim); err != nil {
		return fmt.Errorf("override: %w", err)
	}
	if err := m.writeEnv(id, inst.Slug, iso, man.Mail); err != nil {
		return fmt.Errorf("env: %w", err)
	}
	// Pin the new generation's folder sources before its first up (#604). A
	// refusal here rolls the update back.
	if err := m.refreshFolderPins(ctx, id, ""); err != nil {
		return err
	}
	// The per-app network exists from install. Its internal flag must follow
	// the new version's internet permission, in both directions (#633).
	// Docker cannot change the flag of a network, so a network with the wrong
	// one is made again, and the app's stopped containers are made again on
	// it. rec says so first, so a rollback puts the old flag back.
	net, err := m.docker.NetworkInspect(ctx, appNetwork(id))
	if err != nil {
		return fmt.Errorf("inspect network: %w", err)
	}
	if want := !man.Permissions.Internet; !net.Exists || net.Internal != want {
		rec.NetworkRemade = true
		if err := m.writeUpdateRecord(id, *rec); err != nil {
			return err
		}
		if err := m.remakeAppNetwork(ctx, id, net, want); err != nil {
			return err
		}
	}
	return nil
}

func appNetwork(id string) string { return "moose-app-" + id }

// remakeAppNetwork makes the app's own network again with internal as its
// flag, and then the app's containers, which must be stopped, from the files
// on disk without starting them. A container on a removed network cannot
// start, and compose does not see that the network changed, so it must make
// them again (`docker compose create --force-recreate`, which keeps their
// anonymous volumes). The containers on the network now (Caddy) are taken off
// first, because Docker does not remove a network a container is on, and put
// back after.
func (m *Manager) remakeAppNetwork(ctx context.Context, id string, net NetworkInfo, internal bool) error {
	name := appNetwork(id)
	if net.Exists {
		for _, c := range net.Containers {
			if err := m.docker.NetworkDisconnect(ctx, name, c); err != nil {
				return fmt.Errorf("take %s off the app network: %w", c, err)
			}
		}
		if err := m.docker.NetworkRemove(ctx, name); err != nil {
			return fmt.Errorf("remove the app network: %w", err)
		}
	}
	if err := m.docker.NetworkCreate(ctx, name, internal); err != nil {
		return fmt.Errorf("create network: %w", err)
	}
	for _, c := range net.Containers {
		if err := m.docker.NetworkConnect(ctx, name, c); err != nil {
			slog.Warn("update: put a container back on the app network", "instance_id", id, "name", c, "err", err)
		}
	}
	if out, err := m.docker.ComposeCreate(ctx, m.instanceDir(id), "moose-"+id); err != nil {
		return fmt.Errorf("make the app's containers again on the new network: %w\n%s", err, out)
	}
	if internal {
		slog.Info("app network made again, with no internet access", "instance_id", id)
	} else {
		slog.Info("app network made again, with internet access", "instance_id", id)
	}
	return nil
}

// --- the previous generation ----------------------------------------------

// keepPrevious copies the current files to <name>.prev and the current pins
// to instance_images_prev. It replaces any older previous generation: one
// generation of rollback.
func (m *Manager) keepPrevious(id string, pins []store.InstanceImage) error {
	dir := m.instanceDir(id)
	for _, name := range updateFiles {
		if err := copyFileAtomic(filepath.Join(dir, name), filepath.Join(dir, name+".prev")); err != nil {
			return err
		}
	}
	return m.store.SetInstancePrevImages(id, pins)
}

// putPreviousBack makes the previous generation current again: the .prev
// copies over the current files, and the previous pins as the current pins.
// It can run again after a failure.
func (m *Manager) putPreviousBack(id string) error {
	dir := m.instanceDir(id)
	for _, name := range updateFiles {
		if err := copyFileAtomic(filepath.Join(dir, name+".prev"), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	prev, err := m.store.GetInstancePrevImages(id)
	if err != nil {
		return err
	}
	if len(prev) == 0 {
		return errors.New("the previous image pins are missing")
	}
	return m.store.SetInstanceImages(id, prev)
}

// dropPrevious removes the previous generation, with its record and any
// older copy: after a rollback it is the same as the current one, and after
// its 7 days nothing can roll back to it. The row then has nothing to roll
// back to either.
func (m *Manager) dropPrevious(id string) {
	dir := m.instanceDir(id)
	names := []string{prevRecordFile, prevRecordFile + olderSuffix}
	for _, name := range updateFiles {
		names = append(names, name+".prev", name+".prev"+olderSuffix)
	}
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("update: remove a previous-generation file", "instance_id", id, "src", name, "err", err)
		}
	}
	if err := m.store.SetInstancePrevImages(id, nil); err != nil {
		slog.Warn("update: clear the previous image pins", "instance_id", id, "err", err)
	}
	if err := m.store.ClearInstanceLastUpdate(id); err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Warn("update: clear the last update", "instance_id", id, "err", err)
	}
}

// keepOlder copies the previous generation's files, and its record when there
// is one, to <name>.old before an update replaces them. It reports false when
// there are no previous files to keep.
func (m *Manager) keepOlder(id string) (bool, error) {
	dir := m.instanceDir(id)
	if _, err := os.Stat(filepath.Join(dir, "manifest.yml.prev")); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	for _, name := range updateFiles {
		if err := copyFileAtomic(filepath.Join(dir, name+".prev"), filepath.Join(dir, name+".prev"+olderSuffix)); err != nil {
			return false, err
		}
	}
	err := copyFileAtomic(filepath.Join(dir, prevRecordFile), filepath.Join(dir, prevRecordFile+olderSuffix))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return true, nil
}

// putOlderBack makes the older copy the previous generation again, with pins
// as its image pins, after an update that did not go through. It can run
// again after a failure.
func (m *Manager) putOlderBack(id string, pins []store.InstanceImage) error {
	dir := m.instanceDir(id)
	for _, name := range updateFiles {
		if err := copyFileAtomic(filepath.Join(dir, name+".prev"+olderSuffix), filepath.Join(dir, name+".prev")); err != nil {
			return err
		}
	}
	err := copyFileAtomic(filepath.Join(dir, prevRecordFile+olderSuffix), filepath.Join(dir, prevRecordFile))
	if errors.Is(err, fs.ErrNotExist) {
		err = os.Remove(filepath.Join(dir, prevRecordFile))
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		return err
	}
	if err := m.store.SetInstancePrevImages(id, pins); err != nil {
		return err
	}
	m.removeOlder(id)
	return nil
}

// removeOlder removes the older copy keepOlder made.
func (m *Manager) removeOlder(id string) {
	dir := m.instanceDir(id)
	names := []string{prevRecordFile + olderSuffix}
	for _, name := range updateFiles {
		names = append(names, name+".prev"+olderSuffix)
	}
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("update: remove an older-generation file", "instance_id", id, "src", name, "err", err)
		}
	}
}

// endPrevious ends the previous generation of an update that did not go
// through. With an older copy, it is put back, so the rollback by hand to it
// still works, and only the new version's images can go. Without one, or when
// it cannot be put back, the previous generation is dropped, and the images of
// both the new version and the replaced generation go when nothing uses them.
func (m *Manager) endPrevious(id string, rec updateRecord) {
	if rec.OlderKept {
		err := m.putOlderBack(id, rec.DroppedImages)
		if err == nil {
			m.reclaimImages(context.Background(), id, rec.NewImages)
			return
		}
		slog.Warn("update: could not put the older version back; it can no longer be rolled back to", "instance_id", id, "err", err)
	}
	if rec.PrevKept || rec.OlderKept {
		m.dropPrevious(id)
	}
	m.reclaimImages(context.Background(), id, append(rec.NewImages, rec.DroppedImages...))
}

// reclaimReplaced removes the images of a version that was taken back. finishRecord
// already tries, but Docker refuses while a stopped container still uses the
// image. Call it once the old version's containers took their place.
func (m *Manager) reclaimReplaced(ctx context.Context, id string, rec updateRecord) {
	m.reclaimImages(ctx, id, rec.NewImages)
}

// keepGoodRecord ends a good update: its record is kept with the previous
// generation as update.prev.json, so a rollback by hand knows what the update
// added, and the older copy goes. The row is already written.
func (m *Manager) keepGoodRecord(id string, rec updateRecord) {
	rec.OlderKept, rec.DroppedImages = false, nil
	if err := m.writeRecordFile(id, prevRecordFile, rec); err != nil {
		slog.Warn("update: keep the update record; the update cannot be rolled back by hand", "instance_id", id, "err", err)
		if err := m.store.ClearInstanceLastUpdate(id); err != nil {
			slog.Warn("update: clear the last update", "instance_id", id, "err", err)
		}
	}
	m.removeOlder(id)
	m.removeUpdateRecord(id)
}

func copyFileAtomic(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(src); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// --- the progress record -----------------------------------------------------

func (m *Manager) writeUpdateRecord(id string, rec updateRecord) error {
	return m.writeRecordFile(id, updateRecordFile, rec)
}

func (m *Manager) writeRecordFile(id, name string, rec updateRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(m.instanceDir(id), name)
	if err := writeFileSynced(p+".tmp", func(w io.Writer) error { _, err := w.Write(b); return err }); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// readUpdateRecord reads update.json. ok is false when there is none.
func (m *Manager) readUpdateRecord(id string) (rec updateRecord, ok bool, err error) {
	return m.readRecordFile(id, updateRecordFile)
}

func (m *Manager) readRecordFile(id, name string) (rec updateRecord, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(m.instanceDir(id), name))
	if errors.Is(err, fs.ErrNotExist) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, false, fmt.Errorf("read the update record: %w", err)
	}
	return rec, true, nil
}

func (m *Manager) removeUpdateRecord(id string) {
	if err := os.Remove(filepath.Join(m.instanceDir(id), updateRecordFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("update: remove the update record", "instance_id", id, "err", err)
	}
}

// --- ending an update that did not go through ---------------------------------

// endBeforeStop ends an update that failed while the old version still ran:
// nothing of the old version changed. The row goes back to running and the
// failure is recorded.
func (m *Manager) endBeforeStop(inst store.Instance, rec updateRecord, kind, msg string, cause error) {
	slog.Warn("app update failed before it changed the app", "instance_id", inst.ID, "version", rec.From, "new_version", rec.To, "step", kind, "err", cause)
	m.endPrevious(inst.ID, rec)
	m.removeUpdateRecord(inst.ID)
	if err := m.store.SetState(inst.ID, rec.was()); err != nil {
		slog.Warn("update: set the state back", "instance_id", inst.ID, "err", err)
	}
	inst.State = rec.was()
	m.emitState(inst, "updating")
	m.recordUpdateFailure(inst, rec.To, kind, msg)
}

// restartAfterStop ends an update that failed after the old version stopped
// and before anything new was written: the old version is started again on
// its own files and data.
func (m *Manager) restartAfterStop(ctx context.Context, inst store.Instance, oldMan *manifest.Manifest, rec updateRecord, kind, msg string, cause error) error {
	slog.Warn("app update failed; starting the old version again", "instance_id", inst.ID, "version", rec.From, "new_version", rec.To, "step", kind, "err", cause)
	// The old version is stopped: start it again even when the caller's
	// context is gone, as rollbackUpdate does.
	ctx = context.WithoutCancel(ctx)
	m.finishRecord(inst.ID, rec)
	if rec.was() != "running" {
		m.endRolledBack(inst, rec, kind, msg)
		m.splashWas(ctx, inst, oldMan, rec)
		return errors.New(msg)
	}
	if err := m.startOld(ctx, inst, oldMan); err != nil {
		m.endUpdateFailed(ctx, inst, oldMan, rec.To, kind, msg+". The old version did not start again either", err)
		return errors.New(msg)
	}
	m.endRolledBack(inst, rec, kind, msg)
	return errors.New(msg)
}

// rollbackUpdate puts the old version back after the new one was written:
// stop, restore the snapshot, put the previous generation back, drop what the
// new version added, start the old version.
func (m *Manager) rollbackUpdate(ctx context.Context, inst store.Instance, oldMan *manifest.Manifest, rec updateRecord, kind, msg string, cause error) error {
	slog.Warn("app update failed; rolling back", "instance_id", inst.ID, "version", rec.From, "new_version", rec.To, "step", kind, "err", cause)
	// The rollback runs to its end even when the caller's context is gone.
	ctx = context.WithoutCancel(ctx)
	if err := m.undoUpdate(ctx, inst.ID, rec); err != nil {
		slog.Error("app update rollback failed", "instance_id", inst.ID, "version", rec.From, "err", err)
		m.endUpdateFailed(ctx, inst, oldMan, rec.To, store.UpdateFailedRestore,
			msg+". moose could not put the old version back", nil)
		return errors.New(msg + ". moose could not put the old version back")
	}
	m.finishRecord(inst.ID, rec)
	if rec.was() != "running" {
		// The old version stays stopped, so its containers are made and not
		// started. Until then the new version's stopped ones hold its images.
		if out, err := m.docker.ComposeCreate(ctx, m.instanceDir(inst.ID), "moose-"+inst.ID); err != nil {
			slog.Warn("update: make the old version's containers again", "instance_id", inst.ID, "err", err, "output", out)
		} else {
			m.reclaimReplaced(ctx, inst.ID, rec)
		}
		m.endRolledBack(inst, rec, kind, msg+". moose put the old version back")
		m.splashWas(ctx, inst, oldMan, rec)
		return errors.New(msg + ". moose put the old version back")
	}
	if err := m.startOld(ctx, inst, oldMan); err != nil {
		m.endUpdateFailed(ctx, inst, oldMan, rec.To, kind, msg+". The old version did not start again either", err)
		return errors.New(msg + ". The old version did not start again either")
	}
	m.reclaimReplaced(ctx, inst.ID, rec)
	m.endRolledBack(inst, rec, kind, msg+". moose put the old version back")
	return errors.New(msg + ". moose put the old version back")
}

// undoUpdate is the part of a rollback that changes data and files. It can
// run again after a failure: the snapshot restore, the copies and the drops
// all can.
func (m *Manager) undoUpdate(ctx context.Context, id string, rec updateRecord) error {
	if rec.SnapshotTaken || rec.Writing {
		if err := m.stopForUndo(ctx, id); err != nil {
			return err
		}
	}
	// Only a built app's record has them.
	if rec.PrevVolumes != nil {
		if err := m.store.SetBuiltAppVolumes(id, *rec.PrevVolumes); err != nil {
			return fmt.Errorf("put the kept paths back: %w", err)
		}
		if rec.Writing {
			if err := m.valuesBack(id, rec.From); err != nil {
				return fmt.Errorf("put the values back: %w", err)
			}
		}
	}
	// A moved database goes back first: the snapshot's dump is of the old
	// major's database, and the restore checks that the grant names it.
	if err := m.moveServicesBack(ctx, id, rec.MovedServices); err != nil {
		return err
	}
	if rec.SnapshotTaken {
		if err := m.RestoreSnapshot(ctx, id, rec.From); err != nil {
			return fmt.Errorf("restore the snapshot: %w", err)
		}
	}
	if rec.PrevKept && rec.Writing {
		if err := m.putPreviousBack(id); err != nil {
			return fmt.Errorf("put the previous version back: %w", err)
		}
	}
	if rec.PrevTier != "" {
		if err := m.store.SetInstanceUsernsTier(id, rec.PrevTier); err != nil {
			return fmt.Errorf("put the tier back: %w", err)
		}
	}
	// The old override is back, so its folder sources must be pinned again
	// before remakeAppNetwork creates the old containers (#604). The new
	// generation's pins file is stale now.
	if err := m.refreshFolderPins(ctx, id, ""); err != nil {
		return err
	}
	if rec.NetworkRemade {
		// The old files are back: the network follows the old version's
		// internet permission again, and the containers are made again on
		// it. This always runs, so an undo that stopped half way finishes.
		old, err := m.loadInstanceManifest(id)
		if err != nil {
			return fmt.Errorf("read the old manifest: %w", err)
		}
		net, err := m.docker.NetworkInspect(ctx, appNetwork(id))
		if err != nil {
			return fmt.Errorf("inspect network: %w", err)
		}
		if err := m.remakeAppNetwork(ctx, id, net, !old.Permissions.Internet); err != nil {
			return err
		}
	}
	if len(rec.AddedServices) > 0 {
		grants, err := m.store.GetServiceGrants(id)
		if err != nil {
			return err
		}
		var keep, drop []store.ServiceGrant
		for _, g := range grants {
			if slices.Contains(rec.AddedServices, g.LogicalName) {
				drop = append(drop, g)
			} else {
				keep = append(keep, g)
			}
		}
		if len(drop) > 0 {
			m.dropServiceGrants(ctx, id, drop)
			if err := m.store.SetServiceGrants(id, keep); err != nil {
				return err
			}
		}
	}
	if len(rec.AddedConfig) > 0 {
		cfg, err := m.store.GetInstanceConfig(id)
		if err != nil {
			return err
		}
		var keep []store.InstanceConfig
		for _, c := range cfg {
			if !slices.Contains(rec.AddedConfig, c.AppEnv) {
				keep = append(keep, c)
			}
		}
		if len(keep) != len(cfg) {
			if err := m.store.SetInstanceConfig(id, keep); err != nil {
				return err
			}
		}
	}
	if len(rec.AddedSecrets) > 0 {
		secrets, err := m.store.GetInstanceSecrets(id)
		if err != nil {
			return err
		}
		var keep []store.InstanceSecret
		for _, s := range secrets {
			if !slices.Contains(rec.AddedSecrets, s.Name) {
				keep = append(keep, s)
			}
		}
		if len(keep) != len(secrets) {
			if err := m.store.SetInstanceSecrets(id, keep); err != nil {
				return err
			}
		}
	}
	return nil
}

// errAppNotStopped says an undo did not start, because moose cannot be sure
// that the app's containers have stopped.
var errAppNotStopped = errors.New("the app's containers may still be running")

// stopForUndo returns nil only when no container of the app runs, because the
// undo replaces data the containers would write to. `compose stop` reads the
// files on disk, and those can be the new version's broken files, so its
// failure says nothing about the containers: they may have stopped before the
// new files were written. So after a failure it asks Docker, and stops what
// runs by id. When containers still run, or Docker does not answer, the undo
// must not start.
func (m *Manager) stopForUndo(ctx context.Context, id string) error {
	project := "moose-" + id
	out, err := m.docker.ComposeStop(ctx, m.instanceDir(id), project)
	if err == nil {
		return nil
	}
	slog.Warn("update rollback: compose stop failed; asking Docker what runs", "instance_id", id, "err", err, "output", out)
	running, err := m.docker.RunningContainers(ctx, project)
	if err != nil {
		return fmt.Errorf("%w: %w", errAppNotStopped, err)
	}
	if len(running) == 0 {
		return nil
	}
	for _, c := range running {
		// A stop that fails is not the answer: the container may be gone
		// already. The second question below decides.
		if out, err := m.docker.StopContainer(ctx, c); err != nil {
			slog.Warn("update rollback: stop a container", "instance_id", id, "err", err, "output", out)
		}
	}
	running, err = m.docker.RunningContainers(ctx, project)
	if err != nil {
		return fmt.Errorf("%w: %w", errAppNotStopped, err)
	}
	if len(running) > 0 {
		return fmt.Errorf("%w: %s", errAppNotStopped, strings.Join(running, " "))
	}
	return nil
}

// undoOnce is undoUpdate, unless the record says the undo already finished.
func (m *Manager) undoOnce(ctx context.Context, id string, rec updateRecord) error {
	if rec.UndoDone {
		return nil
	}
	return m.undoUpdate(ctx, id, rec)
}

// finishRecord ends a rollback whose undo is done: the previous generation
// (now the current one) goes, or the older one comes back in its place, then
// the record, and the new version's images go when nothing uses them.
func (m *Manager) finishRecord(id string, rec updateRecord) {
	if !rec.UndoDone {
		rec.UndoDone = true
		if err := m.writeUpdateRecord(id, rec); err != nil {
			// Without the mark, a brain that stops next would run the undo
			// again over an older .prev. So the older copy is not put back:
			// the way back to it is lost, but the current files stay right.
			slog.Warn("update: could not mark the undo done; the older version can no longer be rolled back to", "instance_id", id, "err", err)
			rec.OlderKept = false
		}
	}
	m.endPrevious(id, rec)
	m.removeUpdateRecord(id)
}

// startOld starts the old version after a failed update, the way Start does:
// `compose up -d`, Caddy's network, the health wait and the route.
func (m *Manager) startOld(ctx context.Context, inst store.Instance, man *manifest.Manifest) error {
	id := inst.ID
	budget := m.updateHealthBudget(man)
	upCtx, cancel := context.WithTimeout(ctx, budget)
	out, err := m.composeUpInstance(upCtx, id, pullRetryDelays)
	cancel()
	if err != nil {
		return fmt.Errorf("compose up: %w\n%s", err, out)
	}
	m.connectCaddy(ctx, id)
	if err := m.waitHealthy(ctx, id, man.MainService, budget); err != nil {
		return err
	}
	host := m.routeHost(inst)
	upstream := fmt.Sprintf("moose-%s-%s:%d", id, man.MainService, man.MainPort)
	if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream)); err != nil {
		slog.Warn("update: caddy upstream flip failed (continuing)", "instance_id", id, "host", host, "upstream", upstream, "err", err)
	}
	return nil
}

// splashWas shows the page of the state an app that did not run goes back to.
func (m *Manager) splashWas(ctx context.Context, inst store.Instance, man *manifest.Manifest, rec updateRecord) {
	host := m.routeHost(inst)
	if err := m.caddy.AddSplashRoute(ctx, inst.ID, host, man.Name, splashState(rec.was())); err != nil {
		slog.Warn("update: caddy splash flip failed", "instance_id", inst.ID, "host", host, "err", err)
	}
}

// endRolledBack ends an update whose old version is back as it was: the row is
// running (or what a built app was before), with the failure recorded on it.
func (m *Manager) endRolledBack(inst store.Instance, rec updateRecord, kind, msg string) {
	if err := m.store.SetState(inst.ID, rec.was()); err != nil {
		slog.Warn("update: set the state back", "instance_id", inst.ID, "err", err)
	}
	inst.State = rec.was()
	m.emitState(inst, "updating")
	m.recordUpdateFailure(inst, rec.To, kind, msg)
	slog.Info("app update rolled back", "instance_id", inst.ID, "version", rec.From, "new_version", rec.To, "step", kind)
}

// endUpdateFailed ends an update whose old version is not running: the row
// is update_failed and the route shows the "failed" splash. When the undo did
// not finish, update.json stays, and a Start finishes it (finishRollback).
func (m *Manager) endUpdateFailed(ctx context.Context, inst store.Instance, man *manifest.Manifest, version, kind, msg string, cause error) {
	if cause != nil {
		slog.Error("app update failed and the old version is not running", "instance_id", inst.ID, "new_version", version, "step", kind, "err", cause)
	}
	host := m.routeHost(inst)
	if err := m.caddy.AddSplashRoute(ctx, inst.ID, host, man.Name, "failed"); err != nil {
		slog.Warn("update: caddy splash flip failed", "instance_id", inst.ID, "host", host, "err", err)
	}
	if err := m.store.SetState(inst.ID, "update_failed"); err != nil {
		slog.Warn("update: set state update_failed", "instance_id", inst.ID, "err", err)
	}
	inst.State = "update_failed"
	m.emitState(inst, "updating")
	m.recordUpdateFailure(inst, version, kind, msg)
}

// finishRollback is the first part of a Start from update_failed: when the
// rollback did not finish, it runs the undo again. The caller holds the lock.
func (m *Manager) finishRollback(ctx context.Context, inst store.Instance) error {
	rec, ok, err := m.readUpdateRecord(inst.ID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if err := m.undoOnce(ctx, inst.ID, rec); err != nil {
		slog.Error("update rollback failed again", "instance_id", inst.ID, "version", rec.From, "err", err)
		if errors.Is(err, errAppNotStopped) {
			return errors.New("moose could not stop the app, so it cannot put the old version back yet. Try again")
		}
		return errors.New("moose still cannot put the old version of the app back. See the app's logs")
	}
	if rec.Rollback {
		if err := m.restampFromStore(inst.ID); err != nil {
			slog.Error("update rollback: bring the old files up to date", "instance_id", inst.ID, "err", err)
			return errors.New("moose could not bring the app's settings up to date. Try again")
		}
		if err := m.recordRollback(inst.ID, rec); err != nil {
			return errors.New("moose could not record the rollback. Try again")
		}
	}
	m.finishRecord(inst.ID, rec)
	slog.Info("update rollback finished", "instance_id", inst.ID, "version", rec.From)
	return nil
}

// recoverUpdates puts back the old version of every instance the brain left
// in `updating` (it stopped in the middle of an update). It runs at the start
// of the startup pass, before anything else is running, so it takes no lock.
// Afterwards the row is running (the pass then brings the containers up if
// they are not) or update_failed.
func (m *Manager) recoverUpdates(ctx context.Context) {
	insts, err := m.store.List()
	if err != nil {
		slog.Warn("reconcile: list instances for interrupted updates", "err", err)
		return
	}
	for _, inst := range insts {
		if inst.State != "updating" {
			continue
		}
		const msg = "The update did not finish, so moose put the old version back"
		rec, ok, err := m.readUpdateRecord(inst.ID)
		if err != nil {
			slog.Error("reconcile: interrupted update has an unreadable record", "instance_id", inst.ID, "err", err)
			m.markUpdateFailedAtStartup(inst, inst.Update.Version, "The update did not finish, and moose cannot tell how far it got")
			continue
		}
		if !ok {
			// No record: the update stopped before it changed anything.
			slog.Info("reconcile: interrupted update changed nothing", "instance_id", inst.ID)
			m.endRolledBack(inst, updateRecord{To: inst.Update.Version}, store.UpdateFailedInterrupted, msg)
			continue
		}
		if rec.Rollback {
			m.recoverRollback(ctx, inst, rec)
			continue
		}
		if err := m.undoOnce(ctx, inst.ID, rec); err != nil {
			slog.Error("reconcile: could not put the old version back", "instance_id", inst.ID, "version", rec.From, "err", err)
			m.markUpdateFailedAtStartup(inst, rec.To, "The update did not finish, and moose could not put the old version back")
			continue
		}
		m.finishRecord(inst.ID, rec)
		if (rec.SnapshotTaken || rec.Writing) && rec.was() == "running" {
			// The new version may be up. Bring the old one up now; the pass
			// below would leave containers that are up alone.
			if out, err := m.composeUpInstance(ctx, inst.ID, nil); err != nil {
				slog.Warn("reconcile: compose up after an interrupted update", "instance_id", inst.ID, "err", err, "output", out)
			}
		}
		slog.Info("reconcile: interrupted update rolled back", "instance_id", inst.ID, "version", rec.From, "new_version", rec.To)
		m.endRolledBack(inst, rec, store.UpdateFailedInterrupted, msg)
	}
}

// markUpdateFailedAtStartup is endUpdateFailed for the startup pass, which
// writes the splash itself, after its other work.
func (m *Manager) markUpdateFailedAtStartup(inst store.Instance, version, msg string) {
	if err := m.store.SetState(inst.ID, "update_failed"); err != nil {
		slog.Warn("reconcile: set state update_failed", "instance_id", inst.ID, "err", err)
	}
	inst.State = "update_failed"
	m.emitState(inst, "updating")
	m.recordUpdateFailure(inst, version, store.UpdateFailedRestore, msg)
}

// --- the row's update fields -------------------------------------------------

// setUpdateCheck stores what a check found, when it differs from the row.
func (m *Manager) setUpdateCheck(inst store.Instance, check store.UpdateCheck) {
	if inst.Update.Equal(check) {
		return
	}
	if err := m.store.SetInstanceUpdateCheck(inst.ID, check); err != nil {
		slog.Warn("update check: store the result", "instance_id", inst.ID, "err", err)
		return
	}
	m.publishUpdateChanged(inst.ID)
	// A version that newly waits for a yes is told to whoever may give it
	// (#634). The same version found again is not told again.
	if check.Status == store.UpdateNeedsApproval &&
		(inst.Update.Version != check.Version || inst.Update.Status != store.UpdateNeedsApproval) {
		m.notify(func(u UpdateNotifier) { u.AppUpdateNeedsApproval(updateNote(inst, inst.Version, check.Version)) })
	}
}

func (m *Manager) recordUpdateFailure(inst store.Instance, version, kind, msg string) {
	if inst.Built() {
		return // its deploy says it (deploy.go)
	}
	f := store.UpdateFailure{Version: version, Kind: kind, Message: msg, At: time.Now()}
	if err := m.store.RecordInstanceUpdateFailure(inst.ID, f); err != nil {
		slog.Warn("update: record the failure", "instance_id", inst.ID, "err", err)
	}
	m.publishUpdateChanged(inst.ID)
}

func (m *Manager) publishUpdateChanged(id string) {
	m.bus.Publish(events.AppUpdateChanged, map[string]any{"instance_id": id})
}
