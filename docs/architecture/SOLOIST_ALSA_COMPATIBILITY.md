# ALSA для Soloist на Station Lite

Официальный Linux Soloist открывает PipeWire или PulseAudio. Совместимый ARM64 runtime предоставляет `libpulse.so.0` из apulse, который обращается к ALSA через `libasound.so.2`. DSP и декодирование Spotify остаются внутри Soloist. Штатный OpenQuasar Audio Controller управляет Master, а Soloist передаёт сэмплы напрямую в ALSA через apulse. [Spotify CLI](https://developer.spotify.com/documentation/soloist/reference/command-line) · [apulse](https://github.com/i-rinat/apulse)

**CONFIRMED на Lite 1**. `/etc/asound.conf` направляет default через `soft_volume → dmix_spk_plug → dmix_spk → hw:0,0`. При синтетическом сигнале через `plug:default` ядро показало `RUNNING`, interleaved S16_LE stereo 48 кГц, период 960 и буфер 7680 кадров. После окончания PCM был закрыт, Master остался 39/255 с отображением 15%.

**PARTIALLY VERIFIED**. Bundled loader разрешил зависимости apulse из тестового `lib64/`. Полноценный запуск Spotify должен отдельно показать, какие библиотеки находятся в `/proc/PID/maps`, какие модули преобразования частоты используются, и как проходятся cork, drain, pause и resume. В локальный минимальный архив вошли только статически проверенное замыкание и явно выбранные корни. До прогона Spotify результат для дополнительных ALSA rate plugins и коэффициентов громкости не подтверждён. [Протокол замеров](../audit/SOLOIST_LITE_BENCHMARK.md)
