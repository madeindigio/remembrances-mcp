package migratev4

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
)

// ResolveSecret turns a --*-pass value into the password. The value names
// where the password is, never the password itself, so it cannot leak through
// argv, ps or shell history:
//
//	env:NAME   the environment variable NAME
//	file:PATH  the first line of PATH, which must not be readable by group or others
//	(empty)    the environment variable fallbackEnv, if set
//
// Anything else is refused.
func ResolveSecret(spec, fallbackEnv string) (string, error) {
	switch {
	case spec == "":
		return os.Getenv(fallbackEnv), nil
	case strings.HasPrefix(spec, "env:"):
		name := strings.TrimPrefix(spec, "env:")
		v, ok := os.LookupEnv(name)
		if !ok {
			return "", fmt.Errorf("the environment variable %s is not set", name)
		}
		return v, nil
	case strings.HasPrefix(spec, "file:"):
		path := strings.TrimPrefix(spec, "file:")
		st, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
			return "", fmt.Errorf("%s is readable by group or others (mode %o); chmod 600 it", path, st.Mode().Perm())
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(strings.SplitN(string(b), "\n", 2)[0], "\r"), nil
	}
	return "", errors.New("a password is never accepted on the command line: use env:<VAR> or file:<path to a 0600 file>")
}
