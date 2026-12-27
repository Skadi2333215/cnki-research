# 知网文献检索

一个 Windows 文献检索工具：根据研究问题生成知网检索方案，筛选文献并将结果导出为 Excel。

## 下载哪个版本

打开 Windows「设置 → 系统 → 关于」，在「设备规格」里看「系统类型」。[微软查看方法](https://support.microsoft.com/en-us/windows/hardware/printer/help-with-installing-printers-on-arm-pcs)

- **64 位操作系统，基于 x64 的处理器**（Intel 或 AMD）→ 下载 `CNKI Research.exe`。
- **基于 ARM 的处理器** → 下载 `CNKI Research ARM64.exe`。
- **32 位操作系统** → 当前没有适用的版本。

在 [最新发行版](https://github.com/Skadi2333215/cnki-research/releases/latest) 选择对应文件。双击 EXE 即可运行，需要 WebView2 运行时，并安装 Edge、Chrome 或 Brave 中的至少一款。

仓库也提供与发行版一致的备用下载。[Windows x64](https://raw.githubusercontent.com/Skadi2333215/cnki-research/main/dist/CNKI%20Research.exe) · [Windows ARM64](https://raw.githubusercontent.com/Skadi2333215/cnki-research/main/dist/CNKI%20Research%20ARM64.exe)

EXE 可以放在下载文件夹或其他本机目录。结果默认保存到 Windows 桌面，也可以在控制台选择其他可写入的目录。

## 两个入口

**控制台**只用设置一次，以后每次任务都会用到：
- **ChatGPT 订阅（预览）** 在「控制台 → 新增配置」选择「ChatGPT 订阅（预览）」，点击 Continue with ChatGPT，在系统浏览器确认 OpenAI 域名并授权套餐使用。选择返回的模型并保存。已有配置可从「编辑」重新登录。仅适用于具备[官方授权资格](https://developers.openai.com/siwc/token-sharing-open-source)的账户和客户端。请自行核对 ChatGPT 设置中的实际用量。
  - 生成检索方案和筛选时，研究需求、筛选标准和待评文献信息将发送给 OpenAI。使用套餐额度或可用点数。遇到额度不足或限流时暂停筛选，不切换到 API Key。
  - 同一 Windows 用户的订阅配置共用一个账号。首次授权后，Windows 凭据管理器保存登录凭据和设备、客户端、账号标识。重启软件或电脑后自动恢复登录，使用时按需续期。按 [OpenAI 有效期说明](https://developers.openai.com/siwc/token-sharing-open-source/token-reference)，每次续期成功后可再续期 30 天，超过 30 天未续期可能需要重新登录。临时断网时可在联网后重试，授权失效时请重新登录。
  - 「退出 ChatGPT 登录」会清除本机续期凭据，并尝试注销远端会话，已发出的请求可能继续完成。清除本机数据还会删除注册标识。删除单个模型配置不会退出其他配置。要撤销授权，请在 ChatGPT 设置中管理应用访问权限。
- API Key 配置：从服务商预设选择（如 DeepSeek、通义千问、Kimi、智谱 GLM、硅基流动、OpenAI），也可以填写自定义兼容服务。可以保存多套，并选一套设为默认。请在软件控制台填写自己的 API Key。密钥保存在本机 Windows 凭据管理器，程序通过 HTTPS 向选定的 AI 服务发送密钥。
- 新任务默认值：近几年、来源类别、最多收录篇数。
- 结果文件夹和翻页间隔（默认 2–6 秒）。
- 软件更新：启动后会在后台检查最新版。控制台可以手动检查、查看更新内容和下载适合本机的版本。

**任务**是一次研究检索，分五步：
1. 写需求：用一两句话写研究问题，AI 拆出检索词和筛选标准。
2. 定方案：改检索词、年份、来源类别、篇数。
3. 采集：程序优先打开 Windows 默认浏览器，若不支持或启动失败，会按 Edge、Chrome、Brave 的顺序尝试其他已安装的浏览器，在知网列表页每页读 50 篇。遇到人机验证，窗口会弹到最前，你滑完程序自动继续。
4. 筛选：AI 按研究需求给每篇打 0–100 分并写一句理由，60 分以上的文献再打开详情页补全摘要。没有摘要或 AI 调用失败的标为“待人工审核”。
5. 交付：生成一个 Excel 文件，含“最终筛选结果”“采集结果”“检索说明”三张表。

任务开始时会复制控制台的设置，中途修改控制台只影响下一次任务。

## 清除本机数据

支持此功能的版本可在「控制台 → 本机数据」选择「清除本机数据并退出」。确认后，软件会清除设置、旧版注册表设置、任务记录、浏览器缓存，以及它保存在 Windows 凭据管理器里的 API Key 和 ChatGPT 登录凭据。已导出的 Excel 会保留。清理后可以手动删除 EXE。

## 出错和中断

任务会保存进度。出错时可以选“重试”，从出错的步骤继续。采集中断且已经找到文献时，点“用已有结果完成”会继续筛选这些文献、按需补全摘要，再导出 Excel。重新打开程序可以接着做上次的任务。错误详情记在 `%APPDATA%\CNKIResearch\error.log`。

## 项目结构

- `app/` 存放 Go 源码、测试和 Windows 编译用图标。
- `app/assets/` 存放软件界面和 Logo。
- `dist/` 提供已发布的 Windows 程序，供直接下载。

## 构建和测试

~~~powershell
go test ./...
$env:CNKI_EDGE_TEST=1; go test -count=1 ./...   # 用本地仿造的知网页面跑完整流程和界面
$env:CNKI_LIVE=1; go test -count=1 -run TestLiveCNKI -v ./...   # 真实知网 + 控制台默认 AI 配置
~~~

## 发布 Windows 更新

用户测试通过并确认推送后，发布新的正式版本，让已安装的程序能在控制台检测到更新。

~~~powershell
New-Item -ItemType Directory -Force dist | Out-Null
$version = 'v0.1.12' # 发布时填写新的 GitHub 发行标签
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go build -trimpath -ldflags="-s -w -H=windowsgui -X main.appVersion=$version" -o "dist/CNKI Research.exe" ./app
$env:GOARCH = 'arm64'
go build -trimpath -ldflags="-s -w -H=windowsgui -X main.appVersion=$version" -o "dist/CNKI Research ARM64.exe" ./app
~~~

提交并推送 `dist/` 下的两个下载包。给该提交打上与 `$version` 一致的标签，并创建 GitHub 正式发行版。上传时将 x64 文件命名为 `CNKI.Research.exe`，ARM64 文件命名为 `CNKI.Research.ARM64.exe`，供软件按系统架构识别。发布后确认 GitHub 的最新发行版同时列出两个下载包。

## 开源协议

本项目采用 [MIT 许可证](LICENSE)。该许可证不涵盖知网提供的文献内容。
