package main

import (
	"os"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

// fakeLaunchd points the LaunchAgent at a temp home and records launchctl.
func fakeLaunchd(t *testing.T) *[]string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	tmpHome(t)
	var calls []string
	oldFn, oldOS := launchctlFn, autostartGOOS
	launchctlFn = func(args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}
	autostartGOOS = "darwin"
	t.Cleanup(func() { launchctlFn, autostartGOOS = oldFn, oldOS })
	return &calls
}

func TestAutostartOnWritesAndLoadsAgent(t *testing.T) {
	calls := fakeLaunchd(t)
	cfg := defaultConfig()
	out := captureStdout(t, func() {
		if rc, err := cmdServe(cfg, []string{"--autostart", "on", "--addr", "127.0.0.1:9000"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "autostart on") {
		t.Fatalf("out: %s", out)
	}
	b, err := os.ReadFile(autostartPlistPath())
	if err != nil {
		t.Fatal(err)
	}
	plist := string(b)
	for _, want := range []string{
		"<string>" + autostartLabel + "</string>",
		"<string>serve</string>", "<string>--daemon</string>",
		"<string>--addr</string>", "<string>127.0.0.1:9000</string>",
		"<key>RunAtLoad</key>", "<key>AbandonProcessGroup</key>",
		"<string>" + config.Home() + "</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist lacks %q:\n%s", want, plist)
		}
	}
	if len(*calls) != 2 || !strings.HasPrefix((*calls)[0], "bootout ") || !strings.HasPrefix((*calls)[1], "bootstrap ") {
		t.Fatalf("launchctl calls = %q", *calls)
	}
	if !strings.Contains(autostartLine(), "autostart on") {
		t.Fatalf("line = %q", autostartLine())
	}
}

func TestAutostartOffRemovesAgent(t *testing.T) {
	calls := fakeLaunchd(t)
	cfg := defaultConfig()
	captureStdout(t, func() {
		if rc, err := cmdServe(cfg, []string{"--autostart=on"}); rc != 0 || err != nil {
			t.Fatalf("on: rc=%d err=%v", rc, err)
		}
		if rc, err := cmdServe(cfg, []string{"--autostart", "off"}); rc != 0 || err != nil {
			t.Fatalf("off: rc=%d err=%v", rc, err)
		}
	})
	if autostartInstalled() {
		t.Fatal("plist survived --autostart off")
	}
	if last := (*calls)[len(*calls)-1]; !strings.HasPrefix(last, "bootout ") {
		t.Fatalf("last launchctl call = %q", last)
	}
	out := captureStdout(t, func() {
		if rc, err := cmdServe(cfg, []string{"--autostart"}); rc != 0 || err != nil {
			t.Fatalf("status: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "autostart off") {
		t.Fatalf("status: %s", out)
	}
}

func TestAutostartRejectsUnknownAction(t *testing.T) {
	fakeLaunchd(t)
	if rc, err := cmdServe(defaultConfig(), []string{"--autostart", "maybe"}); err == nil || rc != 2 {
		t.Fatalf("rc=%d err=%v", rc, err)
	}
}

func TestStatusShowsAutostart(t *testing.T) {
	fakeLaunchd(t)
	out := captureStdout(t, func() {
		if rc, err := cmdServe(defaultConfig(), []string{"--status"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "not running") || !strings.Contains(out, "autostart off") {
		t.Fatalf("status: %s", out)
	}
}
