package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
)

// Discovery limits. The page count bounds a provider that keeps inventing
// cursors, and the body limit bounds what one page may make the host read.
const (
	discoveryTimeout   = 15 * time.Second
	discoveryPageLimit = 100
	discoveryBodyLimit = 4 << 20
)

// Discovery messages match the wording of discoverModels in
// src/lib/discovery.ts, because the settings page shows them as they are. None
// of them carries provider text, a URL with a credential or the credential
// itself.
const (
	msgDiscoveryDenied   = "访问被拒绝，请检查 API Key 和模型列表权限。"
	msgDiscoveryNotFound = "找不到模型列表，请检查接口协议和 Base URL。"
	msgDiscoveryOffline  = "连接失败，请检查服务地址、网络和跨域设置。"
	msgDiscoveryRedirect = "模型列表请求被重定向，已停止以保护凭据。"
	msgDiscoveryJSON     = "服务未返回 JSON，请检查 Base URL。"
	msgDiscoveryShape    = "返回内容不是模型列表，请检查接口协议。"
	msgDiscoveryCursor   = "模型列表分页异常，请稍后重试。"
	msgDiscoveryLarge    = "模型列表返回内容过大，已停止读取。"
	msgDiscoveryAddress  = "模型列表地址无效，请检查 Base URL。"
	msgDiscoveryStatus   = "获取失败（HTTP %d），请稍后重试。"
)

var (
	errDiscoveryDenied   = errors.New(msgDiscoveryDenied)
	errDiscoveryNotFound = errors.New(msgDiscoveryNotFound)
	errDiscoveryOffline  = errors.New(msgDiscoveryOffline)
	errDiscoveryRedirect = errors.New(msgDiscoveryRedirect)
	errDiscoveryJSON     = errors.New(msgDiscoveryJSON)
	errDiscoveryShape    = errors.New(msgDiscoveryShape)
	errDiscoveryCursor   = errors.New(msgDiscoveryCursor)
	errDiscoveryLarge    = errors.New(msgDiscoveryLarge)
	errDiscoveryAddress  = errors.New(msgDiscoveryAddress)
)

// discoveryClient refuses to follow redirects. A followed redirect would send
// the credential to a host the user never configured, so a 3xx answer ends the
// request instead.
var discoveryClient = providerhttp.NewClient(discoveryTimeout)

// Discover lists the model IDs a provider offers. The host calls it only when
// the user asks to fetch models; nothing here runs in the background.
//
// secret is the credential the user just typed. With it, the credential stored
// for providerID is not used at all, not even when secret is empty. Without it,
// the stored credential is used only for the same provider ID, protocol and
// endpoint, so a key saved for one service is never sent to another.
func (s *Store) Discover(ctx context.Context, providerID, protocol, url string, secret *string) ([]string, error) {
	details, err := s.DiscoverDetails(ctx, providerID, protocol, url, "", secret)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(details))
	for i, detail := range details {
		ids[i] = detail.ID
	}
	return ids, nil
}

// DiscoverDetails fetches one catalog without changing the saved connection.
// A legacy Discover call can inherit a preset only from the exact connection.
func (s *Store) DiscoverDetails(ctx context.Context, providerID, protocol, url, preset string, secret *string) ([]ModelDetail, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	providerID = strings.TrimSpace(providerID)
	p, err := modelProvider(protocol, url, preset)
	if err != nil {
		return nil, err
	}
	if s != nil && providerID != "" {
		if err := s.bindDiscoveryPreset(providerID, protocol, &p); err != nil {
			return nil, err
		}
	}
	var credential string
	if p.Adapter().Descriptor().Auth != "" {
		if s == nil || providerID == "" || secret != nil {
			return nil, core.ErrDenied
		}
		credential, err = s.loginToken(ctx, providerID, p.Preset, "")
		if err != nil {
			return nil, err
		}
	} else {
		credential = discoveryCredential(secretFromStore(s), providerID, protocol, p.Endpoint, secret)
	}
	if checkSecretValue(providerID, credential) != nil {
		return nil, errDiscoveryDenied
	}
	var index *modelIndex
	if s != nil {
		index = s.modelsDev.get(ctx)
	}
	return discover(ctx, p, credential, index)
}

// ModelHints uses the same resolver as discovery for a manually entered ID.
// Unsaved provider templates may supply connection metadata, never a key.
func (s *Store) ModelHints(ctx context.Context, providerID, protocol, endpoint, preset, id string) (ModelDetail, error) {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > maxNameLength || hasControl(id) {
		return ModelDetail{}, core.ErrInvalid
	}
	if providerID != "" {
		s.mu.Lock()
		for _, saved := range s.doc.Catalog.Providers {
			if saved.ID == providerID {
				protocol, endpoint, preset = saved.Protocol, saved.URL, saved.Preset
				break
			}
		}
		s.mu.Unlock()
	}
	p, err := modelProvider(protocol, endpoint, preset)
	if err != nil {
		return ModelDetail{}, err
	}
	detail, ok := modelDetail(p, id, nil, s.modelsDev.get(ctx))
	if !ok {
		detail = ModelDetail{ID: id}
	}
	return detail, ctx.Err()
}

// A request referring to a saved preset may be stale after a settings edit.
// Do not carry its special headers to another connection. Manual requests to
// a changed URL still use the normal unauthenticated discovery path.
func (s *Store) bindDiscoveryPreset(id, protocol string, p *app.Provider) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, saved := range s.doc.Catalog.Providers {
		if saved.ID != id {
			continue
		}
		same := saved.Protocol == protocol && saved.URL == p.Endpoint
		if p.Preset != "" && (!same || saved.Preset != p.Preset) {
			return ErrConflict
		}
		if same {
			p.Preset = saved.Preset
		}
		break
	}
	return nil
}

// discoveryCredential picks the credential of one discovery request. An
// explicit secret always wins, including an empty one: a user who replaced the
// key must not silently test the stored one. The stored credential is read only
// when no secret was given, and the store releases it only while the provider
// ID, protocol and endpoint all still match.
func discoveryCredential(lookup secretLookup, providerID, protocol, endpoint string, secret *string) string {
	if secret != nil {
		return strings.TrimSpace(*secret)
	}
	providerID = strings.TrimSpace(providerID)
	if lookup == nil || providerID == "" || protocol == "" || endpoint == "" {
		return ""
	}
	stored, err := lookup(providerID, protocol, endpoint)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(stored)
}

// discover bounds the entire walk, including providers that keep inventing
// fresh cursors. Only the first usable entry for an ID is kept across pages.
func discover(ctx context.Context, p app.Provider, credential string, index *modelIndex) ([]ModelDetail, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	base, err := catalogEndpoint(p.Protocol, p.Endpoint)
	if err != nil {
		return nil, err
	}
	client := p.ModelHTTPClient(discoveryClient)
	details := make([]ModelDetail, 0)
	seen := make(map[string]bool)
	cursors := make(map[string]bool)
	catalog := base
	for page := 0; page < discoveryPageLimit; page++ {
		list, cursor, err := discoveryPage(ctx, client, p, catalog, credential, index)
		if err != nil {
			return nil, err
		}
		for _, detail := range list {
			if !seen[detail.ID] {
				seen[detail.ID] = true
				details = append(details, detail)
			}
		}
		if cursor == "" {
			return details, nil
		}
		// A cursor that repeats would loop forever on a broken provider.
		if cursors[cursor] {
			return nil, errDiscoveryCursor
		}
		cursors[cursor] = true
		// normalizeEndpoint refuses a query string, so the catalog URL has none
		// and the cursor is the only query parameter.
		catalog = base + "?" + discoveryCursorParam(p.Protocol) + "=" + url.QueryEscape(cursor)
	}
	return nil, errDiscoveryCursor
}

// catalogEndpoint builds the model list URL the provider's base URL implies. It
// mirrors the paths of discoverModels in src/lib/discovery.ts and the default
// paths of core.NewModel, so a saved base URL reaches the same service for
// discovery and for chat.
func catalogEndpoint(protocol, endpoint string) (string, error) {
	u, err := url.Parse(modelBase(protocol, endpoint))
	if err != nil || u.Host == "" {
		return "", errDiscoveryAddress
	}
	path := strings.TrimRight(u.Path, "/")
	switch protocol {
	case "ollama":
		u.Path = path + "/tags"
	case "gemini":
		if path == "" {
			path = "/v1beta"
		}
		u.Path = strings.TrimSuffix(path, "/models") + "/models"
	default:
		if protocol == "anthropic" {
			path = strings.TrimSuffix(path, "/messages")
		} else {
			path = strings.TrimSuffix(path, "/chat/completions")
		}
		if path == "" {
			path = "/v1"
		}
		u.Path = path + "/models"
	}
	u.RawQuery = ""
	return u.String(), nil
}

// discoveryCursorParam is the pagination parameter each provider understands.
func discoveryCursorParam(protocol string) string {
	switch protocol {
	case "gemini":
		return "pageToken"
	case "anthropic":
		return "after_id"
	}
	return "after"
}

// discoveryPage reads one page of the catalog. Every failure becomes a message
// of this package: the response body of a failing provider is never echoed,
// because it may repeat the credential or describe the host.
func discoveryPage(ctx context.Context, client *http.Client, p app.Provider, endpoint, credential string, index *modelIndex) ([]ModelDetail, string, error) {
	protocol := p.Protocol
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", errDiscoveryAddress
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("User-Agent", "QuailHarness")
	if protocol == "anthropic" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if credential != "" {
		switch protocol {
		case "anthropic":
			req.Header.Set("x-api-key", credential)
		case "gemini":
			req.Header.Set("x-goog-api-key", credential)
		default:
			req.Header.Set("Authorization", "Bearer "+credential)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, "", ctxErr
		}
		if errors.Is(err, providerhttp.ErrProxy) {
			return nil, "", providerhttp.ErrProxy
		}
		return nil, "", errDiscoveryOffline
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, "", errDiscoveryRedirect
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, "", errDiscoveryDenied
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", errDiscoveryNotFound
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, "", fmt.Errorf(msgDiscoveryStatus, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, discoveryBodyLimit+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, "", ctxErr
		}
		return nil, "", errDiscoveryOffline
	}
	if len(body) > discoveryBodyLimit {
		return nil, "", errDiscoveryLarge
	}
	items, cursor, err := parseCatalog(p, body, index)
	if err != nil {
		return nil, "", err
	}
	// A provider might echo a key in an otherwise successful response. Do
	// not forward it to the UI or place it in the next request's query.
	if credential != "" {
		echoed := func(text string) bool {
			return text == credential || len(credential) >= minLeakCheckLength && strings.Contains(text, credential)
		}
		if echoed(cursor) {
			return nil, "", errDiscoveryCursor
		}
		for _, item := range items {
			if echoed(item.ID) || echoed(item.Name) {
				return nil, "", errDiscoveryShape
			}
		}
	}
	return items, cursor, nil
}

// parseCatalog reads one catalog page. Named lists (Gemini, Ollama) live under
// "models", the OpenAI shape under "data". A page that is not one of those two
// shapes is a wrong base URL, not an empty catalog.
func parseCatalog(p app.Provider, body []byte, index *modelIndex) ([]ModelDetail, string, error) {
	if decoder, ok := p.Adapter().(app.CatalogDecoder); ok {
		models, err := decoder.DecodeCatalog(body)
		if err != nil {
			return nil, "", errDiscoveryShape
		}
		out := make([]ModelDetail, 0, len(models))
		for _, m := range models {
			if hasControl(m.RemoteID) || len(m.RemoteID) > maxNameLength {
				continue
			}
			fields := modelFields{"kind": KindChat, "display_name": m.Label,
				"tools": slices.Contains(m.Capabilities, "tools"), "vision": slices.Contains(m.Capabilities, "vision"),
				"reasoning":      slices.Contains(m.Capabilities, "reasoning"),
				"context_window": float64(m.ContextWindow), "max_output_tokens": float64(m.MaxOutputTokens)}
			d, ok := modelDetail(p, m.RemoteID, fields, index)
			if ok {
				d.ReasoningLevels = m.ReasoningLevels
				out = append(out, d)
			}
		}
		return out, "", nil
	}
	protocol := p.Protocol
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, "", errDiscoveryJSON
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, "", errDiscoveryShape
	}
	named := protocol == "gemini" || protocol == "ollama"
	field := "data"
	if named {
		field = "models"
	}
	items, ok := object[field].([]any)
	if !ok {
		return nil, "", errDiscoveryShape
	}
	details := make([]ModelDetail, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := catalogText(entry["id"])
		if named {
			id = catalogText(entry["name"])
			if id == "" {
				id = catalogText(entry["model"])
			}
		}
		if protocol == "gemini" {
			id = strings.TrimSpace(strings.TrimPrefix(id, "models/"))
		}
		if id == "" || len(id) > maxNameLength || hasControl(id) {
			continue
		}
		if detail, ok := modelDetail(p, id, entry, index); ok {
			details = append(details, detail)
		}
	}
	cursor := ""
	if protocol == "gemini" {
		cursor = strings.TrimSpace(catalogText(object["nextPageToken"]))
	} else if hasMore, _ := object["has_more"].(bool); hasMore {
		// has_more without a cursor cannot be followed; reporting it beats
		// returning a silently truncated catalog.
		cursor = strings.TrimSpace(catalogText(object["last_id"]))
		if cursor == "" {
			return nil, "", errDiscoveryCursor
		}
	}
	return details, cursor, nil
}

func catalogText(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}
