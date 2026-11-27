# Skiff 下载功能扩展需求

以下五项按开发优先级排列。第 1、2 项已实现。第 3 项的扩展与桌面配对已实现，面向普通用户的发布暂缓。第 4 项已实现公开点播视频选择、字幕保存和分段合并。第 5 项待开发。前两项补全桌面端的 HTTP/HTTPS 下载流程。后三项作为独立扩展，先支持浏览器发送任务，再支持网页视频和跨设备下载。下载引擎继续独立分发。基础能力见[普通文件下载目标](file-download-goals.md)。

## 1. 网页附件批量下载

- **实际场景**　用户想保存 MIT 一门公开课的全部讲义，手里只有课程页地址，每份 PDF 都要单独点开。另一些资料页还会先跳到详情页，再提供下载链接。[公开课讲义案例](https://www.reddit.com/r/techsupport/comments/cxtj9d/downloading_multiple_pdfs_from_a_webpage/) · [二级页面案例](https://www.reddit.com/r/techsupport/comments/16rmwvc/is_there_a_way_to_download_all_pdf_from_a_website/)
- **竞品做法**　DownThemAll 列出页面链接，支持按类型筛选，或只收集页面选区里的链接。JDownloader 可通过站点规则从特定详情页继续提取文件地址。[DownThemAll 功能说明](https://addons.mozilla.org/en-US/firefox/addon/downthemall/) · [JDownloader 链接收集说明](https://support.jdownloader.org/en/knowledgebase/article/collect-and-download-links-from-unsupported-websites)
- **Skiff 可以怎么改**　在「新建下载」中粘贴公开网页后，可选择「查找网页内容 → 查找附件」。首版识别页面上直接链接的 HTTP/HTTPS 文件，同时显示链接文字和文件名，让用户能认出每份讲义。支持按类型勾选、标记已有任务，并把选中的文件交给现有批量队列。若页面只提供详情页，提示用户打开详情页再查找。
- **验收场景**　一页含 PDF、ZIP 和重复链接，其中一份 PDF 已在队列。用户选择全部 PDF 后，每份新讲义只入队一次，结果显示新增和重复数量，ZIP 不入队。

桌面入口为「新建下载 → 链接」。粘贴一个公开网页地址，点「查找网页内容 → 查找附件 → 按类型勾选 → PDF」，确认保存目录后点「开始下载」。验收样例包含三份讲义，一份已在队列，另一份在网页出现两次。预期结果为新增 2 项、重复 2 项，ZIP 请求数为 0。[可复跑的验收测试](../../tests/integration/transfer/attachments_test.go)

## 2. 断网自动恢复下载

- **实际场景**　有用户从网盘下载到一半时断网，点重试后进度归零。另一位经常出差的用户提到，旅途中连接不稳定，最需要的是继续完成中断的下载。[V2EX 断线案例](https://www.v2ex.com/t/1181642) · [出差用户的需求](https://www.reddit.com/r/macapps/comments/12rgs1w/download_manager/)
- **竞品做法**　AB Download Manager 提供自动重试失败任务的选项。XDM 保留部分文件，在服务器允许续传时从断点继续；链接或登录状态过期时提示更新来源。[AB Download Manager 更新记录](https://github.com/amir1376/ab-download-manager/blob/master/CHANGELOG.md) · [XDM 恢复下载说明](https://xtremedownloadmanager.com/help/resume-broken-download/)
- **Skiff 可以怎么改**　沿用现有断点续传和远端文件版本检查。下载中失去网络时显示「等待网络」，联网后自动继续原先正在下载的任务。用户在等待期间手动暂停，即取消该任务的自动恢复。遇到需要重新登录、远端文件已变化或服务器拒绝续传时，保留部分文件并说明下一步操作。
- **验收场景**　一个任务正在下载，另一个已手动暂停。断网十分钟再联网，支持续传且内容未变的下载自动从原进度继续，手动暂停的任务保持暂停。

本机验收使用独立的 aria2 进程，关闭 HTTP 测试服务及现有连接，十分钟后在同一地址重新提供文件。测试核对续传请求的起点、最终文件内容，以及断网前和等待期间手动暂停的两个任务的请求数。可运行 `go test -count=1 -tags integration ./tests/integration/transfer -run '^TestNetworkRecoveryKeepsManualPauses$' -v -timeout 13m -skiff.outage=10m` 复验。[验收测试](../../tests/integration/transfer/network_recovery_test.go)

## 3. 从浏览器一键交给 Skiff

- **实际场景**　用户在已登录的网站点了一批下载，浏览器触发 16 个文件，下载器只收到 3 个。也有用户平时喜欢用下载器，但偶尔只想让浏览器保存一个小文件。[批量漏接案例](https://www.v2ex.com/t/1181642) · [用户对强制接管的反馈](https://www.reddit.com/r/software/comments/1peonii/windows_does_internet_download_manager_still_do/)
- **竞品做法**　Motrix 的独立浏览器扩展支持从链接右键菜单发送下载，并可在浏览器授权范围内附上所需的请求头和 Cookie。[Motrix 浏览器扩展手册](https://motrix.app/manual/browser-extension/)
- **Skiff 可以怎么改**　以可选浏览器扩展提供「用 Skiff 下载」，由用户主动发送链接。复用现有请求头处理和批量去重能力。浏览器收到桌面端的入队结果后再报告成功，分列新增、重复和失败的数量，允许只重发失败项。
- **验收场景**　浏览器发送一批文件，其中既有已存在的任务，也有失败项。用户能核对每项结果，只重发失败项；在浏览器中正常点击其他下载链接时，仍由浏览器处理。

首版为可选的 Chromium 扩展。首次使用时在 Skiff「文件 → 浏览器扩展」复制配对码。可以右键发送链接、发送网页选区里的链接，或在工具栏扩展页逐行粘贴地址。结果页逐行显示桌面回执。失败项可单独成批重试，刷新结果页后仍能查看本批记录。普通点击继续使用浏览器的下载流程。[扩展目录](../../extensions/chromium)

验收页包含三个文件链接。已有任务保持暂停，另一项首次入队时使用不可写入的保存路径。首轮应显示新增 1、重复 1、失败 1。修复路径后点「只重试失败项」，桌面端仅多收到这一项，结果变为新增 2、重复 1、失败 0。普通点击第四个文件时，由浏览器保存，Skiff 队列中只有前三个任务。[浏览器验收运行方法](../testing/TESTING_RUNBOOK.md#浏览器扩展验收)

### 面向普通用户发布（暂缓）

目前可在 Chrome 开发者模式下加载扩展目录，与 Skiff 开发版配对。扩展 0.1.0 的本地上传包为 `build/skiff-chromium-0.1.0.zip`。决定上架时，从以下步骤继续。

1. **创建商店草稿。** 用项目维护账号注册 Chrome 应用商店开发者，完成一次性注册费支付并开启两步验证。上传与待发布源码对应的扩展 ZIP，记下商店分配的扩展 ID。[账号注册](https://developer.chrome.com/docs/webstore/register) · [两步验证](https://developer.chrome.com/docs/webstore/program-policies/two-step-verification)
2. **补齐商店资料。** 准备简介、图标和至少一张实际使用截图，建议展示批量发送结果。填写权限用途并提供公开的隐私说明，写清扩展如何将用户选中的链接、来源站点和手动填写的请求头交给本机 Skiff。[商店资料要求](https://developer.chrome.com/docs/webstore/cws-dashboard-listing) · [隐私说明要求](https://developer.chrome.com/docs/webstore/program-policies/user-data-faq)
3. **发布配套桌面版。** 用扩展 ID 生成商店链接，在「文件 → 浏览器扩展」增加「安装浏览器扩展」入口。按现有 GitHub Release 流程发布含安装入口和配对功能的桌面版。[项目发版说明](../../README.zh-CN.md#验证与构建)
4. **提交审核并验收。** 给审核员提供桌面版下载地址、配对步骤和右键发送链接的示例。上架后，用全新的 Chrome 配置从正式版 Skiff 打开商店，点「添加至 Chrome」，完成首次配对，再复验上面的批量发送、失败重试与普通点击场景。[Chrome 官方提交流程](https://developer.chrome.com/docs/webstore/publish)

## 4. 网页视频下载

- **实际场景**　有 Mac 用户已经装了普通文件下载器，仍在寻找能保存网页里正在播放的音视频的工具，其中一位明确表示愿意为此付费。[音视频保存需求](https://www.reddit.com/r/macapps/comments/1cins0d/alternative_to_idm_internet_download_manager/) · [另一位 Mac 用户的需求](https://www.reddit.com/r/macapps/comments/1oasem1/any_idm_alternative_for_macos/)
- **竞品做法**　XDM 接受视频页面地址，也能从浏览器识别正在播放的媒体，供用户选择格式。Motrix 对支持的 HLS、DASH 点播流下载分段，再将音视频合并成文件。[XDM 视频下载说明](https://github.com/subhra74/xdm/wiki/How-to-download-streaming-video) · [Motrix 媒体下载说明](https://motrix.app/manual/browser-extension/)
- **Skiff 可以怎么改**　首版面向有可识别媒体地址的公开点播视频。将同一视频的音轨和不同清晰度归到一个标题下，显示时长，按来源实际提供的格式列出清晰度或「仅音频」。任务分别显示下载与合并进度。合并失败时保留已下载的分段，支持单独重试合并。
- **验收场景**　同一讲座提供 720p、1080p 和独立音轨。用户选定 1080p 后得到一个带声音的视频文件。若合并失败，修正问题后再次合并，无需重新下载分段。

桌面入口为「新建下载 → 链接 → 查找网页内容 → 查找视频」。同一页面上的视频按顺序展示，来源有海报和时长时一并显示。用户可逐段选择来源提供的画质和字幕语言，字幕作为同名文件保存。直接视频文件使用现有下载引擎；支持的静态 HLS 和 DASH 分段下载后调用本机 FFmpeg 合并。公开页面需要提供可识别的媒体地址。

验收页同时包含课程预告和完整讲座。只勾选讲座的 1080p 版本与英文字幕，保存目录应有带音轨的 MP4 和对应英文字幕，预告与 720p 文件的请求数均为零。[操作验收](../../tests/integration/transfer/web_video_test.go) · [合并失败后重试](../../tests/integration/transfer/video_manifest_test.go)

## 5. 手机发送链接到电脑或 NAS

- **实际场景**　有人在 Bandcamp 买完音乐，先下载到笔记本，再复制到 NAS。也有人希望用手机分享链接，让家里的电脑直接下载，文件一开始就落在最终要用的地方。[音乐下载到 NAS 的案例](https://www.reddit.com/r/selfhosted/comments/1r8xhmw/looking_for_a_simple_download_tool_that_will_let/) · [手机发起下载的需求](https://www.reddit.com/r/selfhosted/comments/szxy8u/)
- **竞品做法**　Motrix Server 可以部署在 NAS 或家庭服务器上，用户通过网页或已配对的浏览器扩展提交任务，文件保存在服务器的下载目录。[Motrix Server 官方说明](https://motrix.app/manual/docker/)
- **Skiff 可以怎么改**　首版覆盖同一局域网。手机扫码与接收设备配对，通过轻量网页粘贴链接，选择设备和该设备提供的保存目录。接收端将任务存入队列后，手机显示设备名、目录和入队结果，用户即可关闭页面。
- **验收场景**　手机把音乐压缩包发到家中 NAS 的「音乐」目录。收到入队确认后关闭手机页面，NAS 继续下载；若 NAS 离线，手机提示发送失败并保留链接以便重试。
