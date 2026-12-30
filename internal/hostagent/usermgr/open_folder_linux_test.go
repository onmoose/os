//go:build linux

package usermgr

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onmoose/os/internal/hostagent"
)

func TestOpenFolder(t *testing.T) {
	home := t.TempDir()
	site := filepath.Join(home, "Projects", "site")
	if err := os.MkdirAll(site, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "Dockerfile"), []byte("FROM scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(home, "Projects", "link")); err != nil {
		t.Fatal(err)
	}
	r, err := openFolder(home, "Projects/site")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	// The root is the folder that was walked, also when its name now leads
	// somewhere else.
	if err := os.Rename(site, site+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", site); err != nil {
		t.Fatal(err)
	}
	if b, err := r.ReadFile("Dockerfile"); err != nil || string(b) != "FROM scratch" {
		t.Errorf("read through the root = %q, %v", b, err)
	}
	for _, rel := range []string{"Projects/link", "Projects/missing", "Projects/site-old/Dockerfile"} {
		if _, err := openFolder(home, rel); !errors.Is(err, hostagent.ErrNotADirectory) {
			t.Errorf("open %q = %v, want ErrNotADirectory", rel, err)
		}
	}
}
