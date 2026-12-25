// Package version is CalDev's release version: the only place to bump it. It is reported in the
// Server header, /health, outgoing User-Agent headers and the MCP server info. Add a matching
// entry at the top of CHANGELOG.md with every bump.
package version

// Version is CalDev's semantic version.
const Version = "1.5.0"

// UserAgent identifies CalDev in outgoing HTTP requests.
const UserAgent = "CalDev/" + Version
