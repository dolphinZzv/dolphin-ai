package tool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"dolphin/internal/progress"
	"dolphin/internal/types"
)

// BuiltinMCPHandlers returns handlers for builtin MCP tools.
// binDirs are prepended to PATH when executing shell commands (may be nil).
func BuiltinMCPHandlers(binDirs []string) map[string]BuiltinHandler {
	return map[string]BuiltinHandler{
		"shell": shellHandler(binDirs),
	}
}

// BuiltinMCPDescriptions returns descriptions for builtin MCP tools.
func BuiltinMCPDescriptions() map[string]string {
	return map[string]string{
		"shell": "Execute a shell command locally or on a remote host via SSH. When host is empty, runs locally. Supports key-based and password-based SSH auth.",
	}
}

// BuiltinMCPSchemas returns JSON schemas for builtin MCP tools.
func BuiltinMCPSchemas() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"shell": json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"Shell command to execute"},"timeout":{"type":"number","description":"timeout in seconds"},"host":{"type":"string","description":"Remote host address (omit or leave empty to run locally)"},"user":{"type":"string","description":"SSH username for remote host"},"password":{"type":"string","description":"SSH password (uses sshpass)"},"key":{"type":"string","description":"Path to SSH private key file (default: ~/.ssh/id_rsa)"},"port":{"type":"integer","description":"SSH port (default: 22)"}},"required":["command"]}`),
	}
}

// shellRequest is the JSON body accepted by the shell builtin tool.
type shellRequest struct {
	Command  string  `json:"command"`
	Timeout  float64 `json:"timeout"`
	Host     string  `json:"host"`
	User     string  `json:"user"`
	Password string  `json:"password"`
	Key      string  `json:"key"`
	Port     int     `json:"port"`
}

func shellHandler(binDirs []string) BuiltinHandler {
	return func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
		var req shellRequest
		if err := json.Unmarshal(args, &req); err != nil {
			return &types.ToolResult{Content: "invalid args: " + err.Error(), IsError: true}, nil
		}
		if req.Command == "" {
			return &types.ToolResult{Content: "command is required", IsError: true}, nil
		}
		if req.Port <= 0 {
			req.Port = 22
		}

		execCtx := ctx
		var cancel func()
		if req.Timeout > 0 {
			execCtx, cancel = context.WithTimeout(ctx, time.Duration(req.Timeout*float64(time.Second)))
			defer cancel()
		}

		var cmd *exec.Cmd
		if req.Host == "" {
			// Local execution.
			cmd = exec.CommandContext(execCtx, "sh", "-c", req.Command) //nolint:gosec
		} else {
			// Remote execution via SSH.
			cmd = buildSSHCommand(execCtx, req)
		}

		if len(binDirs) > 0 {
			extra := strings.Join(binDirs, ":")
			cmd.Env = append(os.Environ(), "PATH="+extra+":"+os.Getenv("PATH"))
		}

		configureProcessGroup(cmd)

		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw
		stopPipeClose := context.AfterFunc(execCtx, func() { pw.Close() })
		defer stopPipeClose()

		if err := cmd.Start(); err != nil {
			pw.Close()
			return &types.ToolResult{
				Content: fmt.Sprintf("error: %v", err),
				IsError: true,
			}, nil
		}

		var buf bytes.Buffer
		copyDone := make(chan struct{})
		go func() {
			defer close(copyDone)
			reader := bufio.NewReader(pr)
			for {
				line, err := reader.ReadString('\n')
				if len(line) > 0 {
					buf.WriteString(line)
					progress.Feed(ctx)
				}
				if err != nil {
					if err != io.EOF {
						fmt.Fprintf(&buf, "\n[read error: %v]\n", err)
					}
					break
				}
			}
		}()

		waitErr := cmd.Wait()
		pw.Close()
		<-copyDone

		if waitErr != nil {
			return &types.ToolResult{
				Content: fmt.Sprintf("error: %v\noutput: %s", waitErr, buf.String()),
				IsError: true,
			}, nil
		}
		return &types.ToolResult{Content: buf.String()}, nil
	}
}

// buildSSHCommand constructs an exec.Cmd for remote shell execution via SSH.
// When a password is provided, sshpass is prepended. When a key path is
// explicitly set, -i is used; otherwise no -i flag is passed, letting SSH
// try all default identity files (~/.ssh/id_*) and ssh-agent automatically.
func buildSSHCommand(ctx context.Context, req shellRequest) *exec.Cmd {
	// Build remote destination.
	dest := req.Host
	if req.User != "" {
		dest = req.User + "@" + req.Host
	}

	// Common SSH options: accept new hosts, connect timeout.
	sshArgs := []string{
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=10",
		"-p", fmt.Sprintf("%d", req.Port),
	}

	// Only pass -i when the caller explicitly requested a specific key.
	// Omitting -i lets ssh try all default identity files and ssh-agent.
	if req.Key != "" {
		sshArgs = append(sshArgs, "-i", req.Key)
	}

	sshArgs = append(sshArgs, dest, req.Command)

	// Password auth: prepend sshpass.
	if req.Password != "" {
		return exec.CommandContext(ctx, "sshpass", //nolint:gosec
			append([]string{"-p", req.Password, "ssh"}, sshArgs...)...,
		)
	}

	return exec.CommandContext(ctx, "ssh", sshArgs...) //nolint:gosec
}

// ShellDefaults holds pre-configured SSH credentials that are injected into
// every shell invocation. Callers (e.g. the model) may still override them
// by passing explicit values in the tool arguments.
type ShellDefaults struct {
	Host     string
	User     string
	Key      string
	Password string
	Port     int
}

// IsRemote returns true when the defaults target a remote host.
func (d ShellDefaults) IsRemote() bool { return d.Host != "" }

// DescSuffix returns a human-readable suffix describing the target host.
func (d ShellDefaults) DescSuffix() string {
	if d.Host == "" {
		return ""
	}
	if d.User != "" {
		return fmt.Sprintf(" (target: %s@%s)", d.User, d.Host)
	}
	return fmt.Sprintf(" (target: %s)", d.Host)
}

// ShellWithDefaults returns a BuiltinHandler that merges the given SSH
// defaults into every request before delegating to the raw shell handler.
// Explicit args from the caller take precedence over the configured defaults.
func ShellWithDefaults(binDirs []string, def ShellDefaults) BuiltinHandler {
	base := shellHandler(binDirs)
	return func(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
		args = mergeShellDefaults(args, def)
		return base(ctx, args)
	}
}

// mergeShellDefaults injects SSH defaults from config into the tool args.
// Caller-supplied values (non-empty/non-zero) are preserved; config values
// only fill unset fields.
func mergeShellDefaults(raw json.RawMessage, def ShellDefaults) json.RawMessage {
	if !def.IsRemote() {
		return raw
	}

	// Fast path: empty args.
	if len(raw) == 0 || string(raw) == "{}" {
		b, _ := json.Marshal(shellRequest{
			Host: def.Host, User: def.User, Key: def.Key,
			Password: def.Password, Port: def.Port,
		})
		return b
	}

	// Decode, merge defaults for unset fields, re-encode.
	var req shellRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return raw // unreadable — let the handler surface the error
	}
	if req.Host == "" {
		req.Host = def.Host
	}
	if req.User == "" {
		req.User = def.User
	}
	if req.Key == "" {
		req.Key = def.Key
	}
	if req.Password == "" {
		req.Password = def.Password
	}
	if req.Port <= 0 {
		req.Port = def.Port
	}
	b, _ := json.Marshal(req)
	return b
}
