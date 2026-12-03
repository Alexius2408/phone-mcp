// phone-mcp: a small MCP server that lets Claude read the phone's specs and
// status and use a few controls, each set to off / free / ask first.
// Runs in Termux on 127.0.0.1 behind the login gate and Tailscale Funnel.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func statfs(path string) (uint64, uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)
	return st.Blocks * bs, st.Bavail * bs, nil
}

func newServer(cfg *Config, logger *slog.Logger) *Server {
	s := &Server{run: execRunner{}, statfs: statfs, log: logger}
	s.cfg = newConfigStore(cfg, func(err error) { logger.Warn("settings reload", "err", err) })
	s.approver = s.notifyApproval
	s.timers = newTimerManager(cfg.StateDir, s.ringTimer)
	return s
}

func usage() {
	fmt.Fprint(os.Stderr, `phone-mcp `+version+`
usage:
  phone-mcp serve                      run the MCP server (runit service)
  phone-mcp new-token                  print a random token for PHONE_MCP_TOKEN
  phone-mcp check shizuku|data|log|timers|hotspot    checks for the settings app
  phone-mcp approve ID CODE allow|deny used by the approval notification
  phone-mcp version
`)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	switch args[0] {
	case "version":
		fmt.Println(version)
	case "new-token":
		fmt.Println(randHex(32))
	case "serve":
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, "phone-mcp:", err)
			os.Exit(1)
		}
	case "approve":
		cfg, _ := loadConfig(defaultEnvFile())
		if len(args) != 4 || cfg == nil {
			usage()
			os.Exit(2)
		}
		err := recordApproval(cfg.StateDir, args[1], args[2], args[3])
		// close the notification either way
		_, _ = execRunner{}.Run(context.Background(), 5*time.Second, "termux-notification-remove", "phone-"+args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "phone-mcp:", err)
			os.Exit(1)
		}
	case "check":
		if len(args) != 2 {
			usage()
			os.Exit(2)
		}
		os.Exit(check(args[1]))
	default:
		usage()
		os.Exit(2)
	}
}

func serve() error {
	cfg, err := loadConfig(defaultEnvFile())
	if err != nil {
		return err
	}
	if err := cfg.checkServe(); err != nil {
		return err
	}
	level := slog.LevelInfo
	if strings.EqualFold(cfg.LogLevel, "debug") {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	s := newServer(cfg, logger)
	s.timers.restore()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      time.Duration(cfg.ApprovalSeconds+60) * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		logger.Info("shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	modes := []string{}
	for _, n := range controlNames {
		modes = append(modes, n+"="+string(cfg.Controls[n]))
	}
	logger.Info("serving MCP", "addr", cfg.Addr, "version", version, "controls", strings.Join(modes, " "))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// check prints a short human-readable result for the settings-app buttons.
func check(what string) int {
	cfg, err := loadConfig(defaultEnvFile())
	if err != nil {
		fmt.Println("settings problem:", err)
		if cfg == nil {
			return 1
		}
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	s := newServer(cfg, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	switch what {
	case "shizuku":
		st := s.shizukuStatus(ctx)
		if st["running"] == true {
			fmt.Println("Shizuku: OK —", st["note"])
			return 0
		}
		fmt.Println("Shizuku: NOT available —", st["note"])
		return 1
	case "data":
		fails := 0
		line := func(name string, v any) {
			str, isStr := v.(string)
			if isStr && strings.HasPrefix(str, "unavailable") {
				fails++
				fmt.Printf("✗ %s: %s\n", name, str)
				return
			}
			fmt.Printf("✓ %s\n", name)
		}
		sp := s.specs(ctx)
		dev, _ := sp["device"].(map[string]any)
		fmt.Printf("Phone: %v %v, Android %v\n", dev["manufacturer"], dev["model"], sp["software"].(map[string]any)["android"])
		line("cameras", sp["cameras"])
		line("sensors", sp["sensors"])
		line("display/GPU (Shizuku)", sp["display_and_gpu"])
		lv := s.live(ctx)
		line("battery", lv["battery"])
		line("thermal (Shizuku)", lv["thermal"])
		if st, ok := lv["storage"].(map[string]any)["internal"].(map[string]any); ok {
			fmt.Printf("✓ storage: %v GB free of %v GB\n", st["free_gb"], st["total_gb"])
		} else {
			fails++
			fmt.Println("✗ storage")
		}
		nw := s.network(ctx)
		line("Wi-Fi", nw["wifi"])
		line("mobile", nw["mobile"])
		if _, err := s.apps(ctx, "size", 1, false); err != nil {
			fails++
			fmt.Println("✗ apps (Shizuku):", err)
		} else {
			fmt.Println("✓ apps (Shizuku)")
		}
		if fails > 0 {
			return 1
		}
		return 0
	case "hotspot":
		if err := s.ensureHotspotHelper(ctx, cfg.HotspotDex); err != nil {
			fmt.Println(err)
			return 1
		}
		out, err := s.rishWait(ctx, "CLASSPATH="+cfg.HotspotDex+" app_process /system/bin PhoneHotspot info 2>&1", hotspotWait)
		fmt.Println("helper ok: " + cfg.HotspotDex)
		fmt.Println(strings.TrimSpace(out))
		if err != nil {
			fmt.Println(err)
			return 1
		}
		return 0
	case "timers":
		m := newTimerManager(cfg.StateDir, func(*ownTimer) {})
		b, err := os.ReadFile(m.file)
		var list []*ownTimer
		if err == nil {
			_ = json.Unmarshal(b, &list)
		}
		n := 0
		for _, t := range list {
			if time.Until(t.Ends) > 0 {
				n++
				fmt.Printf("%s  rings at %s  (%s left)  %s\n", t.ID, t.Ends.Format("15:04:05"), time.Until(t.Ends).Round(time.Second), t.Label)
			}
		}
		if n == 0 {
			fmt.Println("No own timers running.")
		}
		return 0
	case "log":
		lines := readControlsLog(cfg.StateDir, 30)
		if len(lines) == 0 {
			fmt.Println("No controls used yet.")
		}
		for _, l := range lines {
			fmt.Println(l)
		}
		return 0
	}
	usage()
	return 2
}
