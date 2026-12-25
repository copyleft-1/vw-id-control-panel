param(
    [Parameter(Mandatory = $true)][string]$CarHost,
    [string]$Dir = $PSScriptRoot,
    [string]$User = 'root'
)
# 部署管理面板到车机（车机必须在线，SSH 可用）
# 用法：pwsh -File deploy-panel.ps1 -CarHost <车机IP>
$ErrorActionPreference = 'Stop'
$bin = Join-Path $Dir 'control-panel-linux-arm64'
if (-not (Test-Path $bin)) { throw "未找到 $bin，请先编译 control-panel-linux-arm64" }

Write-Host "[1/4] 上传二进制 ..."
scp -O $bin "${User}@${CarHost}:/data/control-panel/control-panel.new"
if ($LASTEXITCODE -ne 0) { throw "scp 失败（车机不在线或链路不稳）" }

Write-Host "[2/4] 落位并重启服务 ..."
ssh "${User}@${CarHost}" "chmod +x /data/control-panel/control-panel.new && mv /data/control-panel/control-panel.new /data/control-panel/control-panel && systemctl restart vwhub-control-panel.service"

Write-Host "[3/4] 校验后台接口 ..."
ssh "${User}@${CarHost}" "sleep 1; printf 'api  /api/version -> '; curl -s -o /dev/null -w '%{http_code} %{size_download}B\n' -m3 http://127.0.0.1:18080/api/version"

Write-Host "[4/4] 完成。后台接口仅监听车机本机 127.0.0.1:18080"