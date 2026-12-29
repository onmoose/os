package store

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

func builtApp(t *testing.T, s *Store, id string) {
	t.Helper()
	if err := s.Create(Instance{ID: id, ManifestID: "built-" + id, Name: id, Slug: id, State: "building", Scope: ScopePersonal,
		Exposure: ExposureRestricted, UsernsTier: UsernsTierDefault, Source: SourceBuilt, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddBuiltApp(BuiltApp{InstanceID: id, Folder: "Projects/" + id}); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltApp(t *testing.T) {
	s := open(t)
	builtApp(t, s, "site")
	inst, err := s.Get("site")
	if err != nil || !inst.Built() || !inst.Unpublished() {
		t.Errorf("instance = %+v, %v", inst, err)
	}
	if err := s.SetBuiltAppPort("site", 3000); err != nil {
		t.Fatal(err)
	}
	if a, err := s.GetBuiltApp("site"); err != nil || !reflect.DeepEqual(a, BuiltApp{InstanceID: "site", Folder: "Projects/site", Port: 3000, Volumes: []string{}}) {
		t.Errorf("built app = %+v, %v", a, err)
	}
	if err := s.SetBuiltAppVolumes("site", []string{"/a", "/b c"}); err != nil {
		t.Fatal(err)
	}
	if a, err := s.GetBuiltApp("site"); err != nil || !slices.Equal(a.Volumes, []string{"/a", "/b c"}) {
		t.Errorf("kept paths = %+v, %v", a, err)
	}
	if _, err := s.GetBuiltApp("other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another app = %v", err)
	}
	if err := s.SetInstanceUsernsTier("site", UsernsTierCaps); err != nil {
		t.Fatal(err)
	}
	if inst, _ = s.Get("site"); inst.UsernsTier != UsernsTierCaps {
		t.Errorf("tier = %s", inst.UsernsTier)
	}
}

func TestDeployQueue(t *testing.T) {
	s := open(t)
	builtApp(t, s, "a")
	builtApp(t, s, "b")
	t0 := time.Unix(1000, 0)
	add := func(id string, at int, want int, replaced ...int) {
		t.Helper()
		d, err := s.AddDeploy(id, "u", t0.Add(time.Duration(at)*time.Second))
		if err != nil || d.Number != want || d.State != DeployCopying {
			t.Fatalf("add %s = %+v, %v", id, d, err)
		}
		if r, err := s.QueueDeploy(id, d.Number, t0); err != nil || !slices.Equal(r, replaced) {
			t.Fatalf("queue %s %d replaced %v, %v", id, d.Number, r, err)
		}
	}
	if _, err := s.TakeDeploy(t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("take from an empty queue = %v", err)
	}
	add("a", 0, 1)
	first, err := s.TakeDeploy(t0)
	if err != nil || first.InstanceID != "a" || first.State != DeployBuilding || first.StartedAt != t0 {
		t.Fatalf("take = %+v, %v", first, err)
	}
	// While 1 builds: only the newest waiting one of an app stays.
	add("a", 1, 2)
	add("b", 2, 1)
	add("a", 3, 3, 2)
	if d, _ := s.GetDeploy("a", 2); d.State != DeployReplaced || !d.Ended() {
		t.Errorf("deploy 2 = %+v", d)
	}
	if u, err := s.UnfinishedDeploys(); err != nil || len(u) != 1 || u[0].Number != 1 {
		t.Errorf("unfinished = %+v, %v", u, err)
	}

	first.State, first.ImageID, first.Bases, first.EndedAt = DeployLive, "sha256:x", []string{"nginx@sha256:y"}, t0.Add(time.Minute)
	if err := s.UpdateDeploy(first); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetDeploy("a", 1); d.State != DeployLive || d.ImageID != "sha256:x" || !slices.Equal(d.Bases, first.Bases) || !d.EndedAt.Equal(first.EndedAt) {
		t.Errorf("deploy 1 = %+v", d)
	}
	if d, _ := s.TakeDeploy(t0); d.InstanceID != "b" {
		t.Errorf("the oldest waiting one goes first, got %+v", d)
	}
	if ok, err := s.EndWaitingDeploy("a", 3, DeployCancelled, t0); err != nil || !ok {
		t.Errorf("cancel a waiting one = %v, %v", ok, err)
	}
	if ok, err := s.EndWaitingDeploy("a", 3, DeployCancelled, t0); err != nil || ok {
		t.Errorf("cancel it again = %v, %v", ok, err)
	}

	add("a", 4, 4)
	// Two copies that end in the wrong order: the older publish does not go live
	// after the newer one.
	older, err := s.AddDeploy("b", "u", t0)
	if err != nil {
		t.Fatal(err)
	}
	add("b", 5, older.Number+1)
	if r, err := s.QueueDeploy("b", older.Number, t0); err != nil || !slices.Equal(r, []int{older.Number}) {
		t.Errorf("queue the older one = %v, %v", r, err)
	}
	if d, _ := s.GetDeploy("b", older.Number); d.State != DeployReplaced || !d.Ended() {
		t.Errorf("the older one = %+v", d)
	}
	// A cancel during the copy keeps it out of the queue.
	if d, err := s.AddDeploy("b", "u", t0); err != nil {
		t.Fatal(err)
	} else if ok, err := s.EndWaitingDeploy("b", d.Number, DeployCancelled, t0); err != nil || !ok {
		t.Errorf("cancel a copy = %v, %v", ok, err)
	} else if _, err := s.QueueDeploy("b", d.Number, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("queue a cancelled one = %v", err)
	}
	gone, err := s.PruneDeploys("a", 1, 1)
	if err != nil || !slices.Equal(gone, []int{3, 2}) {
		t.Errorf("pruned %v, %v", gone, err)
	}
	if err := s.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if l, err := s.ListDeploys("a"); err != nil || len(l) != 0 {
		t.Errorf("deploys of a removed app = %+v, %v", l, err)
	}
	if err := s.UpdateDeploy(first); !errors.Is(err, ErrNotFound) {
		t.Errorf("update after a removal = %v", err)
	}
}
