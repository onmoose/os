package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/store"
)

// connection is the file a local control plane writes for the dev box: where it
// is, and the box's enrollment credentials there.
type connection struct {
	BoxID           string                        `json:"box_id"`
	UpdateTargetURL string                        `json:"update_target_url"`
	Enrollment      profile.EnrollmentCredentials `json:"enrollment"`
}

// readConnection reads and checks the connection file for the dev box.
func readConnection(path, box string) (connection, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return connection{}, err
	}
	var c connection
	if err := json.Unmarshal(b, &c); err != nil {
		return connection{}, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	c.BoxID = strings.TrimSpace(c.BoxID)
	c.UpdateTargetURL = strings.TrimSpace(c.UpdateTargetURL)
	if c.BoxID != box {
		return connection{}, fmt.Errorf("%s is for box %q but the dev box is %q. Run with BOX=%s, or write the file for %s", path, c.BoxID, box, c.BoxID, box)
	}
	if u, err := url.Parse(c.UpdateTargetURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return connection{}, fmt.Errorf("%s: update_target_url must be an http or https URL with a host", path)
	}
	if !c.Enrollment.Complete() {
		return connection{}, fmt.Errorf("%s: enrollment needs a subdomain, a username and a password", path)
	}
	return c, nil
}

// buildSeed is the dev seed for a box with a local control plane: the same box
// id and verification key as the plain dev seed, plus the control plane's URL and
// the enrollment credentials, under the seed's own field names.
func buildSeed(box, verificationKey string, c connection) []byte {
	b, _ := json.Marshal(profile.Seed{
		BoxID:                    box,
		AssertionVerificationKey: verificationKey,
		Enrollment:               c.Enrollment,
		UpdateTargetURL:          c.UpdateTargetURL,
	})
	return append(b, '\n')
}

// writeSeed writes the seed when it is missing or its content differs, and says
// whether it did. The file holds a password, so it is private to the developer.
func writeSeed(path string, content []byte) (bool, error) {
	old, err := os.ReadFile(path)
	if err == nil && bytes.Equal(old, content) {
		return false, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".seed-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), path)
}

// syncState makes a box that already ran follow its seed, before the brain
// starts. The brain keeps the enrollment from the first seed it read, so a
// control plane that was set up again would otherwise leave the box with old
// credentials. It also clears the brain's note that it registered: the brain
// then registers again at its start, which settles every order the two sides
// restart in (the control plane accepts a key it already holds). A state that
// does not exist yet needs nothing.
func syncState(dbPath, seedPath string) ([]string, error) {
	if _, err := os.Stat(dbPath); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	seed, err := profile.ReadSeed(seedPath)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	stored, err := st.GetBoxMeta(store.BoxMetaBoxID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if stored != seed.BoxID {
		return nil, fmt.Errorf("%s is box %q, not %q. Run make clean HOSTED=1 to start a new box", dbPath, stored, seed.BoxID)
	}
	var msgs []string
	if !seed.Enrollment.Complete() {
		// The seed has no control plane (the connection file is gone): the stored
		// credentials go too, or the brain would go on registering with them.
		have, err := st.GetBoxMeta(store.BoxMetaEnrollment)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return msgs, err
		}
		var enr profile.EnrollmentCredentials
		if json.Unmarshal([]byte(have), &enr) == nil && enr.Complete() {
			if err := st.SetBoxMeta(store.BoxMetaEnrollment, "{}"); err != nil {
				return msgs, err
			}
			msgs = append(msgs, "hosted dev box: no control plane in the seed any more; the box's stored enrollment is cleared")
		}
	}
	if seed.Enrollment.Complete() {
		want, _ := json.Marshal(seed.Enrollment)
		have, err := st.GetBoxMeta(store.BoxMetaEnrollment)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return msgs, err
		}
		if have != string(want) {
			if err := st.SetBoxMeta(store.BoxMetaEnrollment, string(want)); err != nil {
				return msgs, err
			}
			msgs = append(msgs, "hosted dev box: the enrollment credentials in the seed changed; the box's stored copy is updated")
		}
	}
	if v, err := st.GetBoxMeta(inference.MetaRegistered); err == nil && v != "false" {
		if err := st.SetBoxMeta(inference.MetaRegistered, "false"); err != nil {
			return msgs, err
		}
		msgs = append(msgs, "hosted dev box: cleared the stored registration; the brain registers again at its start")
	}
	return msgs, nil
}

// plainSeed brings a seed that still names a control plane back to the plain dev
// form (the box id and the sign-in key only), for a run whose connection file is
// gone. It says whether it rewrote the seed.
func plainSeed(path, box, verificationKey string) (bool, error) {
	seed, err := profile.ReadSeed(path)
	if err != nil {
		return false, err
	}
	if seed.UpdateTargetURL == "" && seed.Enrollment == (profile.EnrollmentCredentials{}) {
		return false, nil
	}
	b, _ := json.Marshal(struct {
		BoxID string `json:"box_id"`
		Key   string `json:"assertion_verification_key"`
	}{box, verificationKey})
	return writeSeed(path, append(b, '\n'))
}
