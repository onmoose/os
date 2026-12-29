//go:build !unix

package lifecycle

import "errors"

// ownerOf has no owner to read off unix. The brain only runs on Linux; this
// keeps the package building elsewhere.
func ownerOf(string) (uid, gid int, err error) {
	return 0, 0, errors.New("file owners are not known on this platform")
}
