// Package storage — персистентность Quasar Server на SQLite (modernc.org/sqlite,
// чистый Go, без cgo — кросс-сборка windows/linux/arm64 без тулчейнов).
package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store обёртка над *sql.DB с методами домена. Все методы потокобезопасны
// (database/sql поддерживает параллельные запросы; WAL включён в DSN).
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS devices (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL DEFAULT '',
  model       TEXT NOT NULL DEFAULT '',
  platform    TEXT NOT NULL DEFAULT '',
  firmware    TEXT NOT NULL DEFAULT '',
  token_hash  TEXT NOT NULL DEFAULT '',
  capabilities TEXT NOT NULL DEFAULT '{}',
  first_seen  INTEGER NOT NULL,
  last_seen   INTEGER NOT NULL,
  registered_by TEXT NOT NULL DEFAULT 'hello'
);
CREATE TABLE IF NOT EXISTS device_state (
  device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
  state     TEXT NOT NULL DEFAULT '{}',
  updated   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
  seq       INTEGER PRIMARY KEY AUTOINCREMENT,
  time      INTEGER NOT NULL,
  type      TEXT NOT NULL,
  device_id TEXT NOT NULL DEFAULT '',
  data      TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_events_time ON events(time);
CREATE INDEX IF NOT EXISTS idx_events_device ON events(device_id);
CREATE TABLE IF NOT EXISTS commands (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  request_id TEXT NOT NULL,
  device_id  TEXT NOT NULL,
  command    TEXT NOT NULL,
  payload    TEXT NOT NULL DEFAULT '{}',
  status     TEXT NOT NULL,            -- sent | ok | error | timeout
  result     TEXT NOT NULL DEFAULT '',
  error      TEXT NOT NULL DEFAULT '',
  created    INTEGER NOT NULL,
  completed  INTEGER NOT NULL DEFAULT 0,
  UNIQUE(device_id, request_id)
);
CREATE INDEX IF NOT EXISTS idx_commands_device ON commands(device_id, id);
CREATE TABLE IF NOT EXISTS ai_profiles (
  id                TEXT PRIMARY KEY,
  name              TEXT NOT NULL,
  description       TEXT NOT NULL DEFAULT '',
  provider_id       TEXT NOT NULL,
  model_id          TEXT NOT NULL,
  system_prompt     TEXT NOT NULL DEFAULT '',
  temperature       REAL,
  max_tokens        INTEGER NOT NULL DEFAULT 0,
  streaming         INTEGER NOT NULL DEFAULT 1,
  allowed_tools     TEXT NOT NULL DEFAULT '[]',
  context_retention INTEGER NOT NULL DEFAULT 10,
  routing_mode      TEXT NOT NULL DEFAULT 'custom_ai',
  preferred_asr     TEXT NOT NULL DEFAULT '',
  preferred_tts     TEXT NOT NULL DEFAULT '',
  voice_json        TEXT NOT NULL DEFAULT '{}',
  limits_json       TEXT NOT NULL DEFAULT '{}',
  is_default        INTEGER NOT NULL DEFAULT 0,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS device_groups (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  device_ids  TEXT NOT NULL DEFAULT '[]',
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);
`

// Open открывает базу с WAL и прагмами. Пустой путь — in-memory база
// (file::memory:?cache=shared не нужен: один дискриптор).
func Open(path string) (*Store, error) {
	dsn := path
	if dsn == "" || dsn == ":memory:" {
		dsn = "file::memory:"
	} else {
		dsn = "file:" + strings.ReplaceAll(dsn, "?", "%3F")
	}
	// OQ-A32: оптимизация производительности WAL, кэша и памяти
	dsn += "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-4000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: open: %w", err)
	}
	// Одинwriter-коннект упрощает конкурентность modernc/sqlite.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("storage: schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Checkpoint выполняет wal_checkpoint(TRUNCATE) при завершении работы.
func (s *Store) Checkpoint() error {
	_, err := s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

// Backup creates a consistent online SQLite snapshot at a new path.
func (s *Store) Backup(targetPath string) error {
	if targetPath == "" {
		return errors.New("target backup path is required")
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	if _, err := os.Lstat(targetPath); err == nil {
		return fmt.Errorf("backup target already exists: %w", os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect backup target: %w", err)
	}

	file, err := os.CreateTemp(dir, ".openquasar-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary backup: %w", err)
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary backup: %w", err)
	}
	if _, err := s.db.Exec("VACUUM INTO ?", temporary); err != nil {
		return fmt.Errorf("sqlite backup (vacuum into): %w", err)
	}
	file, err = os.OpenFile(temporary, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("reopen temporary backup: %w", err)
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("flush temporary backup: %w", err)
	}
	// Publish the completed snapshot without replacing a concurrent writer's
	// snapshot or an existing file (including the live database).
	if err := os.Link(temporary, targetPath); err != nil {
		return fmt.Errorf("publish backup: %w", err)
	}
	return nil
}

var ErrConflict = errors.New("storage: conflict")

// DeviceRecord — persisted представление устройства.
type DeviceRecord struct {
	ID           string
	Name         string
	Model        string
	Platform     string
	Firmware     string
	TokenHash    string
	Caps         map[string]bool
	FirstSeen    time.Time
	LastSeen     time.Time
	RegisteredBy string
}

// UpsertDevice создаёт или обновляет метаданные устройства.
func (s *Store) UpsertDevice(r DeviceRecord) error {
	caps, err := json.Marshal(r.Caps)
	if err != nil {
		return err
	}
	if r.Caps == nil {
		caps = []byte("{}")
	}
	if r.RegisteredBy == "" {
		r.RegisteredBy = "hello"
	}
	_, err = s.db.Exec(`INSERT INTO devices
		(id,name,model,platform,firmware,token_hash,capabilities,first_seen,last_seen,registered_by)
		VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
		  name=excluded.name, model=excluded.model, platform=excluded.platform,
		  firmware=excluded.firmware,
		  token_hash=CASE WHEN excluded.token_hash!='' THEN excluded.token_hash ELSE devices.token_hash END,
		  capabilities=excluded.capabilities, last_seen=excluded.last_seen,
		  registered_by=excluded.registered_by`,
		r.ID, r.Name, r.Model, r.Platform, r.Firmware, r.TokenHash, string(caps),
		r.FirstSeen.UnixMilli(), r.LastSeen.UnixMilli(), r.RegisteredBy)
	return err
}

func (s *Store) SetTokenHash(id string, hash string) error {
	_, err := s.db.Exec(`UPDATE devices SET token_hash=? WHERE id=?`, hash, id)
	return err
}

// SetDeviceToken регистрирует устройство с токеном; ошибка при конфликте PK.
func (s *Store) SetDeviceToken(id, hash string) error {
	_, err := s.db.Exec(`INSERT INTO devices (id, token_hash, first_seen, last_seen)
		VALUES (?,?,?,?) ON CONFLICT(id) DO UPDATE SET token_hash=excluded.token_hash`,
		id, hash, time.Now().UnixMilli(), time.Now().UnixMilli())
	return err
}

func (s *Store) Devices() ([]DeviceRecord, error) {
	rows, err := s.db.Query(`SELECT id,name,model,platform,firmware,token_hash,capabilities,first_seen,last_seen,registered_by FROM devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeviceRecord
	for rows.Next() {
		var r DeviceRecord
		var caps string
		var fs, ls int64
		if err := rows.Scan(&r.ID, &r.Name, &r.Model, &r.Platform, &r.Firmware, &r.TokenHash, &caps, &fs, &ls, &r.RegisteredBy); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(caps), &r.Caps)
		r.FirstSeen = time.UnixMilli(fs)
		r.LastSeen = time.UnixMilli(ls)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Device(id string) (DeviceRecord, bool, error) {
	rows, err := s.db.Query(`SELECT id,name,model,platform,firmware,token_hash,capabilities,first_seen,last_seen,registered_by
		FROM devices WHERE id=?`, id)
	if err != nil {
		return DeviceRecord{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return DeviceRecord{}, false, rows.Err()
	}
	var r DeviceRecord
	var caps string
	var fs, ls int64
	if err := rows.Scan(&r.ID, &r.Name, &r.Model, &r.Platform, &r.Firmware, &r.TokenHash, &caps, &fs, &ls, &r.RegisteredBy); err != nil {
		return DeviceRecord{}, false, err
	}
	json.Unmarshal([]byte(caps), &r.Caps)
	r.FirstSeen = time.UnixMilli(fs)
	r.LastSeen = time.UnixMilli(ls)
	return r, true, nil
}

func (s *Store) DeleteDevice(id string) error {
	_, err := s.db.Exec(`DELETE FROM devices WHERE id=?`, id)
	return err
}

func (s *Store) TouchDevice(id string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE devices SET last_seen=? WHERE id=?`, t.UnixMilli(), id)
	return err
}

// SaveState сохраняет полное состояние устройства (JSON).
func (s *Store) SaveState(id string, state json.RawMessage, t time.Time) error {
	_, err := s.db.Exec(`INSERT INTO device_state (device_id,state,updated) VALUES (?,?,?)
		ON CONFLICT(device_id) DO UPDATE SET state=excluded.state, updated=excluded.updated`,
		id, string(state), t.UnixMilli())
	return err
}

func (s *Store) State(id string) (json.RawMessage, time.Time, bool, error) {
	rows, err := s.db.Query(`SELECT state,updated FROM device_state WHERE device_id=?`, id)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, time.Time{}, false, rows.Err()
	}
	var st string
	var up int64
	if err := rows.Scan(&st, &up); err != nil {
		return nil, time.Time{}, false, err
	}
	return json.RawMessage(st), time.UnixMilli(up), true, nil
}

// InsertEvent записывает событие и возвращает присвоенный seq.
func (s *Store) InsertEvent(t time.Time, typ, deviceID string, data any) (int64, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO events (time,type,device_id,data) VALUES (?,?,?,?)`,
		t.UnixMilli(), typ, deviceID, string(b))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Events(since int64, limit int) ([]EventRow, error) {
	if limit <= 0 || limit > 10000 {
		limit = 1000
	}
	rows, err := s.db.Query(`SELECT seq,time,type,device_id,data FROM events WHERE seq>? ORDER BY seq LIMIT ?`, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRow
	for rows.Next() {
		var r EventRow
		var ts int64
		var data string
		if err := rows.Scan(&r.Seq, &ts, &r.Type, &r.DeviceID, &data); err != nil {
			return nil, err
		}
		r.Data = json.RawMessage(data)
		r.Time = time.UnixMilli(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

type EventRow struct {
	Seq      int64           `json:"seq"`
	Time     time.Time       `json:"time"`
	Type     string          `json:"type"`
	DeviceID string          `json:"device_id"`
	Data     json.RawMessage `json:"data"`
}

// InsertCommand фиксирует отправку команды; повторный (device_id,request_id)
// возвращает ErrConflict (идемпотентность на уровне БД).
func (s *Store) InsertCommand(deviceID, requestID, command string, payload json.RawMessage, t time.Time) error {
	if payload == nil {
		payload = json.RawMessage("{}")
	}
	_, err := s.db.Exec(`INSERT INTO commands (request_id,device_id,command,payload,status,created)
		VALUES (?,?,?,?, 'sent', ?)`, requestID, deviceID, command, string(payload), t.UnixMilli())
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrConflict
	}
	return err
}

func (s *Store) FinishCommand(deviceID, requestID, status string, result json.RawMessage, errMsg string, t time.Time) error {
	if result == nil {
		result = json.RawMessage("{}")
	}
	_, err := s.db.Exec(`UPDATE commands SET status=?, result=?, error=?, completed=? WHERE device_id=? AND request_id=?`,
		status, string(result), errMsg, t.UnixMilli(), deviceID, requestID)
	return err
}

func (s *Store) CommandHistory(deviceID string, limit int) ([]CommandRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id,request_id,command,status,error,created,completed FROM commands
		WHERE device_id=? ORDER BY id DESC LIMIT ?`, deviceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CommandRow
	for rows.Next() {
		var r CommandRow
		var cr, cc int64
		if err := rows.Scan(&r.ID, &r.RequestID, &r.Command, &r.Status, &r.Error, &cr, &cc); err != nil {
			return nil, err
		}
		r.Created = time.UnixMilli(cr)
		r.Completed = time.UnixMilli(cc)
		out = append(out, r)
	}
	return out, rows.Err()
}

type CommandRow struct {
	ID        int64     `json:"id"`
	RequestID string    `json:"request_id"`
	Command   string    `json:"command"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Created   time.Time `json:"created"`
	Completed time.Time `json:"completed,omitempty"`
}

// AIProfileRecord — persisted представление профиля ассистента в SQLite.
// Не содержит секретов или API-ключей (ключи хранятся в конфигурации провайдеров).
type AIProfileRecord struct {
	ID               string
	Name             string
	Description      string
	ProviderID       string
	ModelID          string
	SystemPrompt     string
	Temperature      *float64
	MaxTokens        int
	Streaming        bool
	AllowedToolsJSON string
	ContextRetention int
	RoutingMode      string
	PreferredASR     string
	PreferredTTS     string
	VoiceJSON        string
	LimitsJSON       string
	IsDefault        bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// SaveAIProfile сохраняет или обновляет профиль ассистента в SQLite.
func (s *Store) SaveAIProfile(rec AIProfileRecord) error {
	streamingInt := 0
	if rec.Streaming {
		streamingInt = 1
	}
	isDefaultInt := 0
	if rec.IsDefault {
		isDefaultInt = 1
	}

	_, err := s.db.Exec(`INSERT INTO ai_profiles (
		id, name, description, provider_id, model_id, system_prompt,
		temperature, max_tokens, streaming, allowed_tools, context_retention,
		routing_mode, preferred_asr, preferred_tts, voice_json, limits_json,
		is_default, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO UPDATE SET
		name=excluded.name,
		description=excluded.description,
		provider_id=excluded.provider_id,
		model_id=excluded.model_id,
		system_prompt=excluded.system_prompt,
		temperature=excluded.temperature,
		max_tokens=excluded.max_tokens,
		streaming=excluded.streaming,
		allowed_tools=excluded.allowed_tools,
		context_retention=excluded.context_retention,
		routing_mode=excluded.routing_mode,
		preferred_asr=excluded.preferred_asr,
		preferred_tts=excluded.preferred_tts,
		voice_json=excluded.voice_json,
		limits_json=excluded.limits_json,
		is_default=excluded.is_default,
		updated_at=excluded.updated_at`,
		rec.ID, rec.Name, rec.Description, rec.ProviderID, rec.ModelID, rec.SystemPrompt,
		rec.Temperature, rec.MaxTokens, streamingInt, rec.AllowedToolsJSON, rec.ContextRetention,
		rec.RoutingMode, rec.PreferredASR, rec.PreferredTTS, rec.VoiceJSON, rec.LimitsJSON,
		isDefaultInt, rec.CreatedAt.UnixMilli(), rec.UpdatedAt.UnixMilli(),
	)
	return err
}

// ListAIProfiles возвращает все сохранённые профили ассистентов из SQLite.
func (s *Store) ListAIProfiles() ([]AIProfileRecord, error) {
	rows, err := s.db.Query(`SELECT
		id, name, description, provider_id, model_id, system_prompt,
		temperature, max_tokens, streaming, allowed_tools, context_retention,
		routing_mode, preferred_asr, preferred_tts, voice_json, limits_json,
		is_default, created_at, updated_at
	FROM ai_profiles ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []AIProfileRecord
	for rows.Next() {
		var r AIProfileRecord
		var streamingInt, isDefaultInt int
		var createdMs, updatedMs int64

		if err := rows.Scan(
			&r.ID, &r.Name, &r.Description, &r.ProviderID, &r.ModelID, &r.SystemPrompt,
			&r.Temperature, &r.MaxTokens, &streamingInt, &r.AllowedToolsJSON, &r.ContextRetention,
			&r.RoutingMode, &r.PreferredASR, &r.PreferredTTS, &r.VoiceJSON, &r.LimitsJSON,
			&isDefaultInt, &createdMs, &updatedMs,
		); err != nil {
			return nil, err
		}

		r.Streaming = streamingInt == 1
		r.IsDefault = isDefaultInt == 1
		r.CreatedAt = time.UnixMilli(createdMs)
		r.UpdatedAt = time.UnixMilli(updatedMs)
		result = append(result, r)
	}
	return result, rows.Err()
}

// DeleteAIProfile удаляет профиль из SQLite по ID.
func (s *Store) DeleteAIProfile(id string) error {
	_, err := s.db.Exec(`DELETE FROM ai_profiles WHERE id=?`, id)
	return err
}
