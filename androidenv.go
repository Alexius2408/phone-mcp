package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Termux tools (termux-*, am, rish) need Android's variables. A service can be
// started without them; then they are copied from another Termux process.
var androidVars = []string{"ANDROID_DATA", "ANDROID_ROOT", "ANDROID_ART_ROOT", "ANDROID_I18N_ROOT", "ANDROID_TZDATA_ROOT",
	"ANDROID_RUNTIME_ROOT", "ANDROID_ASSETS", "ANDROID_STORAGE", "EXTERNAL_STORAGE", "BOOTCLASSPATH",
	"DEX2OATBOOTCLASSPATH", "SYSTEMSERVERCLASSPATH", "STANDALONE_SYSTEMSERVER_JARS", "PREFIX", "LD_PRELOAD"}

// androidEnv fills missing Android variables from another process of the
// same app (Termux) that has them, e.g. the running phone-terminal server.
func androidEnv(env []string) []string {
	have := map[string]bool{}
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			have[kv[:i]] = true
		}
	}
	if have["BOOTCLASSPATH"] && have["ANDROID_DATA"] && have["ANDROID_ROOT"] {
		return env
	}
	donor := findDonorEnv()
	for _, k := range androidVars {
		if have[k] {
			continue
		}
		if v, ok := donor[k]; ok {
			env = append(env, k+"="+v)
			have[k] = true
		}
	}
	for k, v := range map[string]string{"ANDROID_DATA": "/data", "ANDROID_ROOT": "/system",
		"ANDROID_ART_ROOT": "/apex/com.android.art", "ANDROID_I18N_ROOT": "/apex/com.android.i18n",
		"ANDROID_TZDATA_ROOT": "/apex/com.android.tzdata", "PREFIX": termuxPrefix()} {
		if !have[k] {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func findDonorEnv() map[string]string {
	ents, _ := os.ReadDir("/proc")
	uid := os.Getuid()
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		st, err := os.Stat(filepath.Join("/proc", e.Name()))
		if err != nil {
			continue
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != uid {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err != nil || !bytes.Contains(b, []byte("BOOTCLASSPATH=")) {
			continue
		}
		m := map[string]string{}
		for _, kv := range bytes.Split(b, []byte{0}) {
			if i := bytes.IndexByte(kv, '='); i > 0 {
				m[string(kv[:i])] = string(kv[i+1:])
			}
		}
		return m
	}
	return map[string]string{}
}

func termuxPrefix() string {
	if p := os.Getenv("PREFIX"); p != "" {
		return p
	}
	return "/data/data/com.termux/files/usr"
}
