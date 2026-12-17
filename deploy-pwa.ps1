param(
    [Parameter(Mandatory = $true)][string]$CarHost,
    [string]$Dir = $PSScriptRoot,
    [string]$User = 'root'
)
# 部署 PWA 版面板到车机（车机必须在线，SSH 可用）
# 用法：pwsh -File deploy-pwa.ps1 -CarHost <车机IP>
$ErrorActionPreference = 'Stop'
$bin = Join-Path $Dir 'lamp-panel-linux-arm64'
if (-not (Test-Path $bin)) { throw "未找到 $bin，请先编译 lamp-panel-linux-arm64" }

Write-Host "[1/4] 上传二进制 ..."
scp -O $bin "${User}@${CarHost}:/data/lamp-panel/lamp-panel.new"
if ($LASTEXITCODE -ne 0) { throw "scp 失败（车机不在线或链路不稳）" }

Write-Host "[2/4] 落位并重启服务 ..."
ssh "${User}@${CarHost}" "chmod +x /data/lamp-panel/lamp-panel.new && mv /data/lamp-panel/lamp-panel.new /data/lamp-panel/lamp-panel && systemctl restart vwhub-lamp-panel.service"

Write-Host "[3/4] 校验 HTTP + HTTPS 路由 ..."
ssh "${User}@${CarHost}" "sleep 1; for u in / /manifest.webmanifest /sw.js /icon-192.png /ca.crt; do printf 'http  %s -> ' \$u; curl -s -o /dev/null -w '%{http_code} %{size_download}B\n' -m3 http://127.0.0.1:8080\$u; done; for u in / /manifest.webmanifest /sw.js; do printf 'https %s -> ' \$u; curl -sk -o /dev/null -w '%{http_code} %{size_download}B\n' -m3 https://127.0.0.1:8443\$u; done"

Write-Host "[4/4] 完成。手机访问 https://${CarHost}:8443 并安装 CA 证书：https://${CarHost}:8443/ca.crt"