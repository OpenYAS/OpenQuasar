# Roadmap

> Исторический срез. Результаты и команды относятся к описанному окружению. [Актуальные сведения](docs/compatibility/CURRENT_STATUS.md).

## v1.x (текущая линия)

- [x] Wire v1: hello/welcome/state/commands/heartbeat/events/goodbye
- [x] Server: REST, WS, registry, command router (dedup), events, SQLite, metrics, Svelte `/panel/`
- [x] Client: mock + native (YASS HAL/IPC, local voice, Home Assistant, experimental Multiroom), реконнект
- [x] e2e сценарии; кросс-сборка win/amd64, linux/amd64+arm64+armhf
- [ ] Ротация/отзыв токенов устройств
- [ ] Физическая приёмка моделей кроме Station Lite 1 и multiroom HW-стенд
- [ ] CI в удалённом раннере GitHub Actions
- [ ] Повышение точности Vosk для длительностей, мелкие улучшения UI.
- [ ] Подтверждение профилей Station 1 и Duo Max, арбитраж Native ALSA на целевом оборудовании и физическая синхронизация Multiroom.
- [ ] Приёмка Custom AI с настроенным провайдером.

## Research ([открытые вопросы RE](research/OPEN_QUESTIONS.md))

1. Разрешение vtable parser/serializer в AsioServer/ConnectorChannel →
   прикладной envelope ASIO IPC (OQ-001)
2. Систематический проход protobuf-классов ELF → полная схема QuasarMessage
   (OQ-002, OQ-006)
3. Read-only динамическая сверка на устройстве через ADB: /proc/net/tcp,
   /proc/net/unix, maps, PIE bias (OQ-003)
4. Glagol: полный JSON envelope и URL path (OQ-004)
5. SDK --cli: инициализационные RPC и подписки (OQ-005)
6. `.led` грамматика и драйвер (OQ-007)

## v2 идеи

- Protobuf-представление wire (бинарная компактность) при сохранении JSON-профиля
- mDNS-обнаружение OpenQuasar-устройств (zeroconf)
- C-клиент минимальной версии для ARM32 Buildroot
- Аудио-адаптеры native-клиента за явным разрешением (ALSA)
