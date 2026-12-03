package harnesses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/requestyai/cli/internal/client"
	"github.com/requestyai/cli/internal/config"
	"github.com/tailscale/hujson"
)

const (
	vscodeGroupName = "Requesty"
	vscodeVendor    = "customendpoint"
	vscodeTitle     = "VS Code"

	// vscodeAPIType is the Anthropic Messages format, which lets Requesty
	// apply automatic prompt caching. VS Code appends /v1/messages to a base
	// URL without a version segment.
	vscodeAPIType = "messages"

	// vscodeAuthHeader carries the key. VS Code only reads the group apiKey
	// from its own secret storage, which we cannot write to, and sends a
	// well known auth header in requestHeaders instead of its own.
	vscodeAuthHeader = "x-api-key"

	vscodeModelsTimeout = 10 * time.Second

	vscodeDefaultContextWindow = 200_000
	vscodeDefaultMaxTokens     = 8_192
)

type vscodeModel struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	ToolCalling     bool              `json:"toolCalling"`
	Vision          bool              `json:"vision"`
	MaxInputTokens  int               `json:"maxInputTokens"`
	MaxOutputTokens int               `json:"maxOutputTokens"`
	RequestHeaders  map[string]string `json:"requestHeaders"`
}

type VSCodeHarness struct {
	config    config.Config
	configDir string
}

// NewVSCodeHarness is GitHub Copilot Chat in VS Code, configured through
// chatLanguageModels.json in the default profile's user directory.
func NewVSCodeHarness(config config.Config) (Harness, error) {
	userConfigDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get user config path: %w", err)
	}

	return newVSCodeHarness(config, filepath.Join(userConfigDir, "Code", "User")), nil
}

func newVSCodeHarness(config config.Config, configDir string) *VSCodeHarness {
	return &VSCodeHarness{
		config:    config,
		configDir: configDir,
	}
}

func (v *VSCodeHarness) Name() string {
	return "VS Code"
}

func (v *VSCodeHarness) Description() []string {
	return []string{
		"takes a backup of chatLanguageModels.json",
		"adds a Requesty group to Copilot Chat with every model the key can use",
	}
}

func (v *VSCodeHarness) Status() (Status, error) {
	status := Status{}

	// The code shell command is optional on macOS, so a user directory
	// left by VS Code also counts as installed.
	if path, err := exec.LookPath("code"); err == nil {
		status.Executable = true
		status.ExecutablePath = path
	} else if !errors.Is(err, exec.ErrNotFound) {
		return status, fmt.Errorf("failed to find executable: %w", err)
	} else if info, err := os.Stat(v.configDir); err == nil && info.IsDir() {
		status.Executable = true
	}

	modelsPath := v.modelsPath()
	status.Files = append(status.Files, modelsPath)

	groups, err := readVSCodeGroups(modelsPath)
	if err != nil {
		return status, err
	}

	if index := requestyGroupIndex(groups); index >= 0 {
		models, _ := groups[index]["models"].([]any)
		for _, model := range models {
			if entry, ok := model.(map[string]any); ok && entry["url"] == v.config.RouterBaseURL {
				status.Configured = true
				break
			}
		}
	}

	return status, nil
}

func (v *VSCodeHarness) Launch(LaunchOptions) error {
	return launchNotImplemented(v.Name())
}

// Configure writes the Requesty group with the picked model first, then
// every other tool calling model and managed policy the key can use, since
// VS Code has no working model discovery for custom endpoints. Merging keeps
// the other groups; overwriting leaves only Requesty.
func (v *VSCodeHarness) Configure(opts ConfigureOptions) error {
	modelsPath := v.modelsPath()

	groups, err := readVSCodeGroups(modelsPath)
	if err != nil {
		return err
	}

	group := map[string]any{
		"name":    vscodeGroupName,
		"vendor":  vscodeVendor,
		"apiType": vscodeAPIType,
		"models":  v.configuredModels(opts),
	}

	index := requestyGroupIndex(groups)
	switch {
	case opts.Overwrite:
		groups = []map[string]any{group}
	case index >= 0:
		// Keep what VS Code saved on the group, such as a key entered in
		// its UI, which is a secret storage reference. A group url makes
		// VS Code discover models instead of reading ours, so drop it.
		delete(groups[index], "url")
		maps.Copy(groups[index], group)
	default:
		groups = append(groups, group)
	}

	if err := backupAndWriteConfigFileAsJSON(modelsPath, groups); err != nil {
		return fmt.Errorf("failed to write language models file: %w", err)
	}

	return nil
}

// configuredModels is the picked model followed by the profile's models and
// managed policies. When the list cannot be fetched, only the picked model
// is written.
func (v *VSCodeHarness) configuredModels(opts ConfigureOptions) []vscodeModel {
	models := []vscodeModel{v.modelFrom(client.Model{
		ID:                  opts.Model,
		ContextWindow:       opts.ContextWindow,
		MaxOutputTokens:     opts.MaxOutputTokens,
		SupportsToolCalling: true,
		SupportsVision:      true,
	})}

	ctx, cancel := context.WithTimeout(context.Background(), vscodeModelsTimeout)
	defer cancel()

	apiClient := client.New(v.config)
	listed, err := apiClient.Models(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: could not list Requesty models for VS Code (%v); adding %s only.\n", err, opts.Model)
		return models
	}
	policies, _ := apiClient.ManagedPolicies(ctx)

	listed = slices.Concat(policies, listed)
	slices.SortFunc(listed, func(a, b client.Model) int { return strings.Compare(a.ID, b.ID) })

	for _, model := range listed {
		// Copilot Chat hides models without tool calling from agents.
		if model.ID == "" || !model.SupportsToolCalling {
			continue
		}
		if model.ID == opts.Model {
			models[0] = v.modelFrom(model)
			continue
		}
		if slices.ContainsFunc(models, func(m vscodeModel) bool { return m.ID == model.ID }) {
			continue
		}
		models = append(models, v.modelFrom(model))
	}

	return models
}

// modelFrom describes a Requesty model to VS Code, which takes the sum of
// maxInputTokens and maxOutputTokens as the context window.
func (v *VSCodeHarness) modelFrom(model client.Model) vscodeModel {
	contextWindow := model.ContextWindow
	if contextWindow <= 0 {
		contextWindow = vscodeDefaultContextWindow
	}
	maxOutputTokens := model.MaxOutputTokens
	if maxOutputTokens <= 0 {
		maxOutputTokens = vscodeDefaultMaxTokens
	}
	maxOutputTokens = min(maxOutputTokens, contextWindow/2)

	headers := attributionHeaders(vscodeTitle)
	headers[vscodeAuthHeader] = v.config.APIKey

	return vscodeModel{
		ID:              model.ID,
		Name:            model.ID,
		URL:             v.config.RouterBaseURL,
		ToolCalling:     model.SupportsToolCalling,
		Vision:          model.SupportsVision,
		MaxInputTokens:  contextWindow - maxOutputTokens,
		MaxOutputTokens: maxOutputTokens,
		RequestHeaders:  headers,
	}
}

func (v *VSCodeHarness) modelsPath() string {
	return filepath.Join(v.configDir, "chatLanguageModels.json")
}

// readVSCodeGroups reads the provider groups in chatLanguageModels.json, an
// array. A missing or empty file has none.
func readVSCodeGroups(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to read language models file: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, nil
	}

	// VS Code parses this file as JSON with comments and trailing commas.
	data, err = hujson.Standardize(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode language models file: %w", err)
	}

	var groups []map[string]any
	if err := json.Unmarshal(data, &groups); err != nil {
		return nil, fmt.Errorf("failed to decode language models file: %w", err)
	}

	return groups, nil
}

func requestyGroupIndex(groups []map[string]any) int {
	return slices.IndexFunc(groups, func(group map[string]any) bool {
		return group["vendor"] == vscodeVendor && group["name"] == vscodeGroupName
	})
}
