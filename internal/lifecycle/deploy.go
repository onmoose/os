package lifecycle

// Building and publishing a user's own app (#727, APP_HOSTING.md # Publish a
// folder: the first slice).
//
// A publish is a row in app_deploys. The folder is copied when the person
// presses the button, and then the row waits. One worker (RunDeploys) takes the
// oldest waiting row, builds it (internal/builder, with host-agent's help), and
// publishes the image: the first one as a small install (publishFirst), a later
// one through the update path of every app (applyGeneration).

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/events"
	"github.com/onmoose/os/internal/hostclient"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/protocol"
	"github.com/onmoose/os/internal/store"
)

// AppBuilder is the slice of builder.Builder that a deploy uses.
type AppBuilder interface {
	Build(ctx context.Context, spec builder.Spec, log io.Writer) (builder.Result, error)
	Inspect(ctx context.Context, imageID string) (builder.Config, error)
	Tag(ctx context.Context, imageID, name string) error
	RemoveLeftovers(ctx context.Context) error
	// Logs is the last lines a container wrote.
	Logs(ctx context.Context, container string, lines int) (string, error)
	// Diff is `docker diff` of a container.
	Diff(ctx context.Context, container string) (string, error)
}

// BuildHost is the slice of hostclient.Client that a deploy uses.
type BuildHost interface {
	BuildCopy(ctx context.Context, req protocol.BuildCopyRequest) (protocol.BuildCopyResponse, error)
	BuildStart(ctx context.Context, req protocol.BuildStartRequest) (protocol.BuildStartResponse, error)
	BuildFinish(ctx context.Context, req protocol.BuildFinishRequest) (protocol.BuildFinishResponse, error)
}

// AnswerFunc asks an app for a page on its port, past the login, while its
// visitors still see the splash. Any answer from the app is true.
type AnswerFunc func(ctx context.Context, instanceID, host, upstream string) (bool, error)

// The kinds of a failed deploy. The dashboard has a prompt for an agent for the
// ones the user's files can fix.
const (
	DeployFailedNoDockerfile = "no_dockerfile"
	DeployFailedFolder       = "folder"    // the folder is gone
	DeployFailedProject      = "project"   // the project's moose.yml
	DeployFailedTooBig       = "too_big"   // the folder or the image
	DeployFailedNoSpace      = "no_space"  // the drive
	DeployFailedBuild        = "build"     // a step of the Dockerfile
	DeployFailedMemory       = "memory"    // the build
	DeployFailedTimeout      = "timeout"   // the build
	DeployFailedPort         = "port"      // moose does not know the port
	DeployFailedNoAnswer     = "no_answer" // the app runs, but not on its port
	DeployFailedStopped      = "stopped"   // the app stops right after it starts
	DeployFailedStart        = "start"     // anything else after the build
	DeployFailedInterrupted  = "interrupted"
	DeployFailedMoose        = "moose" // not the user's files
)

const (
	buildTimeout = 20 * time.Minute
	copyTimeout  = 10 * time.Minute
	// hostTimeout is for host-agent to set a build up, or to clean up after it.
	hostTimeout = 2 * time.Minute
	// diskFloor is what a build leaves free on the box's drive. host-agent
	// checks the room before a build, but an image can take more than it
	// expects, and a full drive stops every app.
	diskFloor = 1 << 30
	// keepDeploys is how many deploys of an app keep their row and their log.
	keepDeploys = 5
	// builtTagPrefix starts the name of a built image: moose-build/<app>:<deploy>.
	builtTagPrefix = "moose-build/"
	// maxBuildLog is where a log stops. The last lines are always written.
	maxBuildLog = 2 << 20
)

// Refusals the API maps to a status.
var (
	ErrBuildsOff = errors.New("app hosting is off on this box")
	ErrNotBuilt  = errors.New("moose did not build this app")
	// ErrDeployOver: there is nothing to cancel any more.
	ErrDeployOver = errors.New("it is too late to cancel this one")
	// ErrAppBusy: the app is being removed, or a failed update must be
	// finished first.
	ErrAppBusy = errors.New("the app is busy. Try again in a moment")
	ErrBadPort = errors.New("the port must be a number from 1 to 65535")
)

// errCancelled ends a build the user cancelled.
var errCancelled = errors.New("cancelled")

// errDiskLow ends a build that takes the last free space of the drive.
var errDiskLow = errors.New("the drive is almost full")

// diskPoll is how often a running build's drive is looked at.
var diskPoll = time.Second

// deployFailure is a failed deploy, in words for the user.
type deployFailure struct {
	kind, msg string
	cause     error
}

func (e *deployFailure) Error() string { return e.msg }
func (e *deployFailure) Unwrap() error { return e.cause }

// notAnswering is a built app that does not become ready.
type notAnswering struct {
	kind string
	port int
}

func (e *notAnswering) Error() string {
	if e.kind == DeployFailedStopped {
		return "The app stopped right after it started"
	}
	return fmt.Sprintf("The app does not answer on port %d. It must listen on that port on 0.0.0.0, not only on localhost", e.port)
}

type deployQueue struct {
	wake chan struct{}
	// copyMu makes the copies one after the other, so two quick publishes of
	// an app keep their order.
	copyMu sync.Mutex

	mu     sync.Mutex
	id     string // the build that runs now
	number int
	cancel context.CancelCauseFunc
}

// EnableBuilds turns app hosting on. domain is the app domain; an empty one
// leaves it off. answers may be nil (the dev loop): an app with no HEALTHCHECK is
// then good when it runs. Call it before RunDeploys and Reconcile.
func (m *Manager) EnableBuilds(domain string, b AppBuilder, h BuildHost, answers AnswerFunc) {
	if domain == "" {
		return
	}
	m.appDomain, m.builder, m.buildHost, m.answers = domain, b, h, answers
	m.deploys.wake = make(chan struct{}, 1)
}

// BuildsOn reports whether this box can build and host its owner's own apps.
func (m *Manager) BuildsOn() bool { return m.appDomain != "" && m.hosted() }

func buildID(id string, number int) string { return id + "-" + strconv.Itoa(number) }

func (m *Manager) buildLogDir(id string) string {
	return filepath.Join(m.stateDir, "builds", id)
}

// BuildLog is the path of a deploy's log. It may not be there yet.
func (m *Manager) BuildLog(id string, number int) string {
	return filepath.Join(m.buildLogDir(id), strconv.Itoa(number)+".log")
}

// newBuiltID is the id of a new built app: a little of its name, for whoever
// reads it, and a random part. Its container is reached as moose-<id>-app, and a
// name on the network has at most 63 characters.
func newBuiltID(base string) string {
	if len(base) > 20 {
		base = strings.TrimRight(base[:20], "-")
	}
	return base + "-" + strings.ToLower(rand.Text()[:16])
}

// AppFromFolder makes an app for a folder in its owner's home and starts its
// first publish. folder is relative to the home; the caller checked that the
// owner may give it to an app. slug is the address the owner picked, "" to make
// one from the folder's name; one that cannot be had is an AddressError.
func (m *Manager) AppFromFolder(ctx context.Context, owner Owner, folder, slug string) (store.Instance, store.Deploy, error) {
	if !m.BuildsOn() {
		return store.Instance{}, store.Deploy{}, ErrBuildsOff
	}
	name := path.Base(folder)
	base := manifest.Slug(name)
	if base == "" {
		base = "app"
	}
	if len(base) > 40 { // room for a suffix in a DNS label
		base = strings.TrimRight(base[:40], "-")
	}
	// The address moose makes itself keeps to the same rules.
	if slug == "" {
		a, err := m.CheckAddress(base)
		if err != nil {
			return store.Instance{}, store.Deploy{}, err
		}
		if slug = a.Slug; !a.Free {
			slug = a.Suggestion
		}
	}
	// Checked here, next to the row: it can be taken since the page asked.
	reason, err := m.addressProblem(slug)
	if err != nil {
		return store.Instance{}, store.Deploy{}, err
	}
	if reason != "" {
		return store.Instance{}, store.Deploy{}, &AddressError{reason}
	}
	id := newBuiltID(base)
	inst := store.Instance{
		ID: id, ManifestID: manifest.BuiltID(id), Name: name, Slug: slug, State: "building",
		OwnerUserID: owner.UserID, Scope: store.ScopePersonal, Exposure: store.ExposureRestricted,
		UsernsTier: store.UsernsTierDefault, Source: store.SourceBuilt, CreatedAt: time.Now(),
	}
	if err := m.store.Create(inst); err != nil {
		// The row's slug is unique, so of two that pass the check one gets it.
		if taken, terr := m.store.SlugTaken(slug); terr == nil && taken {
			return store.Instance{}, store.Deploy{}, &AddressError{addressTaken}
		}
		return store.Instance{}, store.Deploy{}, fmt.Errorf("write instance row: %w", err)
	}
	err = m.store.AddBuiltApp(store.BuiltApp{InstanceID: id, Folder: folder})
	var d store.Deploy
	if err == nil {
		d, err = m.store.AddDeploy(id, owner.UserID, time.Now())
	}
	if err != nil {
		if derr := m.store.Delete(id); derr != nil {
			slog.Error("app from a folder: remove the row again", "instance_id", id, "err", derr)
		}
		return store.Instance{}, store.Deploy{}, fmt.Errorf("record the app: %w", err)
	}
	m.emitState(inst, "absent")
	slog.Info("app made from a folder", "instance_id", id, "name", name, "slug", slug, "dir", folder)
	go m.copySource(d)
	return inst, d, nil
}

// PublishAgain starts another publish of a built app. port is the owner's
// answer when moose asked for it, 0 to leave it as it is.
func (m *Manager) PublishAgain(ctx context.Context, id, userID string, port int) (store.Deploy, error) {
	if !m.BuildsOn() {
		return store.Deploy{}, ErrBuildsOff
	}
	inst, err := m.store.Get(id)
	if err != nil {
		return store.Deploy{}, err
	}
	switch {
	case !inst.Built():
		return store.Deploy{}, ErrNotBuilt
	case inst.State == "uninstalling" || inst.State == "update_failed":
		return store.Deploy{}, ErrAppBusy
	case port < 0 || port > 65535:
		return store.Deploy{}, ErrBadPort
	}
	if port != 0 {
		if err := m.store.SetBuiltAppPort(id, port); err != nil {
			return store.Deploy{}, err
		}
	}
	d, err := m.store.AddDeploy(id, userID, time.Now())
	if err != nil {
		return store.Deploy{}, err
	}
	m.deployChanged(d)
	go m.copySource(d)
	return d, nil
}

// CancelDeploy stops a deploy that is not at its start step yet.
func (m *Manager) CancelDeploy(id string, number int) error {
	ended, err := m.store.EndWaitingDeploy(id, number, store.DeployCancelled, time.Now())
	if err != nil {
		return err
	}
	if ended {
		m.removeSource(id, number)
		m.firstFailed(id, number)
		m.publishDeploy(id, number, store.DeployCancelled)
		return nil
	}
	m.deploys.mu.Lock()
	defer m.deploys.mu.Unlock()
	if m.deploys.cancel == nil || m.deploys.id != id || m.deploys.number != number {
		return ErrDeployOver
	}
	m.deploys.cancel(errCancelled)
	return nil
}

// dropDeploys stops what an app that is being removed still builds, and removes
// its copies and logs. The rows go with the app's row.
func (m *Manager) dropDeploys(id string) {
	ds, err := m.store.ListDeploys(id)
	if err != nil {
		slog.Warn("uninstall: list the deploys", "instance_id", id, "err", err)
	}
	for _, d := range ds {
		if d.Ended() {
			continue
		}
		if err := m.CancelDeploy(id, d.Number); err != nil && !errors.Is(err, ErrDeployOver) {
			slog.Warn("uninstall: cancel a deploy", "instance_id", id, "err", err)
		}
		m.removeSource(id, d.Number)
	}
	if err := os.RemoveAll(m.buildLogDir(id)); err != nil {
		slog.Warn("uninstall: remove the build logs", "instance_id", id, "err", err)
	}
}

func (m *Manager) deployChanged(d store.Deploy) { m.publishDeploy(d.InstanceID, d.Number, d.State) }

func (m *Manager) publishDeploy(id string, number int, state string) {
	m.bus.Publish(events.AppDeployChanged, map[string]any{"instance_id": id, "number": number, "state": state})
}

// --- copying the folder -------------------------------------------------------

// copySource copies the app's folder for a deploy and puts it in the queue. The
// copy is made when the person presses Publish, also when another build runs, so
// later edits never get into this one.
func (m *Manager) copySource(d store.Deploy) {
	m.deploys.copyMu.Lock()
	defer m.deploys.copyMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), copyTimeout)
	defer cancel()
	id := d.InstanceID
	// A publish made while the brain starts is copied by its own request and by
	// recoverDeploys. The second one must not touch the copy: a build may
	// already read it.
	if cur, err := m.store.GetDeploy(id, d.Number); err != nil || cur.State != store.DeployCopying {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.Error("deploy: read it before the copy", "instance_id", id, "err", err)
		}
		return
	}
	if err := m.copyFolder(ctx, d); err != nil {
		// A cancel or an uninstall during the copy already ended the deploy.
		if cur, gerr := m.store.GetDeploy(id, d.Number); gerr == nil && !cur.Ended() {
			m.endDeploy(cur, err)
		}
		m.removeSource(id, d.Number)
		return
	}
	replaced, err := m.store.QueueDeploy(id, d.Number, time.Now())
	if err != nil {
		m.removeSource(id, d.Number)
		if !errors.Is(err, store.ErrNotFound) {
			slog.Error("deploy: put it in the queue", "instance_id", id, "err", err)
			m.endDeploy(d, mooseFault(err))
		}
		return
	}
	for _, n := range replaced {
		m.removeSource(id, n)
		m.publishDeploy(id, n, store.DeployReplaced)
	}
	if slices.Contains(replaced, d.Number) {
		return // a newer publish went past this one
	}
	m.publishDeploy(id, d.Number, store.DeployWaiting)
	m.wakeDeploys()
}

func (m *Manager) copyFolder(ctx context.Context, d store.Deploy) error {
	inst, err := m.store.Get(d.InstanceID)
	if err != nil {
		return mooseFault(err)
	}
	app, err := m.store.GetBuiltApp(inst.ID)
	if err != nil {
		return mooseFault(err)
	}
	owner, err := m.store.GetUser(inst.OwnerUserID)
	if err != nil {
		return mooseFault(err)
	}
	out, err := m.buildHost.BuildCopy(ctx, protocol.BuildCopyRequest{BuildID: buildID(inst.ID, d.Number), Username: owner.Username, Path: app.Folder})
	if err != nil {
		return hostFailure(err, app.Folder)
	}
	if err := m.store.SetDeploySource(inst.ID, d.Number, out.Dir); err != nil {
		if rerr := os.RemoveAll(out.Dir); rerr != nil {
			slog.Warn("deploy: remove a copy", "dir", out.Dir, "err", rerr)
		}
		return mooseFault(err)
	}
	// Checked here, so the answer comes at once and not after a wait. It is
	// checked again when the build starts.
	src, err := readSource(out.Dir, app.Folder)
	if err != nil {
		return err
	}
	typed, err := m.store.GetBuiltSettings(inst.ID)
	if err != nil {
		return mooseFault(err)
	}
	return checkInput(src, typed)
}

// removeSource removes a deploy's copy of the folder.
func (m *Manager) removeSource(id string, number int) {
	dir, err := m.store.GetDeploySource(id, number)
	if err != nil || dir == "" {
		return
	}
	// host-agent named the dir after the build. Anything else is not a copy.
	if filepath.Base(dir) != buildID(id, number) {
		slog.Error("deploy: the copy has an unexpected path, leaving it", "instance_id", id, "dir", dir)
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		slog.Warn("deploy: remove the copy", "instance_id", id, "dir", dir, "err", err)
	}
}

func mooseFault(cause error) error {
	return &deployFailure{kind: DeployFailedMoose, msg: "Something went wrong in moose, not in your app. Publish it again", cause: cause}
}

// hostFailure puts host-agent's refusals in words.
func hostFailure(err error, folder string) error {
	f := &deployFailure{cause: err}
	var room *hostclient.BuildNoSpaceError
	switch {
	case errors.As(err, &room):
		const gb = 1 << 30
		f.kind, f.msg = DeployFailedNoSpace, fmt.Sprintf("There is not enough free space to build the app. Free up %d GB and publish it again", max(1, (room.Need-room.Free+gb-1)/gb))
	case errors.Is(err, hostclient.ErrBuildFolderTooBig):
		f.kind, f.msg = DeployFailedTooBig, "The folder is too big. It can have up to 1 GB and 200,000 files. Leave out what the build makes itself, such as node_modules"
	case errors.Is(err, hostclient.ErrBuildFolderGone):
		f.kind, f.msg = DeployFailedFolder, "The folder "+folder+" is not there any more"
	case errors.Is(err, hostclient.ErrBuildsUnsupported):
		f.kind, f.msg = DeployFailedMoose, "This box cannot build apps yet. It needs a moose update first"
	default:
		return mooseFault(err)
	}
	return f
}

// --- the worker ---------------------------------------------------------------

func (m *Manager) wakeDeploys() {
	select {
	case m.deploys.wake <- struct{}{}:
	default:
	}
}

// RunDeploys builds and publishes what is in the queue, one at a time, until ctx
// ends. Start it after Reconcile: a publish a restart cut off is put right there
// first.
func (m *Manager) RunDeploys(ctx context.Context) {
	if !m.BuildsOn() {
		return
	}
	m.recoverDeploys(ctx)
	for {
		d, err := m.store.TakeDeploy(time.Now())
		if err == nil {
			m.deployChanged(d)
			m.runDeploy(ctx, d)
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			slog.Error("deploy: read the queue", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-m.deploys.wake:
		case <-time.After(time.Minute):
		}
	}
}

// recoverDeploys puts right what a stopped brain left in the middle. A build is
// done once more from its copy; the second time it is given up.
func (m *Manager) recoverDeploys(ctx context.Context) {
	if err := m.builder.RemoveLeftovers(ctx); err != nil {
		slog.Warn("deploy: remove old builders", "err", err)
	}
	ds, err := m.store.UnfinishedDeploys()
	if err != nil {
		slog.Error("deploy: list the unfinished ones", "err", err)
		return
	}
	for _, d := range ds {
		id := d.InstanceID
		inst, err := m.store.Get(id)
		if err != nil {
			continue
		}
		if d.State == store.DeployCopying {
			go m.copySource(d)
			continue
		}
		if _, err := m.buildHost.BuildFinish(ctx, protocol.BuildFinishRequest{BuildID: buildID(id, d.Number)}); err != nil {
			slog.Warn("deploy: finish a build that was cut off", "instance_id", id, "err", err)
		}
		if inst.Version == strconv.Itoa(d.Number) {
			// The app's row was written, and only the deploy's was not.
			m.endDeploy(d, nil)
			continue
		}
		if inst.Unpublished() {
			// Reconcile leaves it alone, so a half made app may be there.
			if err := m.teardown(ctx, inst, true); err != nil {
				slog.Warn("deploy: remove a half made app", "instance_id", id, "err", err)
			}
		}
		if d.Restarts++; d.Restarts > 1 {
			m.endDeploy(d, &deployFailure{kind: DeployFailedInterrupted, msg: "The box restarted twice while it built the app. Publish it again"})
			continue
		}
		slog.Info("deploy: building again after a restart", "instance_id", id, "version", d.Number)
		d.State, d.StartedAt = store.DeployCopying, time.Time{}
		if err := m.store.UpdateDeploy(d); err != nil {
			slog.Error("deploy: put it back in the queue", "instance_id", id, "err", err)
			continue
		}
		// The copy is still there, so it goes straight to the queue.
		if replaced, err := m.store.QueueDeploy(id, d.Number, time.Now()); err != nil {
			slog.Error("deploy: put it back in the queue", "instance_id", id, "err", err)
		} else {
			for _, n := range replaced {
				m.removeSource(id, n)
			}
		}
	}
}

// runDeploy builds and publishes one deploy.
func (m *Manager) runDeploy(ctx context.Context, d store.Deploy) {
	id := d.InstanceID
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	m.deploys.mu.Lock()
	m.deploys.id, m.deploys.number, m.deploys.cancel = id, d.Number, cancel
	m.deploys.mu.Unlock()

	slog.Info("deploy started", "instance_id", id, "version", d.Number)
	log, err := newBuildLog(m.BuildLog(id, d.Number), d.Restarts > 0)
	if err != nil {
		slog.Error("deploy: open the log", "instance_id", id, "err", err)
		m.endDeploy(d, mooseFault(err))
		return
	}
	err = m.deploy(ctx, &d, log)
	if cerr := log.Close(); cerr != nil {
		slog.Warn("deploy: write the log", "instance_id", id, "err", cerr)
	}
	m.stopCancel()
	if errors.Is(context.Cause(ctx), errCancelled) {
		err = errCancelled
	} else if ctx.Err() != nil {
		return // the brain stops; recoverDeploys goes on from here
	}
	m.endDeploy(d, err)
}

// stopCancel ends the time in which the running deploy can be cancelled.
func (m *Manager) stopCancel() {
	m.deploys.mu.Lock()
	defer m.deploys.mu.Unlock()
	m.deploys.cancel = nil
}

// endDeploy writes how a deploy ended and removes what it leaves. A nil err is a
// good one.
func (m *Manager) endDeploy(d store.Deploy, err error) {
	id := d.InstanceID
	m.removeSource(id, d.Number)
	d.EndedAt = time.Now()
	var f *deployFailure
	var input *needsInput
	switch {
	case err == nil:
		d.State = store.DeployLive
		slog.Info("deploy live", "instance_id", id, "version", d.Number)
	case errors.Is(err, errCancelled):
		d.State = store.DeployCancelled
		slog.Info("deploy cancelled", "instance_id", id, "version", d.Number)
	case errors.As(err, &input):
		d.State, d.Missing = store.DeployNeedsInput, input.missing
		slog.Info("deploy needs settings", "instance_id", id, "version", d.Number, "count", len(input.missing))
	default:
		if !errors.As(err, &f) {
			f = &deployFailure{kind: DeployFailedStart, msg: err.Error(), cause: err}
		}
		d.State, d.FailedKind, d.Message = store.DeployFailed, f.kind, f.msg
		slog.Warn("deploy failed", "instance_id", id, "version", d.Number, "step", f.kind, "err", errors.Join(err, f.cause))
	}
	if err != nil {
		// The app first, so whoever sees the deploy's end sees the app's too.
		m.firstFailed(id, d.Number)
	}
	if uerr := m.store.UpdateDeploy(d); uerr != nil {
		if !errors.Is(uerr, store.ErrNotFound) { // removed in the meantime
			slog.Error("deploy: write the result", "instance_id", id, "err", uerr)
		}
		return
	}
	inst, gerr := m.store.Get(id)
	if gerr == nil {
		// The version that runs, and the one the button goes back to, whose
		// values are read on the way back.
		var live []int
		for _, v := range []string{inst.Version, inst.LastUpdate.From} {
			if n, err := strconv.Atoi(v); err == nil {
				live = append(live, n)
			}
		}
		gone, err := m.store.PruneDeploys(id, keepDeploys, live...)
		if err != nil {
			slog.Warn("deploy: remove old ones", "instance_id", id, "err", err)
		}
		for _, n := range gone {
			if err := os.Remove(m.BuildLog(id, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("deploy: remove an old log", "instance_id", id, "err", err)
			}
		}
	}
	m.deployChanged(d)
	if m.deployEnded != nil && gerr == nil {
		m.deployEnded(d, inst)
	}
}

// OnDeployEnd sets who is told how each deploy ended: the audit log. Call it
// before RunDeploys.
func (m *Manager) OnDeployEnd(f func(store.Deploy, store.Instance)) { m.deployEnded = f }

// firstFailed marks an app that never had a working version as failed, unless
// another publish of it is on its way. number is the one that ends now.
func (m *Manager) firstFailed(id string, number int) {
	inst, err := m.store.Get(id)
	if err != nil || !inst.Unpublished() {
		return
	}
	state := "failed"
	if ds, err := m.store.ListDeploys(id); err == nil {
		for _, d := range ds {
			if !d.Ended() && d.Number != number {
				state = "building"
			}
		}
	}
	m.setBuiltState(inst, state)
}

func (m *Manager) setBuiltState(inst store.Instance, state string) {
	if inst.State == state {
		return
	}
	if err := m.store.SetState(inst.ID, state); err != nil {
		slog.Warn("deploy: set the app's state", "instance_id", inst.ID, "err", err)
		return
	}
	prev := inst.State
	inst.State = state
	m.emitState(inst, prev)
}

func (m *Manager) deploy(ctx context.Context, d *store.Deploy, log *buildLog) error {
	id := d.InstanceID
	inst, err := m.store.Get(id)
	if err != nil {
		return mooseFault(err)
	}
	app, err := m.store.GetBuiltApp(id)
	if err != nil {
		return mooseFault(err)
	}
	if inst.Unpublished() {
		m.setBuiltState(inst, "building")
	}
	dir, err := m.store.GetDeploySource(id, d.Number)
	if err != nil {
		return mooseFault(err)
	}
	src, err := readSource(dir, app.Folder)
	if err != nil {
		return err
	}
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		return mooseFault(err)
	}
	// Before the build, so a wrong name does not cost the wait.
	services, err := builtServices(src.Services, grants)
	if err != nil {
		return err
	}
	src.Services = services
	// One publish has one set of values: the ones there are when its build
	// starts.
	typed, err := m.store.GetBuiltSettings(id)
	if err != nil {
		return mooseFault(err)
	}
	if err := checkInput(src, typed); err != nil {
		return err
	}
	src.values = deployValues(src, typed)
	if err := m.store.SetDeploySettings(id, d.Number, src.values); err != nil {
		return mooseFault(err)
	}
	// Before writeDockerfile: with no Dockerfile to ask for it, no secret is a
	// build argument.
	values, err := buildValues(src, id, m.URLOf(inst))
	if err != nil {
		return err
	}
	if src.app != nil {
		// The owner's answer wins over moose.yml, and that over the rules. The
		// port of moose's own web server is fixed.
		if !src.app.Static() {
			src.app.Port = cmp.Or(app.Port, src.Port, src.app.Port)
		}
		src.Port = src.app.Port
		if err := writeDockerfile(dir, &src, values); err != nil {
			return err
		}
	}
	res, err := m.build(ctx, inst, *d, builder.Spec{Source: dir, Context: src.Context, Dockerfile: src.Dockerfile,
		Values: values, Hide: secretValues(values), NoCache: mountsSecret(src.dockerfile)}, src.app != nil, log)
	if err != nil {
		return err
	}
	d.ImageID, d.Bases = res.ImageID, res.Bases
	image := []store.InstanceImage{{Service: "app", Image: builtTagPrefix + id + ":" + strconv.Itoa(d.Number), Digest: res.ImageID, Ref: res.ImageID}}

	gen, err := m.builtGeneration(ctx, inst, app, src, *d, image[0])
	if err != nil {
		m.reclaimImages(context.WithoutCancel(ctx), id, image)
		return err
	}
	// From here a cancel comes too late: the app itself changes now.
	m.stopCancel()
	if err := context.Cause(ctx); err != nil {
		m.reclaimImages(context.WithoutCancel(ctx), id, image)
		return err
	}
	d.State = store.DeployStarting
	if err := m.store.UpdateDeploy(*d); err != nil {
		m.reclaimImages(ctx, id, image)
		return mooseFault(err)
	}
	m.deployChanged(*d)

	// What the app says when it does not get ready is the useful part of the
	// log, and it must be read before the containers go.
	kind := DeployFailedStart
	gen.unready = func(err error) {
		var no *notAnswering
		if errors.As(err, &no) {
			kind = no.kind
			// moose guessed the port, so it asks for the right one.
			if kind == DeployFailedNoAnswer && src.app != nil && !src.app.Static() {
				kind = DeployFailedPort
			}
		}
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if out, lerr := m.builder.Logs(lctx, "moose-"+id+"-app", 50); lerr == nil && strings.TrimSpace(out) != "" {
			if hide := m.hiddenFromLog(id, secretValues(values)); hide != nil {
				out = hide.Replace(out)
			}
			fmt.Fprintf(log, "\nThe last lines the app wrote:\n%s\n", out)
		}
	}
	if err := m.publish(ctx, id, *d, gen); err != nil {
		m.reclaimImages(context.WithoutCancel(ctx), id, image)
		var f *deployFailure
		if errors.As(err, &f) {
			return f
		}
		return &deployFailure{kind: kind, msg: err.Error(), cause: err}
	}
	return nil
}

// build makes the image. A build disk that is full gets one more try with an
// empty cache, because the cache is most of what is on it. wrote says moose
// wrote the Dockerfile, so a failure does not speak of it.
func (m *Manager) build(ctx context.Context, inst store.Instance, d store.Deploy, spec builder.Spec, wrote bool, log *buildLog) (builder.Result, error) {
	var oom bool
	try := func(empty bool) (builder.Result, error) {
		bid := buildID(inst.ID, d.Number)
		// host-agent does the whole setup, also when the caller goes away. So a
		// cancel waits for it, and every start gets its finish: without one the
		// swap stays on and the build disk stays mounted.
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), hostTimeout)
		defer scancel()
		host, err := m.buildHost.BuildStart(sctx, protocol.BuildStartRequest{BuildID: bid, UserID: inst.OwnerUserID, EmptyCache: empty})
		var res builder.Result
		switch {
		case err != nil:
			err = hostFailure(err, "")
		case ctx.Err() != nil:
			err = ctx.Err()
		default:
			tctx, cancel := context.WithTimeoutCause(ctx, buildTimeout, context.DeadlineExceeded)
			defer cancel()
			bctx, stop := context.WithCancelCause(tctx)
			defer stop(nil)
			go m.watchDisk(bctx, stop)
			spec.ID, spec.StateDir, spec.CgroupParent, spec.AppArmorProfile = bid, host.StateDir, host.CgroupParent, host.AppArmorProfile
			res, err = m.builder.Build(bctx, spec, log)
			if err != nil && errors.Is(context.Cause(bctx), errDiskLow) {
				err = &deployFailure{kind: DeployFailedNoSpace, msg: "moose stopped the build, because the drive is almost full. Free up some space and publish it again", cause: errDiskLow}
			}
		}
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), hostTimeout)
		defer fcancel()
		fin, ferr := m.buildHost.BuildFinish(fctx, protocol.BuildFinishRequest{BuildID: bid})
		if ferr != nil {
			slog.Error("deploy: finish the build on the host", "instance_id", inst.ID, "err", ferr)
		}
		oom = fin.OutOfMemory
		return res, err
	}
	tooBig := "The built app is bigger than 4 GB. A smaller base image, or a build in two stages, makes it smaller"
	failed := "A step of the Dockerfile failed. The log below says which one"
	if wrote {
		tooBig = "The built app is bigger than 4 GB. Remove large files it does not need from the folder"
		failed = "The app could not be built. The log below says what went wrong"
	}
	res, err := try(false)
	if errors.Is(err, builder.ErrDiskFull) {
		fmt.Fprintln(log, "\nThe build disk was full. moose empties the cache and builds once more.")
		res, err = try(true)
	}
	var f *deployFailure
	switch {
	case err == nil:
		return res, nil
	case errors.As(err, &f):
		return res, f
	case ctx.Err() != nil:
		return res, context.Cause(ctx)
	case errors.Is(err, context.DeadlineExceeded):
		return res, &deployFailure{kind: DeployFailedTimeout, msg: "The build took more than 20 minutes, so moose stopped it", cause: err}
	case oom:
		return res, &deployFailure{kind: DeployFailedMemory, msg: "The build needed more memory than this box can give it", cause: err}
	case errors.Is(err, builder.ErrDiskFull):
		return res, &deployFailure{kind: DeployFailedTooBig, msg: "The build needed more than 10 GB of disk space", cause: err}
	case errors.Is(err, builder.ErrImageTooBig):
		return res, &deployFailure{kind: DeployFailedTooBig, msg: tooBig, cause: err}
	case errors.Is(err, builder.ErrBuildFailed):
		return res, &deployFailure{kind: DeployFailedBuild, msg: failed, cause: err}
	}
	return res, mooseFault(err)
}

// watchDisk stops a build when the drive has less than diskFloor free.
func (m *Manager) watchDisk(ctx context.Context, stop context.CancelCauseFunc) {
	t := time.NewTicker(diskPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		free, _, err := m.diskSpace(m.stateDir)
		if err != nil {
			slog.Warn("deploy: read the free space", "err", err)
		} else if free < diskFloor {
			stop(errDiskLow)
			return
		}
	}
}

// builtGeneration turns a built image into a version of the app: its port, its
// tier, its manifest and its compose file.
func (m *Manager) builtGeneration(ctx context.Context, inst store.Instance, app store.BuiltApp, src source, d store.Deploy, image store.InstanceImage) (generation, error) {
	cfg, err := m.builder.Inspect(ctx, image.Digest)
	if err != nil {
		return generation{}, mooseFault(err)
	}
	port := app.Port
	switch {
	case src.Port != 0:
		port = src.Port
	case len(cfg.Ports) == 1:
		// The image says it, so an older answer of the owner is out of date.
		if port != 0 {
			if err := m.store.SetBuiltAppPort(inst.ID, 0); err != nil {
				return generation{}, mooseFault(err)
			}
		}
		port = cfg.Ports[0]
	case port != 0:
	case len(cfg.Ports) > 1:
		return generation{}, &deployFailure{kind: DeployFailedPort, msg: "moose does not know which port to use, because the Dockerfile exposes more than one"}
	default:
		return generation{}, &deployFailure{kind: DeployFailedPort, msg: "moose does not know which port the app listens on, because the Dockerfile has no EXPOSE line"}
	}
	if err := m.builder.Tag(ctx, image.Digest, image.Image); err != nil {
		return generation{}, mooseFault(err)
	}
	data, err := dataPaths(src.Data)
	if err != nil {
		return generation{}, err
	}
	kept, err := keptPaths(app.Volumes, append(data, cfg.Volumes...), src.app != nil)
	if err != nil {
		return generation{}, err
	}
	pins := []servicePin{{Service: image.Service, Image: image.Image, Digest: image.Digest, ref: image.Digest}}
	ids, err := m.resolveImageUsers(ctx, inst.ID, pins)
	if err != nil {
		return generation{}, &deployFailure{kind: DeployFailedBuild, msg: "moose cannot use the USER line of the Dockerfile: the user " + strconv.Quote(cfg.User) + " is not in the image, or its id is above 65535", cause: err}
	}
	// An image that starts as root needs the capabilities its start script
	// uses. The user is never asked (DECISIONS.md 2026-12-29).
	root := ids[image.Service].uid == 0
	env, err := composeEnv(appEnv(src.Env, src.Services))
	if err != nil {
		return generation{}, mooseFault(err)
	}
	name := inst.Name
	if src.Name != "" {
		name = src.Name
	}
	man, compose, err := manifest.SynthesizeBuilt(manifest.Built{ID: inst.ID, Name: name, Version: strconv.Itoa(d.Number), Image: image.Image, Port: port, RootStart: root,
		Env: env, Secrets: src.Secrets, Services: src.Services, Config: configFields(src.values)})
	if err != nil {
		return generation{}, mooseFault(err)
	}
	if err := m.admitUpdate(ctx, man, compose); err != nil {
		return generation{}, mooseFault(err)
	}
	_, base, err := m.hostIdentity(ctx)
	if err != nil {
		return generation{}, mooseFault(err)
	}
	if base == 0 {
		// Only the dev loop: its Docker has no remap, so no tier but host.
		man.RootSetup, man.ImageUser = false, false
	}
	tier, err := pickTier(man, base)
	if err != nil {
		return generation{}, mooseFault(err)
	}
	iso := isolation{uid: os.Geteuid(), gid: os.Getegid(), sharedBase: m.sharedRoot, tier: tier, remapBase: base, kept: kept}
	if tier == store.UsernsTierImage {
		iso.imageIDs = ids
	}
	return generation{man: man, compose: compose, pins: pins, iso: iso, base: base, config: src.values}, nil
}

// publish puts a built version in place of the one that runs, or of nothing.
func (m *Manager) publish(ctx context.Context, id string, d store.Deploy, gen generation) error {
	defer m.lockInstance(id)()
	release, err := m.acquireHeavy(ctx)
	if err != nil {
		return err
	}
	defer release()
	// A new Valkey database holds its number until its grant is in the store.
	defer m.releaseMoveNames(id)
	// Read again under the lock: the app may be stopped or removed since.
	inst, err := m.store.Get(id)
	if err != nil {
		return mooseFault(err)
	}
	step := func(string) {}
	if inst.Unpublished() {
		return m.publishFirst(ctx, inst, gen)
	}
	switch inst.State {
	case "running", "stopped", "failed":
	default:
		return ErrAppBusy
	}
	oldMan, err := m.loadInstanceManifest(id)
	if err != nil {
		return mooseFault(err)
	}
	if gen.reown, err = m.ownerChanges(inst, gen.iso); err != nil {
		return mooseFault(err)
	}
	app, err := m.store.GetBuiltApp(id)
	if err != nil {
		return mooseFault(err)
	}
	rec := updateRecord{From: inst.Version, To: gen.man.Version, NewImages: toInstanceImages(gen.pins), PrevVolumes: &app.Volumes}
	prev := inst.State
	if prev != "running" {
		rec.Was = prev
	}
	// The record goes first: the startup pass reads Was from it.
	if err := m.writeUpdateRecord(id, rec); err != nil {
		return mooseFault(err)
	}
	if err := m.store.SetState(id, "updating"); err != nil {
		m.removeUpdateRecord(id)
		return mooseFault(err)
	}
	inst.State = "updating"
	m.emitState(inst, prev)
	if err := m.applyGeneration(ctx, inst, oldMan, gen, rec, step); err != nil {
		return err
	}
	// An app published many times a day would keep a copy of its data for each
	// (APP_HOSTING.md # Publish again).
	m.keepOneSnapshot(id, rec.From)
	return nil
}

// publishFirst is the install of a built app. When it fails nothing is left but
// the app's row and the deploy with its log.
func (m *Manager) publishFirst(ctx context.Context, inst store.Instance, gen generation) error {
	id, man := inst.ID, gen.man
	host := m.hostOf(inst)
	// An app with no good version has nothing in a database. One that is left
	// over is from a first publish a restart cut off.
	dropDatabases := func() {
		ctx := context.WithoutCancel(ctx)
		grants, err := m.store.GetServiceGrants(id)
		if err != nil {
			slog.Warn("first publish: read the databases", "instance_id", id, "err", err)
			return
		}
		m.dropServiceGrants(ctx, id, grants)
		if err := m.store.SetServiceGrants(id, nil); err != nil {
			slog.Warn("first publish: forget the databases", "instance_id", id, "err", err)
		}
	}
	plain := "The app did not start"
	fail := func(err error) error {
		slog.Warn("first publish failed", "instance_id", id, "err", err)
		if gen.unready != nil {
			gen.unready(err)
		}
		if terr := m.teardown(context.WithoutCancel(ctx), inst, true); terr != nil {
			slog.Warn("first publish: clean up", "instance_id", id, "err", terr)
		}
		if serr := m.store.SetInstanceImages(id, nil); serr != nil {
			slog.Warn("first publish: clear the image pins", "instance_id", id, "err", serr)
		}
		if serr := m.store.SetInstanceSecrets(id, nil); serr != nil {
			slog.Warn("first publish: clear the secrets", "instance_id", id, "err", serr)
		}
		dropDatabases()
		if serr := m.store.SetInstanceConfig(id, nil); serr != nil {
			slog.Warn("first publish: clear the values", "instance_id", id, "err", serr)
		}
		var no *notAnswering
		if errors.As(err, &no) {
			return no
		}
		return errors.New(plain)
	}
	if err := m.writeInstanceDir(id, man, gen.compose); err != nil {
		return fail(fmt.Errorf("instance dir: %w", err))
	}
	if err := m.store.SetInstanceImages(id, toInstanceImages(gen.pins)); err != nil {
		return fail(fmt.Errorf("persist the image: %w", err))
	}
	if err := m.store.SetInstanceUsernsTier(id, gen.iso.tier); err != nil {
		return fail(fmt.Errorf("persist the tier: %w", err))
	}
	secrets, err := generateSecrets(man.Secrets)
	if err != nil {
		return fail(fmt.Errorf("generate secrets: %w", err))
	}
	if err := m.store.SetInstanceSecrets(id, secrets); err != nil {
		return fail(fmt.Errorf("persist secrets: %w", err))
	}
	if err := m.store.SetInstanceConfig(id, gen.config); err != nil {
		return fail(fmt.Errorf("persist config: %w", err))
	}
	dropDatabases()
	grants, err := m.provisionServices(ctx, id, man.ID, man.Services, gen.base)
	if err == nil {
		if err = m.store.SetServiceGrants(id, grants); err != nil {
			m.dropServiceGrants(context.WithoutCancel(ctx), id, grants)
		}
	}
	if err != nil {
		plain = "moose could not make the database"
		return fail(fmt.Errorf("provision services: %w", err))
	}
	if err := m.prepareBindDirs(id, gen.compose, gen.iso); err != nil {
		return fail(err)
	}
	if err := m.writeOverride(id, man, gen.compose, gen.pins, gen.iso, store.ResourceLimits{}); err != nil {
		return fail(fmt.Errorf("override: %w", err))
	}
	if err := m.writeEnv(id, inst.Slug, gen.iso, nil); err != nil {
		return fail(fmt.Errorf("env: %w", err))
	}
	if err := m.docker.NetworkCreate(ctx, appNetwork(id), !man.Permissions.Internet); err != nil {
		return fail(fmt.Errorf("create network: %w", err))
	}
	m.connectCaddy(ctx, id)
	if err := m.caddy.AddSplashRoute(ctx, id, host, man.Name, "starting"); err != nil {
		slog.Warn("first publish: caddy splash route failed (continuing)", "instance_id", id, "host", host, "err", err)
	}
	upCtx, cancel := context.WithTimeout(ctx, m.healthWait)
	out, err := m.docker.ComposeUp(upCtx, m.instanceDir(id), "moose-"+id)
	cancel()
	if err != nil {
		return fail(fmt.Errorf("compose up: %w\n%s", err, out))
	}
	if err := m.waitReady(ctx, inst, man, m.healthWait); err != nil {
		return fail(err)
	}
	upstream := fmt.Sprintf("moose-%s-%s:%d", id, man.MainService, man.MainPort)
	if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream)); err != nil {
		slog.Warn("first publish: caddy upstream flip failed (continuing)", "instance_id", id, "host", host, "err", err)
	}
	if err := m.store.SetBuiltAppVolumes(id, gen.iso.kept); err != nil {
		return fail(fmt.Errorf("record the kept paths: %w", err))
	}
	if err := m.store.FinishInstanceUpdate(id, man.Version, man.Name, store.LastUpdate{}); err != nil {
		return fail(fmt.Errorf("record the app: %w", err))
	}
	prev := inst.State
	inst.State, inst.Version = "running", man.Version
	m.emitState(inst, prev)
	m.bus.Publish(events.AppInstalled, map[string]any{"instance_id": id, "name": man.Name, "slug": inst.Slug, "url": m.URLOf(inst)})
	return nil
}

// waitReady waits until a new version is good. For a store app that is its
// container's health. A built app with no HEALTHCHECK must also answer on its
// port: an app that listens on the wrong one runs just as well.
func (m *Manager) waitReady(ctx context.Context, inst store.Instance, man *manifest.Manifest, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	err := m.waitHealthy(ctx, inst.ID, man.MainService, timeout)
	if !inst.Built() {
		return err
	}
	silent := &notAnswering{kind: DeployFailedNoAnswer, port: man.MainPort}
	stopped := &notAnswering{kind: DeployFailedStopped, port: man.MainPort}
	running, health, ierr := m.docker.Inspect(ctx, inst.ID, man.MainService)
	if err != nil {
		if ierr == nil && !running {
			return errors.Join(stopped, err)
		}
		return err
	}
	if health != "none" || m.answers == nil {
		return nil
	}
	upstream := fmt.Sprintf("moose-%s-%s:%d", inst.ID, man.MainService, man.MainPort)
	for {
		ok, aerr := m.answers(ctx, inst.ID, m.hostOf(inst), upstream)
		if ok {
			return nil
		}
		// Docker starts a stopped container again and again. A few times is
		// enough to know.
		if counts, err := m.docker.RestartCounts(ctx); err == nil && counts[inst.ID] >= 3 {
			return stopped
		}
		if time.Now().After(deadline) {
			if running, _, err := m.docker.Inspect(ctx, inst.ID, man.MainService); err == nil && !running {
				return errors.Join(stopped, aerr)
			}
			return errors.Join(silent, aerr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.healthPoll):
		}
	}
}

// URLOf is an app's address for people, on hosted.
func (m *Manager) URLOf(inst store.Instance) string { return profile.AppURL(m.hostOf(inst)) }

// ownerChanges reports whether the data of a built app must get a new owner for
// iso: another tier, or in the image tier another user. In the caps tier the
// image's own start script gives files away, so the owner says nothing there.
func (m *Manager) ownerChanges(inst store.Instance, iso isolation) (bool, error) {
	if inst.UsernsTier != iso.tier {
		return true, nil
	}
	if iso.tier != store.UsernsTierImage {
		return false, nil
	}
	want, err := iso.builtOwner()
	if err != nil {
		return false, err
	}
	uid, gid, err := ownerOf(filepath.Join(m.instanceDir(inst.ID), "data"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && (uid != want.uid || gid != want.gid), err
}

// builtOwner is the host owner of a built app's data dir.
func (it *isolation) builtOwner() (hostOwner, error) {
	owners, err := it.bindDirOwners(map[string][]string{"app": {"data"}})
	return owners["data"], err
}

// reownData gives everything in a built app's data dir and kept folders to the user of its new
// version, and moves the app to the new version's tier. The app is stopped and
// the snapshot is taken, so a rollback puts the old owners back.
func (m *Manager) reownData(ctx context.Context, inst store.Instance, iso isolation) error {
	own, err := iso.builtOwner()
	if err != nil {
		return err
	}
	for _, dir := range []string{"data", keptDir} {
		err = filepath.WalkDir(filepath.Join(m.instanceDir(inst.ID), dir), func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return m.chown(p, own.uid, own.gid) // Lchown: a link is not followed
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("give the data to its new user: %w", err)
		}
	}
	slog.Info("built app: the data has a new owner", "instance_id", inst.ID, "tier", iso.tier, "uid", own.uid, "gid", own.gid)
	return m.store.SetInstanceUsernsTier(inst.ID, iso.tier)
}

// keepOneSnapshot removes every pre-update copy of an app's data but the one of
// version.
func (m *Manager) keepOneSnapshot(id, version string) {
	dir := m.snapshotsDir(id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		base, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || base == snapshotBase(version) || !strings.HasPrefix(base, "pre-update-") {
			continue
		}
		if err := removeSnapshotSet(dir, base); err != nil {
			slog.Warn("deploy: remove an old copy of the data", "instance_id", id, "snapshot", base, "err", err)
		}
	}
}

// --- the log ------------------------------------------------------------------

// buildLog writes a deploy's log. It stops at maxBuildLog, and then keeps the
// last lines in memory, because the end is what says why a build failed.
type buildLog struct {
	mu   sync.Mutex
	f    *os.File
	n    int
	tail []string
	cut  bool
}

// newBuildLog starts a deploy's log. again keeps what a build that a restart cut
// off wrote: a page that follows the log goes on from its place in the file.
func newBuildLog(p string, again bool) (*buildLog, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	mode := os.O_TRUNC
	if again {
		mode = os.O_APPEND
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|mode, 0o600)
	if err != nil {
		return nil, err
	}
	l := &buildLog{f: f}
	if again {
		if fi, err := f.Stat(); err == nil {
			l.n = int(fi.Size())
		}
		fmt.Fprintln(l, "\nThe box restarted. moose builds the app again.")
	}
	return l, nil
}

func (l *buildLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n+len(p) > maxBuildLog {
		l.cut = true
	}
	if l.cut {
		if l.tail = append(l.tail, string(p)); len(l.tail) > 200 {
			l.tail = l.tail[1:]
		}
		return len(p), nil
	}
	n, err := l.f.Write(p)
	l.n += n
	return n, err
}

func (l *buildLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var err error
	if l.cut {
		_, err = l.f.WriteString("\n... the log is too long. These are its last lines ...\n" + strings.Join(l.tail, ""))
	}
	return errors.Join(err, l.f.Close())
}

// hiddenFromLog is what an app's own lines must not put in the build log: the
// user's secrets, and the secrets and passwords moose made for it.
func (m *Manager) hiddenFromLog(id string, secrets []string) *strings.Replacer {
	generated, err := m.store.GetInstanceSecrets(id)
	if err != nil {
		slog.Warn("deploy: read the secrets to hide them", "instance_id", id, "err", err)
	}
	for _, s := range generated {
		secrets = append(secrets, s.Value)
	}
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		slog.Warn("deploy: read the databases to hide their passwords", "instance_id", id, "err", err)
	}
	for _, g := range grants {
		secrets = append(secrets, g.Password)
	}
	return builder.Hide(secrets)
}
