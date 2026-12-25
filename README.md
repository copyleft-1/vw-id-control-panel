# VW ID.3 车机后台数据服务（control-panel）

> 使用前请先阅读 [DISCLAIMER.md](DISCLAIMER.md)。本项目仅用于个人学习与自有车辆实验，部署、备份和风险由使用者自行承担。

## 项目定位

`control-panel` 是运行在车机本地的轻量后台服务，使用 Go 编译为单文件二进制，**仅监听本机回环地址**：

```
127.0.0.1:18080
```

它不提供网页界面，也不对车机热点或局域网开放端口。唯一调用方是车机上的 **VW HUB 原生页面**（配套仓库：[vw-id-vwhub](https://github.com/copyleft-1/vw-id-vwhub)）。

主要作用：

- 后台定时采集并缓存车机本地状态接口的数据，通过本机 HTTP API 提供给 VW HUB 原生页面。
- 提供极智灯光参数读取/设置接口。
- 读取 `functions.json`，提供功能插件状态查询和开关/暂停命令执行。

> VW HUB 和行车记录仪是独立原生应用，入口常驻，`control-panel` 不管理它们的显示/隐藏或启用/禁用。

> 本仓库是脱敏后的公开版本：不包含车辆热点名、个人局域网地址、真实证书私钥、日志或固件；`install-control-panel-native.sh` 内嵌公开构建的通用 Linux ARM64 二进制。部署前请按自己的车机环境修改配置。

## 功能

- **车辆数据**：动力电池电量、充电状态与功率、本次充电电量、预计剩余时间、剩余续航、总里程、行驶方向等。
- **极智灯光**：灯带亮度、超速提醒门槛读取与设置。
- **功能插件管理**：根据 `functions.json` 查询插件状态，支持单个开启/关闭、临时暂停/恢复，以及批量暂停/启用。

## 接口

所有接口仅在本机 `127.0.0.1:18080` 提供：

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
| `name` / `note` | 名称与说明 |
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

修改源码后需要重新编译，Linux ARM64 二进制用于车机部署。

## 部署到车机

1. 把 `functions.example.json` 复制并改为车机上的 `/data/control-panel/functions.json`，按实际路径修改 `check/on/off/pause/resume` 命令。
2. 将编译好的 `control-panel` 二进制和 `functions.json` 上传到车机 `/data/control-panel/`，确保二进制可执行。
3. 通过 `vwhub` 插件或 systemd 守护启动，不需要配置热点放行或 iptables 规则。
4. 启动后服务仅监听 `127.0.0.1:18080`；可在车机本机用 `curl http://127.0.0.1:18080/api/version` 检查。
5. 可选环境变量 `VWHUB_BRIDGE=1` 开启安卓桥状态推送；默认关闭。

> 车机系统路径、服务名、接口和固件版本因车型/版本而异。请先备份原文件，确认接口后再操作，不要直接照搬到不匹配的车型。
>
> 本服务与 VW HUB 原生页面配套使用，端口已改为 `18080`；升级时需要同时部署新版 `vwhub-agent.jar`。

## 单文件安装脚本

`install-control-panel-native.sh` 是自包含安装脚本，内置最新编译的 Linux ARM64 `control-panel` 二进制和公开示例 `functions.json`。在车机 root 执行：

```sh
sh install-control-panel-native.sh
```

脚本会备份旧文件，把文件安装到 `/data/control-panel/`，并注册 `/data/vwhub/plugins/60-control-panel/{manifest,run.sh}`。插件启动脚本只负责启动后台服务，不开放任何端口。

常用参数：

- `--reset-config`：用内置示例覆盖已有的 `functions.json`（覆盖前会备份）
- `--no-plugin`：只安装文件，不注册 vwhub 插件
- `--plugin-dir DIR`：指定 vwhub 插件目录
- `--start`：安装后立即后台启动

首次部署后请按自己的车机环境修改 `functions.json` 里的 `check/on/off` 命令。

> 从旧版 `lamp-panel` 升级：新安装脚本使用 `/data/control-panel`、插件 ID `control-panel` 和插件目录 `60-control-panel`。旧版 `/data/lamp-panel`、`60-lamp-panel` 不会自动迁移或清理，确认新服务正常后请自行停用并删除旧目录和旧插件。