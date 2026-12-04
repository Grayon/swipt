package clidata

import "embed"

//go:embed locales/*/translation.json sideload/trust.js package.json
var Assets embed.FS
