package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The hotspot helper (hotspot/PhoneHotspot.java, built to a .dex) is part of
// this program. Before every hotspot change phone-mcp checks that the copy in
// /data/local/tmp is there and the same; if not, it puts it there by itself:
// Termux writes it to shared storage, and the Shizuku shell (which can't read
// Termux's own files) copies it into /data/local/tmp. Nothing to do by hand.

//go:embed hotspot/phone-hotspot.dex
var hotspotDex []byte

var hotspotMu sync.Mutex

func hotspotDexSum() string {
	s := sha256.Sum256(hotspotDex)
	return hex.EncodeToString(s[:])
}

// sharedStaging is a folder both Termux and the Shizuku shell can use.
func sharedStaging() string {
	for _, d := range []string{"/storage/emulated/0/Download", os.ExpandEnv("$HOME/storage/shared/Download")} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return filepath.Join(d, ".phone-mcp")
		}
	}
	return ""
}

// ensureHotspotHelper makes sure dest holds exactly the built-in helper.
func (s *Server) ensureHotspotHelper(ctx context.Context, dest string) error {
	hotspotMu.Lock()
	defer hotspotMu.Unlock()

	want := hotspotDexSum()
	if out, err := s.rish(ctx, "sha256sum "+dest+" 2>/dev/null"); err == nil && strings.HasPrefix(strings.TrimSpace(out), want) {
		return nil // already there and the same
	}

	dir := sharedStaging()
	if dir == "" {
		return errors.New("can't reach the phone's shared storage to set up the hotspot helper: run termux-setup-storage once in Termux and tap Allow")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("hotspot helper: %v (run termux-setup-storage once)", err)
	}
	tmp := filepath.Join(dir, "phone-hotspot.dex")
	if err := os.WriteFile(tmp, hotspotDex, 0o600); err != nil {
		return fmt.Errorf("hotspot helper: %v (run termux-setup-storage once)", err)
	}
	defer os.Remove(dir) // only removes the folder if it is empty
	defer os.Remove(tmp)

	// the shell user sees shared storage as /storage/emulated/0
	src := strings.Replace(tmp, os.ExpandEnv("$HOME/storage/shared"), "/storage/emulated/0", 1)
	cmd := "rm -f " + dest + "; cp " + src + " " + dest + " && chmod 400 " + dest + " && sha256sum " + dest
	out, err := s.rish(ctx, cmd)
	if err != nil {
		return fmt.Errorf("couldn't copy the hotspot helper with Shizuku: %v", err)
	}
	if !strings.Contains(out, want) {
		return errors.New("the hotspot helper copy doesn't match: " + strings.TrimSpace(out))
	}
	s.log.Info("hotspot helper installed", "path", dest)
	return nil
}
