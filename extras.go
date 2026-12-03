package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Names for timers/alarms: no quotes, $, backslashes or shell signs, so they
// can safely sit inside single quotes in a rish command.
var labelRe = regexp.MustCompile(`^[\p{L}\p{N} .,!?:()+-]{1,40}$`)
var packageRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z0-9_]+)+$`)

func argLabel(args map[string]any) (string, error) {
	v, ok := args["label"]
	if !ok || v == nil || v == "" {
		return "", nil
	}
	s, ok := v.(string)
	if !ok || !labelRe.MatchString(s) {
		return "", errors.New("label: up to 40 letters, digits, spaces and . , ! ? : ( ) + -")
	}
	return s, nil
}

// amResult turns `am start` output into an error when Android refused.
func amResult(out string, err error) error {
	if err != nil {
		return err
	}
	if strings.Contains(out, "Error:") || strings.Contains(out, "unable to resolve") || strings.Contains(out, "Exception") {
		line := strings.TrimSpace(out)
		if i := strings.Index(line, "Error"); i >= 0 {
			line = line[i:]
		}
		if len(line) > 200 {
			line = line[:200]
		}
		return errors.New("Android refused: " + line)
	}
	return nil
}

func enabledSettings(cfg *Config) []string {
	var out []string
	for _, n := range settingNames {
		if cfg.Controls[n] != ModeOff {
			out = append(out, n)
		}
	}
	return out
}

// ---------- own timers ----------

type ownTimer struct {
	ID    string    `json:"id"`
	Label string    `json:"label"`
	Ends  time.Time `json:"ends"`
	t     *time.Timer
}

type timerManager struct {
	mu     sync.Mutex
	timers map[string]*ownTimer
	fire   func(*ownTimer)
	file   string
}

func newTimerManager(stateDir string, fire func(*ownTimer)) *timerManager {
	return &timerManager{timers: map[string]*ownTimer{}, fire: fire, file: filepath.Join(stateDir, "timers.json")}
}

func (m *timerManager) saveLocked() {
	list := []*ownTimer{}
	for _, t := range m.timers {
		list = append(list, t)
	}
	b, _ := json.Marshal(list)
	tmp := m.file + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, m.file)
	}
}

func (m *timerManager) scheduleLocked(t *ownTimer) {
	d := time.Until(t.Ends)
	if d < 0 {
		d = 0
	}
	t.t = time.AfterFunc(d, func() {
		m.mu.Lock()
		_, still := m.timers[t.ID]
		delete(m.timers, t.ID)
		m.saveLocked()
		m.mu.Unlock()
		if still {
			m.fire(t)
		}
	})
}

// restore re-arms timers after a restart; ones that ended while phone-mcp
// was down ring now if that was under 10 minutes ago.
func (m *timerManager) restore() {
	b, err := os.ReadFile(m.file)
	if err != nil {
		return
	}
	var list []*ownTimer
	if json.Unmarshal(b, &list) != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range list {
		if time.Since(t.Ends) > 10*time.Minute {
			continue
		}
		m.timers[t.ID] = t
		m.scheduleLocked(t)
	}
	m.saveLocked()
}

func (m *timerManager) add(label string, d time.Duration) *ownTimer {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := &ownTimer{ID: randHex(3), Label: label, Ends: time.Now().Add(d).Truncate(time.Second)}
	m.timers[t.ID] = t
	m.scheduleLocked(t)
	m.saveLocked()
	return t
}

func (m *timerManager) cancel(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.timers[id]
	if !ok {
		return false
	}
	t.t.Stop()
	delete(m.timers, id)
	m.saveLocked()
	return true
}

func (m *timerManager) list() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []map[string]any{}
	for _, t := range m.timers {
		out = append(out, map[string]any{"id": t.ID, "label": t.Label, "ends": t.Ends.Format("15:04:05"),
			"remaining": time.Until(t.Ends).Round(time.Second).String()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["ends"].(string) < out[j]["ends"].(string) })
	return out
}

// ringTimer shows the "time's up" notification with sound and vibration.
func (s *Server) ringTimer(t *ownTimer) {
	ctx := context.Background()
	title := "⏰ Timer done"
	content := t.Label
	if content == "" {
		content = "Your timer from Claude is up"
	}
	nid := "phone-timer-" + t.ID
	_, err := s.run.Run(ctx, termuxTimeout, "termux-notification", "--id", nid, "--title", title, "--content", content,
		"--priority", "max", "--sound", "--vibrate", "800,400,800,400,800",
		"--button1", "Stop", "--button1-action", "termux-notification-remove "+nid)
	if err != nil {
		s.log.Warn("timer notification", "err", err)
	}
	for i := 0; i < 3; i++ {
		_, _ = s.run.Run(ctx, termuxTimeout, "termux-vibrate", "-d", "1200", "-f")
		time.Sleep(1500 * time.Millisecond)
	}
	s.logControl("timer", "own timer rang: "+content, "done")
}

// ---------- timer via Clock ----------

var notifRecordRe = regexp.MustCompile(`NotificationRecord\(`)

// clockTimerMarks returns the notification records of the clock app that
// mention a timer, as a set, so a new one can be spotted.
func clockTimerMarks(dump, pkg string) map[string]bool {
	out := map[string]bool{}
	parts := notifRecordRe.Split(dump, -1)
	for _, p := range parts[1:] {
		head := p
		if i := strings.Index(p, "\n"); i >= 0 {
			head = p[:i]
		}
		if pkg != "" && !strings.Contains(head, "pkg="+pkg) {
			continue
		}
		low := strings.ToLower(p)
		if len(low) > 1500 {
			low = low[:1500]
		}
		if strings.Contains(low, "timer") {
			out[strings.TrimSpace(head)] = true
		}
	}
	return out
}

func (s *Server) clockNotifs(ctx context.Context, pkg string) (map[string]bool, error) {
	out, err := s.rish(ctx, "dumpsys notification")
	if err != nil {
		return nil, err
	}
	return clockTimerMarks(out, pkg), nil
}

func (s *Server) setTimer(ctx context.Context, args map[string]any) (any, error) {
	mins, err := argInt(args, "minutes", 0, 0, 1440)
	if err != nil {
		return nil, err
	}
	secs, err := argInt(args, "seconds", 0, 0, 86400)
	if err != nil {
		return nil, err
	}
	total := mins*60 + secs
	if total < 5 || total > 86400 {
		return nil, errors.New("give minutes and/or seconds, 5 s to 24 h")
	}
	label, err := argLabel(args)
	if err != nil {
		return nil, err
	}
	what := fmt.Sprintf("set a %s timer", (time.Duration(total) * time.Second).String())
	if label != "" {
		what += " \"" + label + "\""
	}
	return s.runControl(ctx, "timer", what, func(ctx context.Context) (string, error) {
		cfg := s.cfg.Get()
		before, nerr := s.clockNotifs(ctx, cfg.ClockPackage)
		cmd := fmt.Sprintf("am start -a android.intent.action.SET_TIMER --ei android.intent.extra.alarm.LENGTH %d --ez android.intent.extra.alarm.SKIP_UI true", total)
		if label != "" {
			cmd += " --es android.intent.extra.alarm.MESSAGE '" + label + "'"
		}
		if cfg.ClockPackage != "" {
			cmd += " -p " + cfg.ClockPackage
		}
		out, rerr := s.rish(ctx, cmd)
		clockErr := amResult(out, rerr)
		if clockErr == nil && nerr == nil {
			// give the clock app a moment to post its timer notification
			for i := 0; i < 8; i++ {
				time.Sleep(500 * time.Millisecond)
				after, err := s.clockNotifs(ctx, cfg.ClockPackage)
				if err != nil {
					break
				}
				for k := range after {
					if !before[k] {
						return "Clock app timer started (" + (time.Duration(total) * time.Second).String() + ")", nil
					}
				}
			}
			clockErr = errors.New("the Clock app did not show a running timer")
		}
		if !cfg.TimerFallback {
			if clockErr == nil {
				clockErr = errors.New("could not check the Clock app")
			}
			return "", fmt.Errorf("timer not confirmed: %v (fallback is off)", clockErr)
		}
		t := s.timers.add(label, time.Duration(total)*time.Second)
		return fmt.Sprintf("phone-mcp's own timer %s started, rings at %s with a notification (Clock app: %v). list_timers / cancel_timer manage it.",
			t.ID, t.Ends.Format("15:04:05"), clockErr), nil
	})
}

func (s *Server) listTimers(ctx context.Context, _ map[string]any) (any, error) {
	return map[string]any{"own_timers": s.timers.list(),
		"note": "Only phone-mcp's own timers. Timers in the Clock app are managed in the Clock app."}, nil
}

func (s *Server) cancelTimer(ctx context.Context, args map[string]any) (any, error) {
	id, _ := args["id"].(string)
	if !hexRe.MatchString(id) || len(id) != 6 {
		return nil, errors.New("id from list_timers is required")
	}
	return s.runControl(ctx, "timer", "cancel timer "+id, func(ctx context.Context) (string, error) {
		if !s.timers.cancel(id) {
			return "", errors.New("no running own timer with that id")
		}
		return "timer " + id + " cancelled", nil
	})
}

// ---------- alarm ----------

var weekdayNums = map[string]int{"sun": 1, "mon": 2, "tue": 3, "wed": 4, "thu": 5, "fri": 6, "sat": 7}

func (s *Server) nextAlarm(ctx context.Context) string {
	out, err := s.rish(ctx, "dumpsys alarm | grep -i -A3 'next alarm clock\\|nextAlarmClock' | head -8")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (s *Server) setAlarm(ctx context.Context, args map[string]any) (any, error) {
	hour, err := argInt(args, "hour", -1, 0, 23)
	if err != nil || hour < 0 {
		return nil, errors.New("hour (0-23) is required")
	}
	minute, err := argInt(args, "minute", 0, 0, 59)
	if err != nil {
		return nil, err
	}
	label, err := argLabel(args)
	if err != nil {
		return nil, err
	}
	var days []string
	if raw, ok := args["days"].([]any); ok {
		seen := map[int]bool{}
		for _, d := range raw {
			ds, _ := d.(string)
			n, ok := weekdayNums[ds]
			if !ok {
				return nil, errors.New("days must be mon, tue, wed, thu, fri, sat, sun")
			}
			if !seen[n] {
				seen[n] = true
				days = append(days, strconv.Itoa(n))
			}
		}
	}
	what := fmt.Sprintf("set an alarm for %02d:%02d", hour, minute)
	if len(days) > 0 {
		what += " (repeating)"
	}
	if label != "" {
		what += " \"" + label + "\""
	}
	return s.runControl(ctx, "alarm", what, func(ctx context.Context) (string, error) {
		cfg := s.cfg.Get()
		before := s.nextAlarm(ctx)
		cmd := fmt.Sprintf("am start -a android.intent.action.SET_ALARM --ei android.intent.extra.alarm.HOUR %d --ei android.intent.extra.alarm.MINUTES %d --ez android.intent.extra.alarm.SKIP_UI true", hour, minute)
		if len(days) > 0 {
			cmd += " --eial android.intent.extra.alarm.DAYS " + strings.Join(days, ",")
		}
		if label != "" {
			cmd += " --es android.intent.extra.alarm.MESSAGE '" + label + "'"
		}
		if cfg.ClockPackage != "" {
			cmd += " -p " + cfg.ClockPackage
		}
		if err := amResult(s.rish(ctx, cmd)); err != nil {
			return "", err
		}
		time.Sleep(2 * time.Second)
		after := s.nextAlarm(ctx)
		if after != "" && after != before {
			return fmt.Sprintf("alarm %02d:%02d saved in the Clock app (Android's next alarm changed)", hour, minute), nil
		}
		return fmt.Sprintf("alarm %02d:%02d sent to the Clock app; not confirmed (an earlier alarm may be next, or Clock needs the phone unlocked) — ask the user to check the Clock app", hour, minute), nil
	})
}

// ---------- open app / settings page ----------

func (s *Server) installedPackages(ctx context.Context) (map[string]bool, error) {
	out, err := s.rish(ctx, "pm list packages")
	if err != nil {
		return nil, err
	}
	pk := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(l), "package:"); ok {
			pk[p] = true
		}
	}
	return pk, nil
}

func (s *Server) argPackage(ctx context.Context, args map[string]any) (string, error) {
	pkg, _ := args["package"].(string)
	if !packageRe.MatchString(pkg) {
		return "", errors.New("package must be a package name from list_apps, e.g. com.spotify.music")
	}
	installed, err := s.installedPackages(ctx)
	if err != nil {
		return "", err
	}
	if !installed[pkg] {
		return "", errors.New(pkg + " is not installed")
	}
	return pkg, nil
}

func (s *Server) openApp(ctx context.Context, args map[string]any) (any, error) {
	pkg, err := s.argPackage(ctx, args)
	if err != nil {
		return nil, err
	}
	return s.runControl(ctx, "open_app", "open "+pkg, func(ctx context.Context) (string, error) {
		out, err := s.rish(ctx, "monkey -p "+pkg+" -c android.intent.category.LAUNCHER 1")
		if err != nil {
			return "", err
		}
		if strings.Contains(out, "No activities found") || strings.Contains(out, "aborted") {
			return "", errors.New(pkg + " has no launcher screen")
		}
		return pkg + " opened (visible once the phone is unlocked)", nil
	})
}

// settingsPages: tool value → fixed intent arguments.
var settingsPages = map[string]string{
	"main":          "-a android.settings.SETTINGS",
	"wifi":          "-a android.settings.WIFI_SETTINGS",
	"bluetooth":     "-a android.settings.BLUETOOTH_SETTINGS",
	"connections":   "-a android.settings.WIRELESS_SETTINGS",
	"hotspot":       "-a android.settings.TETHER_SETTINGS",
	"mobile_data":   "-a android.settings.DATA_ROAMING_SETTINGS",
	"battery":       "-a android.intent.action.POWER_USAGE_SUMMARY",
	"battery_saver": "-a android.settings.BATTERY_SAVER_SETTINGS",
	"display":       "-a android.settings.DISPLAY_SETTINGS",
	"sound":         "-a android.settings.SOUND_SETTINGS",
	"notifications": "-a android.settings.ALL_APPS_NOTIFICATION_SETTINGS",
	"location":      "-a android.settings.LOCATION_SOURCE_SETTINGS",
	"nfc":           "-a android.settings.NFC_SETTINGS",
	"storage":       "-a android.settings.INTERNAL_STORAGE_SETTINGS",
	"apps":          "-a android.settings.MANAGE_APPLICATIONS_SETTINGS",
	"date_time":     "-a android.settings.DATE_SETTINGS",
	"accessibility": "-a android.settings.ACCESSIBILITY_SETTINGS",
	"developer":     "-a android.settings.APPLICATION_DEVELOPMENT_SETTINGS",
	"about_phone":   "-a android.settings.DEVICE_INFO_SETTINGS",
}

func settingsPageNames() []string {
	var out []string
	for k := range settingsPages {
		out = append(out, k)
	}
	sort.Strings(out)
	return append(out, "app_info", "app_notifications")
}

func (s *Server) openSettingsPage(ctx context.Context, args map[string]any) (any, error) {
	page, err := argEnum(args, "page", "", settingsPageNames())
	if err != nil {
		return nil, err
	}
	intent := settingsPages[page]
	what := "open Settings: " + strings.ReplaceAll(page, "_", " ")
	if page == "app_info" || page == "app_notifications" {
		pkg, err := s.argPackage(ctx, args)
		if err != nil {
			return nil, err
		}
		if page == "app_info" {
			intent = "-a android.settings.APPLICATION_DETAILS_SETTINGS -d package:" + pkg
		} else {
			intent = "-a android.settings.APP_NOTIFICATION_SETTINGS --es android.provider.extra.APP_PACKAGE " + pkg
		}
		what += " for " + pkg
	}
	return s.runControl(ctx, "settings_page", what, func(ctx context.Context) (string, error) {
		if err := amResult(s.rish(ctx, "am start "+intent)); err != nil {
			return "", err
		}
		return what + " (visible once the phone is unlocked)", nil
	})
}

// ---------- change_setting ----------

var timeoutValues = map[string]int{"15s": 15000, "30s": 30000, "1m": 60000, "2m": 120000, "5m": 300000, "10m": 600000}

func (s *Server) changeSetting(ctx context.Context, args map[string]any) (any, error) {
	cfg := s.cfg.Get()
	name, err := argEnum(args, "setting", "", enabledSettings(cfg))
	if err != nil {
		return nil, err
	}
	val, _ := args["value"].(string)
	var cmd, what string
	if name == "screen_timeout" {
		ms, ok := timeoutValues[val]
		if !ok {
			return nil, errors.New("screen_timeout value must be 15s, 30s, 1m, 2m, 5m or 10m")
		}
		cmd, what = fmt.Sprintf("settings put system screen_off_timeout %d", ms), "set screen timeout to "+val
	} else {
		if val != "on" && val != "off" {
			return nil, errors.New(name + " value must be on or off")
		}
		on := val == "on"
		b := map[bool]string{true: "1", false: "0"}[on]
		what = "turn " + strings.ReplaceAll(name, "_", " ") + " " + val
		switch name {
		case "auto_rotate":
			cmd = "settings put system accelerometer_rotation " + b
		case "battery_saver":
			// Samsung ignores `cmd power set-mode 0`; writing the setting
			// turns power saving off there.
			cmd = "cmd power set-mode " + b + "; settings put global low_power " + b
		case "location":
			cmd = "cmd location set-location-enabled " + map[bool]string{true: "true", false: "false"}[on]
		case "nfc":
			cmd = "svc nfc " + map[bool]string{true: "enable", false: "disable"}[on]
		case "hotspot":
			if on {
				// Samsung turns Wi-Fi off for the hotspot; without mobile data
				// this connector would go offline.
				if ok, why := s.mobileDataReady(ctx); !ok {
					return nil, errors.New("refused: the hotspot needs mobile data, and turning it on could take this connector offline — " + why)
				}
			}
			cmd = hotspotCmd(cfg.HotspotDex, on)
		}
	}
	return s.runControl(ctx, name, what, func(ctx context.Context) (string, error) {
		if name == "hotspot" {
			if err := s.ensureHotspotHelper(ctx, cfg.HotspotDex); err != nil {
				return "", err
			}
			return hotspotResult(s.rishWait(ctx, cmd, hotspotWait))
		}
		out, err := s.rish(ctx, cmd)
		if err != nil {
			return "", err
		}
		low := strings.ToLower(out)
		if strings.Contains(low, "unknown command") || strings.Contains(low, "error") || strings.Contains(low, "exception") || strings.Contains(low, "not allowed") {
			return "", errors.New("not possible on this phone: " + strings.TrimSpace(out))
		}
		return s.checkSetting(ctx, name, val, what)
	})
}

// hotspotWait: the helper waits up to 15 s for Android's answer, plus its
// own start-up.
const hotspotWait = 35 * time.Second

// settingReadback reads a setting's real value after a change.
var settingReadback = map[string]string{
	"screen_timeout": "settings get system screen_off_timeout",
	"auto_rotate":    "settings get system accelerometer_rotation",
	"battery_saver":  "settings get global low_power",
	"location":       "cmd location is-location-enabled",
}

// readbackDelay: some settings (location, power saving) switch a moment later.
var readbackDelay = 800 * time.Millisecond

func settingWant(name, val string) string {
	switch name {
	case "screen_timeout":
		return strconv.Itoa(timeoutValues[val])
	case "location":
		return map[string]string{"on": "true", "off": "false"}[val]
	}
	return map[string]string{"on": "1", "off": "0"}[val]
}

// checkSetting reads the setting back, so "done" means it really changed.
func (s *Server) checkSetting(ctx context.Context, name, val, what string) (string, error) {
	cmd, ok := settingReadback[name]
	if !ok {
		return what + ": done (Android doesn't let the shell read this one back)", nil
	}
	want, got := settingWant(name, val), ""
	for i := 0; i < 4; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(readbackDelay):
			}
		}
		out, err := s.rish(ctx, cmd)
		if err != nil {
			return what + ": done, but it could not be read back (" + err.Error() + ")", nil
		}
		if got = lastLine(out); got == want {
			return what + ": done and checked, it is now " + val, nil
		}
	}
	return "", fmt.Errorf("Android did not change it: %s still reads %q (wanted %q)", strings.ReplaceAll(name, "_", " "), got, want)
}

// ---------- list_phone_settings ----------

func (s *Server) listPhoneSettings(ctx context.Context, _ map[string]any) (any, error) {
	cfg := s.cfg.Get()
	shz := s.shizukuStatus(ctx)
	running := shz["running"] == true

	needsShizuku := map[string]bool{"dnd": true, "wifi": true, "bluetooth": true, "timer": true, "alarm": true, "open_app": true, "settings_page": true,
		"screen_timeout": true, "auto_rotate": true, "battery_saver": true, "hotspot": true, "location": true, "nfc": true}
	what := map[string]string{
		"brightness": "screen brightness 0-100% or auto", "volume": "music/ring/notification/alarm/call/system volume",
		"flashlight": "on/off", "vibrate": "vibrate up to 5 s", "dnd": "Do Not Disturb off/priority/alarms/total_silence",
		"wifi": "on/off (off only with mobile data)", "bluetooth": "on/off",
		"timer": "timer in the Clock app (own timer as fallback)", "alarm": "alarm in the Clock app, optional weekdays",
		"open_app": "open an installed app", "settings_page": "open a Settings page",
		"screen_timeout": "15s/30s/1m/2m/5m/10m", "auto_rotate": "on/off", "battery_saver": "on/off",
		"hotspot": "on/off (uses your saved hotspot name and password; on needs mobile data)", "location": "on/off", "nfc": "on/off",
	}
	controls := []map[string]any{}
	for _, n := range controlNames {
		e := map[string]any{"control": n, "mode": string(cfg.Controls[n]), "what": what[n]}
		if needsShizuku[n] {
			e["needs_shizuku"] = true
			if !running {
				e["available_now"] = false
			}
		}
		controls = append(controls, e)
	}
	out := map[string]any{
		"controls":   controls,
		"modes_help": "free = Claude does it at once, ask = the user approves on the phone, off = not available (the user changes this in the settings app)",
		"shizuku":    shz,
	}
	if !running {
		return out, nil
	}

	// current values
	cur := map[string]any{}
	if v, err := s.shellValues(ctx, [][2]string{
		{"timeout", "settings get system screen_off_timeout"},
		{"rotate", "settings get system accelerometer_rotation"},
		{"saver", "settings get global low_power"},
		{"location", "cmd location is-location-enabled"},
	}); err == nil {
		if ms, err := strconv.Atoi(v["timeout"]); err == nil {
			cur["screen_timeout"] = (time.Duration(ms) * time.Millisecond).String()
		}
		if x := v["rotate"]; x == "0" || x == "1" {
			cur["auto_rotate"] = x == "1"
		}
		if x, ok := v["saver"]; ok {
			cur["battery_saver"] = x == "1"
		}
		if x := v["location"]; x == "true" || x == "false" {
			cur["location"] = x == "true"
		}
	}
	if feats, err := s.features(ctx); err == nil {
		list, _ := feats["features"].([]string)
		has := func(f string) bool {
			for _, x := range list {
				if x == f || strings.HasPrefix(x, f+"=") {
					return true
				}
			}
			return false
		}
		cur["phone_has_nfc"] = has("android.hardware.nfc")
	}
	out["current_values"] = cur

	// which Settings pages exist on this phone
	var b strings.Builder
	names := make([]string, 0, len(settingsPages))
	for k := range settingsPages {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		action := strings.TrimPrefix(settingsPages[k], "-a ")
		// one line per page ("@@name answer"), so the line order doesn't matter
		fmt.Fprintf(&b, "echo \"@@%s $(cmd package resolve-activity --brief -a %s | tail -n 1)\"; ", k, action)
	}
	if res, err := s.rish(ctx, b.String()); err == nil {
		pages := map[string]bool{}
		for _, l := range strings.Split(res, "\n") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(l), "@@")
			if !ok {
				continue
			}
			k, answer, _ := strings.Cut(rest, " ")
			if _, known := settingsPages[k]; known {
				pages[k] = strings.Contains(answer, "/") && !strings.Contains(strings.ToLower(answer), "no activity")
			}
		}
		out["settings_pages_on_this_phone"] = pages
		out["settings_pages_note"] = "app_info and app_notifications also work for any installed app"
	}
	return out, nil
}

// ---------- hotspot helper ----------

// hotspotCmd runs the PhoneHotspot helper (Java, app_process) that calls
// Android's tethering service with the shell's rights. The dex path comes
// from the settings file and is checked against a strict pattern.
func hotspotCmd(dex string, on bool) string {
	verb := map[bool]string{true: "start", false: "stop"}[on]
	return "CLASSPATH=" + dex + " app_process /system/bin PhoneHotspot " + verb + " 2>&1"
}

var hotspotResultRe = regexp.MustCompile(`result=(\S+)\s*(.*)`)

func hotspotResult(out string, err error) (string, error) {
	m := hotspotResultRe.FindStringSubmatch(out)
	if m == nil {
		if err != nil {
			return "", err
		}
		low := strings.ToLower(out)
		if strings.Contains(low, "classnotfound") || strings.Contains(low, "no such file") || strings.Contains(low, "dalvik") {
			return "", errors.New("the hotspot helper is missing on the phone (/data/local/tmp/phone-mcp-hotspot.dex): it is set up again automatically next time")
		}
		return "", errors.New("hotspot helper gave no result: " + strings.TrimSpace(out))
	}
	if m[1] != "0" {
		return "", errors.New("Android refused the hotspot change: " + strings.TrimSpace(m[0]))
	}
	return "hotspot changed (" + strings.TrimSpace(m[2]) + ")", nil
}
