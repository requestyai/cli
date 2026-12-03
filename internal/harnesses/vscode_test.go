package harnesses

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/requestyai/cli/internal/client"
	"github.com/requestyai/cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readVSCodeFile(t *testing.T, path string) []map[string]any {
	t.Helper()

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	groups, err := readVSCodeGroups(path)
	require.NoError(t, err)
	return groups
}

func vscodeModelIDs(group map[string]any) []string {
	var ids []string
	for _, model := range group["models"].([]any) {
		ids = append(ids, model.(map[string]any)["id"].(string))
	}
	return ids
}

func TestVSCodeHarnessRoundTrip(t *testing.T) {
	routerURL := newPiRouter(t,
		[]client.Model{
			{ID: "openai/gpt-5", ContextWindow: 400_000, MaxOutputTokens: 128_000, SupportsToolCalling: true, SupportsVision: true},
			{ID: "anthropic/claude-sonnet-4-6", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, SupportsToolCalling: true},
			{ID: "openai/whisper-1"},
		},
		[]client.Model{
			{ID: "policy/coding", ContextWindow: 200_000, MaxOutputTokens: 32_000, SupportsToolCalling: true},
		},
	)
	cfg := config.Config{RouterBaseURL: routerURL, APIKey: "my-api-key"}

	configDir := t.TempDir()
	modelsPath := filepath.Join(configDir, "chatLanguageModels.json")
	require.NoError(t, os.WriteFile(modelsPath, []byte(`[
		// Added by hand.
		{"name": "Other", "vendor": "customendpoint", "models": [],},
		{"name": "Requesty", "vendor": "customendpoint", "apiKey": "${input:chat.lm.secret.abc}", "settings": {"x": 1}, "url": "https://router.requesty.ai/v1", "models": []}
	]`), 0o600))

	harness := newVSCodeHarness(cfg, configDir)

	status, err := harness.Status()
	require.NoError(t, err)
	assert.True(t, status.Executable)
	assert.False(t, status.Configured)

	require.NoError(t, harness.Configure(ConfigureOptions{Model: "anthropic/claude-sonnet-4-6"}))

	groups := readVSCodeFile(t, modelsPath)
	require.Len(t, groups, 2)
	assert.Equal(t, "Other", groups[0]["name"])

	requesty := groups[1]
	assert.Equal(t, "messages", requesty["apiType"])
	assert.Equal(t, "${input:chat.lm.secret.abc}", requesty["apiKey"])
	assert.Equal(t, map[string]any{"x": float64(1)}, requesty["settings"])
	assert.NotContains(t, requesty, "url")
	assert.Equal(t, []string{"anthropic/claude-sonnet-4-6", "openai/gpt-5", "policy/coding"}, vscodeModelIDs(requesty))

	var gpt vscodeModel
	data, err := json.Marshal(requesty["models"].([]any)[1])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &gpt))
	assert.Equal(t, vscodeModel{
		ID:              "openai/gpt-5",
		Name:            "openai/gpt-5",
		URL:             routerURL,
		ToolCalling:     true,
		Vision:          true,
		MaxInputTokens:  272_000,
		MaxOutputTokens: 128_000,
		RequestHeaders:  gpt.RequestHeaders,
	}, gpt)
	assert.Equal(t, "my-api-key", gpt.RequestHeaders["x-api-key"])
	assert.Equal(t, "VS Code", gpt.RequestHeaders[harnessTitleHeader])

	status, err = harness.Status()
	require.NoError(t, err)
	assert.True(t, status.Configured)

	require.NoError(t, harness.Configure(ConfigureOptions{Model: "openai/gpt-5", Overwrite: true}))
	groups = readVSCodeFile(t, modelsPath)
	require.Len(t, groups, 1)
	assert.Nil(t, groups[0]["apiKey"])
	assert.Equal(t, []string{"openai/gpt-5", "anthropic/claude-sonnet-4-6", "policy/coding"}, vscodeModelIDs(groups[0]))
}

func TestVSCodeHarnessConfigureOffline(t *testing.T) {
	cfg := config.Config{RouterBaseURL: newPiRouter(t, nil, nil), APIKey: "my-api-key"}
	configDir := t.TempDir()
	harness := newVSCodeHarness(cfg, configDir)

	require.NoError(t, harness.Configure(ConfigureOptions{Model: "policy/coding", ContextWindow: 100_000, MaxOutputTokens: 80_000}))

	groups := readVSCodeFile(t, filepath.Join(configDir, "chatLanguageModels.json"))
	require.Len(t, groups, 1)
	model := groups[0]["models"].([]any)[0].(map[string]any)
	assert.Equal(t, "policy/coding", model["id"])
	assert.EqualValues(t, 50_000, model["maxInputTokens"])
	assert.EqualValues(t, 50_000, model["maxOutputTokens"])
}
