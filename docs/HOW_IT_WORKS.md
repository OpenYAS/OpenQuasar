# Как работает OpenQuasar

Go-сервер маршрутизирует команды по Wire v1. Go-клиент собирает прикладные подсистемы и получает аудио, ввод и LED через YASS.

- [Текущая архитектура](architecture/CURRENT_ARCHITECTURE.md) показывает границы пакетов, режимы и входные точки.
- [Голосовой тракт](voice/CURRENT_VOICE_PIPELINE.md) описывает TextInput, VoiceInput, ASR, TTS, споттер и Mute.
- [Интеграция YASS](yass-integration.md) связывает аппаратный поток с приложением.
- Медиаплеер находится в [client/pkg/media](../client/pkg/media/), таймеры в [client/pkg/alarms](../client/pkg/alarms/), дополнение Spotify в [client/pkg/spotify](../client/pkg/spotify/).
- [Матрица совместимости](compatibility/CURRENT_STATUS.md) связывает каждое заявление о работоспособности с областью проверки.
