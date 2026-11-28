package migratev4

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// ExecRunner is the production Runner: os/exec. Credentials reach the child
// through its environment only; they are never part of argv, so they do not
// show in ps or in any error this package prints.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Start implements Runner.
func (ExecRunner) Start(ctx context.Context, env []string, name string, args ...string) (Process, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	var logBuf bytes.Buffer
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProcess{cmd: cmd, done: make(chan error, 1), log: &logBuf}
	go func() { p.done <- cmd.Wait() }()
	return p, nil
}

type execProcess struct {
	cmd     *exec.Cmd
	done    chan error
	log     *bytes.Buffer
	stopped bool
}

// Stop interrupts the server and waits for it, killing it after 30 seconds.
func (p *execProcess) Stop() error {
	if p.stopped {
		return nil
	}
	p.stopped = true
	_ = p.cmd.Process.Signal(syscall.SIGINT)
	select {
	case <-p.done:
		return nil
	case <-time.After(30 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
		return fmt.Errorf("the server did not stop on SIGINT and was killed")
	}
}

// HTTPSQL is the production SQL: POST /sql with JSON results.
type HTTPSQL struct {
	Client *http.Client
}

func (h HTTPSQL) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// Query implements SQL.
func (h HTTPSQL) Query(ctx context.Context, ep Endpoint, ns, db, sql string) ([]interface{}, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(ep.URL, "/")+"/sql", strings.NewReader(sql))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if ep.User != "" {
		req.SetBasicAuth(ep.User, ep.Pass)
	}
	if ns != "" {
		req.Header.Set("surreal-ns", ns)
	}
	if db != "" {
		req.Header.Set("surreal-db", db)
	}
	resp, err := h.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var stmts []struct {
		Status string          `json:"status"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &stmts); err != nil {
		return nil, fmt.Errorf("unreadable /sql response: %w", err)
	}
	out := make([]interface{}, 0, len(stmts))
	for i, s := range stmts {
		var v interface{}
		_ = json.Unmarshal(s.Result, &v)
		if s.Status != "OK" {
			return nil, fmt.Errorf("statement %d: %v", i+1, v)
		}
		out = append(out, v)
	}
	return out, nil
}

// Ready implements SQL: it polls /health until the server answers.
func (h HTTPSQL) Ready(ctx context.Context, ep Endpoint) error {
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ep.URL, "/")+"/health", nil)
		resp, err := h.client().Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("%w (last error: %v)", ctx.Err(), err)
			}
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
