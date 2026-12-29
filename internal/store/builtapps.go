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
	DeployCopying   = "copying" // the folder is being copied; not in the queue yet
	DeployWaiting   = "waiting"
	DeployBuilding  = "building"
	DeployStarting  = "starting"
	DeployLive      = "live"
	DeployFailed    = "failed"
	DeployCancelled = "cancelled"
	// DeployReplaced: a newer publish of the same app came while it waited.
	DeployReplaced = "replaced"
	// DeployNeedsInput: it stopped before the build, because settings the app
	// needs have no value.
	DeployNeedsInput = "needs_input"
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
	source_dir  TEXT    NOT NULL DEFAULT '',
	image_id    TEXT    NOT NULL DEFAULT '',
	bases       TEXT    NOT NULL DEFAULT '[]',
	failed_kind TEXT    NOT NULL DEFAULT '',
	failed_message TEXT NOT NULL DEFAULT '',
	restarts    INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL,
	started_at  INTEGER NOT NULL DEFAULT 0,
	ended_at    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (instance_id, number)
);
-- What the owner typed for an app. It reaches the app with its next publish:
-- instance_config holds what the version that runs has.
CREATE TABLE IF NOT EXISTS built_settings (
	instance_id TEXT    NOT NULL REFERENCES instances(id) ON DELETE CASCADE,
	name        TEXT    NOT NULL,
	value       TEXT    NOT NULL,
	secret      INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (instance_id, name)
);`

// BuiltApp is where a built app comes from. Folder is relative to its owner's
// home. Port is the owner's answer when the image does not say it, 0 for none.
type BuiltApp struct {
	InstanceID string
	Folder     string
	Port       int
	// Volumes are the VOLUME paths of every good version so far. The app
	// keeps them, also when a later image no longer says one.
	Volumes []string
	// SecretsMark says which secret values the last build had.
	SecretsMark string
}

// MissingSetting is a value the app needs that the owner has not typed.
type MissingSetting struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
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
	Missing    []MissingSetting
	Restarts   int // how often a brain restart cut the build off
	CreatedAt  time.Time
	StartedAt  time.Time
	EndedAt    time.Time
}

// Ended reports whether the deploy is over.
func (d Deploy) Ended() bool {
	switch d.State {
	case DeployCopying, DeployWaiting, DeployBuilding, DeployStarting:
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
	var volumes string
	err := s.db.QueryRow(`SELECT folder, port, volumes, secrets_mark FROM built_apps WHERE instance_id=?`, id).Scan(&a.Folder, &a.Port, &volumes, &a.SecretsMark)
	if errors.Is(err, sql.ErrNoRows) {
		return BuiltApp{}, ErrNotFound
	}
	if err != nil {
		return BuiltApp{}, err
	}
	if err := json.Unmarshal([]byte(volumes), &a.Volumes); err != nil {
		return BuiltApp{}, fmt.Errorf("read the app's kept paths: %w", err)
	}
	return a, nil
}

// SetBuiltAppVolumes records the paths the app keeps.
func (s *Store) SetBuiltAppVolumes(id string, paths []string) error {
	b, err := json.Marshal(append([]string{}, paths...))
	if err != nil {
		return err
	}
	return s.updateOne(`UPDATE built_apps SET volumes=? WHERE instance_id=?`, string(b), id)
}

// SetBuiltAppSecretsMark records which secret values the last build had.
func (s *Store) SetBuiltAppSecretsMark(id, mark string) error {
	return s.updateOne(`UPDATE built_apps SET secrets_mark=? WHERE instance_id=?`, mark, id)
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

const deployColumns = `instance_id, number, state, user_id, image_id, bases, missing, failed_kind, failed_message, restarts, created_at, started_at, ended_at`

func scanDeploy(row scanner) (Deploy, error) {
	var d Deploy
	var bases, missing string
	var created, started, ended int64
	err := row.Scan(&d.InstanceID, &d.Number, &d.State, &d.UserID, &d.ImageID, &bases, &missing, &d.FailedKind, &d.Message, &d.Restarts, &created, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return Deploy{}, ErrNotFound
	}
	if err != nil {
		return Deploy{}, fmt.Errorf("scan deploy: %w", err)
	}
	if err := json.Unmarshal([]byte(bases), &d.Bases); err != nil {
		return Deploy{}, fmt.Errorf("read the deploy's base images: %w", err)
	}
	if err := json.Unmarshal([]byte(missing), &d.Missing); err != nil {
		return Deploy{}, fmt.Errorf("read what the deploy missed: %w", err)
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

// AddDeploy records a new publish of the app and returns it with its number. It
// is not in the queue before QueueDeploy, because the folder is copied first.
func (s *Store) AddDeploy(id, userID string, now time.Time) (Deploy, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Deploy{}, err
	}
	defer tx.Rollback()
	d := Deploy{InstanceID: id, State: DeployCopying, UserID: userID, CreatedAt: time.Unix(now.Unix(), 0)}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(number),0)+1 FROM app_deploys WHERE instance_id=?`, id).Scan(&d.Number); err != nil {
		return Deploy{}, err
	}
	if _, err := tx.Exec(`INSERT INTO app_deploys (instance_id, number, state, user_id, created_at) VALUES (?,?,?,?,?)`,
		id, d.Number, d.State, userID, now.Unix()); err != nil {
		return Deploy{}, err
	}
	return d, tx.Commit()
}

// QueueDeploy puts a deploy whose copy is made in the queue. An older one of
// the same app that still waits is replaced, in the same write: only the newest
// is built. When a newer one is already past its own copy, this one is the
// replaced one. It returns the numbers it replaced, and ErrNotFound when the
// deploy was cancelled or the app removed during the copy.
func (s *Store) QueueDeploy(id string, number int, now time.Time) ([]int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE app_deploys SET state=? WHERE instance_id=? AND number=? AND state=?`, DeployWaiting, id, number, DeployCopying)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, errors.Join(err, ErrNotFound)
	}
	res, err = tx.Exec(`UPDATE app_deploys SET state=?, ended_at=? WHERE instance_id=? AND number=? AND EXISTS
		(SELECT 1 FROM app_deploys n WHERE n.instance_id=app_deploys.instance_id AND n.number>app_deploys.number AND n.state IN (?,?,?,?))`,
		DeployReplaced, now.Unix(), id, number, DeployWaiting, DeployBuilding, DeployStarting, DeployLive)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n > 0 {
		return []int{number}, tx.Commit()
	}
	rows, err := tx.Query(`UPDATE app_deploys SET state=?, ended_at=? WHERE instance_id=? AND state=? AND number<? RETURNING number`,
		DeployReplaced, now.Unix(), id, DeployWaiting, number)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var replaced []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		replaced = append(replaced, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return replaced, tx.Commit()
}

// UpdateDeploy writes everything about a deploy that changes while it runs. It
// returns ErrNotFound when the app was removed in the meantime.
func (s *Store) UpdateDeploy(d Deploy) error {
	bases, err := json.Marshal(append([]string{}, d.Bases...))
	if err != nil {
		return err
	}
	missing, err := json.Marshal(append([]MissingSetting{}, d.Missing...))
	if err != nil {
		return err
	}
	return s.updateOne(`UPDATE app_deploys SET state=?, image_id=?, bases=?, missing=?, failed_kind=?, failed_message=?, restarts=?, started_at=?, ended_at=?
		WHERE instance_id=? AND number=?`,
		d.State, d.ImageID, string(bases), string(missing), d.FailedKind, d.Message, d.Restarts, unixOrZero(d.StartedAt), unixOrZero(d.EndedAt), d.InstanceID, d.Number)
}

// EndWaitingDeploy moves a deploy that is copied or still waits to state, and reports
// whether it did. The worker may have taken it a moment before.
func (s *Store) EndWaitingDeploy(id string, number int, state string, now time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE app_deploys SET state=?, ended_at=? WHERE instance_id=? AND number=? AND state IN (?,?)`,
		state, now.Unix(), id, number, DeployCopying, DeployWaiting)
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

// SetDeploySource records where the copy of the app's folder is.
func (s *Store) SetDeploySource(id string, number int, dir string) error {
	return s.updateOne(`UPDATE app_deploys SET source_dir=? WHERE instance_id=? AND number=?`, dir, id, number)
}

// GetDeploySource returns the copy's path, "" when there is none yet.
func (s *Store) GetDeploySource(id string, number int) (dir string, err error) {
	err = s.db.QueryRow(`SELECT source_dir FROM app_deploys WHERE instance_id=? AND number=?`, id, number).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return dir, err
}

func (s *Store) GetDeploy(id string, number int) (Deploy, error) {
	return scanDeploy(s.db.QueryRow(`SELECT `+deployColumns+` FROM app_deploys WHERE instance_id=? AND number=?`, id, number))
}

// ListDeploys returns an app's deploys, the newest first.
func (s *Store) ListDeploys(id string) ([]Deploy, error) {
	return s.queryDeploys(`SELECT `+deployColumns+` FROM app_deploys WHERE instance_id=? ORDER BY number DESC`, id)
}

// UnfinishedDeploys returns what a stopped brain left in the middle: copying,
// building or starting.
func (s *Store) UnfinishedDeploys() ([]Deploy, error) {
	return s.queryDeploys(`SELECT `+deployColumns+` FROM app_deploys WHERE state IN (?,?,?) ORDER BY created_at, rowid`, DeployCopying, DeployBuilding, DeployStarting)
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

// GetBuiltSettings returns what the owner typed for an app, ordered by name.
func (s *Store) GetBuiltSettings(id string) ([]InstanceConfig, error) {
	rows, err := s.db.Query(`SELECT name, value, secret FROM built_settings WHERE instance_id=? ORDER BY name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InstanceConfig
	for rows.Next() {
		var c InstanceConfig
		if err := rows.Scan(&c.AppEnv, &c.Value, &c.Secret); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ChangeBuiltSettings sets and removes some of an app's settings in one write.
// A setting that is secret stays secret until it is removed, so a new value
// cannot turn it into one that can be read.
func (s *Store) ChangeBuiltSettings(id string, set []InstanceConfig, remove []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, name := range remove {
		if _, err := tx.Exec(`DELETE FROM built_settings WHERE instance_id=? AND name=?`, id, name); err != nil {
			return err
		}
	}
	for _, c := range set {
		if _, err := tx.Exec(`INSERT INTO built_settings (instance_id, name, value, secret) VALUES (?,?,?,?)
			ON CONFLICT (instance_id, name) DO UPDATE SET value=excluded.value, secret=max(secret, excluded.secret)`,
			id, c.AppEnv, c.Value, c.Secret); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetDeploySettings records the values a deploy was built with.
func (s *Store) SetDeploySettings(id string, number int, values []InstanceConfig) error {
	b, err := json.Marshal(append([]InstanceConfig{}, values...))
	if err != nil {
		return err
	}
	return s.updateOne(`UPDATE app_deploys SET settings=? WHERE instance_id=? AND number=?`, string(b), id, number)
}

// GetDeploySettings returns the values a deploy was built with.
func (s *Store) GetDeploySettings(id string, number int) ([]InstanceConfig, error) {
	var raw string
	err := s.db.QueryRow(`SELECT settings FROM app_deploys WHERE instance_id=? AND number=?`, id, number).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var out []InstanceConfig
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("read the deploy's values: %w", err)
	}
	return out, nil
}
