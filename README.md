# VW ID.3 车辆状态与插件管理 Web 控制台（control-panel）

## 效果截图

| 玻璃主题 | MD3 主题 |
| --- | --- |
| ![玻璃主题](docs/screenshots/panel-glass.png) | ![MD3 主题](docs/screenshots/panel-md3.png) |

一个运行在车机本地的轻量 Web 控制台（Go 静态单文件二进制），提供车辆状态、极智灯光提醒和 VW HUB 插件开关。使用前请先阅读 [DISCLAIMER.md](DISCLAIMER.md)：**仅限个人学习与自有车辆实验，部署和风险由使用者自行承担**。

> 本仓库是脱敏后的公开版本：不包含车辆热点名、个人局域网地址、真实证书私钥、日志或固件；`install-control-panel-native.sh` 内嵌公开构建的通用 Linux ARM64 二进制。部署前请按自己的车机环境修改配置。

> 本服务仅提供网页管理面板，不包含 PWA 离线缓存，也不包含行车记录仪网页端（记录仪只保留车机原生 HMI 页面）。

## 功能

- 车辆状态：动力电池电量 / 充电状态与功率 / 剩余续航 / 整车电源 / 总里程 / 行驶方向 / 海拔 / 12V 电瓶
- 极智灯光提醒：灯带亮度、超速提醒门槛
- 白框修复扫描周期（仅当 `functions` 中 `borderfix` 功能启用时显示）
- 功能插件列表与开关、全部暂停
- MD3 / 玻璃两套视觉主题，浅色 / 深色切换

## 编译

```powershell
go build -o control-panel-win.exe .
$env:GOOS = 'linux'; $env:GOARCH = 'arm64'; $env:CGO_ENABLED = '0'
go build -trimpath -ldflags '-s -w' -o control-panel-linux-arm64 .
```

`main.go` 通过 `//go:embed` 内嵌 `page.html` 和静态资源；修改页面后需要重新编译二进制。仓库内 `certs/` 只有占位文件，不包含任何私钥；启用 HTTPS 前请生成自己的证书并替换（否则仅 HTTP 8080 可用）：

```sh
openssl req -x509 -newkey rsa:2048 -nodes -keyout certs/srv.key -out certs/srv.crt -days 3650 -subj "/CN=vwhub"
cp certs/srv.crt certs/ca.crt
```

（证书只用于局域网 HTTPS 访问；请勿在公开仓库提交真实私钥。）

## 部署到车机（自行操作）

1. 把 `functions.example.json` 复制并改为车机上的 `functions.json`，按实际脚本路径修改 `check/on/off` 命令。
2. 将编译好的二进制和 `functions.json` 上传到车机的 `/data/control-panel/`，确保可执行。
3. 参考 `run.sh` 放行车机热点网段访问 8080/8443 端口，并通过 `vwhub` 插件或服务守护启动。
4. 重启对应服务；浏览器访问车机热点网关地址的 `:8080`（HTTPS 为 `:8443`）。
5. 可选环境变量 `ANDROID_BRIDGE` 用于状态推送桥地址；不设置时默认指向本机占位地址。

> 车机系统路径、服务名、接口和固件版本因车型/版本而异。请先备份原文件，确认接口后再操作；不要直接照搬到不匹配的车型。

## 单文件安装脚本

仓库内的 `install-control-panel-native.sh` 是自包含单文件安装脚本，内置编译好的 Linux ARM64 `control-panel` 二进制和公开示例 `functions.json`。在车机 root 执行：

```sh
sh install-control-panel-native.sh
```

脚本会备份旧文件，把文件安装到 `/data/control-panel/`，并注册 `/data/vwhub/plugins/60-control-panel/{manifest,run.sh}`。默认保留已有的 `functions.json`，加 `--reset-config` 才会用示例覆盖（覆盖前也会备份）；还支持 `--no-plugin` 和 `--start`。首次部署后请按自己的车机环境修改 `functions.json` 里的 `check/on/off` 命令。

> 从旧版 `lamp-panel` 升级：运行新安装脚本会使用 `/data/control-panel`、插件 ID `control-panel` 和插件目录 `60-control-panel`。旧版 `/data/lamp-panel`、`60-lamp-panel` 不会自动迁移或清理，确认新服务正常后请自行停用并删除旧目录/旧插件。