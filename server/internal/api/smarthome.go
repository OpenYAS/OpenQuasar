package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"openquasar/pkg/netguard"
	"openquasar/pkg/wire"
)

const maxHAStatesBytes = 1 << 20

var defaultSafeSmartHomeDomains = []string{
	"light",
	"switch",
	"fan",
	"climate",
}

var haEntityID = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

type haEntityState struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes,omitempty"`
	Domain     string         `json:"domain,omitempty"`
	Name       string         `json:"name,omitempty"`
}

func isSecurityDomain(domain string) bool {
	switch strings.ToLower(strings.TrimSpace(domain)) {
	case "lock", "alarm_control_panel", "siren":
		return true
	default:
		return false
	}
}

func isSecurityKeyword(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	for _, kw := range []string{"замок", "замк", "сигнализац", "охран", "ворота", "garage", "alarm", "lock"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func (s *Server) smartHomeClient() (*http.Client, string, string, error) {
	cfg := s.deps.Cfg.SmartHome
	if !cfg.Enabled {
		return nil, "", "", errors.New("smart home integration is disabled")
	}
	u, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, "", "", errors.New("invalid smarthome.base_url")
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := netguard.NewSafeHTTPClient(netguard.URLOptions{
		IP: netguard.IPOptions{
			AllowPrivateIPs: cfg.AllowPrivateIPs,
			AllowLoopback:   cfg.AllowPrivateIPs,
		},
		AllowedHosts: []string{u.Hostname()},
	}, timeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, strings.TrimRight(u.String(), "/"), strings.TrimSpace(cfg.Token), nil
}

func (s *Server) isEntityAllowed(entityID string) (allowed bool, securityBlocked bool) {
	cfg := s.deps.Cfg.SmartHome
	if !haEntityID.MatchString(entityID) {
		return false, false
	}
	domain, _, _ := strings.Cut(entityID, ".")
	explicitlyAllowed := slices.Contains(cfg.AllowedEntities, entityID)
	if isSecurityDomain(domain) || isSecurityKeyword(entityID) {
		if !cfg.AllowSecurityDevices || !explicitlyAllowed {
			return false, true
		}
		return true, false
	}
	if len(cfg.AllowedEntities) > 0 && !explicitlyAllowed {
		return false, false
	}
	domains := cfg.AllowedDomains
	if len(domains) == 0 {
		domains = defaultSafeSmartHomeDomains
	}
	if slices.Contains(domains, domain) {
		return true, false
	}
	return false, false
}

func (s *Server) fetchSmartHomeEntities(ctx context.Context) ([]haEntityState, error) {
	cl, baseURL, token, err := s.smartHomeClient()
	if err != nil {
		return nil, err
	}
	defer cl.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/states", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := cl.Do(req)
	if err != nil {
		return nil, errors.New("Home Assistant states request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("home assistant returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHAStatesBytes+1))
	if err != nil || len(raw) > maxHAStatesBytes {
		return nil, errors.New("failed to read Home Assistant states")
	}
	var all []haEntityState
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, errors.New("invalid Home Assistant states JSON")
	}
	filtered := make([]haEntityState, 0, len(all))
	for _, st := range all {
		allowed, _ := s.isEntityAllowed(st.EntityID)
		if !allowed {
			continue
		}
		parts := strings.SplitN(st.EntityID, ".", 2)
		st.Domain = parts[0]
		if fn, ok := st.Attributes["friendly_name"].(string); ok {
			st.Name = strings.TrimSpace(fn)
		}
		if st.Name == "" {
			st.Name = st.EntityID
		}
		st.Attributes = nil
		filtered = append(filtered, st)
	}
	return filtered, nil
}

func (s *Server) callSmartHomeService(ctx context.Context, domain, service string, payload map[string]any) error {
	cl, baseURL, token, err := s.smartHomeClient()
	if err != nil {
		return err
	}
	defer cl.CloseIdleConnections()
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/api/services/%s/%s", baseURL, url.PathEscape(domain), url.PathEscape(service))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return errors.New("Home Assistant service request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("home assistant service returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *Server) smartHomeListEntities(w http.ResponseWriter, r *http.Request) {
	if !s.deps.Cfg.SmartHome.Enabled {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":  false,
			"entities": []haEntityState{},
		})
		return
	}
	grant, ok := s.smartHomeAccess(w, r)
	if !ok {
		return
	}
	entities, err := s.fetchSmartHomeEntities(r.Context())
	if err != nil {
		failJSON(w, http.StatusBadGateway, wire.ErrInternal, err.Error())
		return
	}
	if !grant.admin {
		entities = slices.DeleteFunc(entities, func(entity haEntityState) bool {
			return !grant.allowsEntity(entity.EntityID) || !s.voiceEntityAllowed(entity)
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                true,
		"allow_security_devices": grant.admin && s.deps.Cfg.SmartHome.AllowSecurityDevices,
		"entities":               entities,
	})
}

func normalizeSmartHomePhrase(text string) string {
	s := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(text)), "ё", "е")
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' {
			b.WriteRune(r)
			space = false
		} else if unicode.IsSpace(r) && b.Len() > 0 && !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *Server) smartHomeVoice(w http.ResponseWriter, r *http.Request) {
	var grant smartHomeGrant
	if s.deps.Cfg.SmartHome.Enabled {
		var ok bool
		grant, ok = s.smartHomeAccess(w, r)
		if !ok {
			return
		}
	}
	var in struct {
		Text string `json:"text"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	if !s.deps.Cfg.SmartHome.Enabled {
		writeJSON(w, http.StatusOK, map[string]any{
			"handled": false,
			"reply":   "Умный дом не настроен на сервере",
		})
		return
	}
	norm := normalizeSmartHomePhrase(in.Text)
	if norm == "" {
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "text is required")
		return
	}

	// Explicit fail-closed security check before inspecting entities.
	if !s.deps.Cfg.SmartHome.AllowSecurityDevices && isSecurityKeyword(norm) {
		failJSON(w, http.StatusForbidden, wire.ErrForbidden, "управление замками, воротами и сигнализацией запрещено политикой безопасности")
		return
	}

	action, targetQuery, tempVal, hasTemp := parseSmartHomeVoiceIntent(norm)
	if action == "" || targetQuery == "" {
		writeJSON(w, http.StatusOK, map[string]any{"handled": false})
		return
	}
	if !grant.admin && !slices.Contains(grant.Actions, action) {
		failJSON(w, http.StatusForbidden, wire.ErrForbidden, "smart home action is not granted to this device")
		return
	}

	// Resolve alias if present
	if mapped, ok := s.deps.Cfg.SmartHome.Aliases[targetQuery]; ok && mapped != "" {
		targetQuery = mapped
	}

	var matchedEntity haEntityState
	var found bool
	if strings.Contains(targetQuery, ".") {
		if !grant.allowsEntity(targetQuery) {
			failJSON(w, http.StatusForbidden, wire.ErrForbidden, "smart home entity is not granted to this device")
			return
		}
		matchedEntity = haEntityState{EntityID: targetQuery, Name: targetQuery}
		parts := strings.SplitN(targetQuery, ".", 2)
		matchedEntity.Domain = parts[0]
		found = true
	} else {
		entities, err := s.fetchSmartHomeEntities(r.Context())
		if err != nil {
			failJSON(w, http.StatusBadGateway, wire.ErrInternal, err.Error())
			return
		}
		for _, ent := range entities {
			if !grant.allowsEntity(ent.EntityID) || !s.voiceEntityAllowed(ent) {
				continue
			}
			nName := normalizeSmartHomePhrase(ent.Name)
			if nName == targetQuery || strings.Contains(nName, targetQuery) || strings.Contains(ent.EntityID, targetQuery) {
				matchedEntity = ent
				found = true
				break
			}
		}
	}
	if !found {
		writeJSON(w, http.StatusOK, map[string]any{
			"handled": true,
			"reply":   fmt.Sprintf("Устройство умного дома «%s» не найдено", targetQuery),
		})
		return
	}

	allowed, securityBlocked := s.isEntityAllowed(matchedEntity.EntityID)
	if !allowed {
		if securityBlocked {
			failJSON(w, http.StatusForbidden, wire.ErrForbidden, "управление этим охранным устройством запрещено политикой безопасности")
			return
		}
		failJSON(w, http.StatusForbidden, wire.ErrForbidden, "устройство не входит в разрешённый список")
		return
	}
	// The voice bridge only issues direct device actions. Scripts, scenes,
	// covers and helper entities can trigger security actions indirectly.
	if !s.voiceEntityAllowed(matchedEntity) {
		failJSON(w, http.StatusForbidden, wire.ErrForbidden, "домен недоступен для голосового управления")
		return
	}

	payload := map[string]any{"entity_id": matchedEntity.EntityID}
	service := action
	var reply string
	label := matchedEntity.Name
	if label == "" {
		label = matchedEntity.EntityID
	}

	switch action {
	case "set_temperature":
		if !hasTemp || matchedEntity.Domain != "climate" {
			writeJSON(w, http.StatusOK, map[string]any{
				"handled": true,
				"reply":   "Укажите термостат и температуру для настройки",
			})
			return
		}
		service = "set_temperature"
		payload["temperature"] = tempVal
		reply = fmt.Sprintf("Устанавливаю температуру %d°C на %s", tempVal, label)
	case "turn_on":
		reply = "Включаю " + label
	case "turn_off":
		reply = "Выключаю " + label
	default:
		reply = "Выполняю команду для " + label
	}

	if err := s.callSmartHomeService(r.Context(), matchedEntity.Domain, service, payload); err != nil {
		failJSON(w, http.StatusBadGateway, wire.ErrInternal, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"handled":   true,
		"reply":     reply,
		"entity_id": matchedEntity.EntityID,
		"service":   matchedEntity.Domain + "/" + service,
	})
}

func (s *Server) voiceEntityAllowed(entity haEntityState) bool {
	if isSecurityKeyword(entity.EntityID) || isSecurityKeyword(entity.Name) {
		return false
	}
	switch entity.Domain {
	case "light", "fan", "climate":
		return true
	case "switch":
		return slices.Contains(s.deps.Cfg.SmartHome.AllowedEntities, entity.EntityID)
	default:
		return false
	}
}

func parseSmartHomeVoiceIntent(norm string) (action, target string, temp int, hasTemp bool) {
	if rest, ok := trimSmartHomePrefix(norm, "включи ", "активируй ", "запусти "); ok {
		return "turn_on", rest, 0, false
	}
	if rest, ok := trimSmartHomePrefix(norm, "выключи ", "отключи ", "останови "); ok {
		return "turn_off", rest, 0, false
	}
	if rest, ok := trimSmartHomePrefix(norm, "открой "); ok {
		return "turn_on", rest, 0, false
	}
	if rest, ok := trimSmartHomePrefix(norm, "закрой "); ok {
		return "turn_off", rest, 0, false
	}
	if rest, ok := trimSmartHomePrefix(norm, "установи температуру ", "поставь температуру "); ok {
		fields := strings.Fields(rest)
		for i, f := range fields {
			if f == "на" && i+1 < len(fields) {
				if val, err := strconv.Atoi(fields[i+1]); err == nil && val >= 5 && val <= 35 {
					targetName := strings.TrimSpace(strings.Join(fields[:i], " "))
					if targetName == "" {
						targetName = "термостат"
					}
					return "set_temperature", targetName, val, true
				}
			}
		}
	}
	return "", "", 0, false
}

func trimSmartHomePrefix(s string, prefixes ...string) (string, bool) {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return strings.TrimSpace(strings.TrimPrefix(s, p)), true
		}
	}
	return "", false
}
