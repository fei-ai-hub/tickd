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
}

// Execute implements Executor.
func (e *ShellExecutor) Execute(ctx context.Context, snapshot model.RunSnapshot, log io.Writer) Result {
	parsed, err := ParseConfig(model.TaskTypeShell, snapshot.Config)
	if err != nil {
		return Result{Err: err}
	}
	cfg := parsed.(ShellConfig)

	command, err := ExpandEnvRefs(cfg.Command, LookupEnv)
	if err != nil {
		return Result{Err: err}
	}
	env, err := ExpandEnvMap(cfg.Env, LookupEnv)
	if err != nil {
		return Result{Err: err}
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
	cmd := exec.Command(shell, "-lc", command)
	cmd.Dir = workdir
	cmd.Env = mergeEnv(os.Environ(), env)
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	fmt.Fprintf(log, "[tickd] shell start workdir=%s shell=%s\n", workdir, shell)
	if err := cmd.Start(); err != nil {
		return Result{Err: fmt.Errorf("start shell command: %w", err)}
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	select {
	case err := <-waitCh:
		return shellResult(cmd, err)
	case <-ctx.Done():
		terminateGroup(cmd, syscall.SIGTERM)
		select {
		case err := <-waitCh:
			return shellResult(cmd, err)
		case <-time.After(killGrace):
			terminateGroup(cmd, syscall.SIGKILL)
			err := <-waitCh
			return shellResult(cmd, err)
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
