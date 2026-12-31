// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

// stdioSystemEnvWhitelist is the minimal host environment subset passed to a
// stdio child process. Every other host variable (including any secret) is
// excluded; declared credential refs are the only additional injection path.
var stdioSystemEnvWhitelist = []string{
	"HOME", "PATH", "SystemDrive", "SystemRoot", "TEMP", "TMP", "TMPDIR", "USERPROFILE", "WINDIR",
}

type stdioClient struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdoutFile io.ReadCloser
	stdout     *bufio.Reader
	stopWatch  func() bool
	mu         sync.Mutex
	nextID     int
	closed     bool
}

func buildStdioEnv(target ServerTarget, secrets SecretResolver) ([]string, error) {
	env := make(map[string]string)
	for _, name := range stdioSystemEnvWhitelist {
		if value, ok := os.LookupEnv(name); ok {
			env[name] = value
		}
	}
	declared := make([]string, 0, len(target.CredentialEnv))
	for envName := range target.CredentialEnv {
		declared = append(declared, envName)
	}
	sort.Strings(declared)
	for _, envName := range declared {
		ref := target.CredentialEnv[envName]
		if ref == "" {
			return nil, fmt.Errorf("%w: declared credential ref is empty", errCredentialMissing)
		}
		value, ok := resolveSecret(secrets, ref)
		if !ok || value == "" {
			return nil, fmt.Errorf("%w: declared credential ref not resolved", errCredentialMissing)
		}
		env[envName] = value
	}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name+"="+env[name])
	}
	return out, nil
}

func resolveSecret(secrets SecretResolver, ref string) (string, bool) {
	if secrets == nil {
		return "", false
	}
	return secrets.Resolve(ref)
}

func startStdio(ctx context.Context, target ServerTarget, secrets SecretResolver) (*stdioClient, error) {
	env, err := buildStdioEnv(target, secrets)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, target.Command, target.Args...)
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("%w: stdin pipe", errServerUnavailable)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("%w: stdout pipe", errServerUnavailable)
	}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: start child process", errServerUnavailable)
	}
	c := &stdioClient{cmd: cmd, stdin: stdin, stdoutFile: stdout, stdout: bufio.NewReaderSize(stdout, 64<<10)}
	c.stopWatch = context.AfterFunc(ctx, func() {
		_ = stdin.Close()
		_ = stdout.Close()
	})
	return c, nil
}

func (c *stdioClient) call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *rpcError, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, nil, errDisconnected
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c.nextID++
	id := fmt.Sprintf("stdio-%d", c.nextID)
	line, err := encodeRPCRequest(id, method, params)
	if err != nil {
		return nil, nil, err
	}
	line = append(line, '\n')
	if _, err := c.stdin.Write(line); err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errDisconnected
	}
	for {
		raw, err := readLineLimited(c.stdout, contracts.MCPMaxMessageBytes)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, nil, errDisconnected
			}
			return nil, nil, err
		}
		trimmed := trimSpaceBytes(raw)
		if len(trimmed) == 0 {
			continue
		}
		var env rpcResponse
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, nil, errProtocol
		}
		if len(env.ID) == 0 || string(env.ID) == "null" {
			// Notification: not a response to this request.
			continue
		}
		result, rpcErr, err := parseRPCResponse(trimmed, id)
		if err != nil {
			return nil, nil, err
		}
		return result, rpcErr, nil
	}
}

func (c *stdioClient) close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	if c.stopWatch != nil {
		c.stopWatch()
	}
	_ = c.stdin.Close()
	_ = c.stdoutFile.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	done := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

// readLineLimited reads one newline-delimited frame bounded to limit bytes.
// A frame larger than limit fails closed without buffering the remainder.
func readLineLimited(r *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(out)+len(frag) > limit {
			return nil, errMessageTooLarge
		}
		out = append(out, frag...)
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
}

func trimSpaceBytes(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}
