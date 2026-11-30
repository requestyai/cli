package harnesses

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/requestyai/cli/internal/client"
	"github.com/requestyai/cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newPiRouter is a router whose model lists hold the given models and
// policies. With neither, every list fails, as when offline.
func newPiRouter(t *testing.T, models, policies []client.Model) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listed := models
		if r.URL.Path == "/v1/models/managed" {
			listed = policies
		}
		if listed == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": listed}))
	}))
	t.Cleanup(server.Close)

	return server.URL
}

func TestPiHarnessRoundTrip(t *testing.T) {
	routerURL := newPiRouter(t, nil, nil)
	config := config.Config{
		RouterBaseURL: routerURL,
		APIKey:        "my-api-key",
	}

	// Simulate a machine with Pi installed but not integrated.
	configDir := t.TempDir()
	modelsPath := filepath.Join(configDir, "models.json")
	settingsPath := filepath.Join(configDir, "settings.json")
	require.NoError(t, os.WriteFile(modelsPath, []byte(`{
		"providers": {
			"other": {"name": "Other provider"}
		}
	}`), 0o600))
	require.NoError(t, os.WriteFile(settingsPath, []byte(`{
		"theme": "dark"
	}`), 0o600))

	harness := newPiHarness(config, configDir)

	status, err := harness.Status()
	require.NoError(t, err)
	assert.Contains(t, status.Files, modelsPath)
	assert.Contains(t, status.Files, settingsPath)
	assert.Equal(t, false, status.Configured)

	// Configure the machine.
	err = harness.Configure(ConfigureOptions{
		Model:           "anthropic/claude-fable-5",
		ContextWindow:   1_000_000,
		MaxOutputTokens: 64_000,
	})
	require.NoError(t, err)

	// Validate Pi is integrated with Requesty.
	status, err = harness.Status()
	require.NoError(t, err)
	assert.Equal(t, true, status.Configured)

	models, err := os.ReadFile(modelsPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"providers": {
			"other": {"name": "Other provider"},
			"requesty": {
				"name": "Requesty",
				"baseUrl": "`+routerURL+`",
				"api": "anthropic-messages",
				"apiKey": "my-api-key",
				"headers": {
					"X-Title": "Pi",
					"X-Requesty-Client": "requesty-cli",
					"X-Requesty-Client-Version": "dev"
				},
				"models": [
					{"id": "anthropic/claude-fable-5", "contextWindow": 1000000, "maxTokens": 64000}
				]
			}
		}
	}`, string(models))

	settings, err := os.ReadFile(settingsPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"theme": "dark",
		"defaultProvider": "requesty",
		"defaultModel": "anthropic/claude-fable-5",
		"defaultThinkingLevel": "medium"
	}`, string(settings))
}

func TestPiHarnessLaunchEnvPassesHeaders(t *testing.T) {
	harness := newPiHarness(config.Config{RouterBaseURL: "https://router.requesty.ai"}, t.TempDir())

	env, err := harness.launchEnv(LaunchOptions{Env: []string{}}, "/tmp/catalog.json")
	require.NoError(t, err)

	assert.JSONEq(t, `{
		"X-Title": "Pi",
		"X-Requesty-Client": "requesty-cli",
		"X-Requesty-Client-Version": "dev"
	}`, env["REQUESTY_PI_HEADERS"])
}

func TestPiHarnessConfigureCreatesMissingConfig(t *testing.T) {
	routerURL := newPiRouter(t, nil, nil)
	config := config.Config{
		RouterBaseURL: routerURL,
		APIKey:        "my-api-key",
	}
	configDir := t.TempDir()
	modelsPath := filepath.Join(configDir, "models.json")
	settingsPath := filepath.Join(configDir, "settings.json")
	harness := newPiHarness(config, configDir)

	require.NoError(t, harness.Configure(ConfigureOptions{
		Model: "anthropic/claude-fable-5",
	}))

	models, err := os.ReadFile(modelsPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"providers": {
			"requesty": {
				"name": "Requesty",
				"baseUrl": "`+routerURL+`",
				"api": "anthropic-messages",
				"apiKey": "my-api-key",
				"headers": {
					"X-Title": "Pi",
					"X-Requesty-Client": "requesty-cli",
					"X-Requesty-Client-Version": "dev"
				},
				"models": [
					{"id": "anthropic/claude-fable-5", "contextWindow": 200000, "maxTokens": 8192}
				]
			}
		}
	}`, string(models))

	settings, err := os.ReadFile(settingsPath)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"defaultProvider": "requesty",
		"defaultModel": "anthropic/claude-fable-5",
		"defaultThinkingLevel": "medium"
	}`, string(settings))
}

func TestPiHarnessConfigureListsEveryModelTheProfileCanUse(t *testing.T) {
	models := []client.Model{
		{ID: "openai/gpt-6", ContextWindow: 400_000, MaxOutputTokens: 128_000},
		{ID: "anthropic/claude-fable-5", ContextWindow: 1_000_000, MaxOutputTokens: 64_000},
	}
	policies := []client.Model{
		{ID: "claude-fable-5"},
	}
	routerURL := newPiRouter(t, models, policies)
	config := config.Config{
		RouterBaseURL: routerURL,
		APIKey:        "my-api-key",
	}
	configDir := t.TempDir()
	modelsPath := filepath.Join(configDir, "models.json")
	require.NoError(t, os.WriteFile(modelsPath, []byte(`{
		"providers": {
			"requesty": {
				"models": [
					{"id": "openai/gpt-6", "contextWindow": 1},
					{"id": "my/hand-added", "name": "Mine"}
				]
			}
		}
	}`), 0o600))
	harness := newPiHarness(config, configDir)

	require.NoError(t, harness.Configure(ConfigureOptions{
		Model:           "anthropic/claude-fable-5",
		ContextWindow:   1_000_000,
		MaxOutputTokens: 64_000,
	}))

	written, err := os.ReadFile(modelsPath)
	require.NoError(t, err)
	var got struct {
		Providers map[string]struct {
			Models []map[string]any `json:"models"`
		} `json:"providers"`
	}
	require.NoError(t, json.Unmarshal(written, &got))
	wantModels := []map[string]any{
		{"id": "anthropic/claude-fable-5", "contextWindow": 1_000_000.0, "maxTokens": 64_000.0},
		{"id": "claude-fable-5", "contextWindow": 200_000.0, "maxTokens": 8_192.0},
		{"id": "openai/gpt-6", "contextWindow": 400_000.0, "maxTokens": 128_000.0},
		{"id": "my/hand-added", "name": "Mine"},
	}
	assert.Equal(t, wantModels, got.Providers["requesty"].Models)
}
