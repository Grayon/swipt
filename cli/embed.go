package clidata

import "embed"

//go:embed locales/*/translation.json sideload/trust.js src/material-icons.ts package.json
var Assets embed.FS
