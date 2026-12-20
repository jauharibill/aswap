package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/jauharibill/aswap/internal/config"
)

// autostartLabel names the launchd job that starts the proxy at login.
const autostartLabel = "com.github.jauharibill.aswap.serve"

// launchctlFn runs launchctl. A test swaps it to record the calls.
var launchctlFn = func(args ...string) error {
	out, err := exec.Command("launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// autostartGOOS is runtime.GOOS, swappable so the macOS path is tested
// everywhere.
var autostartGOOS = runtime.GOOS

func autostartPlistPath() string {
	return filepath.Join(userHomeDir(), "Library", "LaunchAgents", autostartLabel+".plist")
}

func userHomeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return os.Getenv("HOME")
}

func launchdDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// autostartPlist is the LaunchAgent that runs `aswap serve --daemon` at
// login. --daemon forks the proxy into its own session and exits, so
// AbandonProcessGroup keeps launchd from killing the proxy with it, and
// the usual pid file, log and --restart keep working.
func autostartPlist(exe string, args []string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>` + autostartLabel + `</string>
    <key>ProgramArguments</key>
    <array>
`)
	for _, a := range append([]string{exe, "serve", "--daemon"}, args...) {
		b.WriteString("        <string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString(`    </array>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key>
        <string>` + xmlEscape(autostartPath(exe)) + `</string>
        <key>ASWAP_NO_UPDATE_CHECK</key>
        <string>1</string>
`)
	if h := os.Getenv("ASWAP_HOME"); h != "" {
		b.WriteString("        <key>ASWAP_HOME</key>\n        <string>" + xmlEscape(h) + "</string>\n")
	}
	b.WriteString(`    </dict>
    <key>RunAtLoad</key>
    <true/>
    <key>AbandonProcessGroup</key>
    <true/>
    <key>StandardOutPath</key>
    <string>` + xmlEscape(filepath.Join(config.Home(), "autostart.log")) + `</string>
    <key>StandardErrorPath</key>
    <string>` + xmlEscape(filepath.Join(config.Home(), "autostart.log")) + `</string>
</dict>
</plist>
`)
	return b.String()
}

// autostartPath is the PATH the login job gets: launchd starts with a bare
// one, and the proxy may need claude or other tools next to aswap.
func autostartPath(exe string) string {
	dirs := []string{filepath.Dir(exe)}
	home := userHomeDir()
	for _, d := range []string{
		filepath.Join(home, ".local", "bin"), filepath.Join(home, "go", "bin"),
		"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin",
	} {
		if d != dirs[0] {
			dirs = append(dirs, d)
		}
	}
	return strings.Join(dirs, ":")
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func autostartInstalled() bool {
	_, err := os.Stat(autostartPlistPath())
	return err == nil
}

// autostartLine is the one-line summary `serve --status` prints.
func autostartLine() string {
	if autostartGOOS != "darwin" {
		return "autostart off (only on macOS)"
	}
	if autostartInstalled() {
		return "autostart on (" + shortenHomePath(autostartPlistPath()) + ")"
	}
	return "autostart off (aswap serve --autostart on)"
}

// cmdAutostart handles `aswap serve --autostart [on|off|status]`.
func cmdAutostart(action string, args []string) (int, error) {
	switch action {
	case "", "status":
		fmt.Println("aswap serve:", autostartLine())
		return 0, nil
	case "on", "off":
	default:
		return 2, fmt.Errorf("usage: aswap serve --autostart on|off|status [--addr host:port]")
	}
	if autostartGOOS != "darwin" {
		return 1, errors.New("--autostart sets up a macOS LaunchAgent; on Linux use a systemd user unit running `aswap serve`")
	}
	path := autostartPlistPath()
	// Unload any previous job first; it is fine if none was loaded.
	_ = launchctlFn("bootout", launchdDomain()+"/"+autostartLabel)
	if action == "off" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 1, err
		}
		fmt.Println("aswap serve: autostart off; the running proxy keeps running (aswap serve --stop)")
		return 0, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return 1, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 1, err
	}
	if err := os.MkdirAll(config.Home(), 0o700); err != nil {
		return 1, err
	}
	if err := os.WriteFile(path, []byte(autostartPlist(exe, args)), 0o644); err != nil {
		return 1, err
	}
	// Loading runs the job once now (RunAtLoad); with a proxy already up
	// that start only reports "already running" in autostart.log.
	if err := launchctlFn("bootstrap", launchdDomain(), path); err != nil {
		return 1, err
	}
	fmt.Printf("aswap serve: autostart on\n  job    %s\n  runs   %s serve --daemon%s at every login\n  log    %s\n  off    aswap serve --autostart off\n",
		shortenHomePath(path), shortenHomePath(exe), joinArgs(args), shortenHomePath(filepath.Join(config.Home(), "autostart.log")))
	return 0, nil
}

func joinArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return " " + strings.Join(args, " ")
}
