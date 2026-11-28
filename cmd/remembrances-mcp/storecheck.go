package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
)

// dockerHintEnv holds the migrate-v4 command a Docker image prints when it
// finds a 3.x datastore, with {source} and {target} for the paths. The images
// set it, so the message names their own entrypoint, binaries and paths.
const dockerHintEnv = "REMEMBRANCES_DOCKER_MIGRATE_HINT"

// dockerMigrateHint renders the image's migrate-v4 command for a store URL,
// or "" outside an image that sets the hint.
func dockerMigrateHint(storeURL string) string {
	tmpl := os.Getenv(dockerHintEnv)
	if tmpl == "" {
		return ""
	}
	src, ok := storedetect.PathOf(storeURL)
	if !ok {
		return ""
	}
	target := strings.TrimSuffix(src, filepath.Ext(src)) + "4" + filepath.Ext(src)
	cmd := strings.NewReplacer("{source}", src, "{target}", target).Replace(tmpl)
	return "This datastore was written by SurrealDB 3.x and this image runs SurrealDB 4. It was not opened.\n" +
		"Migrate it once (the source is kept, and a verified backup is made next to it):\n\n  " + cmd + "\n\n" +
		"then start the container again pointing at " + target + " (see docker/README.md)."
}

// runCheckStore is `remembrances-mcp check-store <path>`: it classifies a
// datastore without opening it, for container start scripts. Exit codes: 0 a
// store SurrealDB 4 can open (or none yet), 3 a 3.x store that needs
// migrate-v4, 4 something unrecognised, 2 usage.
func runCheckStore(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("check-store", flag.ContinueOnError)
	fs.SetOutput(out)
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(out, "usage: remembrances-mcp check-store <datastore path or URL>")
		return 2
	}
	path, ok := storedetect.PathOf(fs.Arg(0))
	if !ok {
		return 0
	}
	kind, err := storedetect.Detect(path)
	if err != nil {
		fmt.Fprintf(out, "cannot inspect %s: %v\n", path, err)
		return 4
	}
	switch {
	case kind.NeedsMigrateV4():
		fmt.Fprintf(out, "%s holds a %s store.\n", path, kind)
		if hint := dockerMigrateHint(fs.Arg(0)); hint != "" {
			fmt.Fprintln(out, hint)
		} else {
			fmt.Fprintln(out, "Run `remembrances-mcp migrate-v4 --source "+path+" --target <new path>` first.")
		}
		return 3
	case kind == storedetect.Unknown:
		fmt.Fprintf(out, "%s exists but is not a SurrealDB datastore this binary recognises; refusing to start on it.\n", path)
		return 4
	}
	fmt.Fprintf(out, "%s: %s, ok\n", path, kind)
	return 0
}
