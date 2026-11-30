# Автономный OpenQuasar Client

`client/cmd/openquasar-client.runDaemon` загружает `clientconf.Config` и один раз строит `app.Runtime`. `app.Build` открывает YASS, input Hub, таймеры, MediaPlayer, плагины, Coordinator и Spotter по локальной конфигурации. `Runtime.Shutdown` освобождает этот граф ресурсов.

- Standalone включается при отсутствующем или пустом `server_url`. Явный аргумент `-server=` отключает адрес, заданный в YAML. У локального профиля отсутствует требование к Wire-токену. `device_id` сохраняет роль локальной идентичности и на станции может быть определён автоматически.
- Managed добавляет фоновую сессию после сборки того же runtime. Временные ошибки обрабатываются переподключением с backoff в `Session.Run`. После ошибки авторизации или несовместимой версии завершается Wire, локальные службы продолжают работать. В этом случае для новой попытки запускают daemon с исправленной конфигурацией.
- За полное состояние после повторной регистрации отвечают `server/internal/session` (`state.request`) и `device.Handler.State` на клиенте. `native.Device.OnLink/OnUnlink` привязывают подписки к соединению. Плеер, таймеры и аппаратный ввод остаются в `app.Runtime`.

Сетевые функции Яндекса и Spotify используют собственные учётные данные. При явном выборе `voice.asr_provider: openquasar-server` требуется URL серверного ASR, остальные локальные службы от этого выбора не зависят. Локальный HTTP SDK запускается флагом `-sdk-gateway`.

Проверки — `TestLocalOnlyConfigWithoutServerFields`, `TestDaemonKeepsLocalSDKWithoutWire`, интеграционный сценарий переподключения. Статус сценариев приведён в [матрице совместимости](../compatibility/CURRENT_STATUS.md).
