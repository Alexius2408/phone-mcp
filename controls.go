package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runControl applies the settings-app mode for one control, asks on the
// phone if needed, then runs it and writes one line to controls.log.
func (s *Server) runControl(ctx context.Context, name, what string, do func(context.Context) (string, error)) (any, error) {
	cfg := s.cfg.Get()
	mode := cfg.Controls[name]
	switch mode {
	case ModeOff:
		return nil, errOff
	case ModeAsk:
		ok, err := s.approver(ctx, "Phone: Claude wants to "+what, "Tap Allow to do it, Cancel to refuse.")
		if err != nil {
			s.logControl(name, what, "approval failed: "+err.Error())
			return nil, fmt.Errorf("could not ask for approval: %w", err)
		}
		if !ok {
			s.logControl(name, what, "refused or not answered")
			return nil, errors.New("the user did not allow this on the phone (cancelled or no answer in time)")
		}
	}
	res, err := do(ctx)
	if err != nil {
		s.logControl(name, what, "failed: "+err.Error())
		return nil, err
	}
	s.logControl(name, what, "done ("+string(mode)+")")
	return map[string]any{"done": true, "result": res}, nil
}

func (s *Server) logControl(name, what, result string) {
	dir := s.cfg.Get().StateDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "controls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s\t%s\t%s\t%s\n", time.Now().Format(time.RFC3339), name, what, result)
}

// ---------- the controls ----------

func (s *Server) setBrightness(ctx context.Context, args map[string]any) (any, error) {
	if auto, _ := args["auto"].(bool); auto {
		return s.runControl(ctx, "brightness", "turn on auto brightness", func(ctx context.Context) (string, error) {
			_, err := s.run.Run(ctx, termuxTimeout, "termux-brightness", "auto")
			return "auto brightness on", err
		})
	}
	pct, err := argInt(args, "percent", -1, 0, 100)
	if err != nil || pct < 0 {
		return nil, errors.New("give percent (0-100) or auto: true")
	}
	val := int(math.Round(float64(pct) * 255 / 100))
	return s.runControl(ctx, "brightness", fmt.Sprintf("set brightness to %d%%", pct), func(ctx context.Context) (string, error) {
		_, err := s.run.Run(ctx, termuxTimeout, "termux-brightness", fmt.Sprint(val))
		return fmt.Sprintf("brightness %d%% (auto brightness off)", pct), err
	})
}

var volumeStreams = []string{"music", "ring", "notification", "alarm", "call", "system"}

type volumeInfo struct {
	Stream string `json:"stream"`
	Volume int    `json:"volume"`
	Max    int    `json:"max_volume"`
}

func (s *Server) volumes(ctx context.Context) ([]volumeInfo, error) {
	var v []volumeInfo
	err := s.termuxJSON(ctx, &v, "termux-volume")
	return v, err
}

func (s *Server) setVolume(ctx context.Context, args map[string]any) (any, error) {
	stream, err := argEnum(args, "stream", "music", volumeStreams)
	if err != nil {
		return nil, err
	}
	pct, err := argInt(args, "percent", -1, 0, 100)
	if err != nil || pct < 0 {
		return nil, errors.New("percent (0-100) is required")
	}
	return s.runControl(ctx, "volume", fmt.Sprintf("set %s volume to %d%%", stream, pct), func(ctx context.Context) (string, error) {
		vols, err := s.volumes(ctx)
		if err != nil {
			return "", err
		}
		max := 15
		for _, v := range vols {
			if v.Stream == stream && v.Max > 0 {
				max = v.Max
			}
		}
		step := int(math.Round(float64(pct) * float64(max) / 100))
		_, err = s.run.Run(ctx, termuxTimeout, "termux-volume", stream, fmt.Sprint(step))
		return fmt.Sprintf("%s volume %d/%d", stream, step, max), err
	})
}

func (s *Server) setFlashlight(ctx context.Context, args map[string]any) (any, error) {
	on, err := argBool(args, "on")
	if err != nil {
		return nil, err
	}
	state := map[bool]string{true: "on", false: "off"}[on]
	return s.runControl(ctx, "flashlight", "turn the flashlight "+state, func(ctx context.Context) (string, error) {
		_, err := s.run.Run(ctx, termuxTimeout, "termux-torch", state)
		return "flashlight " + state, err
	})
}

func (s *Server) vibrate(ctx context.Context, args map[string]any) (any, error) {
	ms, err := argInt(args, "duration_ms", 1000, 100, 5000)
	if err != nil {
		return nil, err
	}
	return s.runControl(ctx, "vibrate", fmt.Sprintf("vibrate the phone for %.1f s", float64(ms)/1000), func(ctx context.Context) (string, error) {
		_, err := s.run.Run(ctx, termuxTimeout, "termux-vibrate", "-d", fmt.Sprint(ms), "-f")
		return fmt.Sprintf("vibrated %d ms", ms), err
	})
}

// dndModes maps the tool's values to fixed `cmd notification set_dnd` words.
var dndModes = map[string]string{"off": "off", "priority": "priority", "alarms": "alarms", "total_silence": "none"}

func (s *Server) setDND(ctx context.Context, args map[string]any) (any, error) {
	mode, err := argEnum(args, "mode", "", []string{"off", "priority", "alarms", "total_silence"})
	if err != nil {
		return nil, err
	}
	word := dndModes[mode]
	what := "turn Do Not Disturb off"
	if mode != "off" {
		what = "turn Do Not Disturb on (" + strings.ReplaceAll(mode, "_", " ") + ")"
	}
	return s.runControl(ctx, "dnd", what, func(ctx context.Context) (string, error) {
		_, err := s.rish(ctx, "cmd notification set_dnd "+word)
		return "Do Not Disturb: " + mode, err
	})
}

// mobileDataReady says whether turning Wi-Fi off keeps the phone online.
func (s *Server) mobileDataReady(ctx context.Context) (bool, string) {
	var tel map[string]any
	if err := s.termuxJSON(ctx, &tel, "termux-telephony-deviceinfo"); err != nil {
		return false, "could not check mobile data: " + err.Error()
	}
	enabled := fmt.Sprint(tel["data_enabled"]) == "true"
	sim := strings.ToLower(fmt.Sprint(tel["sim_state"]))
	if !enabled {
		return false, "mobile data is switched off"
	}
	if sim != "ready" {
		return false, "SIM is not ready (" + sim + ")"
	}
	return true, ""
}

func (s *Server) setWifi(ctx context.Context, args map[string]any) (any, error) {
	on, err := argBool(args, "enabled")
	if err != nil {
		return nil, err
	}
	if !on {
		if ok, why := s.mobileDataReady(ctx); !ok {
			return nil, errors.New("refused: turning Wi-Fi off would take this connector offline — " + why)
		}
	}
	word := map[bool]string{true: "enabled", false: "disabled"}[on]
	what := map[bool]string{true: "turn Wi-Fi on", false: "turn Wi-Fi off (mobile data stays on)"}[on]
	return s.runControl(ctx, "wifi", what, func(ctx context.Context) (string, error) {
		_, err := s.rish(ctx, "cmd wifi set-wifi-enabled "+word)
		return "Wi-Fi " + word, err
	})
}

func (s *Server) setBluetooth(ctx context.Context, args map[string]any) (any, error) {
	on, err := argBool(args, "enabled")
	if err != nil {
		return nil, err
	}
	word := map[bool]string{true: "enable", false: "disable"}[on]
	return s.runControl(ctx, "bluetooth", word+" Bluetooth", func(ctx context.Context) (string, error) {
		_, err := s.rish(ctx, "cmd bluetooth_manager "+word)
		return "Bluetooth " + word + "d", err
	})
}

var zenNames = map[string]string{"0": "off", "1": "priority", "2": "total_silence", "3": "alarms"}

func (s *Server) controlStatus(ctx context.Context) (any, error) {
	cfg := s.cfg.Get()
	modes := map[string]string{}
	for _, n := range controlNames {
		modes[n] = string(cfg.Controls[n])
	}
	out := map[string]any{
		"modes":      modes,
		"modes_help": "free = runs at once, ask = the user approves on the phone, off = not available",
	}
	if vols, err := s.volumes(ctx); err == nil {
		v := map[string]string{}
		for _, x := range vols {
			v[x.Stream] = fmt.Sprintf("%d/%d", x.Volume, x.Max)
		}
		out["volume"] = v
	}
	v, err := s.shellValues(ctx, [][2]string{
		{"brightness", "settings get system screen_brightness"},
		{"bmode", "settings get system screen_brightness_mode"},
		{"zen", "settings get global zen_mode"},
		{"wifi", "settings get global wifi_on"},
		{"bluetooth", "settings get global bluetooth_on"},
	})
	if err != nil {
		out["more"] = "brightness, DND, Wi-Fi and Bluetooth state unavailable: " + err.Error()
		return out, nil
	}
	var b float64
	if _, err := fmt.Sscan(v["brightness"], &b); err == nil {
		out["brightness_percent"] = int(math.Round(b * 100 / 255))
	}
	if x, ok := v["bmode"]; ok {
		out["auto_brightness"] = x == "1"
	}
	if z, ok := zenNames[v["zen"]]; ok {
		out["do_not_disturb"] = z
	}
	if x, ok := v["wifi"]; ok && x != "" {
		out["wifi_on"] = x != "0"
	}
	if x, ok := v["bluetooth"]; ok && x != "" {
		out["bluetooth_on"] = x != "0"
	}
	return out, nil
}

// readControlsLog returns the last n lines for the settings-app button.
func readControlsLog(dir string, n int) []string {
	b, err := os.ReadFile(filepath.Join(dir, "controls.log"))
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}
