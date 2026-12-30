package api

// Apps built from a user's own folder (#727, APP_HOSTING.md # Publish a folder:
// the first slice). Hosted and admin only, and an admin sees and publishes only
// their own. With app hosting off every route answers 404, so a box that cannot
// do it says nothing about it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/onmoose/os/internal/audit"
	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/lifecycle"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

// DeployDTO is one publish of a built app.
type DeployDTO struct {
	Number int `json:"number"`
	// State: copying, waiting, building, starting, live, failed, cancelled,
	// replaced, needs_input. "needs_input" stopped before the build, because
	// the settings in Missing have no value. "live" stays on a deploy that a newer one took over from: the
	// app's version says which one runs.
	State string `json:"state" enum:"copying,waiting,building,starting,live,failed,cancelled,replaced,needs_input"`
	// FailedKind and Message say why a failed one failed, Message in plain
	// words.
	FailedKind string `json:"failed_kind,omitempty"`
	Message    string `json:"message,omitempty"`
	// Missing is what a needs_input one asks for.
	Missing   []MissingSettingDTO `json:"missing,omitempty"`
	CreatedAt int64               `json:"created_at"`
	StartedAt int64               `json:"started_at,omitempty"`
	EndedAt   int64               `json:"ended_at,omitempty"`
}

// MissingSettingDTO is a value an app needs before it can be published.
type MissingSettingDTO struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Secret      bool   `json:"secret"`
}

func missingDTO(missing []store.MissingSetting) []MissingSettingDTO {
	var out []MissingSettingDTO
	for _, m := range missing {
		out = append(out, MissingSettingDTO(m))
	}
	return out
}

// BuiltAppDTO is what the app page shows for a built app.
type BuiltAppDTO struct {
	// Folder is relative to the owner's home.
	Folder string `json:"folder"`
	// Port is the owner's answer when moose could not tell it, 0 for none.
	Port int `json:"port"`
	// Deploys are the newest first: the last 5, the running one and the one
	// before it.
	Deploys []DeployDTO `json:"deploys"`
}

func deployDTO(d store.Deploy) DeployDTO {
	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	return DeployDTO{Number: d.Number, State: d.State, FailedKind: d.FailedKind, Message: d.Message, Missing: missingDTO(d.Missing),
		CreatedAt: unix(d.CreatedAt), StartedAt: unix(d.StartedAt), EndedAt: unix(d.EndedAt)}
}

// AddressDTO is what moose says about an address for a new built app.
type AddressDTO struct {
	// Slug is the name, cleaned. It can be empty.
	Slug string `json:"slug"`
	Free bool   `json:"free"`
	// Reason says why it is not free.
	Reason string `json:"reason,omitempty"`
	// Suggestion is a free address near it, when it is not free.
	Suggestion string `json:"suggestion,omitempty"`
	// Domain comes after the slug, with its leading dot.
	Domain string `json:"domain"`
}

func (s *Server) checkAddress(ctx context.Context, in *struct {
	Name string `query:"name" doc:"A folder's name, or what the user typed"`
}) (*struct{ Body AddressDTO }, error) {
	if _, err := s.builder(ctx); err != nil {
		return nil, err
	}
	a, err := s.life.CheckAddress(in.Name)
	if err != nil {
		slog.Error("check an address", "err", err)
		return nil, huma.Error500InternalServerError("Could not check the address. Try again.")
	}
	return &struct{ Body AddressDTO }{Body: AddressDTO(a)}, nil
}

func (s *Server) registerBuiltApps(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "check-app-address", Method: "GET", Path: "/api/v1/apps/address",
		Summary: "Whether an address is free for a new built app",
	}, s.checkAddress)
	huma.Register(api, huma.Operation{
		OperationID: "create-app-from-folder", Method: "POST", Path: "/api/v1/apps/from-folder",
		Summary: "Make an app from a folder with a Dockerfile, build it and publish it (hosted, admin only)",
	}, s.createAppFromFolder)
	huma.Register(api, huma.Operation{
		OperationID: "get-built-app", Method: "GET", Path: "/api/v1/apps/{id}/deploys",
		Summary: "Where a built app comes from, and its last deploys",
	}, s.getBuiltApp)
	huma.Register(api, huma.Operation{
		OperationID: "publish-app", Method: "POST", Path: "/api/v1/apps/{id}/deploys",
		Summary: "Build a built app's folder again and publish it",
	}, s.publishApp)
	huma.Register(api, huma.Operation{
		OperationID: "cancel-deploy", Method: "POST", Path: "/api/v1/apps/{id}/deploys/{number}/cancel",
		Summary: "Stop a deploy that waits or builds",
	}, s.cancelDeploy)
	huma.Register(api, huma.Operation{
		OperationID: "get-app-settings", Method: "GET", Path: "/api/v1/apps/{id}/settings",
		Summary: "The values the owner gave a built app",
	}, s.getSettings)
	huma.Register(api, huma.Operation{
		OperationID: "update-app-settings", Method: "PUT", Path: "/api/v1/apps/{id}/settings",
		Summary: "Change the values of a built app. They reach it with its next publish",
	}, s.updateSettings)
	huma.Register(api, huma.Operation{
		OperationID: "get-at-risk", Method: "GET", Path: "/api/v1/apps/{id}/at-risk",
		Summary: "The folders a built app wrote to that the next publish would lose",
	}, s.getAtRisk)
}

// builder is the gate of every route here: app hosting is on, and the caller is
// an admin.
func (s *Server) builder(ctx context.Context) (auth.Identity, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Identity{}, huma.Error401Unauthorized("unauthenticated")
	}
	if s.life == nil || !s.life.BuildsOn() {
		return auth.Identity{}, huma.Error404NotFound("not found")
	}
	return id, requireAdmin(ctx)
}

// ownBuiltApp loads a built app of the caller. Another person's is a 404, also
// for an admin: its log can hold what is in the files of a home.
func (s *Server) ownBuiltApp(ctx context.Context, id string) (auth.Identity, store.Instance, error) {
	who, err := s.builder(ctx)
	if err != nil {
		return who, store.Instance{}, err
	}
	inst, err := s.store.Get(id)
	if errors.Is(err, store.ErrNotFound) || err == nil && (!inst.Built() || inst.OwnerUserID != who.User.ID) {
		return who, store.Instance{}, huma.Error404NotFound("no such app")
	}
	if err != nil {
		slog.Error("built app: read it", "instance_id", id, "err", err)
		return who, store.Instance{}, huma.Error500InternalServerError("Could not read the app. Try again.")
	}
	return who, inst, nil
}

// refusedBuiltApp audits a change that ownBuiltApp refused. With app hosting off
// there is nothing to record.
func (s *Server) refusedBuiltApp(ctx context.Context, action, id string) {
	if s.life != nil && s.life.BuildsOn() {
		s.auditor.Record(ctx, action, audit.Target{Kind: "app", ID: id}, nil, false)
	}
}

func (s *Server) createAppFromFolder(ctx context.Context, in *struct {
	Body struct {
		Folder string `json:"folder" doc:"Relative to your home, such as Projects/my-site"`
		Slug   string `json:"slug,omitempty" doc:"The address to give the app. Made from the folder's name when left out"`
	}
}) (*struct{ Body InstanceDTO }, error) {
	who, err := s.builder(ctx)
	meta := map[string]any{"folder": in.Body.Folder}
	refuse := func(err error) (*struct{ Body InstanceDTO }, error) {
		s.auditor.Record(ctx, audit.ActionAppPublish, audit.Target{Kind: "app"}, meta, false)
		return nil, err
	}
	if err != nil {
		if s.life != nil && s.life.BuildsOn() {
			return refuse(err)
		}
		return nil, err
	}
	folder := strings.Trim(in.Body.Folder, "/")
	// A whole use-case folder is somebody's documents, not an app.
	if !strings.Contains(folder, "/") {
		return nil, configError("folder", "Choose the folder of one app, such as Projects/my-site")
	}
	made, err := s.madeFolderSet(who.User.ID)
	if err != nil {
		slog.Error("app from a folder: read the folders made through moose", "user_id", who.User.ID, "err", err)
		return nil, huma.Error500InternalServerError("Could not read your folders. Try again.")
	}
	if _, msg := checkFolderPath(sourcePersonal, folder, false, made, nil); msg != "" {
		return nil, configError("folder", strings.ToUpper(msg[:1])+msg[1:]+".")
	}
	inst, d, err := s.life.AppFromFolder(ctx, lifecycle.Owner{UserID: who.User.ID, Username: who.User.Username}, folder, in.Body.Slug)
	var address *lifecycle.AddressError
	if errors.As(err, &address) {
		return refuse(huma.Error409Conflict(address.Reason, &huma.ErrorDetail{Location: "slug", Message: address.Reason}))
	}
	if err != nil {
		slog.Error("app from a folder", "dir", folder, "err", err)
		return refuse(huma.Error500InternalServerError("Could not make the app. Try again."))
	}
	slog.Info("publish asked", "instance_id", inst.ID, "user_id", who.User.ID, "version", d.Number)
	return &struct{ Body InstanceDTO }{Body: s.toDTO(ctx, inst, who.User.Username, nil)}, nil
}

func (s *Server) getBuiltApp(ctx context.Context, in *struct {
	ID string `path:"id"`
}) (*struct{ Body BuiltAppDTO }, error) {
	_, inst, err := s.ownBuiltApp(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	app, err := s.store.GetBuiltApp(inst.ID)
	var ds []store.Deploy
	if err == nil {
		ds, err = s.store.ListDeploys(inst.ID)
	}
	if err != nil {
		slog.Error("built app: read its deploys", "instance_id", inst.ID, "err", err)
		return nil, huma.Error500InternalServerError("Could not read the app. Try again.")
	}
	out := BuiltAppDTO{Folder: app.Folder, Port: app.Port, Deploys: []DeployDTO{}}
	for _, d := range ds {
		out.Deploys = append(out.Deploys, deployDTO(d))
	}
	return &struct{ Body BuiltAppDTO }{Body: out}, nil
}

// AtRiskDTO is what a built app would lose at its next publish.
type AtRiskDTO struct {
	// Folders are paths inside the app's container.
	Folders []string `json:"folders"`
}

// getAtRisk is a route of its own, because asking Docker can take seconds and
// the app's page must not wait for it.
func (s *Server) getAtRisk(ctx context.Context, in *struct {
	ID string `path:"id"`
}) (*struct{ Body AtRiskDTO }, error) {
	_, inst, err := s.ownBuiltApp(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	folders, err := s.life.AtRisk(ctx, inst.ID)
	if err != nil {
		slog.Warn("built app: look for data that would be lost", "instance_id", inst.ID, "err", err)
	}
	return &struct{ Body AtRiskDTO }{Body: AtRiskDTO{Folders: append([]string{}, folders...)}}, nil
}

func (s *Server) publishApp(ctx context.Context, in *struct {
	ID   string `path:"id"`
	Body struct {
		Port int `json:"port,omitempty" doc:"The port the app listens on, when moose asked for it"`
	}
}) (*struct{ Body DeployDTO }, error) {
	who, inst, err := s.ownBuiltApp(ctx, in.ID)
	if err != nil {
		s.refusedBuiltApp(ctx, audit.ActionAppPublish, in.ID)
		return nil, err
	}
	d, err := s.life.PublishAgain(ctx, inst.ID, who.User.ID, in.Body.Port)
	if err != nil {
		if errors.Is(err, lifecycle.ErrBadPort) {
			return nil, configError("port", "The port must be a number from 1 to 65535")
		}
		s.auditor.Record(ctx, audit.ActionAppPublish, audit.Target{Kind: "app", ID: inst.ID}, map[string]any{"name": inst.Name}, false)
		if errors.Is(err, lifecycle.ErrAppBusy) {
			return nil, huma.Error409Conflict("The app is busy, or its last version must be put back first. Press Start, then publish again.")
		}
		slog.Error("publish again", "instance_id", inst.ID, "err", err)
		return nil, huma.Error500InternalServerError("Could not publish the app. Try again.")
	}
	return &struct{ Body DeployDTO }{Body: deployDTO(d)}, nil
}

func (s *Server) cancelDeploy(ctx context.Context, in *struct {
	ID     string `path:"id"`
	Number int    `path:"number"`
}) (*struct{}, error) {
	_, inst, err := s.ownBuiltApp(ctx, in.ID)
	if err != nil {
		s.refusedBuiltApp(ctx, audit.ActionAppPublishCancel, in.ID)
		return nil, err
	}
	err = s.life.CancelDeploy(inst.ID, in.Number)
	s.auditor.Record(ctx, audit.ActionAppPublishCancel, audit.Target{Kind: "app", ID: inst.ID}, map[string]any{"name": inst.Name, "deploy": in.Number}, err == nil)
	switch {
	case errors.Is(err, lifecycle.ErrDeployOver):
		return nil, huma.Error409Conflict("It is too late to cancel this one.")
	case err != nil:
		slog.Error("cancel a deploy", "instance_id", inst.ID, "err", err)
		return nil, huma.Error500InternalServerError("Could not cancel it. Try again.")
	}
	return nil, nil
}

// RecordDeploy audits how a publish ended, with the person who pressed the
// button. cmd/brain gives it to the lifecycle manager, because a publish ends
// long after its request. A cancel and a replaced one have their own record or
// none.
func (s *Server) RecordDeploy(d store.Deploy, inst store.Instance) {
	if d.State != store.DeployLive && d.State != store.DeployFailed && d.State != store.DeployNeedsInput {
		return
	}
	ctx := context.Background()
	if u, err := s.store.GetUser(d.UserID); err == nil {
		ctx = auth.WithIdentity(ctx, auth.Identity{User: u})
	}
	meta := map[string]any{"name": inst.Name, "slug": inst.Slug, "deploy": d.Number}
	if app, err := s.store.GetBuiltApp(inst.ID); err == nil {
		meta["folder"] = app.Folder
	}
	switch {
	case d.State == store.DeployNeedsInput:
		meta["reason"] = d.State
	case d.FailedKind != "":
		meta["reason"] = d.FailedKind
	}
	s.auditor.Record(ctx, audit.ActionAppPublish, audit.Target{Kind: "app", ID: inst.ID}, meta, d.State == store.DeployLive)
}

// SettingDTO is one value the owner gave their app. A secret one is never
// sent back: it is only there.
type SettingDTO struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	Value  string `json:"value,omitempty"`
}

// SettingsDTO is what the owner set for a built app. What moose sets itself and
// what the project's moose.yml sets are not in it.
type SettingsDTO struct {
	Settings []SettingDTO `json:"settings"`
	// Missing is what the newest publish asked for and still has no value.
	Missing []MissingSettingDTO `json:"missing"`
}

const (
	maxSettings     = 100
	maxSettingValue = 32 << 10
)

func (s *Server) settingsOf(id string) (SettingsDTO, error) {
	stored, err := s.store.GetBuiltSettings(id)
	if err != nil {
		slog.Error("built app: read its settings", "instance_id", id, "err", err)
		return SettingsDTO{}, huma.Error500InternalServerError("Could not read the settings. Try again.")
	}
	out := SettingsDTO{Settings: []SettingDTO{}, Missing: []MissingSettingDTO{}}
	for _, c := range stored {
		dto := SettingDTO{Name: c.AppEnv, Secret: c.Secret}
		if !c.Secret {
			dto.Value = c.Value
		}
		out.Settings = append(out.Settings, dto)
	}
	deploys, err := s.store.ListDeploys(id)
	if err != nil {
		slog.Error("built app: read its deploys", "instance_id", id, "err", err)
		return SettingsDTO{}, huma.Error500InternalServerError("Could not read the settings. Try again.")
	}
	if len(deploys) > 0 && deploys[0].State == store.DeployNeedsInput {
		for _, m := range deploys[0].Missing {
			if !slices.ContainsFunc(stored, func(c store.InstanceConfig) bool { return c.AppEnv == m.Name }) {
				out.Missing = append(out.Missing, MissingSettingDTO(m))
			}
		}
	}
	return out, nil
}

func (s *Server) getSettings(ctx context.Context, in *struct {
	ID string `path:"id"`
}) (*struct{ Body SettingsDTO }, error) {
	_, inst, err := s.ownBuiltApp(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	out, err := s.settingsOf(inst.ID)
	if err != nil {
		return nil, err
	}
	return &struct{ Body SettingsDTO }{Body: out}, nil
}

// SettingInput is one value to set.
type SettingInput struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret,omitempty"`
}

func (s *Server) updateSettings(ctx context.Context, in *struct {
	ID   string `path:"id"`
	Body struct {
		Set    []SettingInput `json:"set,omitempty"`
		Remove []string       `json:"remove,omitempty"`
	}
}) (*struct{ Body SettingsDTO }, error) {
	_, inst, err := s.ownBuiltApp(ctx, in.ID)
	if err != nil {
		s.refusedBuiltApp(ctx, audit.ActionAppConfigUpdate, in.ID)
		return nil, err
	}
	// Names only: a value never goes to the audit log, a log line or an error.
	names := []string{}
	for _, v := range in.Body.Set {
		names = append(names, v.Name)
	}
	meta := map[string]any{"name": inst.Name, "set": names, "removed": in.Body.Remove}
	refuse := func(err error) (*struct{ Body SettingsDTO }, error) {
		s.auditor.Record(ctx, audit.ActionAppConfigUpdate, audit.Target{Kind: "app", ID: inst.ID}, meta, false)
		return nil, err
	}
	stored, err := s.store.GetBuiltSettings(inst.ID)
	if err != nil {
		slog.Error("built app: read its settings", "instance_id", inst.ID, "err", err)
		return refuse(huma.Error500InternalServerError("Could not read the settings. Try again."))
	}
	after := map[string]bool{}
	for _, c := range stored {
		after[c.AppEnv] = true
	}
	for _, name := range in.Body.Remove {
		delete(after, name)
	}
	set := make([]store.InstanceConfig, 0, len(in.Body.Set))
	for _, v := range in.Body.Set {
		if err := manifest.CheckSettingName(v.Name); err != nil {
			// The name was typed by the owner, and it may be a value typed in
			// the wrong field. So it is not quoted back.
			meta["set"] = []string{}
			return refuse(configError("set", "A name has capital letters, digits and _, such as API_KEY, and is not one that moose or the system sets"))
		}
		switch {
		case v.Value == "":
			return refuse(configError("set", v.Name+" has no value. Remove it instead"))
		case len(v.Value) > maxSettingValue || strings.ContainsRune(v.Value, 0):
			return refuse(configError("set", "The value of "+v.Name+" is too long, or is not text"))
		}
		after[v.Name] = true
		set = append(set, store.InstanceConfig{AppEnv: v.Name, Value: v.Value, Secret: v.Secret})
	}
	if len(after) > maxSettings {
		return refuse(configError("set", "An app can have at most 100 settings"))
	}
	if err := s.store.ChangeBuiltSettings(inst.ID, set, in.Body.Remove); err != nil {
		slog.Error("built app: change its settings", "instance_id", inst.ID, "err", err)
		return refuse(huma.Error500InternalServerError("Could not save the settings. Try again."))
	}
	s.auditor.Record(ctx, audit.ActionAppConfigUpdate, audit.Target{Kind: "app", ID: inst.ID}, meta, true)
	out, err := s.settingsOf(inst.ID)
	if err != nil {
		return nil, err
	}
	return &struct{ Body SettingsDTO }{Body: out}, nil
}

// deployLogPoll is how often a live log looks for new lines.
var deployLogPoll = 500 * time.Millisecond

// deployLog streams a deploy's log: what is there, then new lines until the
// deploy ends, then one `event: end`. Each frame is a few lines, and its id is
// how far into the file it reaches, so a reader that comes back goes on from
// there (Last-Event-ID).
func (s *Server) deployLog(w http.ResponseWriter, r *http.Request) {
	_, inst, err := s.ownBuiltApp(r.Context(), r.PathValue("id"))
	number, nerr := strconv.Atoi(r.PathValue("number"))
	if err == nil && nerr == nil {
		_, nerr = s.store.GetDeploy(inst.ID, number)
	}
	if err != nil || nerr != nil {
		status := http.StatusNotFound
		var se huma.StatusError
		if errors.As(err, &se) {
			status = se.GetStatus()
		}
		writeStreamError(w, status, http.StatusText(status))
		return
	}
	release, ok := s.beginStream(w, r)
	if !ok {
		return
	}
	defer release()
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	at := int64(parseLastEventID(r))
	quiet := time.Now()
	for {
		// The state first: what is written before the end is then in the file.
		d, derr := s.store.GetDeploy(inst.ID, number)
		over := derr != nil || d.Ended()
		n, err := sendLog(w, s.life.BuildLog(inst.ID, number), at, over)
		if err != nil {
			slog.Warn("deploy log: read it", "instance_id", inst.ID, "err", err)
			return
		}
		if n > at {
			at, quiet = n, time.Now()
			flusher.Flush()
			continue // there may be more
		}
		if over {
			fmt.Fprint(w, "event: end\ndata: {}\n\n")
			flusher.Flush()
			return
		}
		if time.Since(quiet) > 30*time.Second {
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
			quiet = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(deployLogPoll):
		}
	}
}

// sendLog writes the next part of the log at p from at, up to its last whole
// line, and returns where it got to. all takes a last line with no end too.
func sendLog(w io.Writer, p string, at int64, all bool) (int64, error) {
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return at, nil // the build has not started
	}
	if err != nil {
		return at, err
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	n, err := f.ReadAt(buf, at)
	if err != nil && err != io.EOF {
		return at, err
	}
	part := string(buf[:n])
	if end := strings.LastIndexByte(part, '\n'); end >= 0 && !(all && err == io.EOF) {
		part = part[:end+1]
	} else if end < 0 && n < len(buf) && !all {
		return at, nil
	}
	if part == "" {
		return at, nil
	}
	at += int64(len(part))
	data, err := json.Marshal(map[string]string{"text": part})
	if err != nil {
		return at, err
	}
	_, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", at, data)
	return at, err
}
