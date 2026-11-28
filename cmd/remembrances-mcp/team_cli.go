package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/viper"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/team"
)

// The `remembrances-mcp team` CLI (B5).
//
// It talks to the running server over the admin socket and, when no server
// answers, opens the datastore itself. Secrets (a new token or invite code)
// go to stdout or to a 0600 --token-file, and nowhere else; everything else
// the command says goes to stderr, so `TOKEN=$(remembrances-mcp team token
// issue)` captures exactly the secret.

const teamUsage = `usage:
  remembrances-mcp team init [--name NAME] [--token-file FILE] [--adopt-legacy [--adopt-legacy-all-users]]
  remembrances-mcp team token issue [--label LABEL] [--expires 30d|RFC3339] [--token-file FILE]
  remembrances-mcp team token list [--json]
  remembrances-mcp team token revoke ID
  remembrances-mcp team invite create [--max-uses N] [--expires 7d|RFC3339] [--token-file FILE]
  remembrances-mcp team invite list [--json]
  remembrances-mcp team invite revoke ID

connection flags (every command; defaults come from GOMEM_* and the config file):
  --config FILE  --db-path PATH  --admin-socket PATH  --surrealdb-url URL
  --surrealdb-user U  --surrealdb-pass P  --surrealdb-namespace NS  --surrealdb-database DB
  --embedding-dimension N  --offline (skip the socket and open the datastore)
`

// teamCLI carries the streams and the connection settings of one invocation.
type teamCLI struct {
	stdout, stderr io.Writer
	conn           *teamConn
}

// teamConn holds the connection flags shared by every subcommand.
type teamConn struct {
	configFile  *string
	dbPath      *string
	adminSocket *string
	url         *string
	user        *string
	pass        *string
	namespace   *string
	database    *string
	dimension   *int
	offline     *bool
	libsDir     string
	set         map[string]bool
}

func addConnFlags(fs *flag.FlagSet) *teamConn {
	return &teamConn{
		configFile:  fs.String("config", "", "YAML configuration file (default: the standard location, if present)"),
		dbPath:      fs.String("db-path", "", "embedded datastore path"),
		adminSocket: fs.String("admin-socket", "", "admin socket path (default: admin.sock next to the datastore)"),
		url:         fs.String("surrealdb-url", "", "remote SurrealDB URL"),
		user:        fs.String("surrealdb-user", "", "remote SurrealDB user"),
		pass:        fs.String("surrealdb-pass", "", "remote SurrealDB password"),
		namespace:   fs.String("surrealdb-namespace", "", "SurrealDB namespace"),
		database:    fs.String("surrealdb-database", "", "SurrealDB database"),
		dimension:   fs.Int("embedding-dimension", 0, "embedding width, for a datastore the CLI creates (default: the store's width, 768 for a new store)"),
		offline:     fs.Bool("offline", false, "do not try the admin socket; open the datastore directly"),
	}
}

// resolve fills the settings not given as flags from GOMEM_* and the config
// file, with the server's own defaults last, so the CLI finds the same
// datastore and socket the server uses.
func (c *teamConn) resolve(fs *flag.FlagSet) error {
	c.set = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { c.set[f.Name] = true })

	v := viper.New()
	v.SetDefault("db-path", "./remembrances.db")
	v.SetDefault("surrealdb-user", "root")
	v.SetDefault("surrealdb-pass", "root")
	v.SetDefault("surrealdb-namespace", "test")
	v.SetDefault("surrealdb-database", "test")
	v.SetEnvPrefix("GOMEM")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	v.AutomaticEnv()

	path := *c.configFile
	if path == "" {
		path = os.Getenv("GOMEM_CONFIG")
	}
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil {
			std := filepath.Join(home, ".config", "remembrances", "config.yaml")
			if runtime.GOOS == "darwin" {
				std = filepath.Join(home, "Library", "Application Support", "remembrances", "config.yaml")
			}
			if _, err := os.Stat(std); err == nil {
				path = std
			}
		}
	}
	if path != "" {
		v.SetConfigFile(path)
		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("reading %s: %w", path, err)
		}
	}

	for name, p := range map[string]*string{
		"db-path": c.dbPath, "admin-socket": c.adminSocket, "surrealdb-url": c.url,
		"surrealdb-user": c.user, "surrealdb-pass": c.pass,
		"surrealdb-namespace": c.namespace, "surrealdb-database": c.database,
	} {
		if !c.set[name] {
			*p = v.GetString(name)
		}
	}
	c.libsDir = v.GetString("embedded-libs-dir")
	return nil
}

// client returns the admin client to use and a function that releases it.
// The socket is tried first; only when no server answers is the datastore
// opened, because an embedded datastore admits one process at a time.
func (c *teamConn) client(ctx context.Context, stderr io.Writer) (team.AdminClient, func(), error) {
	if !*c.offline {
		if !team.AdminSupported {
			fmt.Fprintln(stderr, "The admin socket is not available on Windows: working offline on the datastore. Stop the server first.")
		} else {
			path, err := team.AdminSocketPath(*c.adminSocket, *c.dbPath)
			if err != nil {
				return nil, nil, err
			}
			sc := team.SocketClient{Path: path}
			if _, err := sc.Do(ctx, team.AdminRequest{Op: team.OpTeamShow}); err == nil {
				return sc, func() {}, nil
			} else if !errors.Is(err, team.ErrNoServer) {
				return nil, nil, fmt.Errorf("admin socket %s: %w", path, err)
			}
			fmt.Fprintf(stderr, "No server answers on %s: opening the datastore directly.\n", path)
		}
	}

	cfg := &storage.ConnectionConfig{
		URL:             *c.url,
		Username:        *c.user,
		Password:        *c.pass,
		Namespace:       *c.namespace,
		Database:        *c.database,
		UseEmbeddedLibs: true,
		EmbeddedLibsDir: c.libsDir,
		Timeout:         30 * time.Second,
	}
	if cfg.URL == "" {
		cfg.DBPath = *c.dbPath
	}
	st := storage.NewSurrealDBStorage(cfg)
	if err := st.Connect(ctx); err != nil {
		return nil, nil, fmt.Errorf("opening the datastore: %w (if the server is running, run the CLI as its user so the admin socket answers)", err)
	}
	if _, err := adoptStoreDimension(ctx, st, *c.dimension); err != nil {
		_ = st.Close()
		return nil, nil, fmt.Errorf("reading the store's embedding width: %w", err)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		_ = st.Close()
		return nil, nil, fmt.Errorf("preparing the schema: %w", err)
	}
	return team.LocalClient{Service: team.NewService(st)}, func() { _ = st.Close() }, nil
}

// runTeam dispatches `remembrances-mcp team ...`.
func runTeam(ctx context.Context, args []string) int {
	// The storage layer logs every migration step at info; the CLI's own
	// output is what the operator reads, so only warnings get through.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	cli := &teamCLI{stdout: os.Stdout, stderr: os.Stderr}
	return cli.run(ctx, args)
}

func (cli *teamCLI) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(cli.stderr, teamUsage)
		return 2
	}
	switch args[0] {
	case "init":
		return cli.init(ctx, args[1:])
	case "token":
		if len(args) < 2 {
			break
		}
		switch args[1] {
		case "issue":
			return cli.tokenIssue(ctx, args[2:])
		case "list":
			return cli.list(ctx, "token list", team.OpTokenList, args[2:])
		case "revoke":
			return cli.revoke(ctx, "token revoke", team.OpTokenRevoke, args[2:])
		}
	case "invite":
		if len(args) < 2 {
			break
		}
		switch args[1] {
		case "create":
			return cli.inviteCreate(ctx, args[2:])
		case "list":
			return cli.list(ctx, "invite list", team.OpInviteList, args[2:])
		case "revoke":
			return cli.revoke(ctx, "invite revoke", team.OpInviteRevoke, args[2:])
		}
	case "help", "-h", "--help":
		fmt.Fprint(cli.stdout, teamUsage)
		return 0
	}
	fmt.Fprint(cli.stderr, teamUsage)
	return 2
}

// flagSet builds a subcommand flag set with the connection flags.
func (cli *teamCLI) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("team "+name, flag.ContinueOnError)
	fs.SetOutput(cli.stderr)
	cli.conn = addConnFlags(fs)
	return fs
}

// open resolves the connection settings and returns the admin client.
func (cli *teamCLI) open(ctx context.Context, fs *flag.FlagSet) (team.AdminClient, func(), int) {
	if err := cli.conn.resolve(fs); err != nil {
		fmt.Fprintf(cli.stderr, "error: %v\n", err)
		return nil, nil, 1
	}
	client, release, err := cli.conn.client(ctx, cli.stderr)
	if err != nil {
		fmt.Fprintf(cli.stderr, "error: %v\n", err)
		return nil, nil, 1
	}
	return client, release, 0
}

// do sends one request and reports a failure on stderr.
func (cli *teamCLI) do(ctx context.Context, client team.AdminClient, req team.AdminRequest) (*team.AdminResponse, int) {
	resp, err := client.Do(ctx, req)
	if err == nil {
		err = resp.Err()
	}
	if err != nil {
		fmt.Fprintf(cli.stderr, "error: %v\n", err)
		return nil, 1
	}
	return resp, 0
}

// call opens the connection and sends one request.
func (cli *teamCLI) call(ctx context.Context, fs *flag.FlagSet, req team.AdminRequest) (*team.AdminResponse, func(), int) {
	client, release, code := cli.open(ctx, fs)
	if code != 0 {
		return nil, nil, code
	}
	resp, code := cli.do(ctx, client, req)
	if code != 0 {
		release()
		return nil, nil, code
	}
	return resp, release, 0
}

// emitSecret prints a secret to stdout, or writes it to the token file.
func (cli *teamCLI) emitSecret(tokenFile, secret, what string) int {
	if tokenFile == "" {
		fmt.Fprintln(cli.stdout, secret)
		fmt.Fprintf(cli.stderr, "This %s is shown once and cannot be recovered.\n", what)
		return 0
	}
	if err := team.WriteSecretFile(tokenFile, secret); err != nil {
		fmt.Fprintf(cli.stderr, "error: the %s was created but could not be written: %v; revoke it and retry\n", what, err)
		return 1
	}
	fmt.Fprintf(cli.stderr, "The %s was written to %s (mode 0600).\n", what, tokenFile)
	return 0
}

func tokenFileFlag(fs *flag.FlagSet) *string {
	return fs.String("token-file", os.Getenv(team.TokenFileEnv),
		"write the secret to this new 0600 file instead of stdout (env "+team.TokenFileEnv+")")
}

func (cli *teamCLI) init(ctx context.Context, args []string) int {
	fs := cli.flagSet("init")
	name := fs.String("name", "team", "team name")
	tokenFile := tokenFileFlag(fs)
	adopt := fs.Bool("adopt-legacy", false, "copy (never move) the local user's legacy memory (its personal and the unassigned scope) into the team scope")
	adoptAll := fs.Bool("adopt-legacy-all-users", false, "with --adopt-legacy, also copy the personal memory of every other legacy user_id label, which every team member can then read")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	client, release, code := cli.open(ctx, fs)
	if code != 0 {
		return code
	}
	defer release()
	resp, code := cli.do(ctx, client, team.AdminRequest{Op: team.OpTeamInit, Name: *name})
	if code != 0 {
		return code
	}
	fmt.Fprintf(cli.stderr, "Team %q created (org %s, scope %s).\n", resp.Team.Name, resp.Team.Org, resp.Team.Scope)

	issued, code := cli.do(ctx, client, team.AdminRequest{Op: team.OpTokenIssue, Label: "admin"})
	if code != 0 {
		return code
	}
	if code := cli.emitSecret(*tokenFile, issued.Token.Token, "team token"); code != 0 {
		return code
	}

	if *adoptAll && !*adopt {
		fmt.Fprintln(cli.stderr, "error: --adopt-legacy-all-users needs --adopt-legacy")
		return 2
	}
	if *adopt {
		return cli.adoptLegacy(ctx, client, *adoptAll)
	}
	return 0
}

func (cli *teamCLI) adoptLegacy(ctx context.Context, client team.AdminClient, allUsers bool) int {
	plan, code := cli.do(ctx, client, team.AdminRequest{Op: team.OpAdoptPlan, AllUsers: allUsers})
	if code != 0 {
		return code
	}
	if allUsers {
		fmt.Fprintln(cli.stderr, "Copying the memory of every legacy user into the team scope, where every member can read it (the originals stay where they are):")
	} else {
		fmt.Fprintln(cli.stderr, "Copying the local user's legacy memory into the team scope (the originals stay where they are):")
	}
	printCounts(cli.stderr, plan.Counts)
	if !allUsers {
		all, code := cli.do(ctx, client, team.AdminRequest{Op: team.OpAdoptPlan, AllUsers: true})
		if code != 0 {
			return code
		}
		skipped := 0
		for t, n := range all.Counts {
			skipped += n - plan.Counts[t]
		}
		if skipped > 0 {
			fmt.Fprintf(cli.stderr, "Left out: %d rows in the personal scopes of other legacy user_id labels. Add --adopt-legacy-all-users to copy them too.\n", skipped)
		}
	}
	done, code := cli.do(ctx, client, team.AdminRequest{Op: team.OpAdoptRun, AllUsers: allUsers})
	if code != 0 {
		return code
	}
	fmt.Fprintln(cli.stderr, "Copied:")
	printCounts(cli.stderr, done.Counts)
	return 0
}

func printCounts(w io.Writer, counts map[string]int) {
	tables := make([]string, 0, len(counts))
	for t := range counts {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	for _, t := range tables {
		fmt.Fprintf(w, "  %-18s %d rows\n", t, counts[t])
	}
}

func (cli *teamCLI) tokenIssue(ctx context.Context, args []string) int {
	fs := cli.flagSet("token issue")
	label := fs.String("label", "", "who or what the token is for")
	expires := fs.String("expires", "", "expiry: a duration (72h, 30d) or an RFC 3339 time; default never")
	tokenFile := tokenFileFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exp, err := parseExpiry(*expires, time.Now())
	if err != nil {
		fmt.Fprintf(cli.stderr, "error: %v\n", err)
		return 2
	}
	resp, release, code := cli.call(ctx, fs, team.AdminRequest{Op: team.OpTokenIssue, Label: *label, ExpiresAt: exp})
	if code != 0 {
		return code
	}
	defer release()
	fmt.Fprintf(cli.stderr, "Token %s issued.\n", resp.Token.Info.ID)
	return cli.emitSecret(*tokenFile, resp.Token.Token, "team token")
}

func (cli *teamCLI) inviteCreate(ctx context.Context, args []string) int {
	fs := cli.flagSet("invite create")
	maxUses := fs.Int("max-uses", 1, "how many members can redeem the code")
	expires := fs.String("expires", "7d", "expiry: a duration (72h, 7d) or an RFC 3339 time; \"never\" for none")
	tokenFile := tokenFileFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exp, err := parseExpiry(*expires, time.Now())
	if err != nil {
		fmt.Fprintf(cli.stderr, "error: %v\n", err)
		return 2
	}
	resp, release, code := cli.call(ctx, fs, team.AdminRequest{Op: team.OpInviteCreate, MaxUses: *maxUses, ExpiresAt: exp})
	if code != 0 {
		return code
	}
	defer release()
	fmt.Fprintf(cli.stderr, "Invite %s created (%d uses).\n", resp.Invite.Info.ID, resp.Invite.Info.MaxUses)
	return cli.emitSecret(*tokenFile, resp.Invite.Code, "invite code")
}

func (cli *teamCLI) list(ctx context.Context, name, op string, args []string) int {
	fs := cli.flagSet(name)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	resp, release, code := cli.call(ctx, fs, team.AdminRequest{Op: op})
	if code != 0 {
		return code
	}
	defer release()

	if *asJSON {
		var v interface{} = resp.Tokens
		if op == team.OpInviteList {
			v = resp.Invites
		}
		enc := json.NewEncoder(cli.stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return 0
	}
	tw := tabwriter.NewWriter(cli.stdout, 0, 4, 2, ' ', 0)
	defer tw.Flush()
	if op == team.OpTokenList {
		fmt.Fprintln(tw, "ID\tLABEL\tCREATED\tLAST USED\tEXPIRES\tSTATUS")
		for _, t := range resp.Tokens {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Label, day(&t.CreatedAt), day(t.LastUsedAt), day(t.ExpiresAt), status(t.RevokedAt, t.ExpiresAt))
		}
		return 0
	}
	fmt.Fprintln(tw, "ID\tUSES\tCREATED BY\tCREATED\tEXPIRES\tSTATUS")
	for _, i := range resp.Invites {
		fmt.Fprintf(tw, "%s\t%d/%d\t%s\t%s\t%s\t%s\n", i.ID, i.Uses, i.MaxUses, i.CreatedBy, day(&i.CreatedAt), day(i.ExpiresAt), status(i.RevokedAt, i.ExpiresAt))
	}
	return 0
}

func (cli *teamCLI) revoke(ctx context.Context, name, op string, args []string) int {
	fs := cli.flagSet(name)
	// The id may come before the flags (`revoke ID --db-path X`), which the
	// flag package would otherwise stop at.
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if id == "" || fs.NArg() != 0 {
		fmt.Fprintf(cli.stderr, "usage: remembrances-mcp team %s ID\n", name)
		return 2
	}
	_, release, code := cli.call(ctx, fs, team.AdminRequest{Op: op, ID: id})
	if code != 0 {
		return code
	}
	defer release()
	fmt.Fprintf(cli.stderr, "%s revoked.\n", id)
	return 0
}

func day(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04")
}

func status(revoked, expires *time.Time) string {
	switch {
	case revoked != nil:
		return "revoked"
	case expires != nil && !time.Now().Before(*expires):
		return "expired"
	default:
		return "active"
	}
}

// parseExpiry reads --expires: empty or "never" for none, a Go duration, a
// number of days ("30d"), or an RFC 3339 time.
func parseExpiry(s string, now time.Time) (*time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "never") {
		return nil, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			t := now.Add(time.Duration(n) * 24 * time.Hour).UTC()
			return &t, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		t := now.Add(d).UTC()
		return &t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		if !t.After(now) {
			return nil, fmt.Errorf("--expires %q is in the past", s)
		}
		u := t.UTC()
		return &u, nil
	}
	return nil, fmt.Errorf("--expires %q: want a duration (72h, 30d), an RFC 3339 time, or never", s)
}
