package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "0123456789abcdef0123456789abcdef0123456789"

type fakeRunner struct {
	mu    sync.Mutex
	out   map[string]string // "prog args..." prefix → output
	calls []string
	hook  func(name string, args []string)
	dyn   func(key string) (string, bool)
	err   map[string]error // "prog args..." prefix → error returned with the output
}

func (f *fakeRunner) Run(_ context.Context, _ time.Duration, name string, args ...string) ([]byte, error) {
	key := filepath.Base(name)
	if len(args) > 0 {
		key += " " + strings.Join(args, " ")
	}
	f.mu.Lock()
	f.calls = append(f.calls, key)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(name, args)
	}
	if f.dyn != nil {
		if out, ok := f.dyn(key); ok {
			return []byte(out), nil
		}
	}
	// longest matching prefix wins
	best, found := "", false
	for k, v := range f.out {
		if strings.HasPrefix(key, k) && len(k) >= len(best) {
			best, found = k, true
			_ = v
		}
	}
	if !found {
		return nil, errors.New(key + ": not faked")
	}
	for k, e := range f.err {
		if strings.HasPrefix(key, k) {
			return []byte(f.out[best]), e
		}
	}
	return []byte(f.out[best]), nil
}

func (f *fakeRunner) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func testServer(t *testing.T, env string) (*Server, *fakeRunner) {
	t.Helper()
	dir := t.TempDir()
	rish := filepath.Join(dir, "rish")
	os.WriteFile(rish, []byte("#!/bin/sh\n"), 0o700)
	envFile := filepath.Join(dir, "env")
	content := `PHONE_MCP_TOKEN="` + testToken + `"
PHONE_MCP_STATE_DIR="` + filepath.Join(dir, "state") + `"
PHONE_MCP_RISH="` + rish + `"
` + env
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(envFile)
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{out: map[string]string{
		"getprop":                     "[ro.product.manufacturer]: [samsung]\n[ro.product.model]: [SM-X000B]\n[ro.build.version.release]: [16]\n[ro.build.version.oneui]: [80000]\n[ro.serialno]: [SECRET123]\n",
		"termux-wifi-connectioninfo":  `{"bssid":"aa:bb:cc:dd:ee:ff","frequency_mhz":5180,"ip":"192.168.1.50","link_speed_mbps":1200,"mac_address":"02:00:00:00:00:00","rssi":-50,"ssid":"HomeNet","supplicant_state":"COMPLETED"}`,
		"termux-telephony-deviceinfo": `{"data_enabled":"true","data_state":"connected","network_type":"nr","network_operator_name":"ExampleTel","sim_operator_name":"ExampleTel","network_operator":"00101","device_id":"IMEI123","sim_serial_number":"8943","sim_subscriber_id":"2320","sim_state":"ready","phone_count":2}`,
		"termux-telephony-cellinfo":   `[{"type":"nr","registered":true,"dbm":-90,"level":3,"nci":123456,"pci":77,"tac":4242}]`,
		"termux-battery-status":       `{"percentage":81,"status":"DISCHARGING","health":"GOOD","temperature":31.5,"plugged":"UNPLUGGED"}`,
		"termux-volume":               `[{"stream":"music","volume":5,"max_volume":15}]`,
		"termux-brightness":           "",
		"termux-torch":                "",
		"termux-vibrate":              "",
		"rish -c echo \"wifi=":        "bluetooth=0\nwifi=1\n",
		"rish -c cmd":                 "",
		"rish -c id -u":               "2000\n",
	}}
	s := &Server{run: fr, root: dir, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		statfs: func(string) (uint64, uint64, error) { return 500e9, 200e9, nil }}
	s.cfg = newConfigStore(cfg, nil)
	s.approver = func(context.Context, string, string) (bool, error) { return false, nil }
	s.timers = newTimerManager(cfg.StateDir, func(*ownTimer) {})
	os.MkdirAll(cfg.StateDir, 0o700)
	return s, fr
}

func rpc(t *testing.T, s *Server, token, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func callText(t *testing.T, s *Server, name string, args map[string]any) (string, bool) {
	t.Helper()
	_, out := rpc(t, s, testToken, "tools/call", map[string]any{"name": name, "arguments": args})
	res := out["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	return text, isErr
}

func TestTokenRequired(t *testing.T) {
	s, _ := testServer(t, "")
	if code, _ := rpc(t, s, "", "initialize", nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: got %d", code)
	}
	if code, _ := rpc(t, s, "wrong-token-wrong-token-wrong-token", "initialize", nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: got %d", code)
	}
	code, out := rpc(t, s, testToken, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != 200 || out["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %d %v", code, out)
	}
	// GET is not allowed even with token
	req := httptest.NewRequest("GET", "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
}

func TestNotificationGets202(t *testing.T) {
	s, _ := testServer(t, "")
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("got %d", w.Code)
	}
}

func toolNames(t *testing.T, s *Server) map[string]bool {
	_, out := rpc(t, s, testToken, "tools/list", nil)
	names := map[string]bool{}
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		names[x.(map[string]any)["name"].(string)] = true
	}
	return names
}

func TestToolsHiddenWhenOff(t *testing.T) {
	s, _ := testServer(t, "PHONE_MCP_CONTROL_WIFI=\"off\"\nPHONE_MCP_SHOW_APPS=\"false\"\n")
	n := toolNames(t, s)
	if n["set_wifi"] || n["list_apps"] || n["get_android_features"] {
		t.Fatalf("off tools listed: %v", n)
	}
	if !n["set_bluetooth"] || !n["get_specs"] || !n["phone_overview"] {
		t.Fatalf("missing tools: %v", n)
	}
	if _, isErr := callText(t, s, "set_wifi", map[string]any{"enabled": true}); !isErr {
		t.Fatal("off tool ran")
	}
}

func TestNetworkRedaction(t *testing.T) {
	s, _ := testServer(t, "")
	text, isErr := callText(t, s, "get_network", nil)
	if isErr {
		t.Fatal(text)
	}
	for _, secret := range []string{"192.168.1.50", "aa:bb:cc", "02:00:00", "ExampleTel", "00101", "IMEI123", "8943", "123456", "4242"} {
		if strings.Contains(text, secret) {
			t.Fatalf("leaked %q:\n%s", secret, text)
		}
	}
	for _, want := range []string{"HomeNet", "5 GHz", "nr", "-90"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	// turning hiding off shows carrier, but cell IDs stay hidden
	s2, _ := testServer(t, "PHONE_MCP_HIDE_CARRIER=\"false\"\nPHONE_MCP_HIDE_ADDRESSES=\"false\"\n")
	text, _ = callText(t, s2, "get_network", nil)
	if !strings.Contains(text, "ExampleTel") || !strings.Contains(text, "192.168.1.50") || strings.Contains(text, "4242") || strings.Contains(text, "IMEI123") {
		t.Fatalf("unhide wrong:\n%s", text)
	}
}

func TestSpecsNoSerial(t *testing.T) {
	s, _ := testServer(t, "")
	text, _ := callText(t, s, "get_specs", nil)
	if strings.Contains(text, "SECRET123") {
		t.Fatal("serial leaked")
	}
	if !strings.Contains(text, "SM-X000B") || !strings.Contains(text, `"one_ui": "8.0"`) {
		t.Fatalf("specs wrong:\n%s", text)
	}
}

func TestControlModes(t *testing.T) {
	// free runs at once
	s, fr := testServer(t, "PHONE_MCP_CONTROL_FLASHLIGHT=\"free\"\n")
	if text, isErr := callText(t, s, "set_flashlight", map[string]any{"on": true}); isErr {
		t.Fatal(text)
	}
	if !fr.called("termux-torch on") {
		t.Fatal("torch not called")
	}
	// ask + refused → nothing runs
	s, fr = testServer(t, "")
	if _, isErr := callText(t, s, "set_brightness", map[string]any{"percent": 40}); !isErr {
		t.Fatal("refused approval still succeeded")
	}
	if fr.called("termux-brightness") {
		t.Fatal("brightness ran without approval")
	}
	// ask + allowed → runs with the scaled value
	s.approver = func(context.Context, string, string) (bool, error) { return true, nil }
	if text, isErr := callText(t, s, "set_brightness", map[string]any{"percent": 40}); isErr {
		t.Fatal(text)
	}
	if !fr.called("termux-brightness 102") {
		t.Fatalf("calls: %v", fr.calls)
	}
	// bad input never reaches a command
	if _, isErr := callText(t, s, "set_do_not_disturb", map[string]any{"mode": "off; rm -rf ~"}); !isErr {
		t.Fatal("bad mode accepted")
	}
	if _, isErr := callText(t, s, "set_brightness", map[string]any{"percent": 400}); !isErr {
		t.Fatal("bad percent accepted")
	}
}

func TestWifiOffNeedsMobileData(t *testing.T) {
	s, fr := testServer(t, "PHONE_MCP_CONTROL_WIFI=\"free\"\n")
	fr.out["termux-telephony-deviceinfo"] = `{"data_enabled":"false","sim_state":"ready"}`
	text, isErr := callText(t, s, "set_wifi", map[string]any{"enabled": false})
	if !isErr || !strings.Contains(text, "mobile data is switched off") || fr.called("rish -c cmd wifi") {
		t.Fatalf("not refused: %s", text)
	}
	fr.out["termux-telephony-deviceinfo"] = `{"data_enabled":"true","sim_state":"ready"}`
	if text, isErr := callText(t, s, "set_wifi", map[string]any{"enabled": false}); isErr {
		t.Fatal(text)
	}
	if !fr.called("rish -c cmd wifi set-wifi-enabled disabled") {
		t.Fatal("wifi cmd not run")
	}
}

func TestSettingsReload(t *testing.T) {
	s, _ := testServer(t, "")
	if toolNames(t, s)["set_volume"] != true {
		t.Fatal("volume should be listed")
	}
	cfg := s.cfg.Get()
	b, _ := os.ReadFile(cfg.EnvFile)
	time.Sleep(10 * time.Millisecond)
	os.WriteFile(cfg.EnvFile, append(b, []byte("PHONE_MCP_CONTROL_VOLUME=\"off\"\n")...), 0o600)
	if toolNames(t, s)["set_volume"] {
		t.Fatal("reload did not apply")
	}
}

func TestApprovalRoundTrip(t *testing.T) {
	s, fr := testServer(t, "PHONE_MCP_APPROVAL_SECONDS=\"10\"\n")
	state := s.cfg.Get().StateDir
	fr.out["termux-notification"] = ""
	fr.hook = func(name string, args []string) {
		if filepath.Base(name) != "termux-notification" {
			return
		}
		for i, a := range args {
			if a == "--button1-action" {
				f := strings.Fields(args[i+1])[1:] // ENV=… exe approve id nonce allow
				if !strings.HasPrefix(strings.Fields(args[i+1])[0], "PHONE_MCP_ENV_FILE=") {
					t.Error("settings file not passed to the button")
				}
				go func() {
					// a wrong code must not count
					if err := recordApproval(state, f[2], strings.Repeat("0", 32), "allow"); err == nil {
						t.Error("wrong nonce accepted")
					}
					if err := recordApproval(state, f[2], f[3], f[4]); err != nil {
						t.Error(err)
					}
				}()
			}
		}
	}
	ok, err := s.notifyApproval(context.Background(), "t", "x")
	if err != nil || !ok {
		t.Fatalf("approval: %v %v", ok, err)
	}
	if err := recordApproval(state, "zz", "x", "allow"); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestCheckServe(t *testing.T) {
	c := &Config{Token: testToken, Addr: "0.0.0.0:8084"}
	if c.checkServe() == nil {
		t.Fatal("public address accepted")
	}
	c = &Config{Token: "short", Addr: "127.0.0.1:8084"}
	if c.checkServe() == nil {
		t.Fatal("short token accepted")
	}
	c = &Config{Token: testToken, Addr: "127.0.0.1:8084"}
	if err := c.checkServe(); err != nil {
		t.Fatal(err)
	}
}

func TestParsers(t *testing.T) {
	ds := "Latency: 2ms\nApp Size: 1000000000\nPhotos Size: 5000000000\nPackage Names: [\"com.a\",\"com.b\"]\nApp Sizes: [100000000,2000000]\nApp Data Sizes: [50000000,1000000]\nCache Sizes: [10000000,0]\n"
	d := parseDiskstats(ds)
	if len(d.packages) != 2 || d.app[0] != 1e8 || d.categories["Photos Size"] != 5e9 {
		t.Fatalf("diskstats: %+v", d)
	}
	th := parseThermal("Thermal Status: 1\nCurrent temperatures from HAL:\n\tTemperature{mValue=38.5, mType=3, mName=skin, mStatus=0}\n\tTemperature{mValue=40.1, mType=0, mName=cpu0, mStatus=0}\n")
	if th["status"] != "light" || len(th["temperatures"].([]map[string]any)) != 2 {
		t.Fatalf("thermal: %v", th)
	}
	if oneUI("80000") != "8.0" || oneUI("70100") != "7.1" {
		t.Fatal("oneUI")
	}
	if got := parseCPURange("0-3,5"); len(got) != 5 {
		t.Fatalf("cpu range %v", got)
	}
}

func TestAppsSorted(t *testing.T) {
	s, fr := testServer(t, "")
	fr.out["rish -c dumpsys diskstats"] = "Package Names: [\"com.small\",\"com.big\",\"com.android.system\"]\nApp Sizes: [1000000,900000000,5]\nApp Data Sizes: [1000000,100000000,5]\nCache Sizes: [0,0,0]\n"
	fr.out["rish -c pm list packages -3"] = "package:com.small\npackage:com.big\npackage:com.new\n"
	text, isErr := callText(t, s, "list_apps", nil)
	if isErr {
		t.Fatal(text)
	}
	if strings.Index(text, "com.big") > strings.Index(text, "com.small") || strings.Contains(text, "com.android.system") || !strings.Contains(text, "com.new") {
		t.Fatalf("apps:\n%s", text)
	}
}
