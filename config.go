package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var dexPathRe = regexp.MustCompile(`^/data/local/tmp/[A-Za-z0-9._-]+\.dex$`)

// Mode says how Claude may use one control.
type Mode string

const (
	ModeOff  Mode = "off"  // tool hidden and refused
	ModeFree Mode = "free" // runs right away
	ModeAsk  Mode = "ask"  // phone notification with Allow / Cancel first
)

// controlNames are the controls the connector knows, in display order.
var controlNames = []string{"brightness", "volume", "flashlight", "vibrate", "dnd", "wifi", "bluetooth",
	"timer", "alarm", "open_app", "settings_page",
	"screen_timeout", "auto_rotate", "battery_saver", "hotspot", "location", "nfc"}

// settingNames are the controls that change_setting handles.
var settingNames = []string{"screen_timeout", "auto_rotate", "battery_saver", "hotspot", "location", "nfc"}

// controlDefaults: harmless actions run at once, everything else asks.
var controlDefaults = map[string]Mode{"timer": ModeFree, "alarm": ModeFree, "open_app": ModeFree, "settings_page": ModeFree,
	"hotspot": ModeOff} // experimental

// Config holds everything read from ~/.config/phone-mcp/env.
type Config struct {
	Token    string
	Addr     string
	EnvFile  string
	StateDir string
	Rish     string
	LogLevel string

	ShowSpecs   bool
	ShowLive    bool
	ShowNetwork bool
	ShowApps    bool

	HideAddresses bool // IP, MAC, BSSID
	HideCarrier   bool // operator / SIM provider names and codes
	HideIDs       bool // IMEI, SIM serial, subscriber ID, software version

	Controls        map[string]Mode
	ApprovalSeconds int
	ClockPackage    string // the clock app (found by the installer); empty = any clock app
	TimerFallback   bool   // own timer when the clock app doesn't take it
	HotspotDex      string // PhoneHotspot helper, readable by the shell user
}

func defaultEnvFile() string {
	if p := os.Getenv("PHONE_MCP_ENV_FILE"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "phone-mcp", "env")
}

// parseEnvFile reads KEY="value" lines as written by the settings app and by
// hand. Comments, blank lines and an optional "export " are allowed.
func parseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		vals[k] = v
	}
	return vals, sc.Err()
}

// loadConfig reads the env file; a key missing there falls back to the
// process environment, then to the default.
func loadConfig(envFile string) (*Config, error) {
	vals, err := parseEnvFile(envFile)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	get := func(k, def string) string {
		if v, ok := vals[k]; ok {
			return v
		}
		if v, ok := os.LookupEnv(k); ok {
			return v
		}
		return def
	}
	var errs []string
	boolean := func(k string, def bool) bool {
		raw := strings.ToLower(get(k, strconv.FormatBool(def)))
		switch raw {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		}
		errs = append(errs, fmt.Sprintf("%s: %q is not true/false", k, raw))
		return def
	}

	home, _ := os.UserHomeDir()
	c := &Config{
		Token:    get("PHONE_MCP_TOKEN", ""),
		Addr:     get("PHONE_MCP_ADDR", "127.0.0.1:8084"),
		EnvFile:  envFile,
		StateDir: get("PHONE_MCP_STATE_DIR", filepath.Join(home, ".local", "state", "phone-mcp")),
		Rish:     get("PHONE_MCP_RISH", filepath.Join(home, "bin", "rish")),
		LogLevel: get("PHONE_MCP_LOG_LEVEL", "info"),

		ShowSpecs:   boolean("PHONE_MCP_SHOW_SPECS", true),
		ShowLive:    boolean("PHONE_MCP_SHOW_LIVE", true),
		ShowNetwork: boolean("PHONE_MCP_SHOW_NETWORK", true),
		ShowApps:    boolean("PHONE_MCP_SHOW_APPS", true),

		HideAddresses: boolean("PHONE_MCP_HIDE_ADDRESSES", true),
		HideCarrier:   boolean("PHONE_MCP_HIDE_CARRIER", true),
		HideIDs:       boolean("PHONE_MCP_HIDE_IDS", true),

		Controls: map[string]Mode{},
	}

	for _, n := range controlNames {
		k := "PHONE_MCP_CONTROL_" + strings.ToUpper(n)
		def := ModeAsk
		if d, ok := controlDefaults[n]; ok {
			def = d
		}
		m := Mode(strings.ToLower(get(k, string(def))))
		switch m {
		case ModeOff, ModeFree, ModeAsk:
		default:
			errs = append(errs, fmt.Sprintf("%s: %q must be off, free or ask", k, m))
			m = def
		}
		c.Controls[n] = m
	}

	secs, err := strconv.Atoi(get("PHONE_MCP_APPROVAL_SECONDS", "90"))
	if err != nil || secs < 10 || secs > 600 {
		errs = append(errs, "PHONE_MCP_APPROVAL_SECONDS must be 10-600")
		secs = 90
	}
	c.ApprovalSeconds = secs

	c.ClockPackage = get("PHONE_MCP_CLOCK_PACKAGE", "")
	if c.ClockPackage != "" && !packageRe.MatchString(c.ClockPackage) {
		errs = append(errs, "PHONE_MCP_CLOCK_PACKAGE is not a package name")
		c.ClockPackage = ""
	}
	c.TimerFallback = boolean("PHONE_MCP_TIMER_FALLBACK", true)

	c.HotspotDex = get("PHONE_MCP_HOTSPOT_DEX", "/data/local/tmp/phone-mcp-hotspot.dex")
	if !dexPathRe.MatchString(c.HotspotDex) {
		errs = append(errs, "PHONE_MCP_HOTSPOT_DEX must be a .dex file in /data/local/tmp")
		c.HotspotDex = "/data/local/tmp/phone-mcp-hotspot.dex"
	}

	if len(errs) > 0 {
		return c, fmt.Errorf("settings: %s", strings.Join(errs, "; "))
	}
	return c, nil
}

// checkServe makes sure the server is never started open or public.
func (c *Config) checkServe() error {
	if len(c.Token) < 32 {
		return fmt.Errorf("PHONE_MCP_TOKEN must be set and at least 32 characters")
	}
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return fmt.Errorf("PHONE_MCP_ADDR: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("PHONE_MCP_ADDR must be a 127.0.0.1 address, got %q", c.Addr)
	}
	return nil
}

// ConfigStore reloads the env file when it changes, so the settings app's
// lists and switches apply without a restart. Token and address stay as they
// were at start.
type ConfigStore struct {
	mu    sync.Mutex
	cur   *Config
	mod   time.Time
	size  int64
	onErr func(error)
}

func newConfigStore(c *Config, onErr func(error)) *ConfigStore {
	s := &ConfigStore{cur: c, onErr: onErr}
	if fi, err := os.Stat(c.EnvFile); err == nil {
		s.mod, s.size = fi.ModTime(), fi.Size()
	}
	return s
}

func (s *ConfigStore) Get() *Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	fi, err := os.Stat(s.cur.EnvFile)
	if err != nil || (fi.ModTime().Equal(s.mod) && fi.Size() == s.size) {
		return s.cur
	}
	next, err := loadConfig(s.cur.EnvFile)
	if err != nil {
		if s.onErr != nil {
			s.onErr(err)
		}
		if next == nil {
			return s.cur
		}
	}
	next.Token, next.Addr = s.cur.Token, s.cur.Addr
	s.cur, s.mod, s.size = next, fi.ModTime(), fi.Size()
	return s.cur
}
