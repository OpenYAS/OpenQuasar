package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// DeviceGroupRecord — сохранённая именованная группа устройств.
type DeviceGroupRecord struct {
	ID          string
	Name        string
	Description string
	DeviceIDs   []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// SaveDeviceGroup создаёт или обновляет группу устройств в SQLite.
func (s *Store) SaveDeviceGroup(rec DeviceGroupRecord) error {
	ids := dedupeStrings(rec.DeviceIDs)
	rawIDs, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	_, err = s.db.Exec(`INSERT INTO device_groups (id, name, description, device_ids, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name,
			description=excluded.description,
			device_ids=excluded.device_ids,
			updated_at=excluded.updated_at`,
		rec.ID, rec.Name, rec.Description, string(rawIDs),
		rec.CreatedAt.UnixMilli(), rec.UpdatedAt.UnixMilli(),
	)
	return err
}

func scanDeviceGroup(scan func(dest ...any) error) (DeviceGroupRecord, error) {
	var rec DeviceGroupRecord
	var rawIDs string
	var createdMs, updatedMs int64
	if err := scan(&rec.ID, &rec.Name, &rec.Description, &rawIDs, &createdMs, &updatedMs); err != nil {
		return DeviceGroupRecord{}, err
	}
	if err := json.Unmarshal([]byte(rawIDs), &rec.DeviceIDs); err != nil || rec.DeviceIDs == nil {
		rec.DeviceIDs = []string{}
	}
	rec.CreatedAt = time.UnixMilli(createdMs).UTC()
	rec.UpdatedAt = time.UnixMilli(updatedMs).UTC()
	return rec, nil
}

// GetDeviceGroup возвращает сохранённую группу по ID.
func (s *Store) GetDeviceGroup(id string) (DeviceGroupRecord, bool, error) {
	row := s.db.QueryRow(`SELECT id, name, description, device_ids, created_at, updated_at FROM device_groups WHERE id=?`, id)
	rec, err := scanDeviceGroup(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceGroupRecord{}, false, nil
	}
	if err != nil {
		return DeviceGroupRecord{}, false, err
	}
	return rec, true, nil
}

// ListDeviceGroups возвращает все сохранённые группы устройств по возрастанию id.
func (s *Store) ListDeviceGroups() ([]DeviceGroupRecord, error) {
	rows, err := s.db.Query(`SELECT id, name, description, device_ids, created_at, updated_at FROM device_groups ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DeviceGroupRecord
	for rows.Next() {
		rec, err := scanDeviceGroup(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteDeviceGroup удаляет группу по ID и возвращает true, если запись существовала.
func (s *Store) DeleteDeviceGroup(id string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM device_groups WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
