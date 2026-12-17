package store

// The inference key of an app bound to the box-level moose account. The key is
// asked for per app instance, so one row holds it by instance: the id the
// inference service knows it by (to revoke it), the key itself and the base URL
// it works at (to check it still works), and the last error the service gave for
// it (to show in plain words where the app's AI state is shown). The key is
// plaintext at rest, like the AI account keys and the values it was written to
// (NEXT.md # App-secret injection hardening).

import (
	"database/sql"
	"errors"
	"time"
)

// InferenceKey is the key row of one app instance.
type InferenceKey struct {
	InstanceID string
	KeyID      string
	Key        string
	BaseURL    string
	// ErrorCode is the last error code the inference service gave for the key,
	// or empty when the last answer was good.
	ErrorCode string
	UpdatedAt time.Time
}

// inferenceKeysDDL creates the instance_inference_keys table. It goes with the
// instance, so an uninstall removes it; the caller revokes the key itself.
const inferenceKeysDDL = `CREATE TABLE IF NOT EXISTS instance_inference_keys (
	instance_id TEXT    PRIMARY KEY REFERENCES instances(id) ON DELETE CASCADE,
	key_id      TEXT    NOT NULL,
	api_key     TEXT    NOT NULL,
	base_url    TEXT    NOT NULL,
	error_code  TEXT    NOT NULL DEFAULT '',
	updated_at  INTEGER NOT NULL
)`

const inferenceKeyCols = `instance_id, key_id, api_key, base_url, error_code, updated_at`

// PutInferenceKey writes the key row of an instance, replacing the one it has.
// The instance must exist.
func (s *Store) PutInferenceKey(k InferenceKey) error {
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO instance_inference_keys (`+inferenceKeyCols+`) VALUES (?,?,?,?,?,?)`,
		k.InstanceID, k.KeyID, k.Key, k.BaseURL, k.ErrorCode, k.UpdatedAt.Unix())
	return err
}

// GetInferenceKey returns the key row of an instance, or ErrNotFound.
func (s *Store) GetInferenceKey(instanceID string) (InferenceKey, error) {
	k, err := scanInferenceKey(s.db.QueryRow(`SELECT `+inferenceKeyCols+` FROM instance_inference_keys WHERE instance_id=?`, instanceID))
	return k, err
}

// ListInferenceKeys returns every key row, ordered by instance.
func (s *Store) ListInferenceKeys() ([]InferenceKey, error) {
	rows, err := s.db.Query(`SELECT ` + inferenceKeyCols + ` FROM instance_inference_keys ORDER BY instance_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InferenceKey
	for rows.Next() {
		k, err := scanInferenceKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DeleteInferenceKey removes the key row of an instance. A missing row is not
// an error.
func (s *Store) DeleteInferenceKey(instanceID string) error {
	_, err := s.db.Exec(`DELETE FROM instance_inference_keys WHERE instance_id=?`, instanceID)
	return err
}

// SetInferenceKeyError records the last error code for an instance's key, or
// clears it with an empty code. A missing row is not an error.
func (s *Store) SetInferenceKeyError(instanceID, code string) error {
	_, err := s.db.Exec(`UPDATE instance_inference_keys SET error_code=? WHERE instance_id=?`, code, instanceID)
	return err
}

func scanInferenceKey(row scanner) (InferenceKey, error) {
	var k InferenceKey
	var at int64
	err := row.Scan(&k.InstanceID, &k.KeyID, &k.Key, &k.BaseURL, &k.ErrorCode, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return InferenceKey{}, ErrNotFound
	}
	if err != nil {
		return InferenceKey{}, err
	}
	k.UpdatedAt = time.Unix(at, 0)
	return k, nil
}
