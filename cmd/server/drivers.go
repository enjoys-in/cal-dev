package main

import (
	"github.com/enjoys-in/cal-dev/internal/driver"

	// The drivers CALDEV_MODE can name. Import another one here to make it available.
	_ "github.com/enjoys-in/cal-dev/internal/driver/airsend"
	_ "github.com/enjoys-in/cal-dev/internal/driver/standalone"
)

// describeKeys says how MCP API keys are checked, for the startup log.
func describeKeys(k *driver.MCPKeys) string {
	switch {
	case k == nil || k.Check == nil:
		return "off"
	case k.Issue:
		return "issued and checked by CalDev (/api/mcp-keys)"
	case k.Cache:
		return "checked by the host system, cached briefly"
	default:
		return "checked by the host system"
	}
}
