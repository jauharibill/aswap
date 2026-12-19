package main

import (
	"fmt"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/telemetry"
)

var telemetryUsage = `usage: aswap telemetry on | off | status

Anonymous usage pings, on by default. While on, aswap sends at most one
ping per hour — when you start a tool (aswap run, codex or opencode) and
when you check for updates — to https://aswap.bill.web.id/ping. The
whole payload is the aswap version, the platform, and a random install
id aswap keeps in ~/.aswap/config.json. Nothing else: no keys, no model
names, no requests, no account or machine names.

  aswap telemetry on      start pinging (or say so explicitly)
  aswap telemetry off     stop pinging
  aswap telemetry status  say where the pings go and whether it is on

A fresh install is counted from the first run; "aswap telemetry off" is
the only way to stop being counted.`

func cmdTelemetry(cfg *config.Config, args []string) (int, error) {
	if len(args) > 1 || (len(args) == 1 && (args[0] == "--help" || args[0] == "help")) {
		fmt.Print(telemetryUsage)
		return 0, nil
	}
	if len(args) == 0 {
		telemetryStatus(cfg)
		fmt.Print("\n")
		fmt.Print(telemetryUsage)
		return 0, nil
	}
	switch args[0] {
	case "on":
		telemetry.SetTelemetry(cfg, true)
		if cfg.InstallID == "" {
			cfg.InstallID = telemetry.NewID()
		}
		if err := cfg.Save(); err != nil {
			return 1, err
		}
		fmt.Printf("aswap telemetry: on\n  install id %s\n  pings to   https://aswap.bill.web.id/ping\n", cfg.InstallID)
	case "off":
		telemetry.SetTelemetry(cfg, false)
		if err := cfg.Save(); err != nil {
			return 1, err
		}
		fmt.Println("aswap telemetry: off; pings stopped")
	case "status":
		telemetryStatus(cfg)
	default:
		return 2, fmt.Errorf("unknown telemetry action %q\n%s", args[0], telemetryUsage)
	}
	return 0, nil
}

func telemetryStatus(cfg *config.Config) {
	if !telemetry.On(cfg) {
		fmt.Println("aswap telemetry: off (no data is sent; `aswap telemetry on` to count this machine)")
		return
	}
	kind := "on (default)"
	if cfg != nil && cfg.Telemetry != nil {
		kind = "on (set explicitly)"
	}
	fmt.Printf("aswap telemetry: %s, at most one ping per hour to https://aswap.bill.web.id/ping\n", kind)
}
