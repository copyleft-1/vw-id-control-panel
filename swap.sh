#!/bin/sh
# 替换 /data/control-panel/control-panel 并重启（自行确认路径与进程名）
cd /data/control-panel || exit 1
[ -f control-panel.bak ] || cp -p control-panel control-panel.bak
for p in $(pidof control-panel); do kill "$p"; done
sleep 1
mv -f control-panel.new control-panel || exit 1
chmod 755 control-panel
setsid ./control-panel /data/control-panel/functions.json >/tmp/control-panel.log 2>&1 </dev/null &
sleep 3
ps -ef | grep -v grep | grep control-panel
curl -s -m 3 http://127.0.0.1:18080/api/charging
echo