package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SourceBuilt is Instance.Source for an app moose built from a user's own files
// (#727, APP_HOSTING.md). Every other app has "".
const SourceBuilt = "built"

// Built reports whether moose builds this app from its owner's files.
func (i Instance) Built() bool { return i.Source == SourceBuilt }

// Unpublished reports whether a built app never had a working version. It then
// has no compose file, no route and nothing to start.
func (i Instance) Unpublished() bool { return i.Built() && i.Version == "" }

// Deploy states (APP_HOSTING.md # Deploys).
const (
	DeployWaiting   = "waiting"
	DeployBuilding  = "building"
	DeployStarting  = "starting"
	DeployLive      = "live"
	DeployFailed    = "failed"
	DeployCancelled = "cancelled"
	// DeployReplaced: a newer publish of the same app came while it waited.
	DeployReplaced = "replaced"
)

// builtAppsDDL is what the box knows about a built app next to its instance
// row, and one row per publish. The app's rows go with the app.
const builtAppsDDL = `
CREATE TABLE IF NOT EXISTS built_apps (
	instance_id TEXT PRIMARY KEY REFERENCES instances(id) ON DELETE CASCADE,
	folder      TEXT NOT NULL,
	port        INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS app_deploys (
	instance_id TEXT    NOT NULL REFERENCES instances(id) ON DELETE CASCADE,
	number      INTEGER NOT NULL,
	state       TEXT    NOT NULL,
	user_id     TEXT    NOT NULL,
	image_id    TEXT    NOT NULL DEFAULT '',
	bases       TEXT    NOT NULL DEFAULT '[]',
	failed_kind TEXT    NOT NULL DEFAULT '',
	failed_message TEXT NOT NULL DEFAULT '',
	restarts    INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL,
	started_at  INTEGER NOT NULL DEFAULT 0,
	ended_at    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (instance_id, number)
);`

// BuiltApp is where a built app comes from. Folder is relative to its owner's
// home. Port is the owner's answer when the image does not say it, 0 for none.
type BuiltApp struct {
	InstanceID string
	Folder     string
	Port       int
}

// Deploy is one publish of a built app.
type Deploy struct {
	InstanceID string
	Number     int // counts up per app; the app's version while it is live
	State      string
	UserID     string // who pressed Publish
	ImageID    string
	Bases      []string // the images the build started from, with digests
	FailedKind string
	Message    string // plain words for the user, when it failed
	Restarts   int    // how often a brain restart cut the build off
	CreatedAt  time.Time
	StartedAt  time.Time
	EndedAt    time.Time
}

// Ended reports whether the deploy is over.
func (d Deploy) Ended() bool {
	switch d.State {
	case DeployWaiting, DeployBuilding, DeployStarting:
		return false
	}
	return true
}

// AddBuiltApp records where a built app comes from.
func (s *Store) AddBuiltApp(a BuiltApp) error {
	_, err := s.db.Exec(`INSERT INTO built_apps (instance_id, folder, port) VALUES (?,?,?)`, a.InstanceID, a.Folder, a.Port)
	return err
}

// GetBuiltApp returns ErrNotFound for an app moose did not build.
func (s *Store) GetBuiltApp(id string) (BuiltApp, error) {
	a := BuiltApp{InstanceID: id}
	err := s.db.QueryRow(`SELECT folder, port FROM built_apps WHERE instance_id=?`, id).Scan(&a.Folder, &a.Port)
	if errors.Is(err, sql.ErrNoRows) {
		return BuiltApp{}, ErrNotFound
	}
	return a, err
}

// SetBuiltAppPort keeps the owner's answer for later deploys.
func (s *Store) SetBuiltAppPort(id string, port int) error {
	return s.updateOne(`UPDATE built_apps SET port=? WHERE instance_id=?`, port, id)
}

// SetInstanceUsernsTier changes the tier of a built app, whose image can change
// its user from one version to the next. A store app's tier never changes.
func (s *Store) SetInstanceUsernsTier(id, tier string) error {
	return s.updateOne(`UPDATE instances SET userns_tier=? WHERE id=?`, tier, id)
}

const deployColumns = `instance_id, number, state, user_id, image_id, bases, failed_kind, failed_message, restarts, created_at, started_at, ended_at`

func scanDeploy(row scanner) (Deploy, error) {
	var d Deploy
	var bases string
	var created, started, ended int64
	err := row.Scan(&d.InstanceID, &d.Number, &d.State, &d.UserID, &d.ImageID, &bases, &d.FailedKind, &d.Message, &d.Restarts, &created, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return Deploy{}, ErrNotFound
	}
	if err != nil {
		return Deploy{}, fmt.Errorf("scan deploy: %w", err)
	}
	if err := json.Unmarshal([]byte(bases), &d.Bases); err != nil {
		return Deploy{}, fmt.Errorf("read the deploy's base images: %w", err)
	}
	d.CreatedAt = time.Unix(created, 0)
	if started != 0 {
		d.StartedAt = time.Unix(started, 0)
	}
	if ended != 0 {
		d.EndedAt = time.Unix(ended, 0)
	}
	return d, nil
}

// AddDeploy puts a new publish of the app in the queue and returns it with its
// number. An older one of the same app that still waits is replaced, in the
// same write: only the newest is built. It returns the replaced one's number, 0
// for none.
func (s *Store) AddDeploy(id, userID string, now time.Time) (d Deploy, replaced int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Deploy{}, 0, err
	}
	defer tx.Rollback()
	err = tx.QueryRow(`SELECT number FROM app_deploys WHERE instance_id=? AND state=?`, id, DeployWaiting).Scan(&replaced)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Deploy{}, 0, err
	}
	if _, err := tx.Exec(`UPDATE app_deploys SET state=?, ended_at=? WHERE instance_id=? AND state=?`, DeployReplaced, now.Unix(), id, DeployWaiting); err != nil {
		return Deploy{}, 0, err
	}
	d = Deploy{InstanceID: id, State: DeployWaiting, UserID: userID, CreatedAt: time.Unix(now.Unix(), 0)}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(number),0)+1 FROM app_deploys WHERE instance_id=?`, id).Scan(&d.Number); err != nil {
		return Deploy{}, 0, err
	}
	if _, err := tx.Exec(`INSERT INTO app_deploys (instance_id, number, state, user_id, created_at) VALUES (?,?,?,?,?)`,
		id, d.Number, d.State, userID, now.Unix()); err != nil {
		return Deploy{}, 0, err
	}
	return d, replaced, tx.Commit()
}

// UpdateDeploy writes everything about a deploy that changes while it runs. It
// returns ErrNotFound when the app was removed in the meantime.
func (s *Store) UpdateDeploy(d Deploy) error {
	bases, err := json.Marshal(append([]string{}, d.Bases...))
	if err != nil {
		return err
	}
	return s.updateOne(`UPDATE app_deploys SET state=?, image_id=?, bases=?, failed_kind=?, failed_message=?, restarts=?, started_at=?, ended_at=?
		WHERE instance_id=? AND number=?`,
		d.State, d.ImageID, string(bases), d.FailedKind, d.Message, d.Restarts, unixOrZero(d.StartedAt), unixOrZero(d.EndedAt), d.InstanceID, d.Number)
}

// EndWaitingDeploy moves a deploy that still waits to state, and reports
// whether it did. The worker may have taken it a moment before.
func (s *Store) EndWaitingDeploy(id string, number int, state string, now time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE app_deploys SET state=?, ended_at=? WHERE instance_id=? AND number=? AND state=?`,
		state, now.Unix(), id, number, DeployWaiting)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TakeDeploy marks the oldest waiting deploy as building and returns it, or
// ErrNotFound when none waits.
func (s *Store) TakeDeploy(now time.Time) (Deploy, error) {
	return scanDeploy(s.db.QueryRow(`UPDATE app_deploys SET state=?, started_at=?
		WHERE rowid=(SELECT rowid FROM app_deploys WHERE state=? ORDER BY created_at, rowid LIMIT 1)
		RETURNING `+deployColumns, DeployBuilding, now.Unix(), DeployWaiting))
}

func (s *Store) GetDeploy(id string, number int) (Deploy, error) {
	return scanDeploy(s.db.QueryRow(`SELECT `+deployColumns+` FROM app_deploys WHERE instance_id=? AND number=?`, id, number))
}

// ListDeploys returns an app's deploys, the newest first.
func (s *Store) ListDeploys(id string) ([]Deploy, error) {
	return s.queryDeploys(`SELECT `+deployColumns+` FROM app_deploys WHERE instance_id=? ORDER BY number DESC`, id)
}

// UnfinishedDeploys returns what a stopped brain left building or starting.
func (s *Store) UnfinishedDeploys() ([]Deploy, error) {
	return s.queryDeploys(`SELECT `+deployColumns+` FROM app_deploys WHERE state IN (?,?) ORDER BY created_at, rowid`, DeployBuilding, DeployStarting)
}

func (s *Store) queryDeploys(q string, args ...any) ([]Deploy, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deploy
	for rows.Next() {
		d, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// PruneDeploys drops the ended deploys of an app past the newest keep, but
// never the ones in spare. It returns the numbers it dropped.
func (s *Store) PruneDeploys(id string, keep int, spare ...int) ([]int, error) {
	all, err := s.ListDeploys(id)
	if err != nil {
		return nil, err
	}
	var gone []int
next:
	for i, d := range all {
		if i < keep || !d.Ended() {
			continue
		}
		for _, n := range spare {
			if d.Number == n {
				continue next
			}
		}
		if _, err := s.db.Exec(`DELETE FROM app_deploys WHERE instance_id=? AND number=?`, id, d.Number); err != nil {
			return gone, err
		}
		gone = append(gone, d.Number)
	}
	return gone, nil
}
