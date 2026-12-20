<div align="center">

<h1>Codex Cage</h1>

<p><strong>面向 Codex 的本地轻量化隔离桌面工作区</strong><br />Isolated Local Desktop Workspace for Codex Multi-Account Workflows</p>

[![GitHub Repository](https://img.shields.io/badge/GitHub-XXiaer%2Fcodex--cage-181717?logo=github)](https://github.com/XXiaer/codex-cage)
[![Releases](https://img.shields.io/github/v/release/XXiaer/codex-cage?include_prereleases)](https://github.com/XXiaer/codex-cage/releases)
[![CI](https://github.com/XXiaer/codex-cage/actions/workflows/ci.yml/badge.svg)](https://github.com/XXiaer/codex-cage/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

</div>

**Codex Cage** 是基于 MIT 许可的 [`Lee-xeo/Claude-Cage`](https://github.com/Lee-xeo/Claude-Cage) `v0.2.7` 与 [`sylvinus/agent-vm`](https://github.com/sylvinus/agent-vm) 深度定制的 Windows x64 独立桌面分支，专注于把 OpenAI Codex CLI、Codex Desktop、内置浏览器与编辑器收拢在轻量化 Debian 13 隔离环境中。

## 核心特性

- **全链路 Codex 化**：默认工作区、终端入口、桌面壳与界面品牌全面聚焦 Codex 工作流，内置 **Codex Desktop** 与零拷贝 CLI 包装脚本。
- **原生多账号管理与 3 档共享隔离模式**：在同一工作台管理多个 Codex 账号，按需切换共享/隔离策略，减少账号间串号与配置冲突。
- **5h + 7d 实时额度监控与防打断自动切号**：直观展示 5 小时与 7 天额度窗口状态；在任务进行中支持平滑、防打断自动切换至可用账号。
- **防风控脱敏与低磁盘瘦身**：对敏感诊断与环境信号做脱敏处理，并优化虚拟磁盘与缓存体积，降低本地存储占用。
- **Debian 13 隔离环境与 Mihomo 代理**：通过 QEMU 在本地运行轻量 Debian 13 客机，内置 Mihomo 代理核心接管环境出站流量，与宿主网络隔离。
- **独立安装与禁用自动更新**：桌面壳与安装包使用独立标识（`io.github.xxiaer.codex-cage`），**已禁用在线自动更新**，避免被上游更新覆盖；同时将 WebView2 数据目录独立为 `webview2-codex`。

## Windows x64 下载选型

前往 [GitHub Releases](https://github.com/XXiaer/codex-cage/releases) 下载最新 Windows x64 安装包并核对 `SHA256SUMS`：

| 发行包 | 适用场景 | 说明 |
| --- | --- | --- |
| `CodexCage-<version>-windows-amd64-setup.exe` | 推荐日常安装 | 内置离线 Microsoft Edge WebView2 Runtime 安装器（缺失时自动安装），使用独立安装目录（默认 `D:\CodexCage` 或 `%LOCALAPPDATA%\Programs\CodexCage`）与独立卸载项，与原版 Claude Cage 互不冲突。 |
| `CodexCage-<version>-windows-amd64-portable.zip` | 便携使用 / 已有 WebView2 | 解压即用，不含离线 WebView2 安装器，体积更轻；若系统缺少 WebView2 Runtime，请先安装微软官方运行时或改用 `setup.exe`。 |

> **系统要求**：Windows 10 22H2（Build 19045）或 Windows 11 x64；运行虚拟机需在「Windows 功能」中启用 **Windows 虚拟机监控程序平台**（Windows Hypervisor Platform）。

## 快速上手

1. 安装或解压并启动 `CodexCage.exe`。
2. 导入你自己的 Clash/Mihomo 节点配置或订阅并应用代理（本仓库不提供代理服务）。
3. 首次启动选择虚拟机存储目录，等待 Debian 13 环境初始化完成后即可打开项目并开始使用 Codex。

> [!IMPORTANT]
> **与原版共用配置目录提示**：Codex Cage 默认继续沿用 `%USERPROFILE%\.claude-cage`（可通过 `CLAUDE_CAGE_CONFIG` 指定独立路径）以兼容既有环境与虚拟机数据，因此 **请勿同时打开原版 Claude Cage 与 Codex Cage**。检测到同一配置目录正被另一版本占用时，Codex Cage 会主动弹窗提示并拒绝唤起原版窗口。

## 源码构建

### 环境依赖

- **Go 1.26**（与 `go.mod` 一致）
- **.NET 10 SDK**（用于构建 `desktop/windows/Cage.Windows.csproj`）
- **Node.js 22+ / 24** 与 `npm`
- **PowerShell 7 (`pwsh`)**
- Windows 运行时依赖目录（包含 `mihomo.exe`、`cloud-linux-amd64.tar`、`cloud-linux-amd64.tar.sha256`、`dependencies.json`、`runtime\conpty\*`、`runtime\openssh`、`runtime\qemu\qemu-system-x86_64.exe`；打包 `setup.exe` 还需 `runtime\MicrosoftEdgeWebView2RuntimeInstallerX64.exe`）

### 构建步骤

```powershell
# 1. 恢复仓库内的 Git 符号链接（Windows 免管理员权限）
.\scripts\link-windows.ps1

# 2. 构建独立输出目录（示例：通过 -RuntimeSourceDir 或环境变量 CODEX_CAGE_RUNTIME_DIR 指定运行时目录）
.\scripts\build-codex-cage-windows.ps1 -RuntimeSourceDir <runtime-resources-dir>

# 3. 打包 Windows setup.exe、portable.zip、Mihomo 对应源码与 SHA256SUMS
.\scripts\package-codex-cage-windows.ps1 -RuntimeSourceDir <runtime-resources-dir>
```

可选参数：

- `-SkipUI`：复用已有 `ui/dist` 跳过前端重建
- `-IncludeWebView2Installer`：在 `build-codex-cage-windows.ps1` 中一并复制离线 WebView2 安装器
- `-CreateDesktopShortcut` / `-DesktopShortcutPath <path>`：按需创建桌面快捷方式
- `-LocalProxy http://127.0.0.1:<port>`：仅在需要时为当前构建/打包进程设置临时代理

## 许可与第三方组件源码说明

- 本仓库主代码采用 **[MIT License](LICENSE)**。
- 随附组件保留其原始许可证，详见 [NOTICE](NOTICE) 与 [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES)：
  - **Mihomo**（独立可执行文件）：**GPL-3.0**。每次 Release 会随安装包附带对应的 `mihomo-v*-source.tar.gz` 源码压缩包并在 `SHA256SUMS` 中提供校验值。
  - **QEMU 11.1.0**（Windows 虚拟化运行时）：**GPL-2.0**。固定版本信息、构建脚本与补丁见 `packaging/windows/dependencies.json`、`patches/qemu/`、`scripts/build-qemu-windows.ps1` 及上游源码仓库 `https://github.com/qemu/qemu/commit/e470268ff446ec56728215a987ed166d5ed8fb64`。
  - **ConPTY**（`conpty.dll` / `OpenConsole.exe`）：MIT（`packaging/windows/conpty-license.txt`）。
  - **noVNC**：MPL-2.0（`ui/vendor/novnc/LICENSE.txt`）。

## 上游致谢与免责声明

感谢以下开源项目提供基础能力：

- [`Lee-xeo/Claude-Cage`](https://github.com/Lee-xeo/Claude-Cage)（`v0.2.7`，MIT）：上游桌面工作台、虚拟机管理与代理隔离架构。
- [`sylvinus/agent-vm`](https://github.com/sylvinus/agent-vm)（MIT）：基础隔离环境方案。
- [Lima](https://github.com/lima-vm/lima)、[gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock)、[sshocker](https://github.com/lima-vm/sshocker)、[SFTP](https://github.com/pkg/sftp)、[QEMU](https://www.qemu.org/)、[Mihomo](https://github.com/MetaCubeX/mihomo)、[noVNC](https://github.com/novnc/noVNC)、[code-server](https://github.com/coder/code-server)。

> **免责声明**：Codex Cage 是独立社区开源项目，与 **OpenAI**、**Anthropic** 无任何隶属、授权或赞助关系。本项目不提供账号、额度或代理服务，请自行遵守相关平台服务条款与当地法律法规。
