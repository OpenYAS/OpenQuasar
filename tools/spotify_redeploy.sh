#!/bin/sh
# spotify_redeploy.sh — восстановление Spotify-дополнения OpenQuasar на колонке
# после перезагрузки (RAM-инсталляция исчезает, на flash остаются soloist.run и кэш).
#
# Использование (из корня репозитория, Git Bash / Linux):
#   ADB="R:/Software/ADB/adb.exe" SPEAKER=10.10.10.144:5555 \
#   SOLOIST_TARBALL=R:/OpenYa/reverse/quasar/.tmp_horohi/soloist-station-lite.tar.gz \
#   ./tools/spotify_redeploy.sh
#
# Переменные:
#   ADB               путь к adb (по умолчанию adb из PATH)
#   SPEAKER           адрес колонки (по умолчанию 10.10.10.144:5555)
#   SOLOIST_TARBALL   архив с дистрибутивом soloist (bin/soloist + lib64/)
#   SPOTIFY_API_KEY   ключ Soloist, прописывается в client.yaml
#   CLIENT_YAML       готовый client.yaml на хосте (иначе правится на устройстве)
set -e

# Git Bash / MSYS: отключаем преобразование Unix-путей в Windows-пути
# (иначе adb push /tmp/... уходит в C:/Program Files/Git/tmp/...)
export MSYS_NO_PATHCONV=1
export MSYS2_ARG_CONV_EXCL="*"

ADB="${ADB:-adb}"
SPEAKER="${SPEAKER:-10.10.10.144:5555}"
SOLOIST_TARBALL="${SOLOIST_TARBALL:-}"
SPOTIFY_API_KEY="${SPOTIFY_API_KEY:-}"
DEV_DIR=/tmp/openquasar
SPOT_DIR=$DEV_DIR/spotify

adb_sh() { "$ADB" -s "$SPEAKER" shell "$@"; }

echo "=== 1. Сборка openquasar-client (linux/arm64)"
export GOROOT="${GOROOT:-R:/OpenYa/reverse/quasar/.toolchains/go}"
GOOS=linux GOARCH=arm64 "$GOROOT/bin/go.exe" build -o openquasar-client ./client/cmd/openquasar-client

echo "=== 2. Подключение к колонке"
"$ADB" connect "$SPEAKER" >/dev/null 2>&1 || true
adb_sh "echo connected"

echo "=== 3. Базовая инсталляция в RAM ($DEV_DIR)"
adb_sh "mkdir -p $DEV_DIR"
"$ADB" -s "$SPEAKER" push openquasar-client $DEV_DIR/openquasar-client >/dev/null
adb_sh "chmod 755 $DEV_DIR/openquasar-client"

if ! adb_sh "test -f $DEV_DIR/client.yaml" 2>/dev/null; then
  echo "!! $DEV_DIR/client.yaml отсутствует — создайте конфиг (см. docs/spotify-addon.md, раздел 5.1)"
fi

echo "=== 4. Дистрибутив Soloist (bin + lib64)"
if adb_sh "test -x $SPOT_DIR/bin/soloist -o -f $SPOT_DIR/bin/soloist.gz" 2>/dev/null; then
  echo "уже установлен, пропускаю"
elif [ -n "$SOLOIST_TARBALL" ] && [ -f "$SOLOIST_TARBALL" ]; then
  "$ADB" -s "$SPEAKER" push "$SOLOIST_TARBALL" /tmp/soloist-dist.tar.gz >/dev/null
  adb_sh "mkdir -p $SPOT_DIR && gzip -dc /tmp/soloist-dist.tar.gz | tar -xf - -C $SPOT_DIR ./bin ./lib64 && rm -f /tmp/soloist-dist.tar.gz"
  adb_sh "chmod 755 $SPOT_DIR/bin/* $SPOT_DIR/lib64/*.so* $SPOT_DIR/lib64/ld-linux* 2>/dev/null; true"
  # сжатие бинарника для экономии tmpfs (распаковка идет на flash при старте)
  adb_sh "cd $SPOT_DIR/bin && gzip -9 soloist 2>/dev/null; true"
  adb_sh "ls -la $SPOT_DIR/bin $SPOT_DIR/lib64 | head -n 8"
else
  echo "!! SOLOIST_TARBALL не задан и $SPOT_DIR/bin пуст — Soloist не будет запущен."
  echo "   Укажите SOLOIST_TARBALL (архив bin/+lib64/) или подключите внешний демон на ws_port."
fi

if [ -n "$SPOTIFY_API_KEY" ]; then
  adb_sh "sed -i 's|  api_key: \"[^\"]*\"|  api_key: \"$SPOTIFY_API_KEY\"|' $DEV_DIR/client.yaml 2>/dev/null; true"
fi

echo "=== 5. Скрипты управления"
adb_sh "cat > $DEV_DIR/start.sh << 'EOF'
#!/bin/sh
cd /tmp/openquasar
[ -f $DEV_DIR/client.pid ] && kill -9 \$(cat $DEV_DIR/client.pid) 2>/dev/null
killall -9 openquasar-client 2>/dev/null
# стоковый Quasar после перезагрузки занимает Glagol 1961 — останавливаем
killall -9 maind quasar_launcher2 spotiya 2>/dev/null
# ротация лога: держим последние 2000 строк (лог растёт ~2 МБ/день)
[ -f $DEV_DIR/client.log ] && tail -n 2000 $DEV_DIR/client.log > $DEV_DIR/client.log.tmp && mv -f $DEV_DIR/client.log.tmp $DEV_DIR/client.log
for id in \$(ipcs -s 2>/dev/null | awk '{if (\$2 ~ /^[0-9]+\$/) print \$2}'); do ipcrm -s \$id 2>/dev/null; done
for id in \$(ipcs -m 2>/dev/null | awk '{if (\$2 ~ /^[0-9]+\$/) print \$2}'); do ipcrm -m \$id 2>/dev/null; done
amixer set 'Master' 25% >/dev/null 2>&1
amixer sset 'SPK mute' off >/dev/null 2>&1
export SSL_CERT_FILE=/system/vendor/quasar/certs/ca-certificates.crt
nohup $DEV_DIR/openquasar-client -config $DEV_DIR/client.yaml -glagol 0.0.0.0:1961 -sdk-gateway 127.0.0.1:9850 > $DEV_DIR/client.log 2>&1 &
echo \$! > $DEV_DIR/client.pid
echo \"OpenQuasar Client started with PID \$(cat $DEV_DIR/client.pid)\"
EOF
chmod 755 $DEV_DIR/start.sh
cat > $DEV_DIR/status.sh << 'EOF'
#!/bin/sh
if kill -0 \$(cat /tmp/openquasar/client.pid 2>/dev/null) 2>/dev/null; then
  echo \"OpenQuasar Client is RUNNING (PID \$(cat /tmp/openquasar/client.pid))\"
else
  echo \"OpenQuasar Client is NOT running\"
fi
tail -n 25 /tmp/openquasar/client.log
EOF
chmod 755 $DEV_DIR/status.sh
cat > $DEV_DIR/stop.sh << 'EOF'
#!/bin/sh
kill -9 \$(cat /tmp/openquasar/client.pid 2>/dev/null) 2>/dev/null
killall -9 openquasar-client ld-linux-aarch64.so.1 2>/dev/null
echo stopped
EOF
chmod 755 $DEV_DIR/stop.sh"

echo "=== 6. Запуск и проверка"
adb_sh "$DEV_DIR/start.sh"
sleep 10
adb_sh "$DEV_DIR/status.sh" | head -n 8
adb_sh "$DEV_DIR/openquasar-client cli spotify status 2>&1 | grep -a -E 'Connected|Logged in'"
echo "=== Готово. Если Logged in: false — привяжите аккаунт в приложении Spotify"
echo "    (Devices → «Station Lite Spotify» → запустить любой трек)."
