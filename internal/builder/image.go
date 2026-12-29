package builder

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// ErrImageTooBig means the built image is over the size limit.
var ErrImageTooBig = errors.New("the built image is too big")

const maxManifest = 1 << 20

var blobName = regexp.MustCompile(`^blobs/sha256/[0-9a-f]{64}$`)

// cleanImage reads the image tar a builder wrote and writes a new one that
// Docker can load. It returns the ID the image must have once it is loaded.
//
// The builder ran code the box did not write, so nothing in its tar is trusted
// (APP_HOSTING.md # The image tar is untrusted). The new tar holds the blobs
// and a manifest made here, with no names. So a name in the builder's tar, for
// example the Caddy image's, never reaches Docker, whichever file it is in:
// every other file is left behind.
//
// It streams: a blob goes from r to w and is never kept.
func cleanImage(r io.Reader, w io.Writer, limit int64) (id string, err error) {
	in, out := tar.NewReader(r), tar.NewWriter(w)
	seen := map[string]bool{}
	var raw []byte
	var total int64
	for {
		h, err := in.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read the image: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		switch {
		case blobName.MatchString(h.Name):
			if seen[h.Name] {
				return "", fmt.Errorf("the image has %s twice", h.Name)
			}
			seen[h.Name] = true
			if total += h.Size; total > limit {
				return "", ErrImageTooBig
			}
			if err := out.WriteHeader(&tar.Header{Name: h.Name, Mode: 0o644, Size: h.Size, Typeflag: tar.TypeReg}); err != nil {
				return "", err
			}
			if _, err := io.Copy(out, in); err != nil {
				return "", err
			}
		case h.Name == "manifest.json":
			if raw != nil || h.Size > maxManifest {
				return "", errors.New("the image has a bad manifest")
			}
			if raw, err = io.ReadAll(in); err != nil {
				return "", err
			}
		}
	}

	var man []struct {
		Config string
		Layers []string
	}
	if err := json.Unmarshal(raw, &man); err != nil || len(man) != 1 {
		return "", errors.New("the image has a bad manifest")
	}
	for _, f := range append([]string{man[0].Config}, man[0].Layers...) {
		if !seen[f] {
			return "", errors.New("the image's manifest names a file it does not have")
		}
	}
	clean, err := json.Marshal([]map[string]any{{"Config": man[0].Config, "RepoTags": nil, "Layers": man[0].Layers}})
	if err != nil {
		return "", err
	}
	if err := out.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(clean)), Typeflag: tar.TypeReg}); err != nil {
		return "", err
	}
	if _, err := out.Write(clean); err != nil {
		return "", err
	}
	// Docker's ID of an image is the digest of its config.
	return "sha256:" + strings.TrimPrefix(man[0].Config, "blobs/sha256/"), out.Close()
}
