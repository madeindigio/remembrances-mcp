package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The admin protocol (B5).
//
// The `remembrances-mcp team` CLI administers the team either through the
// running server, over a unix socket at <data-dir>/admin.sock, or, when no
// server answers, by opening the datastore itself. Both paths send the same
// AdminRequest to the same Dispatch, so the CLI behaves identically online and
// offline. The wire format is one JSON request and one JSON response per
// connection.
//
// A response may carry a secret (a fresh token or invite code). The socket is
// therefore owner-only and peer-checked, responses are never logged, and the
// CLI prints a secret only to its own stdout or to a 0600 file.

// Admin operations.
const (
	OpTeamInit     = "team.init"
	OpTeamShow     = "team.show"
	OpTokenIssue   = "token.issue"
	OpTokenList    = "token.list"
	OpTokenRevoke  = "token.revoke"
	OpInviteCreate = "invite.create"
	OpInviteList   = "invite.list"
	OpInviteRevoke = "invite.revoke"
	OpAdoptPlan    = "adopt.plan"
	OpAdoptRun     = "adopt.run"
)

// AdminRequest is one admin call.
type AdminRequest struct {
	Op        string     `json:"op"`
	Name      string     `json:"name,omitempty"`
	Label     string     `json:"label,omitempty"`
	ID        string     `json:"id,omitempty"`
	MaxUses   int        `json:"max_uses,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// AllUsers widens adopt.plan and adopt.run to every legacy user's
	// personal scope; see Service.AdoptLegacy.
	AllUsers bool `json:"all_users,omitempty"`
}

// AdminResponse is the answer to an AdminRequest. Error is empty on success.
type AdminResponse struct {
	Error   string         `json:"error,omitempty"`
	Team    *Team          `json:"team,omitempty"`
	Token   *IssuedToken   `json:"token,omitempty"`
	Invite  *IssuedInvite  `json:"invite,omitempty"`
	Tokens  []TokenInfo    `json:"tokens,omitempty"`
	Invites []InviteInfo   `json:"invites,omitempty"`
	Counts  map[string]int `json:"counts,omitempty"`
}

// Err returns the response error as an error value, or nil.
func (r *AdminResponse) Err() error {
	if r == nil || r.Error == "" {
		return nil
	}
	return errors.New(r.Error)
}

// AdminClient sends admin requests: to the running server over the socket,
// or to a Service opened in process.
type AdminClient interface {
	Do(ctx context.Context, req AdminRequest) (*AdminResponse, error)
}

// LocalClient dispatches to a Service in this process: the offline path of
// the CLI, and the server end of the socket.
type LocalClient struct {
	Service *Service
}

// Do dispatches req.
func (c LocalClient) Do(ctx context.Context, req AdminRequest) (*AdminResponse, error) {
	return Dispatch(ctx, c.Service, req), nil
}

// Dispatch executes one admin request. Every failure is reported in the
// response, so a socket client always gets an answer it can print.
func Dispatch(ctx context.Context, svc *Service, req AdminRequest) *AdminResponse {
	resp := &AdminResponse{}
	fail := func(err error) *AdminResponse {
		resp.Error = err.Error()
		return resp
	}
	if svc == nil {
		return fail(ErrNoTeam)
	}

	var err error
	switch req.Op {
	case OpTeamInit:
		resp.Team, err = svc.Init(ctx, req.Name)
	case OpTeamShow:
		resp.Team, err = svc.Team(ctx)
	case OpTokenIssue:
		resp.Token, err = svc.IssueToken(ctx, req.Label, req.ExpiresAt)
	case OpTokenList:
		resp.Tokens, err = svc.ListTokens(ctx)
	case OpTokenRevoke:
		err = svc.RevokeToken(ctx, req.ID)
	case OpInviteCreate:
		resp.Invite, err = svc.CreateInvite(ctx, InviteOptions{
			MaxUses: req.MaxUses, ExpiresAt: req.ExpiresAt, CreatedBy: AdminCreator,
		})
	case OpInviteList:
		resp.Invites, err = svc.ListInvites(ctx)
	case OpInviteRevoke:
		err = svc.RevokeInvite(ctx, req.ID)
	case OpAdoptPlan:
		resp.Counts, err = svc.AdoptLegacyPlan(ctx, req.AllUsers)
	case OpAdoptRun:
		resp.Counts, err = svc.AdoptLegacy(ctx, req.AllUsers)
	default:
		err = fmt.Errorf("unknown admin operation %q", req.Op)
	}
	if err != nil {
		return fail(err)
	}
	return resp
}

// AdminSocketName is the file name of the admin socket in the data dir.
const AdminSocketName = "admin.sock"

// AdminSocketPath returns where the admin socket lives: the override when one
// is configured, otherwise admin.sock next to the embedded datastore. A
// db-path may carry an engine scheme (surrealkv:///data/x.db, rocksdb://...)
// which is stripped; "memory" and an empty path fall back to the working
// directory.
func AdminSocketPath(override, dbPath string) (string, error) {
	if s := strings.TrimSpace(override); s != "" {
		return filepath.Abs(s)
	}
	p := strings.TrimSpace(dbPath)
	if i := strings.Index(p, "://"); i >= 0 {
		p = p[i+len("://"):]
	}
	dir := "."
	if p != "" && p != "memory" {
		dir = filepath.Dir(p)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(abs, AdminSocketName), nil
}

// TokenFileEnv names the environment variable that supplies a default
// --token-file to the CLI.
const TokenFileEnv = "REMEMBRANCES_TEAM_TOKEN_FILE"

// WriteSecretFile writes a secret to a new file readable by its owner only.
// It refuses to overwrite an existing file: a secret must never land in a
// file someone else created or can already read.
func WriteSecretFile(path, secret string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("refusing to overwrite %s: remove it first or pick another path", path)
		}
		return err
	}
	if _, err := f.WriteString(secret + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	return f.Close()
}
