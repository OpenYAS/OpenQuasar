# Boot — загрузка платформы

Основной материал: `docs/architecture/STARTUP.md` и
`docs/original-quasar/01_SYSTEM_AND_STARTUP.md`.

Кратко (подтверждённое):

- Ядро Linux 4.9.68, Buildroot, SoC Amlogic AXG (A113X, 4×Cortex-A53).
- Скрипты поставки: `onboot.sh`, `run.sh`, `q` — окружение, сеть, время
  (chrony, unbound, iptables-обвязка yio_*).
- `launch.json` → maind `--platformd --mediad --updatesd --telemetry
  --fluent-bitd` [EV-0012].
- OTA: `device_ota_update.sh` + `ota_script.pub` (проверка подписи скрипта);
  автоматическая перепрошивка НЕ выполнялась и не выполнялась бы без разрешения.
- Полная цепочка bootrom→u-boot→kernel не исследовалась (вне поставки).
