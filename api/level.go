package api

import (
	_ "embed"
	"encoding/json"
)

//go:embed package.json
var manifest []byte

// TODO: at the next stable release, raise oldestAPILevel to apiLevel, then remove what only the earlier levels need:
//   - api/*.d.ts: delete the @available apiLevel annotations, and merge defineAction's stream into run as an async generator.
//   - internal/proto: delete the reserved fields and renumber the rest.
//   - internal/api: delete unversionedLevel and reject requests without swipt-api-level.
//   - internal/automation/runtime: delete the renamed specifiers of the iOS modules from extension.ts.
//   - internal/automation: delete the manifests without platforms from manifest.go.
var Level, OldestLevel, MinimumIOSVersion, MinimumAndroidSDK, PeerDependencies = func() (int64, int64, int, int, map[string]string) {
	var fields struct {
		APILevel          int64             `json:"apiLevel"`
		OldestAPILevel    int64             `json:"oldestAPILevel"`
		MinimumIOSVersion int               `json:"minimumIOSVersion"`
		MinimumAndroidSDK int               `json:"minimumAndroidSDK"`
		PeerDependencies  map[string]string `json:"peerDependencies"`
	}
	if err := json.Unmarshal(manifest, &fields); err != nil {
		panic(err)
	}
	return fields.APILevel, fields.OldestAPILevel, fields.MinimumIOSVersion, fields.MinimumAndroidSDK, fields.PeerDependencies
}()
