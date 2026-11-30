# Protocol Fixtures — проверенные примеры сообщений

Каждый fixture — валидное сообщение OpenQuasar Wire v1, используется тестами
(`pkg/wire`) и служит эталоном для независимых реализаций.

## device.hello

```json
{
  "type": "device.hello",
  "protocol_version": 1,
  "device": {
    "id": "test-speaker-001",
    "model": "openquasar-reference",
    "name": "Test Speaker",
    "platform": "linux",
    "firmware": "1.0.0",
    "capabilities": {
      "audio.playback": true,
      "audio.volume": true,
      "led.rgb": false,
      "device.state": true
    }
  },
  "auth": { "token": "device-token-1" }
}
```

## server.welcome

```json
{
  "type": "server.welcome",
  "session_id": "sess-0123456789abcdef",
  "server_version": "1.0.0",
  "heartbeat_interval_sec": 30,
  "server_capabilities": ["commands", "state_sync", "events", "heartbeat", "reconnect"]
}
```

## device.state (full)

```json
{
  "type": "device.state",
  "full": true,
  "state": {
    "volume": 35,
    "playing": false,
    "muted": false,
    "track": { "title": "OpenQuasar Signal", "artist": "Mock Player", "index": "0" },
    "extra": { "mode": "mock" },
    "updated_at": "2026-10-24T12:00:00Z"
  }
}
```

## device.command + device.command_result (ok)

```json
{ "type": "device.command", "request_id": "req-002", "command": "volume.set", "payload": { "volume": 50 } }
```

```json
{ "type": "device.command_result", "request_id": "req-002", "status": "ok", "result": { "volume": 50 } }
```

## device.command_result (error)

```json
{
  "type": "device.command_result",
  "request_id": "req-003",
  "status": "error",
  "error_code": "command_unsupported",
  "error": "mock device does not implement led.set"
}
```

## server.error

```json
{ "type": "server.error", "code": "protocol_unsupported", "message": "server speaks protocol v1, client sent v99" }
```

## device.heartbeat / device.goodbye / device.event

```json
{ "type": "device.heartbeat" }
```

```json
{ "type": "device.goodbye" }
```

```json
{ "type": "device.event", "event_type": "button.press", "event_data": { "key": "volume_up", "press": 3 } }
```

## observe.hello

```json
{ "type": "observe.hello", "auth": { "token": "<admin_key>" } }
```

## Примеры из постановки задачи (ЧАСТЬ XII)

Эти формы также разбираются конвертом (`pkg/wire`), поля device_id вне
конверта игнорируются:

```json
{ "type": "device.state", "device_id": "test-speaker-001", "state": { "volume": 35, "playing": false } }
```
