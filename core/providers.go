package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

func (m *Model) Discover(ctx context.Context) ([]ModelInfo, error) {
	suffix := "/chat/completions"
	if m.cfg.Protocol == "anthropic" {
		suffix = "/messages"
	}
	catalog := strings.TrimSuffix(m.cfg.Endpoint, suffix) + "/models"
	param := "after_id"
	if m.cfg.Protocol == "gemini" {
		catalog = m.cfg.Endpoint + "/models"
		param = "pageToken"
	} else if m.cfg.Protocol == "ollama" {
		catalog = strings.TrimSuffix(m.cfg.Endpoint, "/chat") + "/tags"
	}
	endpoint := catalog
	var models []ModelInfo
	seen := map[string]bool{}
	for page := 0; page < 100; page++ {
		items, after, err := m.catalogPage(ctx, endpoint)
		if err != nil {
			return nil, err
		}
		models = append(models, items...)
		if after == "" {
			return models, nil
		}
		if seen[after] {
			return nil, fmt.Errorf("%w: repeated model catalog cursor", ErrInvalid)
		}
		seen[after] = true
		endpoint = catalog + "?" + param + "=" + url.QueryEscape(after)
	}
	return nil, ErrLimit
}

func (m *Model) catalogPage(ctx context.Context, endpoint string) ([]ModelInfo, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", ErrInvalid
	}
	resp, err := m.do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, chatLimit+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > chatLimit {
		return nil, "", ErrLimit
	}
	if m.cfg.Protocol == "gemini" || m.cfg.Protocol == "ollama" {
		var response struct {
			Next   string `json:"nextPageToken"`
			Models []struct {
				Name    string   `json:"name"`
				Model   string   `json:"model"`
				Version string   `json:"version"`
				Methods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
		}
		if json.Unmarshal(data, &response) != nil || response.Models == nil {
			return nil, "", fmt.Errorf("%w: model catalog", ErrInvalid)
		}
		var models []ModelInfo
		for _, item := range response.Models {
			id := item.Name
			if m.cfg.Protocol == "gemini" {
				if item.Methods != nil && !slices.Contains(item.Methods, "generateContent") {
					continue
				}
				id = strings.TrimPrefix(id, "models/")
			} else if item.Model != "" {
				id = item.Model
			}
			models = append(models, ModelInfo{RemoteID: id, Version: item.Version})
		}
		if m.cfg.Protocol == "ollama" {
			response.Next = ""
		}
		return models, response.Next, nil
	}
	var body struct {
		HasMore bool   `json:"has_more"`
		LastID  string `json:"last_id"`
		Data    []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err = json.Unmarshal(data, &body); err != nil || body.Data == nil {
		return nil, "", fmt.Errorf("%w: model catalog", ErrInvalid)
	}
	models := make([]ModelInfo, len(body.Data))
	for i, entry := range body.Data {
		models[i].RemoteID = entry.ID
	}
	if m.cfg.Protocol == "anthropic" && body.HasMore {
		if body.LastID == "" || len(models) == 0 {
			return nil, "", fmt.Errorf("%w: missing model catalog cursor", ErrInvalid)
		}
		return models, body.LastID, nil
	}
	return models, "", nil
}
