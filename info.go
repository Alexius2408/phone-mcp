package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const termuxTimeout = 12 * time.Second

func (s *Server) readFile(path string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.root, path))
	return string(b), err
}

// ---------- getprop ----------

var propLine = regexp.MustCompile(`^\[([^\]]+)\]: \[(.*)\]$`)

func parseGetprop(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if mm := propLine.FindStringSubmatch(strings.TrimSpace(l)); mm != nil {
			m[mm[1]] = mm[2]
		}
	}
	return m
}

func (s *Server) props(ctx context.Context) map[string]string {
	out, err := s.run.Run(ctx, termuxTimeout, "/system/bin/getprop")
	if err != nil {
		return map[string]string{}
	}
	return parseGetprop(string(out))
}

func firstProp(p map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(p[k]); v != "" {
			return v
		}
	}
	return ""
}

func putIf(m map[string]any, k string, v any) {
	switch x := v.(type) {
	case string:
		if x == "" {
			return
		}
	case nil:
		return
	}
	m[k] = v
}

// oneUI turns Samsung's "80000" into "8.0".
func oneUI(raw string) string {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 10000 {
		return raw
	}
	major, minor := n/10000, (n%10000)/100
	return fmt.Sprintf("%d.%d", major, minor)
}

// ---------- /proc and /sys ----------

func parseMeminfo(s string) map[string]uint64 {
	m := map[string]uint64{}
	for _, l := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseUint(f[0], 10, 64)
		if err == nil {
			m[strings.TrimSpace(k)] = n * 1024 // kB → bytes
		}
	}
	return m
}

func gb(b uint64) float64 { return math.Round(float64(b)/1e8) / 10 } // decimal GB, 1 digit

// parseCPURange turns "0-7" or "0-3,5" into the list of CPU numbers.
func parseCPURange(s string) []int {
	var out []int
	for _, part := range strings.Split(strings.TrimSpace(s), ",") {
		a, b, isRange := strings.Cut(part, "-")
		lo, err := strconv.Atoi(a)
		if err != nil {
			continue
		}
		hi := lo
		if isRange {
			if hi, err = strconv.Atoi(b); err != nil {
				continue
			}
		}
		for i := lo; i <= hi && i < 1024; i++ {
			out = append(out, i)
		}
	}
	return out
}

func (s *Server) cpuInfo() map[string]any {
	res := map[string]any{}
	present, err := s.readFile("/sys/devices/system/cpu/present")
	if err != nil {
		return res
	}
	cpus := parseCPURange(present)
	res["cores"] = len(cpus)
	clusters := map[int]int{} // max MHz → core count
	for _, c := range cpus {
		raw, err := s.readFile(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/cpufreq/cpuinfo_max_freq", c))
		if err != nil {
			continue
		}
		khz, err := strconv.Atoi(strings.TrimSpace(raw))
		if err == nil {
			clusters[khz/1000]++
		}
	}
	if len(clusters) > 0 {
		var freqs []int
		for f := range clusters {
			freqs = append(freqs, f)
		}
		sort.Sort(sort.Reverse(sort.IntSlice(freqs)))
		var list []string
		for _, f := range freqs {
			list = append(list, fmt.Sprintf("%d× up to %.2f GHz", clusters[f], float64(f)/1000))
		}
		res["clusters"] = list
	}
	return res
}

// ---------- Termux:API helpers ----------

func (s *Server) termuxJSON(ctx context.Context, v any, name string, args ...string) error {
	out, err := s.run.Run(ctx, termuxTimeout, name, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("%s returned no data (is the Termux:API app installed and allowed?)", name)
	}
	return nil
}

func pick(src map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := src[k]; ok && v != nil && v != "" {
			out[k] = v
		}
	}
	return out
}

// ---------- specs ----------

func (s *Server) specs(ctx context.Context) map[string]any {
	p := s.props(ctx)
	out := map[string]any{}

	dev := map[string]any{}
	putIf(dev, "manufacturer", firstProp(p, "ro.product.manufacturer", "ro.product.vendor.manufacturer"))
	putIf(dev, "brand", firstProp(p, "ro.product.brand"))
	putIf(dev, "marketing_name", firstProp(p, "ro.product.marketname", "ro.product.vendor.marketname", "ro.config.marketing_name"))
	putIf(dev, "model", firstProp(p, "ro.product.model", "ro.product.vendor.model"))
	putIf(dev, "device", firstProp(p, "ro.product.device", "ro.product.vendor.device"))
	putIf(dev, "first_api_level", firstProp(p, "ro.product.first_api_level"))
	out["device"] = dev

	sw := map[string]any{}
	putIf(sw, "android", firstProp(p, "ro.build.version.release"))
	putIf(sw, "sdk", firstProp(p, "ro.build.version.sdk"))
	if v := firstProp(p, "ro.build.version.oneui"); v != "" {
		sw["one_ui"] = oneUI(v)
	}
	putIf(sw, "security_patch", firstProp(p, "ro.build.version.security_patch"))
	putIf(sw, "build", firstProp(p, "ro.build.display.id"))
	putIf(sw, "build_date", firstProp(p, "ro.build.date"))
	if k, err := s.readFile("/proc/version"); err == nil {
		f := strings.Fields(k)
		if len(f) >= 3 {
			sw["kernel"] = f[2]
		}
	}
	out["software"] = sw

	chip := map[string]any{}
	putIf(chip, "soc_manufacturer", firstProp(p, "ro.soc.manufacturer"))
	putIf(chip, "soc_model", firstProp(p, "ro.soc.model"))
	putIf(chip, "platform", firstProp(p, "ro.board.platform", "ro.hardware.chipname", "ro.hardware"))
	putIf(chip, "abis", firstProp(p, "ro.product.cpu.abilist"))
	for k, v := range s.cpuInfo() {
		chip["cpu_"+k] = v
	}
	out["chip"] = chip

	if mi, err := s.readFile("/proc/meminfo"); err == nil {
		m := parseMeminfo(mi)
		out["ram_gb"] = gb(m["MemTotal"])
		if m["SwapTotal"] > 0 {
			out["swap_gb"] = gb(m["SwapTotal"])
		}
	}

	if total, _, err := s.statfs("/data"); err == nil {
		out["internal_storage_gb"] = gb(total)
	}

	out["cameras"] = s.cameras(ctx)
	out["sensors"] = s.sensors(ctx)

	// Extras that need Shizuku
	extra := map[string]any{}
	if d, err := s.display(ctx); err == nil {
		extra["display"] = d
	}
	if g, err := s.gpu(ctx); err == nil && g != "" {
		extra["gpu"] = g
	}
	if len(extra) > 0 {
		for k, v := range extra {
			out[k] = v
		}
	} else {
		out["display_and_gpu"] = "unavailable: " + errNoShizuku.Error()
	}
	return out
}

func (s *Server) cameras(ctx context.Context) any {
	var cams []map[string]any
	if err := s.termuxJSON(ctx, &cams, "termux-camera-info"); err != nil {
		return "unavailable: " + err.Error()
	}
	var out []map[string]any
	for _, c := range cams {
		e := pick(c, "id", "facing", "focal_lengths", "capabilities")
		if sizes, ok := c["jpeg_output_sizes"].([]any); ok {
			best := 0.0
			bestStr := ""
			for _, sz := range sizes {
				m, _ := sz.(map[string]any)
				w, _ := m["width"].(float64)
				h, _ := m["height"].(float64)
				if w*h > best {
					best, bestStr = w*h, fmt.Sprintf("%.0fx%.0f", w, h)
				}
			}
			if best > 0 {
				e["max_photo"] = bestStr
				e["max_megapixels"] = math.Round(best/1e5) / 10
			}
		}
		out = append(out, e)
	}
	return out
}

func (s *Server) sensors(ctx context.Context) any {
	var res struct {
		Sensors []string `json:"sensors"`
	}
	if err := s.termuxJSON(ctx, &res, "termux-sensor", "-l"); err != nil {
		return "unavailable: " + err.Error()
	}
	return map[string]any{"count": len(res.Sensors), "names": res.Sensors}
}

var (
	wmSize    = regexp.MustCompile(`Physical size: (\d+x\d+)`)
	wmDensity = regexp.MustCompile(`Physical density: (\d+)`)
	fpsRe     = regexp.MustCompile(`fps=([0-9.]+)`)
)

func (s *Server) display(ctx context.Context) (map[string]any, error) {
	out, err := s.rish(ctx, "wm size; wm density; dumpsys display | grep -o 'fps=[0-9.]*' | sort -u")
	if err != nil {
		return nil, err
	}
	d := map[string]any{}
	if m := wmSize.FindStringSubmatch(out); m != nil {
		d["resolution"] = m[1]
	}
	if m := wmDensity.FindStringSubmatch(out); m != nil {
		d["density_dpi"] = m[1]
	}
	seen := map[int]bool{}
	var rates []int
	for _, m := range fpsRe.FindAllStringSubmatch(out, -1) {
		f, _ := strconv.ParseFloat(m[1], 64)
		r := int(math.Round(f))
		if r > 0 && !seen[r] {
			seen[r] = true
			rates = append(rates, r)
		}
	}
	sort.Ints(rates)
	if len(rates) > 0 {
		d["refresh_rates_hz"] = rates
	}
	return d, nil
}

var glesRe = regexp.MustCompile(`GLES: ([^\n]+)`)

func (s *Server) gpu(ctx context.Context) (string, error) {
	out, err := s.rish(ctx, "dumpsys SurfaceFlinger | grep -m1 GLES:")
	if err != nil {
		return "", err
	}
	if m := glesRe.FindStringSubmatch(out); m != nil {
		return strings.TrimSpace(m[1]), nil
	}
	return "", nil
}

// ---------- live status ----------

func (s *Server) live(ctx context.Context) map[string]any {
	out := map[string]any{}

	storage := map[string]any{}
	for name, path := range map[string]string{"internal": "/data", "shared": "/storage/emulated/0"} {
		total, free, err := s.statfs(path)
		if err != nil || total == 0 {
			continue
		}
		storage[name] = map[string]any{
			"total_gb":     gb(total),
			"free_gb":      gb(free),
			"used_gb":      gb(total - free),
			"used_percent": math.Round(float64(total-free)/float64(total)*1000) / 10,
		}
	}
	if cats, err := s.storageCategories(ctx); err == nil && len(cats) > 0 {
		storage["by_category_gb"] = cats
	}
	out["storage"] = storage

	if mi, err := s.readFile("/proc/meminfo"); err == nil {
		m := parseMeminfo(mi)
		ram := map[string]any{"total_gb": gb(m["MemTotal"]), "available_gb": gb(m["MemAvailable"])}
		if m["SwapTotal"] > 0 {
			ram["swap_total_gb"], ram["swap_free_gb"] = gb(m["SwapTotal"]), gb(m["SwapFree"])
		}
		out["ram"] = ram
	}

	var bat map[string]any
	if err := s.termuxJSON(ctx, &bat, "termux-battery-status"); err != nil {
		out["battery"] = "unavailable: " + err.Error()
	} else {
		b := pick(bat, "percentage", "status", "plugged", "health", "temperature", "voltage", "current", "current_average", "technology", "cycle", "charge_counter", "energy")
		if t, ok := b["temperature"]; ok {
			b["temperature_c"] = t
			delete(b, "temperature")
		}
		out["battery"] = b
	}

	if th, err := s.thermal(ctx); err == nil {
		out["thermal"] = th
	} else {
		out["thermal"] = "unavailable: " + err.Error()
	}

	if up, err := s.readFile("/proc/uptime"); err == nil {
		if f := strings.Fields(up); len(f) > 0 {
			if sec, err := strconv.ParseFloat(f[0], 64); err == nil {
				out["uptime"] = (time.Duration(sec) * time.Second).Round(time.Minute).String()
			}
		}
	}
	return out
}

var (
	thermalStatusRe = regexp.MustCompile(`Thermal Status: (\d+)`)
	tempRe          = regexp.MustCompile(`Temperature\{mValue=([-0-9.]+), mType=(-?\d+), mName=([^,]+), mStatus=(\d+)\}`)
)

var thermalStatusNames = []string{"none", "light", "moderate", "severe", "critical", "emergency", "shutdown"}
var tempTypes = map[string]string{"0": "cpu", "1": "gpu", "2": "battery", "3": "skin", "4": "usb_port", "5": "power_amplifier", "6": "bcl_voltage", "7": "bcl_current", "8": "bcl_percentage", "9": "npu", "10": "tpu", "11": "display", "12": "modem", "13": "soc", "14": "wifi", "15": "camera", "16": "flashlight", "17": "speaker", "18": "ambient", "19": "pogo"}

func parseThermal(out string) map[string]any {
	res := map[string]any{}
	if m := thermalStatusRe.FindStringSubmatch(out); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 0 && n < len(thermalStatusNames) {
			res["status"] = thermalStatusNames[n]
		}
	}
	// "Current temperatures from HAL" comes first; keep the first value per name
	seen := map[string]bool{}
	var temps []map[string]any
	for _, m := range tempRe.FindAllStringSubmatch(out, -1) {
		if seen[m[3]] {
			continue
		}
		seen[m[3]] = true
		v, _ := strconv.ParseFloat(m[1], 64)
		typ := tempTypes[m[2]]
		if typ == "" {
			typ = "other"
		}
		temps = append(temps, map[string]any{"name": m[3], "type": typ, "celsius": math.Round(v*10) / 10})
	}
	if len(temps) > 0 {
		res["temperatures"] = temps
	}
	return res
}

func (s *Server) thermal(ctx context.Context) (map[string]any, error) {
	out, err := s.rish(ctx, "dumpsys thermalservice")
	if err != nil {
		return nil, err
	}
	return parseThermal(out), nil
}

// ---------- network ----------

func (s *Server) network(ctx context.Context) map[string]any {
	cfg := s.cfg.Get()
	out := map[string]any{}

	var wifi map[string]any
	if err := s.termuxJSON(ctx, &wifi, "termux-wifi-connectioninfo"); err != nil {
		out["wifi"] = "unavailable: " + err.Error()
	} else {
		w := pick(wifi, "ssid", "ssid_hidden", "frequency_mhz", "link_speed_mbps", "rssi", "supplicant_state")
		if f, ok := wifi["frequency_mhz"].(float64); ok {
			switch {
			case f >= 5925:
				w["band"] = "6 GHz"
			case f >= 4900:
				w["band"] = "5 GHz"
			case f > 0:
				w["band"] = "2.4 GHz"
			}
		}
		if !cfg.HideAddresses {
			for k, v := range pick(wifi, "ip", "mac_address", "bssid") {
				w[k] = v
			}
		}
		out["wifi"] = w
	}

	var tel map[string]any
	if err := s.termuxJSON(ctx, &tel, "termux-telephony-deviceinfo"); err != nil {
		out["mobile"] = "unavailable: " + err.Error()
	} else {
		m := pick(tel, "data_enabled", "data_state", "data_activity", "network_type", "network_roaming", "phone_type", "phone_count", "sim_state", "network_country_iso", "sim_country_iso")
		if !cfg.HideCarrier {
			for k, v := range pick(tel, "network_operator", "network_operator_name", "sim_operator", "sim_operator_name") {
				m[k] = v
			}
		}
		if !cfg.HideIDs {
			for k, v := range pick(tel, "device_id", "sim_serial_number", "sim_subscriber_id", "device_software_version") {
				m[k] = v
			}
		}
		out["mobile"] = m
	}

	// Signal strength only. Cell IDs, area codes and PCI are never passed on,
	// because they can locate the phone.
	var cells []map[string]any
	if err := s.termuxJSON(ctx, &cells, "termux-telephony-cellinfo"); err == nil {
		var sig []map[string]any
		for _, c := range cells {
			if r, _ := c["registered"].(bool); r {
				sig = append(sig, pick(c, "type", "dbm", "level", "asu"))
			}
		}
		if len(sig) > 0 {
			out["mobile_signal"] = sig
		}
	}

	if v, err := s.shellValues(ctx, [][2]string{{"wifi", "settings get global wifi_on"}, {"bluetooth", "settings get global bluetooth_on"}}); err == nil {
		if x, ok := v["wifi"]; ok && x != "" {
			out["wifi_on"] = x != "0"
		}
		if x, ok := v["bluetooth"]; ok && x != "" {
			out["bluetooth_on"] = x != "0"
		}
	}
	if cfg.HideAddresses || cfg.HideCarrier || cfg.HideIDs {
		var hidden []string
		if cfg.HideAddresses {
			hidden = append(hidden, "IP/MAC/BSSID")
		}
		if cfg.HideCarrier {
			hidden = append(hidden, "carrier")
		}
		if cfg.HideIDs {
			hidden = append(hidden, "IMEI/SIM IDs")
		}
		out["hidden_on_purpose"] = strings.Join(hidden, ", ")
	}
	return out
}

// ---------- apps (Shizuku) ----------

type appSize struct {
	Package string  `json:"package"`
	User    bool    `json:"user_installed"`
	AppMB   float64 `json:"app_mb"`
	DataMB  float64 `json:"data_mb"`
	CacheMB float64 `json:"cache_mb"`
	TotalMB float64 `json:"total_mb"`
}

type diskstats struct {
	packages         []string
	app, data, cache []float64
	categories       map[string]float64 // bytes
}

var dsArray = regexp.MustCompile(`(?m)^(Package Names|App Sizes|App Data Sizes|Cache Sizes): \[(.*)\]\s*$`)
var dsCat = regexp.MustCompile(`(?m)^(App Size|App Data Size|App Cache Size|Photos Size|Videos Size|Audio Size|Downloads Size|System Size|Other Size): (\d+)\s*$`)

func parseDiskstats(out string) diskstats {
	d := diskstats{categories: map[string]float64{}}
	for _, m := range dsArray.FindAllStringSubmatch(out, -1) {
		raw := "[" + m[2] + "]"
		switch m[1] {
		case "Package Names":
			_ = json.Unmarshal([]byte(raw), &d.packages)
		case "App Sizes":
			_ = json.Unmarshal([]byte(raw), &d.app)
		case "App Data Sizes":
			_ = json.Unmarshal([]byte(raw), &d.data)
		case "Cache Sizes":
			_ = json.Unmarshal([]byte(raw), &d.cache)
		}
	}
	for _, m := range dsCat.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.ParseFloat(m[2], 64)
		d.categories[m[1]] = n
	}
	return d
}

func mb(b float64) float64 { return math.Round(b/1e5) / 10 }

func (s *Server) storageCategories(ctx context.Context) (map[string]float64, error) {
	out, err := s.rish(ctx, "dumpsys diskstats")
	if err != nil {
		return nil, err
	}
	d := parseDiskstats(out)
	res := map[string]float64{}
	for k, v := range d.categories {
		res[strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(k, " Size"), " ", "_"))] = math.Round(v/1e8) / 10
	}
	return res, nil
}

func (s *Server) apps(ctx context.Context, sortBy string, limit int, includeSystem bool) (map[string]any, error) {
	ds, err := s.rish(ctx, "dumpsys diskstats")
	if err != nil {
		return nil, err
	}
	user := map[string]bool{}
	if pl, err := s.rish(ctx, "pm list packages -3"); err == nil {
		for _, l := range strings.Split(pl, "\n") {
			if p, ok := strings.CutPrefix(strings.TrimSpace(l), "package:"); ok {
				user[p] = true
			}
		}
	}
	d := parseDiskstats(ds)
	var list []appSize
	at := func(a []float64, i int) float64 {
		if i < len(a) {
			return a[i]
		}
		return 0
	}
	for i, p := range d.packages {
		if !includeSystem && len(user) > 0 && !user[p] {
			continue
		}
		a, dt, c := at(d.app, i), at(d.data, i), at(d.cache, i)
		list = append(list, appSize{Package: p, User: user[p], AppMB: mb(a), DataMB: mb(dt), CacheMB: mb(c), TotalMB: mb(a + dt)})
	}
	// apps without a size entry yet (installed after Android's last calculation)
	if len(user) > 0 {
		have := map[string]bool{}
		for _, p := range d.packages {
			have[p] = true
		}
		for p := range user {
			if !have[p] {
				list = append(list, appSize{Package: p, User: true})
			}
		}
	}
	if sortBy == "name" {
		sort.Slice(list, func(i, j int) bool { return list[i].Package < list[j].Package })
	} else {
		sort.Slice(list, func(i, j int) bool { return list[i].TotalMB > list[j].TotalMB })
	}
	total := len(list)
	if len(list) > limit {
		list = list[:limit]
	}
	return map[string]any{
		"apps_total": total,
		"shown":      len(list),
		"apps":       list,
		"note":       "Sizes come from Android's own storage calculation (dumpsys diskstats, refreshed about once a day). total_mb = app + data (cache is part of data). Names are package names.",
	}, nil
}

func (s *Server) features(ctx context.Context) (map[string]any, error) {
	out, err := s.rish(ctx, "pm list features")
	if err != nil {
		return nil, err
	}
	var feats []string
	gles := ""
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if f, ok := strings.CutPrefix(l, "feature:"); ok {
			if g, ok := strings.CutPrefix(f, "reqGlEsVersion="); ok {
				gles = g
				continue
			}
			feats = append(feats, f)
		}
	}
	sort.Strings(feats)
	res := map[string]any{"count": len(feats), "features": feats}
	if gles != "" {
		if n, err := strconv.ParseInt(strings.TrimPrefix(gles, "0x"), 16, 64); err == nil {
			res["opengl_es"] = fmt.Sprintf("%d.%d", n>>16, n&0xffff)
		}
	}
	return res, nil
}

// ---------- overview ----------

func (s *Server) overview(ctx context.Context) map[string]any {
	cfg := s.cfg.Get()
	out := map[string]any{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	add := func(k string, f func() any) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := f()
			mu.Lock()
			out[k] = v
			mu.Unlock()
		}()
	}
	if cfg.ShowSpecs {
		add("specs", func() any { return s.specs(ctx) })
	}
	if cfg.ShowLive {
		add("live", func() any { return s.live(ctx) })
	}
	if cfg.ShowNetwork {
		add("network", func() any { return s.network(ctx) })
	}
	if cfg.ShowApps {
		add("biggest_apps", func() any {
			a, err := s.apps(ctx, "size", 10, false)
			if err != nil {
				return "unavailable: " + err.Error()
			}
			return a
		})
	}
	add("shizuku", func() any { return s.shizukuStatus(ctx) })
	wg.Wait()
	return out
}
