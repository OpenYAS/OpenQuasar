package api

import (
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/config"
)

type smartHomeRequestQuota struct {
	mu     sync.Mutex
	minute int64
	perID  map[string]int
}

func (q *smartHomeRequestQuota) allow(id string, limit int, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	minute := now.Unix() / 60
	if q.perID == nil || minute != q.minute {
		q.minute = minute
		q.perID = make(map[string]int)
	}
	if q.perID[id] >= limit {
		return false
	}
	q.perID[id]++
	return true
}

type smartHomeGrant struct {
	admin bool
	config.SmartHomeDevicePermission
}

func (g smartHomeGrant) allowsEntity(entityID string) bool {
	return g.admin || slices.Contains(g.Entities, entityID)
}

// Called after the API middleware verifies that the bearer belongs to the
// provided device ID. Quota is consumed before decoding or calling HA.
func (s *Server) smartHomeAccess(w http.ResponseWriter, r *http.Request) (smartHomeGrant, bool) {
	if s.adminAuthorized(r) {
		return smartHomeGrant{admin: true}, true
	}
	id := r.Header.Get("X-Device-ID")
	cfg := &s.deps.Cfg.SmartHome
	permission, ok := cfg.DevicePermissions[id]
	if !ok || len(permission.Entities) == 0 || len(permission.Actions) == 0 {
		failJSON(w, http.StatusForbidden, wire.ErrForbidden, "smart home access is not granted to this device")
		return smartHomeGrant{}, false
	}
	now := time.Now()
	if !s.smartHomeQuota.allow(id, cfg.DeviceRequestLimit(), now) {
		w.Header().Set("Retry-After", strconv.FormatInt(60-now.Unix()%60, 10))
		failJSON(w, http.StatusTooManyRequests, "SMART_HOME_RATE_LIMIT", "smart home request quota exceeded")
		return smartHomeGrant{}, false
	}
	return smartHomeGrant{SmartHomeDevicePermission: permission}, true
}
