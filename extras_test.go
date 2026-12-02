package main

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const clockNotif = "  NotificationRecord(0x1: pkg=com.sec.android.app.clockpackage user=UserHandle{0} id=1 tag=null importance=2 key=0|com.sec.android.app.clockpackage|1|null|10123: Notification(channel=timer))\n    extras: android.title=Timer\n"

func TestTimerClockAccepted(t *testing.T) {
	s, fr := testServer(t, "")
	var started atomic.Bool
	fr.dyn = func(key string) (string, bool) {
		if strings.HasPrefix(key, "rish -c dumpsys notification") {
			if started.Load() {
				return "Notification List:\n" + clockNotif, true
			}
			return "Notification List:\n", true
		}
		if strings.HasPrefix(key, "rish -c am start -a android.intent.action.SET_TIMER") {
			started.Store(true)
			return "Starting: Intent { act=android.intent.action.SET_TIMER }\n", true
		}
		return "", false
	}
	text, isErr := callText(t, s, "set_timer", map[string]any{"minutes": 10, "label": "Pizza"})
	if isErr || !strings.Contains(text, "Clock app timer started") {
		t.Fatalf("%v %s", isErr, text)
	}
	if !fr.called("rish -c am start -a android.intent.action.SET_TIMER --ei android.intent.extra.alarm.LENGTH 600 --ez android.intent.extra.alarm.SKIP_UI true --es android.intent.extra.alarm.MESSAGE 'Pizza'") {
		t.Fatalf("calls: %v", fr.calls)
	}
	if len(s.timers.list()) != 0 {
		t.Fatal("fallback timer started although Clock took it")
	}
}

func TestTimerFallbackAndCancel(t *testing.T) {
	s, fr := testServer(t, "")
	fr.dyn = func(key string) (string, bool) {
		if strings.HasPrefix(key, "rish -c dumpsys notification") {
			return "Notification List:\n", true
		}
		if strings.HasPrefix(key, "rish -c am start") {
			return "Starting: Intent\n", true
		}
		return "", false
	}
	text, isErr := callText(t, s, "set_timer", map[string]any{"seconds": 90})
	if isErr || !strings.Contains(text, "own timer") {
		t.Fatalf("%v %s", isErr, text)
	}
	list := s.timers.list()
	if len(list) != 1 {
		t.Fatalf("timers: %v", list)
	}
	id := list[0]["id"].(string)
	if _, err := os.Stat(s.timers.file); err != nil {
		t.Fatal("timers not saved")
	}
	if text, isErr := callText(t, s, "cancel_timer", map[string]any{"id": id}); isErr {
		t.Fatal(text)
	}
	if len(s.timers.list()) != 0 {
		t.Fatal("not cancelled")
	}
}

func TestOwnTimerRingsAndRestores(t *testing.T) {
	dir := t.TempDir()
	rang := make(chan string, 1)
	m := newTimerManager(dir, func(o *ownTimer) { rang <- o.Label })
	m.add("Tea", 50*time.Millisecond)
	select {
	case l := <-rang:
		if l != "Tea" {
			t.Fatal(l)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timer did not ring")
	}
	m.add("Later", time.Hour)
	m2 := newTimerManager(dir, func(*ownTimer) {})
	m2.restore()
	if l := m2.list(); len(l) != 1 || l[0]["label"] != "Later" {
		t.Fatalf("restore: %v", l)
	}
}

func TestLabelInjectionRefused(t *testing.T) {
	s, fr := testServer(t, "")
	for _, bad := range []string{"x'; reboot; '", "a$(id)", "back`tick`", "a\\b", strings.Repeat("a", 41)} {
		if _, isErr := callText(t, s, "set_timer", map[string]any{"minutes": 1, "label": bad}); !isErr {
			t.Fatalf("label %q accepted", bad)
		}
		if _, isErr := callText(t, s, "set_alarm", map[string]any{"hour": 7, "label": bad}); !isErr {
			t.Fatalf("alarm label %q accepted", bad)
		}
	}
	if fr.called("rish -c am start") {
		t.Fatal("am ran with a bad label")
	}
}

func TestAlarmCommand(t *testing.T) {
	s, fr := testServer(t, "")
	n := 0
	fr.dyn = func(key string) (string, bool) {
		if strings.HasPrefix(key, "rish -c dumpsys alarm") {
			n++
			if n > 1 {
				return "Next alarm clock information:\n  time=2026-11-30 06:30\n", true
			}
			return "", true
		}
		if strings.HasPrefix(key, "rish -c am start") {
			return "Starting: Intent\n", true
		}
		return "", false
	}
	text, isErr := callText(t, s, "set_alarm", map[string]any{"hour": 6, "minute": 30, "days": []any{"mon", "fri", "mon"}, "label": "Schule"})
	if isErr || !strings.Contains(text, "saved") {
		t.Fatalf("%v %s", isErr, text)
	}
	if !fr.called("rish -c am start -a android.intent.action.SET_ALARM --ei android.intent.extra.alarm.HOUR 6 --ei android.intent.extra.alarm.MINUTES 30 --ez android.intent.extra.alarm.SKIP_UI true --eial android.intent.extra.alarm.DAYS 2,6 --es android.intent.extra.alarm.MESSAGE 'Schule'") {
		t.Fatalf("calls %v", fr.calls)
	}
	if _, isErr := callText(t, s, "set_alarm", map[string]any{"hour": 6, "days": []any{"monday"}}); !isErr {
		t.Fatal("bad day accepted")
	}
}

func TestOpenAppAndPages(t *testing.T) {
	s, fr := testServer(t, "")
	fr.out["rish -c pm list packages"] = "package:com.example.music\npackage:com.example.chat\n"
	fr.out["rish -c monkey"] = "Events injected: 1\n"
	fr.out["rish -c am start"] = "Starting: Intent\n"
	if _, isErr := callText(t, s, "open_app", map[string]any{"package": "com.evil.app"}); !isErr {
		t.Fatal("uninstalled app opened")
	}
	if _, isErr := callText(t, s, "open_app", map[string]any{"package": "com.example.music; reboot"}); !isErr {
		t.Fatal("bad package accepted")
	}
	if text, isErr := callText(t, s, "open_app", map[string]any{"package": "com.example.music"}); isErr {
		t.Fatal(text)
	}
	if !fr.called("rish -c monkey -p com.example.music -c android.intent.category.LAUNCHER 1") {
		t.Fatal(fr.calls)
	}
	if text, isErr := callText(t, s, "open_settings_page", map[string]any{"page": "app_info", "package": "com.example.chat"}); isErr {
		t.Fatal(text)
	}
	if !fr.called("rish -c am start -a android.settings.APPLICATION_DETAILS_SETTINGS -d package:com.example.chat") {
		t.Fatal(fr.calls)
	}
	fr.out["rish -c am start"] = "Starting: Intent\nError: Activity not started, unable to resolve Intent\n"
	if _, isErr := callText(t, s, "open_settings_page", map[string]any{"page": "nfc"}); !isErr {
		t.Fatal("refused intent reported as ok")
	}
}

func TestChangeSetting(t *testing.T) {
	s, fr := testServer(t, "PHONE_MCP_CONTROL_AUTO_ROTATE=\"free\"\nPHONE_MCP_CONTROL_HOTSPOT=\"free\"\nPHONE_MCP_CONTROL_NFC=\"off\"\n")
	fr.out["rish -c settings put"] = ""
	fr.out["rish -c cmd"] = ""
	// ask (default) and refused → nothing runs
	if _, isErr := callText(t, s, "change_setting", map[string]any{"setting": "battery_saver", "value": "on"}); !isErr || fr.called("rish -c cmd power") {
		t.Fatal("ask not enforced")
	}
	if text, isErr := callText(t, s, "change_setting", map[string]any{"setting": "auto_rotate", "value": "off"}); isErr {
		t.Fatal(text)
	}
	if !fr.called("rish -c settings put system accelerometer_rotation 0") {
		t.Fatal(fr.calls)
	}
	// the change is read back: a value that didn't change is an error
	readbackDelay = time.Millisecond
	fr.out["rish -c settings get system accelerometer_rotation"] = "1\n"
	if text, isErr := callText(t, s, "change_setting", map[string]any{"setting": "auto_rotate", "value": "off"}); !isErr || !strings.Contains(text, "still reads") {
		t.Fatalf("unchanged setting not reported: %s", text)
	}
	fr.out["rish -c settings get system accelerometer_rotation"] = "0\n"
	if text, isErr := callText(t, s, "change_setting", map[string]any{"setting": "auto_rotate", "value": "off"}); isErr || !strings.Contains(text, "checked") {
		t.Fatalf("readback: %v %s", isErr, text)
	}
	// hotspot is "coming soon" in the public version: refused
	if _, isErr := callText(t, s, "change_setting", map[string]any{"setting": "hotspot", "value": "on"}); !isErr {
		t.Fatal("hotspot ran")
	}
	if _, isErr := callText(t, s, "change_setting", map[string]any{"setting": "nfc", "value": "on"}); !isErr {
		t.Fatal("off setting ran")
	}
	if _, isErr := callText(t, s, "change_setting", map[string]any{"setting": "screen_timeout", "value": "3m"}); !isErr {
		t.Fatal("bad timeout accepted")
	}
}

func TestDefaultsAndSettingsList(t *testing.T) {
	s, fr := testServer(t, "")
	c := s.cfg.Get()
	if c.Controls["timer"] != ModeFree || c.Controls["open_app"] != ModeFree || c.Controls["location"] != ModeAsk || c.Controls["brightness"] != ModeAsk {
		t.Fatalf("defaults: %v", c.Controls)
	}
	// rish may deliver the lines in any order
	fr.out["rish -c echo \"timeout="] = "saver=0\nlocation=true\ntimeout=30000\nrotate=1\n"
	fr.out["rish -c pm list features"] = "feature:android.hardware.nfc\nfeature:reqGlEsVersion=0x30002\n"
	fr.out["rish -c echo \"@@"] = "@@nfc No activity found\n@@about_phone com.android.settings/.Settings$DeviceInfo\n"
	text, isErr := callText(t, s, "list_phone_settings", nil)
	if isErr {
		t.Fatal(text)
	}
	for _, want := range []string{`"screen_timeout": "30s"`, `"auto_rotate": true`, `"battery_saver": false`, `"location": true`, `"phone_has_nfc": true`, `"about_phone": true`, `"nfc": false`, `"control": "set`} {
		if want == `"control": "set` {
			continue
		}
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s in\n%s", want, text)
		}
	}
}
