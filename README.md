# VW ID.3 车辆状态与插件管理 Web 控制台（control-panel）

> 使用前请先阅读 [DISCLAIMER.md](DISCLAIMER.md)。本项目仅用于个人学习与自有车辆实验，部署、备份和风险由使用者自行承担。

## 界面截图

| 玻璃主题 | MD3 主题 |
| --- | --- |
| ![玻璃主题](docs/screenshots/panel-glass-20261224.png) | ![MD3 主题](docs/screenshots/panel-md3-20261224.png) |

## 项目定位

`control-panel` 是运行在车机本地的轻量数据服务与 Web 管理面板，使用 Go 编译为单文件二进制，默认监听：

```
127.0.0.1:8080
```

主要作用：

- 向浏览器提供管理面板，查看车辆状态、调整极智灯光参数、启用/暂停功能插件。
- 为 **VW HUB 原生车机页面**提供车辆数据、灯光参数和插件开关接口（配套仓库：[vw-id-vwhub](https://github.com/copyleft-1/vw-id-vwhub)）。
- 后台定时采集并缓存车机本地状态接口的数据，避免每个页面单独查询。

> VW HUB 和行车记录仪是独立原生应用，入口常驻。`control-panel` 不负责管理它们的显示/隐藏或启用/禁用。

> 本仓库是脱敏后的公开版本：不包含车辆热点名、个人局域网地址、真实证书私钥、日志或固件；`install-control-panel-native.sh` 内嵌公开构建的通用 Linux ARM64 二进制。部署前请按自己的车机环境修改配置。

## 功能

- **车辆状态**：动力电池电量、充电状态与功率、剩余续航；接口同时提供本次充电电量、预计充满时间、总里程、行驶方向等数据。
- **极智灯光提醒**：灯带亮度、超速提醒门槛设置。
- **功能插件**：根据 `functions.json` 显示插件列表与启用状态，支持单个开启/关闭、临时暂停，以及「全部暂停 / 全部启用」。
- **双主题界面**：MD3 / 玻璃两套视觉主题，支持浅色 / 深色切换。
- **演示模式**：浏览器打开 `/?demo=1` 时显示本地演示数据与调试入口，车机正常访问时不显示。

## 接口

| 接口 | 说明 |
| --- | --- |
| `GET /api/charging` | 电量、充电状态、充电功率、本次电量、预计剩余时间 |
| `GET /api/vehicle` | 剩余续航、总里程、行驶方向、车辆状态 |
| `GET /api/state` | 功能插件列表与启用状态 |
| `POST /api/toggle?id=<id>&action=on/off/pause/resume` | 切换插件状态 / 临时暂停 / 恢复 |
| `GET /api/brightness` / `POST /api/brightness?v=<n>` | 读取或设置灯带亮度 |
| `GET /api/minlimit` / `POST /api/minlimit?v=<n>` | 读取或设置超速提醒门槛 |
| `GET /api/live` | 最近一次采集的完整缓存数据与数据年龄 |
| `GET /api/version` | 服务版本 |

## 配置：`functions.json`

功能插件列表由 `/data/control-panel/functions.json` 定义，每个插件包含：

| 字段 | 说明 |
| --- | --- |
| `id` | 唯一标识 |
| `name` / `note` | 页面显示名称与说明 |
| `check` | 检测当前是否启用的 shell 命令，返回 0 视为启用 |
| `on` / `off` | 长期开启 / 关闭命令 |
| `pause` / `resume` | 临时暂停 / 恢复命令，可选 |

命令通过 `/bin/sh -c` 执行，配置前请确认路径和服务名与自己的车机一致。仓库内的 `functions.example.json` 是公开示例。

## 编译

```powershell
go build -o control-panel-win.exe .
$env:GOOS = 'linux'; $env:GOARCH = 'arm64'; $env:CGO_ENABLED = '0'
go build -trimpath -ldflags '-s -w' -o control-panel-linux-arm64 .
```

`main.go` 通过 `//go:embed` 内嵌 `page.html` 和静态资源；修改页面后必须重新编译二进制才会生效。

## 部署到车机

1. 把 `functions.example.json` 复制并改为车机上的 `/data/control-panel/functions.json`，按实际路径修改 `check/on/off/pause/resume` 命令。
2. 将编译好的 `control-panel` 二进制和 `functions.json` 上传到车机 `/data/control-panel/`，确保二进制可执行。
3. 参考 `run.sh`，按车机热点网段设置 `CAR_NET` 放开 8080 端口，并通过 `vwhub` 插件或 systemd 守护启动。
4. 重启对应服务后，浏览器访问车机热点网关地址的 `:8080`。
5. 可选环境变量 `VWHUB_BRIDGE=1` 开启安卓桥状态推送；默认关闭，不设置时不发无用请求。

> 车机系统路径、服务名、接口和固件版本因车型/版本而异。请先备份原文件，确认接口后再操作，不要直接照搬到不匹配的车型。

## 单文件安装脚本

`install-control-panel-native.sh` 是自包含安装脚本，内置最新编译的 Linux ARM64 `control-panel` 二进制和公开示例 `functions.json`。在车机 root 执行：

```sh
sh install-control-panel-native.sh
```

脚本会备份旧文件，把文件安装到 `/data/control-panel/`，并注册 `/data/vwhub/plugins/60-control-panel/{manifest,run.sh}`。

常用参数：

- `--reset-config`：用内置示例覆盖已有的 `functions.json`（覆盖前会备份）
- `--no-plugin`：只安装文件，不注册 vwhub 插件
- `--plugin-dir DIR`：指定 vwhub 插件目录
- `--start`：安装后立即后台启动

首次部署后请按自己的车机环境修改 `functions.json` 里的 `check/on/off` 命令。

> 从旧版 `lamp-panel` 升级：新安装脚本使用 `/data/control-panel`、插件 ID `control-panel` 和插件目录 `60-control-panel`。旧版 `/data/lamp-panel`、`60-lamp-panel` 不会自动迁移或清理，确认新服务正常后请自行停用并删除旧目录和旧插件。