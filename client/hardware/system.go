package hardware

import (
	"strconv"

	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
)

// SystemState реализует adapters.SystemStateAdapter поверх системного
// контроллера YASS (метрики /proc собирает pkg/system внутри YASS). Ключи
// совпадают с прежним снимком /proc клиента (load1, uptime_sec, ...), чтобы
// формат device_state не изменился.
type SystemState struct {
	sys hal.SystemController
}

// NewSystemState собирает адаптер системных метрик над YASS.
func NewSystemState(sys hal.SystemController) *SystemState {
	return &SystemState{sys: sys}
}

// Snapshot возвращает строковый снимок метрик; на хостах без источников
// (нет /proc и нет данных батареи) возвращается adapters.ErrUnavailable.
func (s *SystemState) Snapshot() (map[string]string, error) {
	if s.sys == nil {
		return nil, adapters.ErrUnavailable
	}
	st, err := s.sys.Stats()
	if err != nil {
		return nil, mapErr(err)
	}
	hasHostMetrics := st.UptimeSec != 0 || st.MemAvailKB != 0 || st.LoadAvg1 != 0 || st.LoadAvg5 != 0 || st.LoadAvg15 != 0
	hasBattery := st.Battery != nil && (st.Battery.CapacityPercent != nil || st.Battery.Status != "" ||
		st.Battery.HealthPercent != nil || st.Battery.CycleCount != nil || st.Battery.IsPD != nil || st.Battery.PDProtocol != "")
	if !hasHostMetrics && !hasBattery {
		return nil, adapters.ErrUnavailable
	}
	m := map[string]string{}
	if hasHostMetrics {
		m["uptime_sec"] = strconv.FormatInt(st.UptimeSec, 10)
		if st.LoadAvg1 != 0 || st.LoadAvg5 != 0 || st.LoadAvg15 != 0 {
			m["load1"] = strconv.FormatFloat(st.LoadAvg1, 'f', -1, 64)
			m["load5"] = strconv.FormatFloat(st.LoadAvg5, 'f', -1, 64)
			m["load15"] = strconv.FormatFloat(st.LoadAvg15, 'f', -1, 64)
		}
		if st.MemAvailKB != 0 {
			m["mem_available_kb"] = strconv.FormatInt(st.MemAvailKB, 10)
		}
	}
	if hasBattery {
		if st.Battery.CapacityPercent != nil {
			m["battery_percent"] = strconv.Itoa(*st.Battery.CapacityPercent)
		}
		if st.Battery.Status != "" {
			m["battery_status"] = st.Battery.Status
		}
		if st.Battery.HealthPercent != nil {
			m["battery_health_percent"] = strconv.Itoa(*st.Battery.HealthPercent)
		}
		if st.Battery.CycleCount != nil {
			m["battery_cycles"] = strconv.Itoa(*st.Battery.CycleCount)
		}
		if st.Battery.IsPD != nil {
			m["battery_is_pd"] = strconv.FormatBool(*st.Battery.IsPD)
		}
		if st.Battery.PDProtocol != "" {
			m["battery_pd_protocol"] = st.Battery.PDProtocol
		}
	}
	return m, nil
}
