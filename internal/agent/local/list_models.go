package local

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// nonChatModelMarkers name models that cannot hold a conversation, for
// servers that list them without saying so.
var nonChatModelMarkers = []string{"-tts", "-asr", "embed", "whisper", "moderation", "transcribe", "dall-e"}

// ListModels returns the chat models the service offers, using the agent's own
// credentials. An alias of a model already listed is left out; prefer (the
// model in use) comes first and stands for its aliases.
func (a *Agent) ListModels(ctx context.Context, prefer string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models list: HTTP %d", resp.StatusCode)
	}
	type entry struct {
		ID           string   `json:"id"`
		Aliases      []string `json:"aliases"`
		Capabilities struct {
			Chat *bool `json:"completion_chat"`
		} `json:"capabilities"`
	}
	var body struct {
		Data []entry `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	slices.SortStableFunc(body.Data, func(x, y entry) int {
		if (x.ID == prefer) == (y.ID == prefer) {
			return 0
		}
		if x.ID == prefer {
			return -1
		}
		return 1
	})
	var ids []string
	for _, m := range body.Data {
		chat := m.Capabilities.Chat == nil || *m.Capabilities.Chat
		for _, marker := range nonChatModelMarkers {
			chat = chat && !strings.Contains(strings.ToLower(m.ID), marker)
		}
		listed := slices.ContainsFunc(m.Aliases, func(al string) bool { return slices.Contains(ids, al) })
		if m.ID != "" && chat && !listed && !slices.Contains(ids, m.ID) {
			ids = append(ids, m.ID)
		}
	}
	return ids, nil
}
