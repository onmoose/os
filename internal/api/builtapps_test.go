package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/onmoose/os/internal/audit"
	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/builder"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/protocol"
	"github.com/onmoose/os/internal/store"
)

// noBuilds never copies a folder: these tests are about the routes. lifecycle's
// own tests build and publish.
type noBuilds struct{ gate chan struct{} }

func (n noBuilds) BuildCopy(context.Context, protocol.BuildCopyRequest) (protocol.BuildCopyResponse, error) {
	<-n.gate
	return protocol.BuildCopyResponse{}, io.EOF
}
func (noBuilds) BuildStart(context.Context, protocol.BuildStartRequest) (o protocol.BuildStartResponse, e error) {
	return
}
func (noBuilds) BuildFinish(context.Context, protocol.BuildFinishRequest) (o protocol.BuildFinishResponse, e error) {
	return
}
func (noBuilds) Build(context.Context, builder.Spec, io.Writer) (r builder.Result, e error) { return }
func (noBuilds) Inspect(context.Context, string) (c builder.Config, e error)                { return }
func (noBuilds) Tag(context.Context, string, string) error                                  { return nil }
func (noBuilds) RemoveLeftovers(context.Context) error                                      { return nil }
func (noBuilds) Logs(context.Context, string, int) (string, error)                          { return "", nil }
func (noBuilds) Diff(context.Context, string) (string, error)                               { return "", nil }

func builtServer(t *testing.T, on bool) (*Server, context.Context, store.User) {
	t.Helper()
	s, _, _ := hostedExposureServer(t, "owner-1", store.ScopePersonal, "running")
	if on {
		n := noBuilds{gate: make(chan struct{})}
		s.life.EnableBuilds("apps.test", n, n, nil)
		t.Cleanup(func() { close(n.gate); time.Sleep(20 * time.Millisecond) })
	}
	u, err := s.store.GetUser("u_admin")
	if err != nil {
		t.Fatal(err)
	}
	s.streams = newStreamCap(maxStreamsPerSession)
	return s, auth.WithIdentity(context.Background(), auth.Identity{User: u, Session: store.Session{Token: "t"}}), u
}

type folderIn = struct {
	Body struct {
		Folder string `json:"folder" doc:"Relative to your home, such as Projects/my-site"`
		Slug   string `json:"slug,omitempty" doc:"The address to give the app. Made from the folder's name when left out"`
	}
}

func makeApp(s *Server, ctx context.Context, folder string) (InstanceDTO, int) {
	in := &folderIn{}
	in.Body.Folder = folder
	out, err := s.createAppFromFolder(ctx, in)
	if err != nil {
		return InstanceDTO{}, statusOf(err)
	}
	return out.Body, 200
}

func statusOf(err error) int {
	if se, ok := err.(interface{ GetStatus() int }); ok {
		return se.GetStatus()
	}
	return 0
}

type idIn = struct {
	ID string `path:"id"`
}

func TestCreateAppFromFolder(t *testing.T) {
	s, admin, _ := builtServer(t, true)
	member := auth.WithIdentity(context.Background(), auth.Identity{User: store.User{ID: "m", Role: store.RoleMember}})
	for _, c := range []struct {
		ctx    context.Context
		folder string
		want   int
	}{
		{context.Background(), "Projects/site", 401},
		{member, "Projects/site", 403},
		{admin, "", 422},
		{admin, "Projects", 422},
		{admin, "../bob/x", 422},
		{admin, "Projects/../../etc", 422},
		{admin, ".ssh/x", 422},
		{admin, "Secret/x", 422},
		{admin, "Projects/site", 200},
	} {
		if _, got := makeApp(s, c.ctx, c.folder); got != c.want {
			t.Errorf("folder %q = %d, want %d", c.folder, got, c.want)
		}
	}
	dto, _ := makeApp(s, admin, "Projects/other")
	if dto.State != "building" || !dto.Built || !dto.Unpublished || !dto.ExposureLocked || dto.URL != "https://other.cindy-fox.apps.test" {
		t.Errorf("app = %+v", dto)
	}
	b, err := s.getBuiltApp(admin, &idIn{ID: dto.ID})
	if err != nil || b.Body.Folder != "Projects/other" || len(b.Body.Deploys) != 1 || b.Body.Deploys[0].State != store.DeployCopying {
		t.Errorf("built app = %+v, %v", b, err)
	}
}

// With app hosting off, and for another person's app, there is nothing there.
func TestBuiltAppsHidden(t *testing.T) {
	s, admin, u := builtServer(t, false)
	if _, got := makeApp(s, admin, "Projects/site"); got != 404 {
		t.Errorf("off: make = %d", got)
	}
	if dto, err := s.fullUserDTO(u); err != nil || dto.AppHosting {
		t.Errorf("off: me says app hosting = %v, %v", dto.AppHosting, err)
	}

	s, admin, u = builtServer(t, true)
	if dto, err := s.fullUserDTO(u); err != nil || !dto.AppHosting {
		t.Errorf("on: me says app hosting = %v, %v", dto.AppHosting, err)
	}
	dto, _ := makeApp(s, admin, "Projects/site")
	other := auth.WithIdentity(context.Background(), auth.Identity{User: store.User{ID: "admin-2", Role: store.RoleAdmin}})
	if _, err := s.getBuiltApp(other, &idIn{ID: dto.ID}); statusOf(err) != 404 {
		t.Errorf("another admin = %v", err)
	}
	apps, _ := s.store.List()
	for _, a := range apps {
		if !a.Built() {
			if _, err := s.getBuiltApp(admin, &idIn{ID: a.ID}); statusOf(err) != 404 {
				t.Errorf("a store app = %v", err)
			}
		}
	}
}

// An app that was never published has nothing to lose, and another person's is
// not there.
func TestGetAtRisk(t *testing.T) {
	s, admin, _ := builtServer(t, true)
	dto, _ := makeApp(s, admin, "Projects/site")
	out, err := s.getAtRisk(admin, &idIn{ID: dto.ID})
	if err != nil || out.Body.Folders == nil || len(out.Body.Folders) != 0 {
		t.Errorf("at risk = %+v, %v", out, err)
	}
	other := auth.WithIdentity(context.Background(), auth.Identity{User: store.User{ID: "admin-2", Role: store.RoleAdmin}})
	if _, err := s.getAtRisk(other, &idIn{ID: dto.ID}); statusOf(err) != 404 {
		t.Errorf("another admin = %v", err)
	}
}

// A publish or a cancel of another person's app is refused, and audited.
func TestRefusedPublishIsAudited(t *testing.T) {
	s, admin, _ := builtServer(t, true)
	dto, _ := makeApp(s, admin, "Projects/site")
	other := auth.WithIdentity(context.Background(), auth.Identity{User: store.User{ID: "admin-2", Role: store.RoleAdmin}})
	if err := s.store.CreateUser(store.User{ID: "admin-2", Username: "bob", DisplayName: "Bob", Role: store.RoleAdmin, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, err := s.publishApp(other, &struct {
		ID   string `path:"id"`
		Body struct {
			Port int `json:"port,omitempty" doc:"The port the app listens on, when moose asked for it"`
		}
	}{ID: dto.ID})
	if statusOf(err) != 404 {
		t.Errorf("publish = %v", err)
	}
	_, err = s.cancelDeploy(other, &struct {
		ID     string `path:"id"`
		Number int    `path:"number"`
	}{ID: dto.ID, Number: 1})
	if statusOf(err) != 404 {
		t.Errorf("cancel = %v", err)
	}
	for _, action := range []string{audit.ActionAppPublish, audit.ActionAppPublishCancel} {
		if got := auditsOf(t, s, action); len(got) != 1 || got[0].Success || got[0].TargetID != dto.ID || got[0].ActorUserID != "admin-2" {
			t.Errorf("%s audits = %+v", action, got)
		}
	}
}

func TestRecordDeploy(t *testing.T) {
	s, _, u := builtServer(t, true)
	inst := store.Instance{ID: "x", Name: "Site", Slug: "site"}
	for _, d := range []store.Deploy{
		{Number: 1, State: store.DeployLive, UserID: u.ID}, {Number: 2, State: store.DeployFailed, FailedKind: "build", UserID: u.ID},
		{Number: 3, State: store.DeployReplaced, UserID: u.ID}, {Number: 4, State: store.DeployCancelled, UserID: u.ID},
		{Number: 5, State: store.DeployNeedsInput, UserID: u.ID},
	} {
		s.RecordDeploy(d, inst)
	}
	got := auditsOf(t, s, audit.ActionAppPublish)
	ok := 0
	for _, a := range got {
		if a.Success {
			ok++
		}
		if a.ActorUserID != u.ID {
			t.Errorf("actor = %q", a.ActorUserID)
		}
	}
	if len(got) != 3 || ok != 1 {
		t.Errorf("audits = %+v", got)
	}
}

func TestDeployLog(t *testing.T) {
	s, admin, _ := builtServer(t, true)
	deployLogPoll = 5 * time.Millisecond
	dto, _ := makeApp(s, admin, "Projects/site")
	d, err := s.store.GetDeploy(dto.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := s.life.BuildLog(dto.ID, 1)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Error(err)
		}
	}
	write("one\ntwo")
	go func() {
		time.Sleep(40 * time.Millisecond)
		write("one\ntwo <b>\nlast")
		d.State, d.EndedAt = store.DeployFailed, time.Now()
		if err := s.store.UpdateDeploy(d); err != nil {
			t.Error(err)
		}
	}()
	read := func(last string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(admin)
		r.SetPathValue("id", dto.ID)
		r.SetPathValue("number", "1")
		r.Header.Set("Last-Event-ID", last)
		w := httptest.NewRecorder()
		s.deployLog(w, r)
		return w.Code, w.Body.String()
	}
	code, body := read("")
	want := "id: 4\ndata: {\"text\":\"one\\n\"}\n\n"
	if code != 200 || !strings.Contains(body, want) || !strings.Contains(body, "last\"}") || !strings.HasSuffix(body, "event: end\ndata: {}\n\n") {
		t.Errorf("stream = %d %q", code, body)
	}
	if _, body = read("4"); strings.Contains(body, "one") || !strings.Contains(body, "two") {
		t.Errorf("from line 2 on = %q", body)
	}
	s.life.SetEnvironment(profile.Appliance, "")
	if code, _ = read(""); code != 404 {
		t.Errorf("off = %d", code)
	}
}

type settingsIn = struct {
	ID   string `path:"id"`
	Body struct {
		Set    []SettingInput `json:"set,omitempty"`
		Remove []string       `json:"remove,omitempty"`
	}
}

func TestBuiltAppSettings(t *testing.T) {
	s, admin, _ := builtServer(t, true)
	dto, _ := makeApp(s, admin, "Projects/site")
	put := func(ctx context.Context, remove []string, set ...SettingInput) (SettingsDTO, int) {
		in := &settingsIn{ID: dto.ID}
		in.Body.Set, in.Body.Remove = set, remove
		out, err := s.updateSettings(ctx, in)
		if err != nil {
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("an error holds a value: %v", err)
			}
			return SettingsDTO{}, statusOf(err)
		}
		return out.Body, 200
	}
	got, code := put(admin, nil, SettingInput{Name: "API_KEY", Value: "hunter2", Secret: true}, SettingInput{Name: "REGION", Value: "eu"})
	want := []SettingDTO{{Name: "API_KEY", Secret: true}, {Name: "REGION", Value: "eu"}}
	if code != 200 || !slices.Equal(got.Settings, want) {
		t.Fatalf("put = %d %+v", code, got)
	}
	// A new value does not turn a secret into one that can be read.
	if got, _ = put(admin, []string{"REGION"}, SettingInput{Name: "API_KEY", Value: "hunter2-new"}); !slices.Equal(got.Settings, want[:1]) {
		t.Errorf("replace = %+v", got)
	}
	for _, bad := range []SettingInput{
		{Name: "MOOSE_APP_URL", Value: "hunter2"}, {Name: "PATH", Value: "hunter2"}, {Name: "lower", Value: "hunter2"},
		{Name: "HUNTER2=x", Value: "v"}, {Name: "A"}, {Name: "A", Value: "hunter2" + strings.Repeat("x", maxSettingValue)},
	} {
		if _, code := put(admin, nil, bad); code != 422 {
			t.Errorf("%q = %d", bad.Name, code)
		}
	}
	other := auth.WithIdentity(context.Background(), auth.Identity{User: store.User{ID: "admin-2", Role: store.RoleAdmin}})
	if err := s.store.CreateUser(store.User{ID: "admin-2", Username: "bob", DisplayName: "Bob", Role: store.RoleAdmin, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, code := put(other, nil, SettingInput{Name: "A", Value: "v"}); code != 404 {
		t.Errorf("another admin put = %d", code)
	}
	if _, err := s.getSettings(other, &struct {
		ID string `path:"id"`
	}{ID: dto.ID}); statusOf(err) != 404 {
		t.Errorf("another admin get = %v", err)
	}
	var ok, refused int
	for _, row := range auditsOf(t, s, audit.ActionAppConfigUpdate) {
		if strings.Contains(fmt.Sprint(row), "hunter2") {
			t.Errorf("an audit row holds a value: %+v", row)
		}
		if row.Success {
			ok++
		} else {
			refused++
		}
	}
	if ok != 2 || refused != 7 { // six bad ones and the other admin's
		t.Errorf("audits: %d good, %d refused", ok, refused)
	}
	// The store apps' route changes values at once, so it refuses a built app.
	cfg, err := s.getAppConfig(admin, &struct {
		ID string `path:"id"`
	}{ID: dto.ID})
	if err != nil || len(cfg.Body.Fields) != 0 {
		t.Errorf("config = %+v, %v", cfg, err)
	}
	if _, err := s.updateAppConfig(admin, &struct {
		ID   string `path:"id"`
		Body AppConfigUpdateBody
	}{ID: dto.ID}); statusOf(err) != 409 {
		t.Errorf("config put = %v", err)
	}
}

// Both ways of asking: the deploy says what is missing, and so do the settings.
func TestMissingSettings(t *testing.T) {
	s, admin, u := builtServer(t, true)
	dto, _ := makeApp(s, admin, "Projects/site")
	d, err := s.store.AddDeploy(dto.ID, u.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d.State, d.Missing = store.DeployNeedsInput, []store.MissingSetting{{Name: "A", Title: "The A", Secret: true}, {Name: "B"}}
	if err := s.store.UpdateDeploy(d); err != nil {
		t.Fatal(err)
	}
	b, err := s.getBuiltApp(admin, &idIn{ID: dto.ID})
	if err != nil || len(b.Body.Deploys[0].Missing) != 2 || b.Body.Deploys[0].State != store.DeployNeedsInput {
		t.Fatalf("deploys = %+v, %v", b, err)
	}
	in := &settingsIn{ID: dto.ID}
	in.Body.Set = []SettingInput{{Name: "A", Value: "v", Secret: true}}
	out, err := s.updateSettings(admin, in)
	if err != nil || !slices.Equal(out.Body.Missing, []MissingSettingDTO{{Name: "B"}}) {
		t.Errorf("settings = %+v, %v", out, err)
	}
}

func TestAppAddress(t *testing.T) {
	s, admin, _ := builtServer(t, true)
	check := func(ctx context.Context, name string) (AddressDTO, int) {
		out, err := s.checkAddress(ctx, &struct {
			Name string `query:"name" doc:"A folder's name, or what the user typed"`
		}{Name: name})
		if err != nil {
			return AddressDTO{}, statusOf(err)
		}
		return out.Body, 200
	}
	member := auth.WithIdentity(context.Background(), auth.Identity{User: store.User{ID: "m", Role: store.RoleMember}})
	if _, code := check(context.Background(), "site"); code != 401 {
		t.Errorf("signed out = %d", code)
	}
	if _, code := check(member, "site"); code != 403 {
		t.Errorf("member = %d", code)
	}
	if a, code := check(admin, "My Trip"); code != 200 || !a.Free || a.Slug != "my-trip" || a.Domain != ".cindy-fox.apps.test" {
		t.Errorf("address = %d %+v", code, a)
	}
	in := &folderIn{}
	in.Body.Folder, in.Body.Slug = "Projects/site", "my-trip"
	if out, err := s.createAppFromFolder(admin, in); err != nil || out.Body.Slug != "my-trip" {
		t.Fatalf("make = %+v, %v", out, err)
	}
	before, _ := s.store.List()
	if _, err := s.createAppFromFolder(admin, in); statusOf(err) != 409 || !strings.Contains(err.Error(), "Another app already uses this address.") {
		t.Errorf("taken = %v", err)
	}
	if after, _ := s.store.List(); len(after) != len(before) {
		t.Error("a refused address made an app")
	}
	if got := auditsOf(t, s, audit.ActionAppPublish); len(got) != 1 || got[0].Success {
		t.Errorf("audits = %+v", got)
	}

	// The route is not read as an app's id.
	mux := http.NewServeMux()
	s.registerAll(humago.New(mux, huma.DefaultConfig(openAPITitle, openAPIVersion)))
	if _, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, "/api/v1/apps/address?name=x", nil)); pattern != "GET /api/v1/apps/address" {
		t.Errorf("route = %q", pattern)
	}

	off, offAdmin, _ := builtServer(t, false)
	if _, err := off.checkAddress(offAdmin, &struct {
		Name string `query:"name" doc:"A folder's name, or what the user typed"`
	}{Name: "x"}); statusOf(err) != 404 {
		t.Errorf("hosting off = %v", err)
	}
}
