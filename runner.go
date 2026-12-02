package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Runner runs one fixed program with fixed arguments. Nothing passes
// through a shell on the Termux side.
type Runner interface {
	Run(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	path, err := resolveProgram(name)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = androidEnv(append(os.Environ(), "RISH_APPLICATION_ID=com.termux"))
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if filepath.Base(path) == "rish" {
		// rish hands the remote command's output to stdout or stderr at
		// random (seen on One UI 8), so both are read together, in order.
		cmd.Stderr = &out
	}
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return out.Bytes(), fmt.Errorf("%s timed out after %s", filepath.Base(name), timeout)
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return out.Bytes(), fmt.Errorf("%s failed: %v %s", filepath.Base(name), err, msg)
	}
	return out.Bytes(), nil
}

// resolveProgram allows absolute paths (rish, /system/bin tools) and bare
// names found in Termux's bin folder only.
func resolveProgram(name string) (string, error) {
	if filepath.IsAbs(name) {
		if _, err := os.Stat(name); err != nil {
			return "", fmt.Errorf("%s not found", name)
		}
		return name, nil
	}
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		prefix = "/data/data/com.termux/files/usr"
	}
	p := filepath.Join(prefix, "bin", name)
	if _, err := os.Stat(p); err != nil {
		if lp, lerr := exec.LookPath(name); lerr == nil {
			return lp, nil
		}
		return "", fmt.Errorf("%s not installed (pkg install termux-api)", name)
	}
	return p, nil
}

var errNoShizuku = errors.New("Shizuku is not running or rish is not set up: open Shizuku and start it via Wireless debugging (needed after every reboot)")

// rish runs one of the connector's own fixed command strings through Shizuku.
// Callers never pass text that came from Claude; only values picked from
// fixed tables or validated numbers end up in cmd.
func (s *Server) rish(ctx context.Context, cmd string) (string, error) {
	return s.rishWait(ctx, cmd, 15*time.Second)
}

// rishWait is rish with its own time limit. The output comes back also when
// the command failed, so callers can read Android's reason.
func (s *Server) rishWait(ctx context.Context, cmd string, timeout time.Duration) (string, error) {
	cfg := s.cfg.Get()
	if _, err := os.Stat(cfg.Rish); err != nil {
		return "", errNoShizuku
	}
	out, err := s.run.Run(ctx, timeout, cfg.Rish, "-c", cmd)
	if err != nil {
		low := strings.ToLower(err.Error() + string(out))
		if strings.Contains(low, "binder") || strings.Contains(low, "not running") || strings.Contains(low, "shizuku") || strings.Contains(low, "permission") {
			return string(out), errNoShizuku
		}
		return string(out), err
	}
	return string(out), nil
}

// shellValues reads several values in one rish call. Each answer comes back
// on its own "name=value" line, so the order of the lines doesn't matter.
// cmds holds {name, fixed read-only command} pairs.
func (s *Server) shellValues(ctx context.Context, cmds [][2]string) (map[string]string, error) {
	var b strings.Builder
	want := map[string]bool{}
	for _, c := range cmds {
		want[c[0]] = true
		fmt.Fprintf(&b, "echo \"%s=$(%s)\"; ", c[0], c[1])
	}
	out, err := s.rish(ctx, b.String())
	if err != nil {
		return nil, err
	}
	vals := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if ok && want[k] {
			vals[k] = strings.TrimSpace(v)
		}
	}
	return vals, nil
}

// lastLine is the last non-empty line of a command's output.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func (s *Server) shizukuStatus(ctx context.Context) map[string]any {
	out, err := s.rish(ctx, "id -u")
	if err != nil {
		return map[string]any{"running": false, "note": err.Error()}
	}
	uid := strings.TrimSpace(out)
	return map[string]any{"running": true, "uid": uid, "note": "Shizuku works (shell uid 2000 is normal)"}
}
