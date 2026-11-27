package migratev4

import (
	"fmt"
	"os"
	"regexp"
)

// dumpRewrites are the textual changes a 3.x dump needs before 4.x imports
// it, each found by importing a real dump (see migratev4_integration_test.go).
// They are applied to a copy of the dump; the original stays as exported.
var dumpRewrites = []struct {
	why string
	re  *regexp.Regexp
	to  string
}{
	{
		// 3.x exports a FLEXIBLE union field (v8's kv_memories.value,
		// option<string | int | float | bool | object | array> FLEXIBLE) as
		// `TYPE any FLEXIBLE`, which 4.x refuses: "FLEXIBLE can only be used
		// with types containing object". `any` already admits nested objects.
		why: "TYPE any FLEXIBLE -> TYPE any",
		re:  regexp.MustCompile(`\bTYPE any FLEXIBLE\b`),
		to:  "TYPE any",
	},
}

// RewriteDump applies dumpRewrites to a dump and reports what changed.
func RewriteDump(dump string) (string, []string) {
	var changes []string
	for _, r := range dumpRewrites {
		n := len(r.re.FindAllStringIndex(dump, -1))
		if n == 0 {
			continue
		}
		dump = r.re.ReplaceAllString(dump, r.to)
		changes = append(changes, fmt.Sprintf("%s (%d)", r.why, n))
	}
	return dump, changes
}

// rewriteDumpFile writes the 4.x copy of a dump next to it, 0600, and returns
// its path and the changes.
func rewriteDumpFile(path string) (string, []string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	out, changes := RewriteDump(string(b))
	dst := path + ".4x.surql"
	if err := os.WriteFile(dst, []byte(out), 0o600); err != nil {
		return "", nil, err
	}
	return dst, changes, nil
}
