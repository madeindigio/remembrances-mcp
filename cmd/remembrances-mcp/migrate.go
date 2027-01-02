package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migratev3"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migratev4"
)

// runSubcommand dispatches the migration and team subcommands before the main
// configuration is loaded, because they take their own flag sets and must work
// against a datastore the server itself refuses to open.
//
// It returns false when os.Args carries no subcommand, so the caller falls
// through to the normal server start-up.
func runSubcommand(ctx context.Context) (handled bool, exitCode int) {
	if len(os.Args) < 2 {
		return false, 0
	}
	switch os.Args[1] {
	case "migrate-v3":
		return true, runMigrateV3(ctx, os.Args[2:])
	case "migrate-v4":
		return true, runMigrateV4(ctx, os.Args[2:])
	case "check-store":
		return true, runCheckStore(os.Args[2:], os.Stdout)
	case "migrate":
		return true, runMigrate(ctx, os.Args[2:])
	case "repair-v13":
		return true, runRepairV13(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	case "reembed":
		return true, runReembedCommand(ctx, os.Args[2:])
	case "team":
		return true, runTeam(ctx, os.Args[2:])
	default:
		return false, 0
	}
}

// runMigrateV3 exports a SurrealDB 2.3 datastore and imports it into 3.2.
func runMigrateV3(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("migrate-v3", flag.ContinueOnError)
	source := fs.String("source", "", "the 2.3 datastore to export (path or endpoint)")
	target := fs.String("target", "", "the 3.2 datastore to import into (path or endpoint)")
	namespace := fs.String("namespace", "test", "SurrealDB namespace")
	database := fs.String("database", "test", "SurrealDB database")
	dump := fs.String("dump", "", "keep the intermediate .surql dump at this path")
	binary := fs.String("surreal-binary", "", "path to a SurrealDB "+migratev3.MinBinaryVersion+"+ binary (default: surreal on PATH)")
	token := fs.String("token", "", "authentication token for a remote endpoint")
	dryRun := fs.Bool("dry-run", false, "export and report the per-table counts without writing the target")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	result, err := migratev3.Migrate(ctx, migratev3.ExecRunner{}, migratev3.Options{
		Source:    *source,
		Target:    *target,
		Namespace: *namespace,
		Database:  *database,
		DumpPath:  *dump,
		Binary:    *binary,
		Token:     *token,
		DryRun:    *dryRun,
	}, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate-v3 failed: %v\n", err)
		return 1
	}
	if result.DryRun {
		fmt.Println("Nothing was written. Re-run without --dry-run to apply.")
	}
	return 0
}

// runMigrate runs the schema migrations against an already 3.x datastore.
//
// v13 is one-way: there is no v13 to v12 path and none will be written, so the
// command refuses to start unless --backup names a writable location or
// --no-backup is passed explicitly. A backup is the rollback.
func runMigrate(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	to := fs.Int("to", storage.TargetSchemaVersion, "target schema version")
	dbPath := fs.String("db-path", "", "embedded datastore path")
	url := fs.String("surrealdb-url", "", "remote SurrealDB URL")
	user := fs.String("surrealdb-user", "root", "remote SurrealDB user")
	pass := fs.String("surrealdb-pass", "root", "remote SurrealDB password")
	namespace := fs.String("surrealdb-namespace", "test", "SurrealDB namespace")
	database := fs.String("surrealdb-database", "test", "SurrealDB database")
	dimension := fs.Int("embedding-dimension", 0, "embedding vector width for the schema (default: the width the store was built at, 768 for a new store)")
	backup := fs.String("backup", "", "write a backup here before migrating")
	noBackup := fs.Bool("no-backup", false, "migrate without a backup (v13 is one-way)")
	dryRun := fs.Bool("dry-run", false, "report what v13 would do and write nothing")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *to != storage.TargetSchemaVersion {
		fmt.Fprintf(os.Stderr,
			"only --to %d is supported by this binary; downgrades are not offered (v13 is one-way)\n",
			storage.TargetSchemaVersion)
		return 2
	}
	if !*dryRun && *backup == "" && !*noBackup {
		fmt.Fprintln(os.Stderr,
			"migration v13 is one-way: pass --backup <path> to record a rollback point, or --no-backup to proceed without one")
		return 2
	}
	if *dbPath == "" && *url == "" {
		fmt.Fprintln(os.Stderr, "either --db-path or --surrealdb-url must be provided")
		return 2
	}

	st := storage.NewSurrealDBStorage(&storage.ConnectionConfig{
		URL:             *url,
		Username:        *user,
		Password:        *pass,
		DBPath:          *dbPath,
		Namespace:       *namespace,
		Database:        *database,
		UseEmbeddedLibs: true,
		Timeout:         30 * time.Second,
	})
	if err := st.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "failed to open the datastore: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()
	if _, err := adoptStoreDimension(ctx, st, *dimension); err != nil {
		fmt.Fprintf(os.Stderr, "migration refused: %v\n", err)
		return 1
	}

	if *dryRun {
		report, err := st.V13DryRun(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dry run failed: %v\n", err)
			return 1
		}
		fmt.Printf("legacy principals to create: %d\n", len(report.LegacyUsers))
		for uid, slug := range report.LegacyUsers {
			fmt.Printf("  %-32s -> app_user:legacy_%s\n", uid, slug)
		}
		if len(report.Quarantined) > 0 {
			fmt.Println("legacy user_id labels left untouched (quarantined):")
			for uid, reason := range report.Quarantined {
				fmt.Printf("  %-32s %s\n", uid, reason)
			}
		}
		fmt.Println("rows to backfill per table:")
		for table, n := range report.RowsPerTable {
			fmt.Printf("  %-24s %d\n", table, n)
		}
		fmt.Println("Nothing was written. Re-run without --dry-run to apply.")
		return 0
	}

	if *backup != "" {
		fmt.Printf("Backup requested at %s. Take it with `surreal export` before continuing;\n", *backup)
		fmt.Println("this command does not shell out to the SurrealDB binary for backups.")
	}

	if err := st.InitializeSchema(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "migration failed: %v\n", err)
		return 1
	}
	if version, err := st.SchemaVersion(ctx); err == nil {
		fmt.Printf("Schema is at version %d.\n", version)
	}
	if code := degradedExit(os.Stderr); code != 0 {
		return code
	}
	if *backup != "" {
		fmt.Printf("If you need to roll back, restore the backup at %s: there is no v13 to v12 path.\n", *backup)
	}
	return 0
}

// degradedExit reports a startup repair that failed during the migration.
// The server serves on in that case, but an operator running migrate asked
// whether the store is right, so the command says no and exits 1. Only the
// fixed codes are printed; the details are in the ERROR log above them.
func degradedExit(w io.Writer) int {
	// A newer schema is no failed repair, and the log has the warning.
	codes := strings.Join(slices.DeleteFunc(strings.Split(storage.DegradedReason(), ", "),
		func(c string) bool { return c == storage.DegradedNewerSchema }), ", ")
	if codes == "" {
		return 0
	}
	if codes == storage.DegradedV13RepairNeeded {
		// The migration itself is done; the hidden memories are a separate,
		// operator-run step.
		fmt.Fprintln(w, storage.StartupNotice())
		return 0
	}
	fmt.Fprintf(w, "degraded: %s\nA startup repair failed; the details are in the log above. The store is not fully repaired.\n", codes)
	return 1
}

// Environment variables that carry the remote passwords of migrate-v4. They
// are read from the environment so a password never appears in argv.
const (
	envMigrateSourcePass = "REMEMBRANCES_MIGRATE_SOURCE_PASS"
	envMigrateTargetPass = "REMEMBRANCES_MIGRATE_TARGET_PASS"
)

// runMigrateV4 moves a SurrealDB 3.x datastore to 4.x.
func runMigrateV4(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("migrate-v4", flag.ContinueOnError)
	source := fs.String("source", "", "the 3.x datastore: a directory (RocksDB or SurrealKV), or a ws:// / http:// endpoint")
	target := fs.String("target", "", "a new directory for the SurrealKV 4 datastore (must not exist), or a 4.x endpoint")
	s3 := fs.String("surreal3-binary", "surreal", "SurrealDB 3.x binary (>= "+migratev4.MinSurreal3+"), used to export")
	s4 := fs.String("surreal4-binary", "surreal", "SurrealDB 4.x binary (>= "+migratev4.MinSurreal4+"), used to import")
	sourceUser := fs.String("source-user", "", "root user of the source: a remote server (default root), or a local store that already defines root users")
	sourcePass := fs.String("source-pass", "", "where the source password is: env:<VAR> or file:<0600 file>; never the password itself (default $"+envMigrateSourcePass+")")
	targetUser := fs.String("target-user", "root", "remote target user")
	targetPass := fs.String("target-pass", "", "where the remote target password is: env:<VAR> or file:<0600 file> (default $"+envMigrateTargetPass+")")
	haveBackup := fs.Bool("i-have-a-backup", false, "confirm a server-side backup of a remote source")
	workDir := fs.String("work-dir", "", "directory for the dumps and the working copy (default: next to the target)")
	report := fs.String("report", "", "JSON report path (default: <target>.migrate-v4-report.json)")
	dryRun := fs.Bool("dry-run", false, "check the preconditions and print the plan; write nothing")
	inPlace := fs.Bool("in-place-experimental", false, "after a verified backup, let a 4.x binary upgrade the store in place (one way)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: remembrances-mcp migrate-v4 --source <3.x store or endpoint> --target <new store or endpoint> [flags]")
		fmt.Fprintln(fs.Output(), "")
		fmt.Fprintln(fs.Output(), "Free disk: with S the source size, D the dumps and T the target, the peak is")
		fmt.Fprintln(fs.Output(), "S + D + max(S, T) (backup + dumps + the larger of the working copy, which is")
		fmt.Fprintln(fs.Output(), "deleted before the import, and the target), plus 10%. Before the export D and T")
		fmt.Fprintln(fs.Output(), "are estimated as S, so 3.3 x S is required; after the export the target's")
		fmt.Fprintln(fs.Output(), "filesystem is checked again for 1.1 x max(S, D). On separate filesystems the")
		fmt.Fprintln(fs.Output(), "backup's needs 1.1 x S and the work/target one 1.1 x (D + max(S, T)).")
		fmt.Fprintln(fs.Output(), "")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	srcPass, err := migratev4.ResolveSecret(*sourcePass, envMigrateSourcePass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "--source-pass: %v\n", err)
		return 2
	}
	tgtPass, err := migratev4.ResolveSecret(*targetPass, envMigrateTargetPass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "--target-pass: %v\n", err)
		return 2
	}
	if *sourceUser == "" && migratev4.IsRemote(*source) {
		*sourceUser = "root"
	}

	rep, err := migratev4.Migrate(ctx, migratev4.Deps{Runner: migratev4.ExecRunner{}, SQL: migratev4.HTTPSQL{}}, migratev4.Options{
		Source:              *source,
		Target:              *target,
		Surreal3Binary:      *s3,
		Surreal4Binary:      *s4,
		SourceUser:          *sourceUser,
		SourcePass:          srcPass,
		TargetUser:          *targetUser,
		TargetPass:          tgtPass,
		IHaveABackup:        *haveBackup,
		WorkDir:             *workDir,
		ReportPath:          *report,
		DryRun:              *dryRun,
		InPlaceExperimental: *inPlace,
	}, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate-v4 failed: %v\n", err)
		if rep != nil && rep.BackupPath != "" {
			if _, statErr := os.Stat(rep.BackupPath); statErr == nil {
				fmt.Fprintf(os.Stderr, "The source was not modified. A verified backup is at %s.\n", rep.BackupPath)
			}
		}
		return 1
	}
	if rep.DryRun {
		fmt.Println("Nothing was written. Re-run without --dry-run to apply.")
	}
	return 0
}
