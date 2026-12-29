package lifecycle

// What a user's own project says about itself (#688, APP_HOSTING.md # The
// contract): its moose.yml and its Dockerfile. The project is not trusted, so
// both are read through an os.Root, as plain files of at most 1 MB, and never
// through a link.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/onmoose/os/internal/manifest"
)

// source is what the copy of a project says.
type source struct {
	*manifest.Project
	dockerfile []byte
}

var errNotPlain = errors.New("must be a plain file inside the project, not a link")

// plainPath looks at a path inside root with no link followed.
func plainPath(root *os.Root, name string) (fs.FileInfo, error) {
	var fi fs.FileInfo
	at := ""
	for _, part := range strings.Split(name, "/") {
		at = path.Join(at, part)
		var err error
		if fi, err = root.Lstat(at); err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil, errNotPlain
		}
	}
	return fi, nil
}

func readPlainFile(root *os.Root, name string) ([]byte, error) {
	fi, err := plainPath(root, name)
	if err != nil {
		return nil, err
	}
	// Before the open: a pipe would block it.
	if !fi.Mode().IsRegular() {
		return nil, errNotPlain
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, manifest.MaxProjectFile+1))
	if err == nil && len(b) > manifest.MaxProjectFile {
		err = errors.New("is bigger than 1 MB")
	}
	return b, err
}

func projectFailure(msg string) error { return &deployFailure{kind: DeployFailedProject, msg: msg} }

// readSource reads the copy at dir. folder is its name for the messages.
func readSource(dir, folder string) (source, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return source{}, mooseFault(err)
	}
	defer root.Close()

	s := source{Project: manifest.DefaultProject()}
	data, err := readPlainFile(root, manifest.ProjectFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return source{}, projectFailure(manifest.ProjectFile + " " + plainFileError(err))
	default:
		if s.Project, err = manifest.ParseProject(data); err != nil {
			return source{}, projectFailure(err.Error())
		}
	}
	if s.Context != "." {
		if fi, err := plainPath(root, s.Context); err != nil || !fi.IsDir() {
			return source{}, projectFailure(fmt.Sprintf("%s: `context` names %q, which is not a folder in the project", manifest.ProjectFile, s.Context))
		}
	}
	s.dockerfile, err = readPlainFile(root, s.Dockerfile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return source{}, &deployFailure{kind: DeployFailedNoDockerfile, msg: "There is no " + s.Dockerfile + " in " + folder + ". A Dockerfile tells moose how to build and run the app"}
	case err != nil:
		return source{}, &deployFailure{kind: DeployFailedNoDockerfile, msg: s.Dockerfile + " " + plainFileError(err)}
	}
	return s, nil
}

// plainFileError words why a file could not be read, with no path of the box.
func plainFileError(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return "cannot be read"
	}
	return err.Error()
}

// composeEnv is the env of a project as the generated compose file has it: the
// moose variables are left for compose to fill in, and every other "$" is
// escaped.
func composeEnv(env map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(env))
	for name, value := range env {
		v, err := manifest.MapEnv(value,
			func(ref string) (string, bool) {
				// The .env file has the data folder's path on the host.
				if ref == "MOOSE_DATA_DIR" {
					return manifest.BuiltDataDir, true
				}
				return "${" + ref + "}", true
			},
			func(s string) string { return strings.ReplaceAll(s, "$", "$$") })
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", name, err)
		}
		out[name] = v
	}
	return out, nil
}
