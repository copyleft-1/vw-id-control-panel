#!/bin/sh
# 替换 /data/lamp-panel/lamp-panel 并重启（自行确认路径与进程名）
cd /data/lamp-panel || exit 1
[ -f lamp-panel.bak ] || cp -p lamp-panel lamp-panel.bak
for p in $(pidof lamp-panel); do kill "$p"; done
sleep 1
mv -f lamp-panel.new lamp-panel || exit 1
chmod 755 lamp-panel
setsid ./lamp-panel /data/lamp-panel/functions.json >/tmp/lamp-panel.log 2>&1 </dev/null &
sleep 3
ps -ef | grep -v grep | grep lamp-panel
curl -s -m 3 http://127.0.0.1:8080/api/charging
echo