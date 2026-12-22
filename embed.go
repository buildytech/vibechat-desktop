// Package vibechat exposes embedded root artifacts shared by internal packages.
package vibechat

import _ "embed"

// DefaultManifestJSON is the declarative FactorY toolchains and runtimes manifest
// synced from buildytech/factory (toolchains.manifest.json).
//
//go:embed toolchains.manifest.json
var DefaultManifestJSON []byte
