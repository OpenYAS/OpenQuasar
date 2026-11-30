#!/usr/bin/env python3
"""
Эталонный автономный скрипт-дополнение на Python для Яндекс Станций.
Демонстрирует работу со Станцией через локальный REST/SSE шлюз OpenQuasar SDK (порт 9850).
Не требует сторонних зависимостей (только стандартная библиотека Python 3).
"""

import json
import sys
import time
import urllib.request
import urllib.error

GATEWAY_BASE = "http://127.0.0.1:9850"

def get_system_info():
    try:
        with urllib.request.urlopen(f"{GATEWAY_BASE}/api/v1/system/info", timeout=3) as resp:
            data = json.loads(resp.read().decode())
            print(f"[*] Станция обнаружена: {data.get('name')} (ID: {data.get('id')}, платформа: {data.get('platform')})")
    except Exception as e:
        print(f"[!] Не удалось подключиться к шлюзу Станции: {e}")
        print("    Убедитесь, что OpenQuasar Client или SDK Daemon запущен.")
        sys.exit(1)

def set_led_color(r: int, g: int, b: int):
    payload = json.dumps({"r": r, "g": g, "b": b}).encode()
    req = urllib.request.Request(
        f"{GATEWAY_BASE}/api/v1/led/color",
        data=payload,
        headers={"Content-Type": "application/json"},
        method="POST"
    )
    try:
        with urllib.request.urlopen(req, timeout=2) as resp:
            return resp.status == 200
    except Exception as e:
        print(f"[!] Ошибка установки цвета: {e}")
        return False

def play_chime(kind: str = "activation"):
    payload = json.dumps({"chime": kind}).encode()
    req = urllib.request.Request(
        f"{GATEWAY_BASE}/api/v1/audio/chime",
        data=payload,
        headers={"Content-Type": "application/json"},
        method="POST"
    )
    try:
        with urllib.request.urlopen(req, timeout=2):
            pass
    except Exception:
        pass

def listen_button_events():
    url = f"{GATEWAY_BASE}/api/v1/input/events"
    req = urllib.request.Request(url, headers={"Accept": "text/event-stream"})
    print(f"[*] Подключение к SSE потоку событий кнопок ({url})...")

    try:
        with urllib.request.urlopen(req) as stream:
            print("[OK] Поток событий открыт. Нажимайте кнопки на колонке (Ctrl+C для выхода):")
            for line in stream:
                line = line.decode("utf-8").strip()
                if line.startswith("data:"):
                    raw_json = line[5:].strip()
                    try:
                        ev = json.loads(raw_json)
                    except json.JSONDecodeError:
                        continue

                    btn = ev.get("button")
                    pressed = ev.get("pressed")

                    if pressed:
                        print(f" -> [НАЖАТИЕ] Кнопка: {btn}")
                        if btn == "volume_up":
                            set_led_color(0, 255, 0) # Зеленый при Vol+
                        elif btn == "volume_down":
                            set_led_color(255, 128, 0) # Оранжевый при Vol-
                        elif btn in ("play_pause", "action"):
                            set_led_color(100, 50, 255) # Фиолетовый
                            play_chime("activation")
                    else:
                        # При отпускании кнопки плавно тушим подсветку
                        time.sleep(0.3)
                        set_led_color(0, 0, 0)

    except KeyboardInterrupt:
        print("\n[*] Завершение работы скрипта.")
        set_led_color(0, 0, 0)
    except Exception as e:
        print(f"[!] Разрыв потока событий: {e}")

def main():
    print("=" * 60)
    print("OpenQuasar Station SDK: Python Companion Script")
    print("=" * 60)
    get_system_info()
    listen_button_events()

if __name__ == "__main__":
    main()
