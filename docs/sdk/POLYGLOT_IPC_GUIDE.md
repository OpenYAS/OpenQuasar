# Руководство по полиглот-плагинам (Python, Bash, Node.js, Rust)

OpenQuasar Station SDK включает встроенный локальный шлюз (`sdk/ipc`), работающий по протоколу HTTP REST и Server-Sent Events (SSE). 

Это позволяет писать дополнения для Станции на **любом языке программирования** без компилятора Go и без изменения исходного кода OpenQuasar.

---

## 1. Параметры подключения

При запуске клиента с `-sdk-gateway 127.0.0.1:9850` локальный шлюз доступен по следующим параметрам.
- **URL:** `http://127.0.0.1:9850`
- **Протокол:** HTTP 1.1 + Server-Sent Events (SSE)
- **Безопасность:** Доступ ограничен локальным интерфейсом (loopback), пароль не требуется.

---

## 2. Справочник REST API эндпоинтов

### 2.1. Светодиоды и индикация

#### Установка цвета всего кольца (RGB):
`POST /api/v1/led/color`
```json
{
  "r": 100,
  "g": 50,
  "b": 255
}
```

#### Установка семантического состояния:
`POST /api/v1/led/state`
```json
{
  "state": "listening"
}
```

#### Запуск анимации .led:
`POST /api/v1/led/pattern`
```json
{
  "name": "alice_listening"
}
```
*Или передача сырого текста анимации:*
```json
{
  "data": "loop\n6B0FFF 00FF00 20\n0000FF FF0000 20\n"
}
```

---

### 2.2. Управление звуком

#### Получение текущей громкости:
`GET /api/v1/audio/volume`
Ответ:
```json
{
  "volume": 72,
  "muted": false
}
```

#### Установка громкости и Mute:
`POST /api/v1/audio/volume`
```json
{
  "volume": 15,
  "muted": false
}
```

#### Воспроизведение звукового сигнала (Earcon Chime):
`POST /api/v1/audio/chime`
```json
{
  "chime": "activation" // "activation" | "cancel" | "error"
}
```

---

### 2.3. Экран часов (Мини 2, Миди, Макс)

#### Вывод текста:
`POST /api/v1/display/text`
```json
{
  "text": "14:30"
}
```

---

### 2.4. Поток событий кнопок в реальном времени (SSE)

`GET /api/v1/input/events`
Эндпоинт отдаёт непрерывный поток событий Server-Sent Events по мере нажатия кнопок на корпусе:
```text
event: connected
data: {"status":"ok"}

event: input
data: {"button":"volume_up","pressed":true,"time":"2026-10-31T15:10:02Z"}

event: input
data: {"button":"volume_up","pressed":false,"time":"2026-10-31T15:10:02.15Z"}
```

---

## 3. Примеры реализации

### 3.1. Bash / Shell скрипт
Мигание красным цветом при ошибке резервного копирования:
```bash
#!/bin/sh
# Включаем красный цвет
curl -s -X POST http://127.0.0.1:9850/api/v1/led/color -d '{"r":255,"g":0,"b":0}'
# Играем сигнал ошибки
curl -s -X POST http://127.0.0.1:9850/api/v1/audio/chime -d '{"chime":"error"}'
sleep 3
# Выключаем подсветку
curl -s -X POST http://127.0.0.1:9850/api/v1/led/state -d '{"state":"off"}'
```

---

### 3.2. Python сервис
Скрипт мониторинга нажатий кнопок:
```python
import json
import urllib.request

def listen_buttons():
    url = "http://127.0.0.1:9850/api/v1/input/events"
    req = urllib.request.Request(url)
    with urllib.request.urlopen(req) as stream:
        for line in stream:
            line = line.decode("utf-8").strip()
            if line.startswith("data:"):
                payload = json.loads(line[5:].strip())
                if payload.get("pressed"):
                    print(f"Кнопка нажата: {payload.get('button')}")

if __name__ == "__main__":
    listen_buttons()
```

---

### 3.3. Node.js сервис
Интеграция с умным домом:
```javascript
const EventSource = require('eventsource');
const es = new EventSource('http://127.0.0.1:9850/api/v1/input/events');

es.addEventListener('input', (event) => {
    const data = JSON.parse(event.data);
    if (data.pressed && data.button === 'play_pause') {
        console.log('Кнопка Play/Pause нажата, переключаем сценарий!');
    }
});
```
