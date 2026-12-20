package vmname

import (
	"path/filepath"

	"github.com/Lee-xeo/Claude-Cage/shared/socketpath"
)

// HomeLimit fits the longest Lima socket in this profile's UNIX socket path.
// A Cage-managed storage link keeps the original logical home after migration.
func HomeLimit(home string, logical bool) Limit {
	real, rest := home, ""
	for !logical {
		if p, err := filepath.EvalSymlinks(real); err == nil {
			real = filepath.Join(p, rest)
			break
		}
		parent := filepath.Dir(real)
		if parent == real {
			real = home
			break
		}
		rest = filepath.Join(filepath.Base(real), rest)
		real = parent
	}
	// <home>/<name>/<socket>, shorter than UnixPathMax (its NUL).
	n := socketpath.UnixPathMax - 1 - len(real) - len("/") - len("/"+socketpath.LongestSock)
	return Limit(max(1, min(n, 76)))
}
