//go:build integration

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var editTools = []string{"code_replace_symbol", "code_insert_before_symbol", "code_insert_after_symbol", "code_delete_symbol"}

const (
	initialize  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	listTools   = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
)

// The four tools that edit source files can damage them. The real program,
// started in every way it can be, offers them only when told to.
func TestCodeEditToolsAreOffUnlessAskedFor(t *testing.T) {
	if os.Getenv("SURREALDB_URL") != "" {
		t.Skip("the program is started with a store of its own, which needs the embedded engine")
	}
	bin := filepath.Join(t.TempDir(), "server")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for name, c := range map[string]struct {
		file     string // configuration file, given with --config
		standard string // configuration file in its standard place
		env      string
		arg      string
		http     bool
		on       bool
	}{
		"no configuration":             {},
		"old file, nothing said":       {file: "log: \"\"\n"},
		"old file, standard place":     {standard: "chunk-size: 800\n"},
		"disable lists something else": {file: "disable:\n  - tools.events\n"},
		"modules enabled":              {file: "modules:\n  tools.code_manipulation:\n    enabled: true\n"},
		"modules with config":          {file: "modules:\n  tools.code_manipulation:\n    enabled: true\n    config:\n      a: b\n"},
		"other variable":               {env: "GOMEM_MODULES=tools.code_manipulation"},
		"false in the file":            {file: "unsafe-code-edit-tools: false\n"},
		"http":                         {http: true},
		"on, file":                     {file: "unsafe-code-edit-tools: true\n", on: true},
		"on, standard place":           {standard: "unsafe-code-edit-tools: true\n", on: true},
		"on, variable":                 {env: "GOMEM_UNSAFE_CODE_EDIT_TOOLS=true", on: true},
		"on, flag":                     {arg: "--unsafe-code-edit-tools", on: true},
		"on, http":                     {arg: "--unsafe-code-edit-tools", http: true, on: true},
		"on, but disabled":             {file: "unsafe-code-edit-tools: true\ndisable:\n  - tools.code_manipulation\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(path, content string) string {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			args := []string{"--db-path", filepath.Join(dir, "db"), "--ollama-url", "http://127.0.0.1:1", "--ollama-model", "none"}
			if c.file != "" {
				args = append(args, "--config", write(filepath.Join(dir, "c.yaml"), c.file))
			}
			if c.standard != "" {
				write(filepath.Join(dir, ".config", "remembrances", "config.yaml"), c.standard)
				write(filepath.Join(dir, "Library", "Application Support", "remembrances", "config.yaml"), c.standard)
			}
			if c.arg != "" {
				args = append(args, c.arg)
			}
			addr := ""
			if c.http {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				addr = l.Addr().String()
				l.Close()
				args = append(args, "--mcp-http", "--mcp-http-addr", addr)
			}
			cmd := exec.Command(bin, args...)
			cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + dir, "GOMEM_EMBEDDING_DIMENSION=768"}
			if c.env != "" {
				cmd.Env = append(cmd.Env, c.env)
			}
			var log bytes.Buffer
			cmd.Stderr = &log
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			var out io.Reader
			if c.http {
				cmd.Stdout = &log // over HTTP the server logs there
			} else if out, err = cmd.StdoutPipe(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			timer := time.AfterFunc(60*time.Second, func() { cmd.Process.Kill() })
			var hello, list string
			if c.http {
				hello, list, err = askHTTP("http://" + addr + "/mcp")
			} else {
				hello, list, err = askStdio(in, out)
			}
			timer.Stop()
			cmd.Process.Kill()
			cmd.Wait()
			if err != nil {
				t.Fatalf("%v\n%s", err, log.String())
			}

			offered := 0
			for _, tool := range editTools {
				if strings.Contains(list, `"name":"`+tool+`"`) {
					offered++
				}
				if strings.Contains(hello, tool) {
					t.Errorf("the server instructions recommend %s", tool)
				}
			}
			var answer struct {
				Result struct{ Tools []struct{ Name string } }
			}
			if err := json.Unmarshal([]byte(list), &answer); err != nil {
				t.Fatal(err)
			}
			want := 0
			if c.on {
				want = len(editTools)
			}
			total := 35 + want
			if strings.Contains(c.file, "tools.events") {
				total = len(answer.Result.Tools) // another module is off
			}
			if offered != want || len(answer.Result.Tools) != total {
				t.Errorf("%d of the 4 edit tools offered, want %d; %d tools in all, want %d", offered, want, len(answer.Result.Tools), total)
			}
			if warned := strings.Contains(log.String(), "can damage source files"); warned != c.on {
				t.Errorf("warned at startup: %v, want %v", warned, c.on)
			}
		})
	}
}

func askStdio(in io.Writer, out io.Reader) (hello, list string, err error) {
	lines := bufio.NewReader(out)
	ask := func(msg, id string) (string, error) {
		fmt.Fprintln(in, msg)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return "", fmt.Errorf("no answer to %s: %w", id, err)
			}
			if strings.Contains(line, `"id":`+id) {
				return line, nil
			}
		}
	}
	if hello, err = ask(initialize, "1"); err != nil {
		return
	}
	fmt.Fprintln(in, initialized)
	list, err = ask(listTools, "2")
	return
}

func askHTTP(url string) (hello, list string, err error) {
	session := ""
	ask := func(msg string) (string, error) {
		req, err := http.NewRequest("POST", url, strings.NewReader(msg))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		if s := res.Header.Get("Mcp-Session-Id"); s != "" {
			session = s
		}
		body, err := io.ReadAll(res.Body)
		text := string(body)
		if i := strings.Index(text, "data:"); i >= 0 {
			text = strings.TrimSpace(strings.SplitN(text[i+len("data:"):], "\n", 2)[0])
		}
		return text, err
	}
	for try := 0; try < 100; try++ {
		if hello, err = ask(initialize); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		return
	}
	if _, err = ask(initialized); err != nil {
		return
	}
	list, err = ask(listTools)
	return
}
