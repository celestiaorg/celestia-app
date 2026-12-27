package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The .env file holds the Grafana password, so only the owner may read it,
// also when the file is already there with a wider mode.
func TestStageObservabilityPayloadEnvFileMode(t *testing.T) {
	for _, existing := range []bool{false, true} {
		src := t.TempDir()
		payload := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(src, "docker"), 0o755))
		for _, script := range []string{"install_metrics.sh", "start_metrics.sh"} {
			require.NoError(t, os.WriteFile(filepath.Join(src, script), nil, 0o755))
		}
		if existing {
			path := filepath.Join(src, "docker", ".env")
			require.NoError(t, os.WriteFile(path, []byte("GRAFANA_PASSWORD=old\n"), 0o644))
			require.NoError(t, os.Chmod(path, 0o644))
		}

		cfg := Config{Observability: []Instance{{Name: "observability-0"}}}
		require.NoError(t, stageObservabilityPayload(cfg, src, payload))

		envPath := filepath.Join(payload, "observability", "docker", ".env")
		info, err := os.Stat(envPath)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		content, err := os.ReadFile(envPath)
		require.NoError(t, err)
		require.Regexp(t, `^GRAFANA_PASSWORD=[a-zA-Z0-9]{16}\n$`, string(content))
	}
}
