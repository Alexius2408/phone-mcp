package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Approval flow: the server writes approvals/<id>.pending with a random
// nonce and shows a notification. Its buttons run
//   phone-mcp approve <id> <nonce> allow|deny
// which writes approvals/<id>.result. The server waits for that file.
// Only someone who can read the notification (the phone's owner) learns the nonce.

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func approvalDir(stateDir string) string { return filepath.Join(stateDir, "approvals") }

func (s *Server) notifyApproval(ctx context.Context, title, text string) (bool, error) {
	cfg := s.cfg.Get()
	dir := approvalDir(cfg.StateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	id, nonce := randHex(6), randHex(16)
	pending := filepath.Join(dir, id+".pending")
	result := filepath.Join(dir, id+".result")
	if err := os.WriteFile(pending, []byte(nonce), 0o600); err != nil {
		return false, err
	}
	defer os.Remove(pending)
	defer os.Remove(result)

	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	nid := "phone-" + id
	env := s.cfg.Get().EnvFile
	// the notification button runs in a plain Termux shell: tell it which settings file to use
	action := func(v string) string {
		return fmt.Sprintf("PHONE_MCP_ENV_FILE=%s %s approve %s %s %s", env, exe, id, nonce, v)
	}
	_, err = s.run.Run(ctx, termuxTimeout, "termux-notification",
		"--id", nid,
		"--title", title,
		"--content", text,
		"--priority", "high",
		"--button1", "Allow", "--button1-action", action("allow"),
		"--button2", "Cancel", "--button2-action", action("deny"),
		"--on-delete", action("deny"),
	)
	if err != nil {
		return false, err
	}

	deadline := time.Now().Add(time.Duration(cfg.ApprovalSeconds) * time.Second)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			_, _ = s.run.Run(context.Background(), termuxTimeout, "termux-notification-remove", nid)
			return false, nil
		case <-tick.C:
		}
		if b, err := os.ReadFile(result); err == nil {
			return strings.TrimSpace(string(b)) == "allow", nil
		}
		if time.Now().After(deadline) {
			_, _ = s.run.Run(context.Background(), termuxTimeout, "termux-notification-remove", nid)
			return false, nil
		}
	}
}

var hexRe = regexp.MustCompile(`^[0-9a-f]+$`)

// recordApproval is the "approve" subcommand run by the notification buttons.
func recordApproval(stateDir, id, nonce, decision string) error {
	if len(id) != 12 || len(nonce) != 32 || !hexRe.MatchString(id) || !hexRe.MatchString(nonce) {
		return errors.New("bad approval id")
	}
	if decision != "allow" && decision != "deny" {
		return errors.New("decision must be allow or deny")
	}
	dir := approvalDir(stateDir)
	want, err := os.ReadFile(filepath.Join(dir, id+".pending"))
	if err != nil {
		return errors.New("this request is no longer waiting")
	}
	if subtle.ConstantTimeCompare(want, []byte(nonce)) != 1 {
		return errors.New("wrong approval code")
	}
	tmp := filepath.Join(dir, id+".tmp")
	if err := os.WriteFile(tmp, []byte(decision), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, id+".result"))
}
