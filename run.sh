#!/bin/sh
# 放行车机热点网段访问 8080/8443，然后启动面板
# 用法：CAR_NET=10.173.189.0/24 ./run.sh   （按你的车机热点网段修改 CAR_NET）
NET=${CAR_NET:?set CAR_NET first, e.g. 10.173.189.0/24}
iptables -C INPUT -s "$NET" -p tcp --dport 8080 -j ACCEPT 2>/dev/null \
  || iptables -I INPUT -s "$NET" -p tcp --dport 8080 -j ACCEPT
iptables -C INPUT -s "$NET" -p tcp --dport 8443 -j ACCEPT 2>/dev/null \
  || iptables -I INPUT 1 -s "$NET" -p tcp --dport 8443 -j ACCEPT
cd /data/control-panel || exit 1
exec ./control-panel /data/control-panel/functions.json