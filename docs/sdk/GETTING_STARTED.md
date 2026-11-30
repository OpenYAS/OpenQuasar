# Быстрый старт с OpenQuasar Station SDK

Это руководство поможет вам за 5 минут настроить окружение, запустить тестовую Станцию (на ПК, эмуляторе или реальной колонке) и написать своё первое дополнение.

---

## 1. Подготовка окружения

### На компьютере (ПК):
Вам понадобятся:
- **Go 1.26+** и локальный модуль YASS по пути из `go.mod`;
- **Python 3.8+** (если вы планируете писать скрипты на Python);
- **ADB** (для загрузки файлов на реальную колонку или эмулятор).

---

## 2. Вариант А: Ваше первое дополнение на Python (без перекомпиляции)

Самый быстрый способ — использовать встроенный локальный шлюз OpenQuasar SDK (`sdk/ipc`), который слушает порт `127.0.0.1:9850`.

### Шаг 1. Запуск клиента со шлюзом SDK
Для разработки запустите mock-клиент на ПК с конфигом из [Quick Start](../../README.md).
Для физической станции используйте [процедуру развёртывания](../DEPLOYMENT.md).
```bash
./bin/openquasar-client -config mock-client.yaml -mode mock -sdk-gateway 127.0.0.1:9850 -cli
```
*(Шлюз автоматически поднимет HTTP API на `http://127.0.0.1:9850`)*.

### Шаг 2. Проверка управления через curl
В соседнем терминале отправьте команду включения фиолетового цвета:
```bash
curl -X POST http://127.0.0.1:9850/api/v1/led/color \
     -H "Content-Type: application/json" \
     -d '{"r": 100, "g": 50, "b": 255}'
```

Установите громкость на 70%:
```bash
curl -X POST http://127.0.0.1:9850/api/v1/audio/volume \
     -H "Content-Type: application/json" \
     -d '{"volume": 70}'
```

### Шаг 3. Реакция на нажатия кнопок на Python (SSE)
Создайте скрипт `smart_button.py`:
```python
import json
import urllib.request

# Подключаемся к потоку аппаратных событий кнопок Станции
req = urllib.request.Request("http://127.0.0.1:9850/api/v1/input/events")
with urllib.request.urlopen(req) as stream:
    print("[*] Подключено к кнопкам Станции. Нажимайте кнопки на колонке...")
    for line in stream:
        line = line.decode("utf-8").strip()
        if line.startswith("data:"):
            data = json.loads(line[5:].strip())
            btn = data.get("button")
            pressed = data.get("pressed")
            if pressed:
                print(f"[КНОПКА] Нажата кнопка: {btn}")
                # При нажатии Play/Pause красим кольцо в зелёный цвет
                if btn == "play_pause":
                    urllib.request.urlopen(
                        urllib.request.Request(
                            "http://127.0.0.1:9850/api/v1/led/color",
                            data=b'{"r": 0, "g": 255, "b": 0}',
                            headers={"Content-Type": "application/json"}
                        )
                    )
```
Запустите его:
```bash
python smart_button.py
```

---

## 3. Вариант Б: Ваше первое дополнение на Go (встроенный плагин)

Если вам нужна максимальная скорость и доступ к голосовому движку Алисы:

### Шаг 1. Создание структуры плагина
```go
package main

import (
	"context"
	"encoding/json"
	"openquasar/sdk/plugin"
)

type MyFirstPlugin struct{}

func (p *MyFirstPlugin) ID() string      { return "my_plugin" }
func (p *MyFirstPlugin) Name() string    { return "Мой первый плагин" }
func (p *MyFirstPlugin) Version() string { return "1.0.0" }

func (p *MyFirstPlugin) Init(ctx context.Context, env plugin.Environment) error {
	// Регистрируем команду, доступную серверу и CLI
	env.RegisterCommand("station.party_mode", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		// Мигаем светодиодами
		_ = env.LED().SetRGB(255, 0, 128)
		// Устанавливаем вечериночную громкость
		_ = env.Audio().SetVolume(15)
		return json.Marshal(map[string]string{"status": "party_started!"})
	})
	return nil
}

func (p *MyFirstPlugin) Start(ctx context.Context) error { return nil }
func (p *MyFirstPlugin) Stop() error                     { return nil }
```

### Шаг 2. Регистрация в клиенте
В `main.go` перед запуском вызовите:
```go
pluginMgr.Register(&MyFirstPlugin{})
```

Теперь команда `station.party_mode` будет автоматически объявлена в возможностях Станции (`capabilities`) на сервере OpenQuasar!
