package main

import "context"

func obj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

var readOnly = map[string]any{"readOnlyHint": true, "openWorldHint": false}
var control = map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}

func (s *Server) tools() []tool {
	noArgs := obj(map[string]any{})
	cfg := s.cfg.Get()
	label := map[string]any{"type": "string", "maxLength": 40, "description": "Optional name, letters/digits/spaces and . , ! ? : ( ) + -"}
	pkg := map[string]any{"type": "string", "description": "Package name from list_apps, e.g. com.spotify.music"}
	return []tool{
		{
			Name: "phone_overview", Title: "Phone overview", group: "always", Annotations: readOnly, InputSchema: noArgs,
			Description: "Everything in one call: specs, live status (storage, RAM, battery, heat), network, the 10 biggest apps and Shizuku state. " +
				"Use first for 'what can my phone handle', 'can my phone run X', 'what suits my phone'.",
			handler: func(ctx context.Context, _ map[string]any) (any, error) { return s.overview(ctx), nil },
		},
		{
			Name: "get_specs", Title: "Phone specs", group: "specs", Annotations: readOnly, InputSchema: noArgs,
			Description: "Hardware and software: model, chip, CPU cores/clocks, GPU, RAM, storage size, display, Android/One UI version, security patch, kernel, cameras, sensors.",
			handler:     func(ctx context.Context, _ map[string]any) (any, error) { return s.specs(ctx), nil },
		},
		{
			Name: "get_live_status", Title: "Live status", group: "live", Annotations: readOnly, InputSchema: noArgs,
			Description: "Right now: free/used storage (plus Android's photos/videos/apps categories), free RAM, battery (%, health, temperature, charging, cycles if reported), thermal status and temperatures, uptime.",
			handler:     func(ctx context.Context, _ map[string]any) (any, error) { return s.live(ctx), nil },
		},
		{
			Name: "get_network", Title: "Network", group: "network", Annotations: readOnly, InputSchema: noArgs,
			Description: "Wi-Fi (name, band, link speed, signal), mobile network type (5G/LTE), data state, signal strength, Wi-Fi/Bluetooth on/off. Some fields are hidden by the user's settings.",
			handler:     func(ctx context.Context, _ map[string]any) (any, error) { return s.network(ctx), nil },
		},
		{
			Name: "list_apps", Title: "Installed apps and sizes", group: "apps", Annotations: readOnly,
			Description: "Installed apps with storage use (app, data, cache), biggest first. Needs Shizuku. Use for 'what's eating my storage'.",
			InputSchema: obj(map[string]any{
				"sort":           map[string]any{"type": "string", "enum": []string{"size", "name"}, "default": "size"},
				"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "default": 30},
				"include_system": map[string]any{"type": "boolean", "default": false, "description": "Also list preinstalled system apps"},
			}),
			handler: func(ctx context.Context, a map[string]any) (any, error) {
				sortBy, err := argEnum(a, "sort", "size", []string{"size", "name"})
				if err != nil {
					return nil, err
				}
				limit, err := argInt(a, "limit", 30, 1, 500)
				if err != nil {
					return nil, err
				}
				sys, _ := a["include_system"].(bool)
				return s.apps(ctx, sortBy, limit, sys)
			},
		},
		{
			Name: "get_android_features", Title: "Android feature list", group: "apps", Annotations: readOnly, InputSchema: noArgs,
			Description: "Hardware/software features Android reports (NFC, UWB, Vulkan level, OpenGL ES version, …). Needs Shizuku.",
			handler:     func(ctx context.Context, _ map[string]any) (any, error) { return s.features(ctx) },
		},
		{
			Name: "control_status", Title: "Controls and their state", group: "always", Annotations: readOnly, InputSchema: noArgs,
			Description: "Which controls are free / ask first / off, plus current brightness, volumes, Do Not Disturb, Wi-Fi and Bluetooth.",
			handler:     func(ctx context.Context, _ map[string]any) (any, error) { return s.controlStatus(ctx) },
		},
		{
			Name: "set_brightness", Title: "Set brightness", group: "control:brightness", Annotations: control,
			Description: "Set screen brightness in percent (turns auto brightness off), or auto: true. May need the user's approval on the phone.",
			InputSchema: obj(map[string]any{
				"percent": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
				"auto":    map[string]any{"type": "boolean"},
			}),
			handler: s.setBrightness,
		},
		{
			Name: "set_volume", Title: "Set volume", group: "control:volume", Annotations: control,
			Description: "Set a volume stream in percent. May need the user's approval on the phone.",
			InputSchema: obj(map[string]any{
				"stream":  map[string]any{"type": "string", "enum": volumeStreams, "default": "music"},
				"percent": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
			}, "percent"),
			handler: s.setVolume,
		},
		{
			Name: "set_flashlight", Title: "Flashlight", group: "control:flashlight", Annotations: control,
			Description: "Turn the flashlight on or off. May need the user's approval on the phone.",
			InputSchema: obj(map[string]any{"on": map[string]any{"type": "boolean"}}, "on"),
			handler:     s.setFlashlight,
		},
		{
			Name: "vibrate", Title: "Vibrate", group: "control:vibrate", Annotations: control,
			Description: "Vibrate the phone (e.g. to find it), 100-5000 ms, also in silent mode. May need the user's approval on the phone.",
			InputSchema: obj(map[string]any{"duration_ms": map[string]any{"type": "integer", "minimum": 100, "maximum": 5000, "default": 1000}}),
			handler:     s.vibrate,
		},
		{
			Name: "set_do_not_disturb", Title: "Do Not Disturb", group: "control:dnd", Annotations: control,
			Description: "Set Do Not Disturb: off, priority (only priority people/apps), alarms (only alarms), total_silence. Needs Shizuku; may need the user's approval.",
			InputSchema: obj(map[string]any{"mode": map[string]any{"type": "string", "enum": []string{"off", "priority", "alarms", "total_silence"}}}, "mode"),
			handler:     s.setDND,
		},
		{
			Name: "set_wifi", Title: "Wi-Fi on/off", group: "control:wifi", Annotations: control,
			Description: "Turn Wi-Fi on or off. Turning it off is refused unless mobile data is on, so this connector stays online. Needs Shizuku; may need the user's approval.",
			InputSchema: obj(map[string]any{"enabled": map[string]any{"type": "boolean"}}, "enabled"),
			handler:     s.setWifi,
		},
		{
			Name: "set_bluetooth", Title: "Bluetooth on/off", group: "control:bluetooth", Annotations: control,
			Description: "Turn Bluetooth on or off. Needs Shizuku; may need the user's approval.",
			InputSchema: obj(map[string]any{"enabled": map[string]any{"type": "boolean"}}, "enabled"),
			handler:     s.setBluetooth,
		},
		{
			Name: "list_phone_settings", Title: "What Claude can do on the phone", group: "always", Annotations: readOnly, InputSchema: noArgs,
			Description: "Lists every control and setting Claude can use on the phone, whether it works right now, its mode (free / ask / off), current values (screen timeout, auto-rotate, battery saver, location, NFC) and which Settings pages exist on this phone. Use for 'what can I turn on and off', 'what settings are there'.",
			handler:     s.listPhoneSettings,
		},
		{
			Name: "set_timer", Title: "Set a timer", group: "control:timer", Annotations: control,
			Description: "Start a timer on the phone, also while it is locked. Tries the Clock app first; if the Clock app doesn't take it, phone-mcp's own timer rings with a notification. The result says which one runs.",
			InputSchema: obj(map[string]any{
				"minutes": map[string]any{"type": "integer", "minimum": 0, "maximum": 1440},
				"seconds": map[string]any{"type": "integer", "minimum": 0, "maximum": 86400},
				"label":   label,
			}),
			handler: s.setTimer,
		},
		{
			Name: "list_timers", Title: "Running own timers", group: "control:timer", Annotations: readOnly, InputSchema: noArgs,
			Description: "phone-mcp's own (fallback) timers with remaining time. Clock-app timers are not listed.",
			handler:     s.listTimers,
		},
		{
			Name: "cancel_timer", Title: "Cancel an own timer", group: "control:timer", Annotations: control,
			Description: "Cancel one of phone-mcp's own timers by id from list_timers.",
			InputSchema: obj(map[string]any{"id": map[string]any{"type": "string"}}, "id"),
			handler:     s.cancelTimer,
		},
		{
			Name: "set_alarm", Title: "Set an alarm", group: "control:alarm", Annotations: control,
			Description: "Create an alarm in the phone's Clock app, optionally repeating on weekdays.",
			InputSchema: obj(map[string]any{
				"hour":   map[string]any{"type": "integer", "minimum": 0, "maximum": 23},
				"minute": map[string]any{"type": "integer", "minimum": 0, "maximum": 59},
				"days":   map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}}},
				"label":  label,
			}, "hour"),
			handler: s.setAlarm,
		},
		{
			Name: "open_app", Title: "Open an app", group: "control:open_app", Annotations: control,
			Description: "Open an installed app on the phone (the user sees it after unlocking).",
			InputSchema: obj(map[string]any{"package": pkg}, "package"),
			handler:     s.openApp,
		},
		{
			Name: "open_settings_page", Title: "Open a Settings page", group: "control:settings_page", Annotations: control,
			Description: "Open a Settings page on the phone; app_info and app_notifications also need package.",
			InputSchema: obj(map[string]any{
				"page":    map[string]any{"type": "string", "enum": settingsPageNames()},
				"package": pkg,
			}, "page"),
			handler: s.openSettingsPage,
		},
		{
			Name: "change_setting", Title: "Change a phone setting", group: "settings", Annotations: control,
			Description: "Change one of the allowed phone settings. screen_timeout takes 15s/30s/1m/2m/5m/10m, the others on/off. hotspot on/off uses the saved hotspot name and password; on is refused without mobile data. Needs Shizuku; may need the user's approval.",
			InputSchema: obj(map[string]any{
				"setting": map[string]any{"type": "string", "enum": enabledSettings(cfg)},
				"value":   map[string]any{"type": "string", "enum": []string{"on", "off", "15s", "30s", "1m", "2m", "5m", "10m"}},
			}, "setting", "value"),
			handler: s.changeSetting,
		},
	}
}
