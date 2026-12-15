package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"tickd/internal/model"
)

const killGrace = 5 * time.Second

// ShellExecutor runs a shell command in a restricted working directory.
type ShellExecutor struct {
	WorkdirRoot string
	WaitDelay   time.Duration
}

// Execute implements Executor.
func (e *ShellExecutor) Execute(ctx context.Context, snapshot model.RunSnapshot, log io.Writer) Result {
	parsed, err := ParseConfig(model.TaskTypeShell, snapshot.Config)
	if err != nil {
		return Result{Err: err}
	}
	cfg := parsed.(ShellConfig)

	command, refs, err := expandShellCommand(cfg.Command, lookupShellEnv)
	if err != nil {
		return Result{Err: err}
	}
	env, err := ExpandEnvMap(cfg.Env, lookupShellEnv)
	if err != nil {
		return Result{Err: err}
	}
	for key, value := range refs {
		if _, ok := env[key]; !ok {
			if env == nil {
				env = make(map[string]string)
			}
			env[key] = value
		}
	}
	for key := range env {
		if strings.HasPrefix(key, "TICKD_") {
			return Result{Err: fmt.Errorf("environment variable name %q is reserved", key)}
		}
	}

	workdir := filepath.Clean(e.WorkdirRoot)
	if cfg.Workdir != "" {
		workdir = filepath.Clean(cfg.Workdir)
	}
	if err := ensureWithin(e.WorkdirRoot, workdir); err != nil {
		return Result{Err: err}
	}
	if err := os.MkdirAll(workdir, 0o750); err != nil {
		return Result{Err: fmt.Errorf("create workdir: %w", err)}
	}

	shell := cfg.Shell
	if shell == "" {
		shell = "/bin/sh"
	}
	waitDelay := e.WaitDelay
	if waitDelay <= 0 {
		waitDelay = killGrace
	}
	cmd := exec.Command(shell, "-lc", command)
	cmd.Dir = workdir
	cmd.Env = mergeEnv(filterProcessEnv(os.Environ()), env)
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.WaitDelay = waitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	fmt.Fprintf(log, "[tickd] shell start workdir=%s shell=%s\n", workdir, shell)
	if err := cmd.Start(); err != nil {
		return Result{Err: fmt.Errorf("start shell command: %w", err)}
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	select {
	case err := <-waitCh:
		if errors.Is(err, exec.ErrWaitDelay) {
			fmt.Fprintf(log, "[tickd] note: command exited but a background process still holds stdout/stderr\n")
		}
		return shellResult(cmd, err)
	case <-ctx.Done():
		terminateGroup(cmd, syscall.SIGTERM)
		select {
		case err := <-waitCh:
			// The shell exited, but children in its process group may
			// still be running after ignoring SIGTERM.
			terminateGroup(cmd, syscall.SIGKILL)
			return shellResult(cmd, err)
		case <-time.After(killGrace):
			terminateGroup(cmd, syscall.SIGKILL)
			select {
			case err := <-waitCh:
				return shellResult(cmd, err)
			case <-time.After(waitDelay):
				return Result{Err: fmt.Errorf("shell process group did not exit after SIGKILL"), Retryable: true}
			}
		}
	}
}

func shellResult(cmd *exec.Cmd, err error) Result {
	if cmd.ProcessState == nil {
		return Result{Err: err}
	}
	code := cmd.ProcessState.ExitCode()
	if code < 0 {
		if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}
	}
	exitCode := code
	if err == nil {
		return Result{ExitCode: &exitCode}
	}
	// A successful command may leave a background child holding the
	// stdout/stderr pipes open. Wait then returns ErrWaitDelay after the grace
	// period; the command itself exited 0, so this is not a failure. Treating
	// it as one would also trigger a retry that starts the background process
	// a second time.
	if code == 0 && errors.Is(err, exec.ErrWaitDelay) {
		return Result{ExitCode: &exitCode}
	}
	return Result{ExitCode: &exitCode, Retryable: true, Err: fmt.Errorf("shell command failed: %w", err)}
}

func terminateGroup(cmd *exec.Cmd, signal syscall.Signal) {
	if cmd.Process == nil {
		return
	}
	err := syscall.Kill(-cmd.Process.Pid, signal)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = cmd.Process.Signal(signal)
	}
}

// lookupShellEnv hides tickd's own secrets from task expansion. Tasks should
// use config.env for their own secrets.
func lookupShellEnv(name string) (string, bool) {
	if strings.HasPrefix(name, "TICKD_") {
		return "", false
	}
	return os.LookupEnv(name)
}

// filterProcessEnv prevents tickd configuration secrets from being inherited
// by arbitrary task commands.
func filterProcessEnv(base []string) []string {
	out := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(key, "TICKD_") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// expandShellCommand replaces ${ENV:NAME} with a shell variable reference and
// returns the resolved values. Substituting raw secrets into shell source
// would allow command injection if the value contains shell metacharacters.
func expandShellCommand(command string, lookup func(string) (string, bool)) (string, map[string]string, error) {
	refs := make(map[string]string)
	var firstErr error
	expanded := envRefPattern.ReplaceAllStringFunc(command, func(match string) string {
		if firstErr != nil {
			return match
		}
		name := envRefPattern.FindStringSubmatch(match)[1]
		value, ok := lookup(name)
		if !ok {
			firstErr = fmt.Errorf("environment variable %s is not set", name)
			return match
		}
		refs[name] = value
		return "${" + name + "}"
	})
	if firstErr != nil {
		return "", nil, firstErr
	}
	return expanded, refs, nil
}

func mergeEnv(base []string, overrides map[string]string) []string {
	values := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		if idx := strings.IndexByte(entry, '='); idx >= 0 {
			values[entry[:idx]] = entry[idx+1:]
		}
	}
	for key, value := range overrides {
		values[key] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	return env
}
