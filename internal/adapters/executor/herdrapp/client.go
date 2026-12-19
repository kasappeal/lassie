package herdrapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Client implements herdrcore.WindowClient over the herdr-app CLI. Every
// method surfaces command and parsing errors; the executor treats them as
// best-effort and continues headless.
type Client struct {
	runner CommandRunner
}

// NewClient returns a Client backed by the herdr-app binary. Tests pass a
// custom runner with canned answers.
func NewClient(runner ...CommandRunner) Client {
	var injected CommandRunner
	if len(runner) > 0 {
		injected = runner[0]
	}
	return Client{runner: injected}
}

func (c Client) runnerOrDefault() CommandRunner {
	if c.runner == nil {
		return execRunner{}
	}
	return c.runner
}

// CreateSpace creates a named space at folder without stealing focus. When
// the space.new response yields the auto-created shell tab's id, that tab is
// closed best-effort so the run's coordinator gets its own tab.
func (c Client) CreateSpace(ctx context.Context, name, folder string) (string, error) {
	runner := c.runnerOrDefault()
	output, err := runner.Output(ctx,
		"do", "space.new",
		"--name", name,
		"--folder", folder,
		"--focus", "false",
	)
	if err != nil {
		return "", fmt.Errorf("create space %q: %w", name, err)
	}
	spaceID, autoShellTabID, err := parseCreateSpaceResponse(output)
	if err != nil {
		return "", fmt.Errorf("parse space.new response: %w", err)
	}
	if autoShellTabID != "" && autoShellTabID != spaceID {
		_, _ = runner.Output(ctx, "do", "tab.close", "--id", autoShellTabID, "--confirmed", "true")
	}
	return spaceID, nil
}

// RenameSpace changes a space's display name by id.
func (c Client) RenameSpace(ctx context.Context, spaceID, name string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "do", "space.rename", "--id", spaceID, "--name", name); err != nil {
		return fmt.Errorf("rename space %q: %w", spaceID, err)
	}
	return nil
}

// CloseSpace closes a space by id; close always passes confirmed true.
func (c Client) CloseSpace(ctx context.Context, spaceID string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "do", "space.close", "--id", spaceID, "--confirmed", "true"); err != nil {
		return fmt.Errorf("close space %q: %w", spaceID, err)
	}
	return nil
}

// CreateTab creates a named tab in a space and returns its id.
func (c Client) CreateTab(ctx context.Context, spaceID, name string) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "do", "tab.new", "--space", spaceID, "--name", name)
	if err != nil {
		return "", fmt.Errorf("create tab %q in space %q: %w", name, spaceID, err)
	}
	tabID, err := parseCreateTabResponse(output)
	if err != nil {
		return "", fmt.Errorf("parse tab.new response: %w", err)
	}
	return tabID, nil
}

// RenameTab changes a tab's display name by id.
func (c Client) RenameTab(ctx context.Context, tabID, name string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "do", "tab.rename", "--id", tabID, "--name", name); err != nil {
		return fmt.Errorf("rename tab %q: %w", tabID, err)
	}
	return nil
}

// CloseTab closes a tab by id; close always passes confirmed true.
func (c Client) CloseTab(ctx context.Context, tabID string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "do", "tab.close", "--id", tabID, "--confirmed", "true"); err != nil {
		return fmt.Errorf("close tab %q: %w", tabID, err)
	}
	return nil
}

// ResolveTab finds the tab holding terminalName inside spaceID from
// `herdr-app ls`. It accepts the JSON tree shape when available and falls
// back to the text listing.
func (c Client) ResolveTab(ctx context.Context, spaceID, terminalName string) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "ls")
	if err != nil {
		return "", fmt.Errorf("list herdr-app state: %w", err)
	}
	tabID, err := parseLS(output, spaceID, terminalName)
	if err != nil {
		return "", fmt.Errorf("parse herdr-app ls: %w", err)
	}
	if tabID == "" {
		return "", fmt.Errorf("terminal %q not found under space %q", terminalName, spaceID)
	}
	return tabID, nil
}

func decodeObject(output string) (map[string]any, error) {
	var value any
	if err := json.Unmarshal([]byte(output), &value); err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("response is not a JSON object")
	}
	if result, ok := object["result"].(map[string]any); ok {
		return result, nil
	}
	return object, nil
}

func firstID(object map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := object[key]
		if !ok {
			continue
		}
		if id := idValue(value); id != "" {
			return id
		}
	}
	return ""
}

func idValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		return firstID(typed, "id", "space_id", "spaceId", "tab_id", "tabId")
	default:
		return ""
	}
}

func parseCreateSpaceResponse(output string) (spaceID, autoShellTabID string, err error) {
	object, err := decodeObject(output)
	if err != nil {
		return "", "", err
	}
	spaceID = firstID(object, "space_id", "spaceId", "space", "id")
	if spaceID == "" {
		return "", "", errors.New("response has no space id")
	}
	autoShellTabID = firstID(object, "tab_id", "tabId", "tab", "root_tab", "rootTab", "first_tab", "firstTab")
	if autoShellTabID == "" {
		if pane, ok := object["root_pane"].(map[string]any); ok {
			autoShellTabID = firstID(pane, "tab_id", "tabId")
		}
	}
	if autoShellTabID == spaceID {
		autoShellTabID = ""
	}
	return spaceID, autoShellTabID, nil
}

func parseCreateTabResponse(output string) (string, error) {
	object, err := decodeObject(output)
	if err != nil {
		return "", err
	}
	tabID := firstID(object, "tab_id", "tabId", "tab", "id")
	if tabID == "" {
		if pane, ok := object["root_pane"].(map[string]any); ok {
			tabID = firstID(pane, "tab_id", "tabId", "id")
		}
	}
	if tabID == "" {
		return "", errors.New("response has no tab id")
	}
	return tabID, nil
}

func parseLS(output, spaceID, terminalName string) (string, error) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return "", errors.New("empty ls output")
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if tabID, err := parseLSJSON([]byte(trimmed), spaceID, terminalName); err == nil {
			return tabID, nil
		}
	}
	return parseLSText(output, spaceID, terminalName), nil
}

func parseLSJSON(raw []byte, spaceID, terminalName string) (string, error) {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return "", err
	}
	if object, ok := root.(map[string]any); ok {
		if result, ok := object["result"]; ok {
			root = result
		} else if data, ok := object["data"]; ok {
			root = data
		}
	}
	var spaces []any
	switch typed := root.(type) {
	case []any:
		spaces = typed
	case map[string]any:
		spaces = sliceOf(typed, "spaces")
		if spaces == nil {
			if space, ok := typed[spaceID].(map[string]any); ok {
				spaces = []any{space}
			}
		}
	}
	for _, space := range spaces {
		spaceObject, ok := space.(map[string]any)
		if !ok {
			continue
		}
		if firstID(spaceObject, "id", "space_id", "spaceId") != spaceID {
			continue
		}
		tabs := sliceOf(spaceObject, "tabs")
		if tabs == nil {
			tabs = sliceOf(spaceObject, "tab_list")
		}
		for _, tab := range tabs {
			tabObject, ok := tab.(map[string]any)
			if !ok {
				continue
			}
			tabID := firstID(tabObject, "id", "tab_id", "tabId")
			if tabID == "" {
				continue
			}
			for _, key := range []string{"terminals", "terminal_list", "panes", "pane_list"} {
				for _, terminal := range sliceOf(tabObject, key) {
					if terminalMatches(terminal, terminalName) {
						return tabID, nil
					}
				}
			}
		}
	}
	return "", nil
}

func sliceOf(object map[string]any, key string) []any {
	items, ok := object[key].([]any)
	if !ok {
		return nil
	}
	return items
}

func terminalMatches(value any, terminalName string) bool {
	if name, ok := value.(string); ok {
		return name == terminalName
	}
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, key := range []string{"name", "terminal_name", "terminalName", "terminal", "id"} {
		if name, ok := object[key].(string); ok && name == terminalName {
			return true
		}
	}
	if nested, ok := object["terminal"].(map[string]any); ok {
		for _, key := range []string{"name", "id"} {
			if name, ok := nested[key].(string); ok && name == terminalName {
				return true
			}
		}
	}
	return false
}

func parseLSText(output, spaceID, terminalName string) string {
	currentSpace := ""
	currentTab := ""
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "space"):
			if valueAfterKeyword(trimmed, "space") == spaceID || lineHasToken(trimmed, spaceID) {
				currentSpace = spaceID
				currentTab = ""
			}
		case strings.Contains(lower, "tab"):
			if currentSpace == spaceID {
				if tabID := valueAfterKeyword(trimmed, "tab"); tabID != "" {
					currentTab = tabID
				}
			}
		case strings.Contains(lower, "terminal"):
			if currentSpace == spaceID && currentTab != "" {
				if valueAfterKeyword(trimmed, "terminal") == terminalName || lineHasToken(trimmed, terminalName) {
					return currentTab
				}
			}
		}
	}
	return ""
}

func valueAfterKeyword(line, keyword string) string {
	lower := strings.ToLower(line)
	index := strings.Index(lower, keyword)
	if index < 0 {
		return ""
	}
	rest := strings.TrimSpace(line[index+len(keyword):])
	rest = strings.TrimLeft(rest, ":=-[]() \t")
	for _, field := range strings.Fields(rest) {
		token := strings.Trim(field, ",:[]()")
		if token == "" {
			continue
		}
		lowerToken := strings.ToLower(token)
		switch lowerToken {
		case "id", "name", "space", "tab", "terminal", "tabs", "terminals":
			continue
		}
		if colon := strings.Index(field, ":"); colon >= 0 {
			if value := strings.Trim(field[colon+1:], ",[]()"); value != "" {
				return value
			}
			continue
		}
		return token
	}
	return ""
}

func lineHasToken(line, want string) bool {
	for _, field := range strings.Fields(line) {
		if strings.Trim(field, ",:[]()-") == want {
			return true
		}
	}
	return false
}
