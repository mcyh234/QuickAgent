# QuickAgent

[![Build & Package](https://github.com/mcyh234/QuickAgent/actions/workflows/build.yml/badge.svg)](https://github.com/mcyh234/QuickAgent/actions/workflows/build.yml)
![Platform](https://img.shields.io/badge/Android-ARM64%20Root%20%7C%20Zero%20APK-10b981)
![PC](https://img.shields.io/badge/PC-Windows%20%7C%20Linux-3b82f6)
![UI](https://img.shields.io/badge/Overlay-Dear%20ImGui%20%2B%20GLES3-8b5cf6)

**QuickAgent** 是一款面向 Root Android (ARM64) 与电脑端协同的 **零 APK、纯 Shell + 原生 Dear ImGui** 智能屏幕助手与局域网托管工作台。

- **手机端零 APK**：所有能力完全运行在单文件自解压脚本 `QuickAgent.sh`（内嵌原生 ARM64 Dear ImGui + GLES3 悬浮层 & Go 局域网守护进程）中，无需 `pm install` 安装任何应用。
- **局域网自动配对 & 电脑端托管**：UDP 局域网自动发现配对；手机点击「电脑托管」、电脑同意后，手机悬浮窗自动收起为边缘脉冲悬浮球，实时投屏至电脑端并支持远程触控、快速截图、OCR 复制、快速解题、侧边翻译与 ImGui 屏幕画笔/透明橡皮擦。
- **高颜值手机端原生 ImGui UI**：精简主面板、单【框选】按钮长按呼出圆形滚轮轮盘、支持 **Apple 液态玻璃 / Android Material / MIUI** 三套风格 + 浅/暗色与强调色平滑动效切换、可调宽高富文本解题窗口（LaTeX / 2D 矩阵 / 分式 / Markdown / HTTP 图片 / 思考过程自动折叠）。

---

## 界面演示

### 手机端核心交互（精简主面板 · 长按【框选】滚轮轮盘 · 外观与主题设置）

| 精简主面板（Material 浅色 · 翡翠） | 长按【框选】圆形滚轮轮盘 | 独立外观与主题设置窗口（Apple 液态玻璃） |
| :---: | :---: | :---: |
| <img src="docs/images/mobile-main.png" width="280" alt="精简主面板" /> | <img src="docs/images/mobile-wheel.png" width="280" alt="长按框选滚轮轮盘" /> | <img src="docs/images/mobile-settings.png" width="280" alt="外观与主题设置窗口" /> |

### 电脑端局域网托管工作台（实时投屏 · 远程触控 · 边缘工具栏 · 屏幕画笔）

<p align="center">
  <img src="docs/images/pc-workbench.png" width="840" alt="QuickAgent 电脑端工作台" />
</p>

---

## 核心特性

### 1. 手机端原生 Dear ImGui 悬浮窗（Android 9–16 / ARM64 Root）
- **单【框选】按钮 + 滚轮轮盘**：主界面仅保留模型快速下拉框、快速配对/托管与唯一【框选】按钮；手指按住【框选】弹出带弹性动效的三扇区滚轮轮盘，滑动即可切换 **解题 / 翻译 / 传电脑**。
- **框选松手零阻塞**：松手瞬间即退出框选层、归还屏幕全部触控，约 120ms 完成原始帧裁切并转入后台流式推理。
- **可调宽高富文本解题窗**：
  - 支持推理模型的 **思考过程** 流式展示，思考结束后自动折叠并突出展示最终答案与解题步骤；
  - 适配 **Markdown**（标题/列表/代码块/表格/引用）、**LaTeX**（希腊字母/上下标/微积分符号）、**2D 矢量矩阵**（`pmatrix`/`bmatrix`/`vmatrix`/`cases`）、**2D 上下分式**（`\frac`）以及 **HTTP/HTTPS 图片** 内联渲染；
  - 右下角 `◢` 手柄自由拖拽调整长宽高，右侧配备较粗触控滑动条，支持内容区直接上下滑动。
- **智能多国语言翻译 + 模拟输入**：
  - 英文/外文自动直译中文，中文可通过翻译窗内的 **多国语言滚轮**（英/日/韩/法/德/西/俄）切换并基于上次截图一键重译；
  - 翻译完成后支持 **点击模拟输入**，自动收起悬浮窗并将译文直接输入到当前聚焦的输入框。
- **双模式呼出 & 硬件音量键急停**：
  - 设置窗内二选一：**悬浮球模式** 或 **音量键隐藏模式**（音量+呼出，音量-完全隐藏）；
  - **长按音量-（≥1秒）** 或 **同时按音量+与音量-** 触发无锁全局急停，瞬间释放 `EVIOCGRAB` 并安全退出。
- **多风格主题 + 平滑动效**：内置 **Apple 液态玻璃**、**Android Material 3**、**MIUI / HyperOS** 三套主题风格，均支持 **暗色 / 浅色** 与 7 款强调色平滑渐变切换。

### 2. 电脑端局域网协同工作台（`QuickAgentPC`）
- **零配置局域网自动配对**：UDP 18921 广播/组播自动发现配对，支持心跳保活与多设备管理。
- **局域网托管工作台**：
  - 实时低延迟投屏，支持在线调节 **FPS / 图像质量 / 缩放比例** 与鼠标远程触控；
  - 窗口边缘工具栏：**快速截图 ✂️**（选区进剪贴板）、**文字复制 🔗**（选区 OCR 进剪贴板）、**快速解题 ⚡**（支持流式解答、复制与继续追问）、**快速翻译 🌐**（右侧抽屉流式翻译）、**屏幕画笔 🖌️**（换色/粗细/透明橡皮擦/撤销/清空，实时同步渲染在手机 ImGui 图层上）。
- **模型与供应商双向同步**：电脑端与手机端 `/sdcard/QuickAgent/providers.json` 支持一键双向合并同步。

---

## 快速开始

### 1. 获取构建产物
前往本仓库的 [GitHub Actions](https://github.com/mcyh234/QuickAgent/actions) 或 Releases 下载最新构建产物：
- `QuickAgentPC.exe`（Windows 电脑端工作台）
- `QuickAgent.sh`（ARM64 Root 手机端单文件自解压脚本）

### 2. 启动电脑端
双击运行 `QuickAgentPC.exe`，浏览器会自动打开工作台（默认 `http://127.0.0.1:18920`），在「接口设置」中配置你的视觉模型 API（OpenAI 兼容接口）。

### 3. 启动手机端（Root ARM64 Android）
将 `QuickAgent.sh` 推送或复制到手机 `/sdcard/QuickAgent.sh`，使用 Root 权限运行：

```sh
su -c "sh /sdcard/QuickAgent.sh start"
```

常用维护命令：
```sh
su -c "sh /sdcard/QuickAgent.sh status"     # 查看运行与电脑配对状态
su -c "sh /sdcard/QuickAgent.sh logs"       # 查看 ImGui 与局域网守护日志
su -c "sh /sdcard/QuickAgent.sh reinstall"  # 强制重新释放并重启
su -c "sh /sdcard/QuickAgent.sh stop"       # 停止全部服务
```

---

## 从源码构建

### 环境依赖
- **Go 1.22+**
- **Android NDK r27+**（用于交叉编译 ARM64 原生 Dear ImGui 可执行文件）
- **Dear ImGui v1.91.8**（克隆至 `android/imgui-app/third_party/imgui`）

### Windows (PowerShell)
```powershell
.\build.ps1
```

### Linux / macOS
```sh
./build.sh
```

构建完成后将生成 `QuickAgent.sh` 以及 `dist/QuickAgentPC(.exe)`。

---

## 目录结构

```text
QuickAgent/
├── android/
│   ├── cmd/quickagent-link/   # Android ARM64 Go 局域网守护（投屏/触控/画笔转发/图片代理/模拟输入）
│   ├── imgui-app/             # 原生 C++ ARM64 Dear ImGui 悬浮窗（SurfaceFlinger/GLES3/主题/富文本）
│   └── launcher.sh.tmpl       # 单文件自解压 Shell 启动模板（零 APK）
├── pc/
│   ├── cmd/quickagent-pc/     # 电脑端入口
│   └── internal/              # HTTP/Web 工作台、托管流媒体、视觉模型解题、剪贴板、局域网发现、存储
├── internal/protocol/         # 手机端与电脑端共享协议定义
├── tools/pack/                # 自解压 QuickAgent.sh 打包校验工具
├── docs/images/               # 实机 UI 演示截图
└── .github/workflows/         # GitHub Actions 自动化测试、跨平台编译与发布工作流
```
