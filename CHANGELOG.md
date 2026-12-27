# 更新日志 / Changelog

本文件记录 **DKStore** 的所有重要版本变更。

All notable changes to **DKStore** are documented in this file.

## [开发中 / Unreleased]

### 新功能
- **新增容器向导与实时端口目录检查**：在「更新」「容器」及「设备」卡片新增「新增容器」入口，支持选择任意在线设备（本地直连、SSH 及群晖管理后台），通过在线搜索公开镜像或粘贴镜像名、`docker run` 命令、`compose.yaml` 创建多服务项目或独立容器；未填标签时自动探测 `:latest` 或最新正式版，自动读取镜像默认端口、挂载目录与环境变量，实时检测目标机器端口占用（支持一键随机分配空闲端口）与浏览/一键创建远程目录，内置 Compose / CLI 键名对照说明并实时展示创建进度 ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680), [`db4509d`](https://github.com/kukushouhou/DKStore/commit/db4509d), [`fcc13e5`](https://github.com/kukushouhou/DKStore/commit/fcc13e5))
- **容器随时修改配置与旧配置对比还原**：「容器」页每行新增「修改配置」按钮，随时可视化调整端口、目录挂载（含读写/只读权限）、命名数据卷、环境变量与硬件设备；按配置更新时支持「对比旧配置」双栏视图，清晰标注旧值并提供单项还原、分栏还原及一键「恢复个性化配置」 ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **`.env` 环境文件与本机文件一步上传**：在新增、修改及版本升级配置界面提供按需展开的 `.env` 与 `env_file` 面板，自动识别必填变量（`${VAR:?提示}`）并支持一键生成随机密钥、一步上传本机配置文件至目标机器目录并回填路径；可视化改值同步写入 `.env` 同时完整保留 `compose.yaml` 变量引用，后续改配与升级自动回读既有 `.env` ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **私有镜像仓库分作用域凭据与安装按需引导**：支持粘贴完整镜像名（含大写仓库路径自动转小写、裸官方镜像如 `nginx` 与本机端口仓库）自动识别仓库与作用范围，按整站（含 `docker.io` 及第三方付费加速镜像站独立域名）、命名空间或单镜像隔离保存多个访问令牌并拉取私有镜像版本列表，内置分步获取指南与连接测试；安装或更新遇私有镜像缺少凭据或原凭据失效时按需弹窗，校验通过并保存后自动继续执行 ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56), [`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2), [`9f766a8`](https://github.com/kukushouhou/DKStore/commit/9f766a8), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **群晖免 SSH 独立容器参数提示与一键转项目**：在群晖免 SSH 独立单容器的新增与修改配置界面，常规参数保持简洁无打扰；当填写了仅 Compose 项目支持的参数（如系统路径挂载、命名数据卷、硬件直通、指定运行用户或额外命令行参数）时，直接标红对应输入项并说明原因，支持点击顶部「切换为 Compose 项目」一键保留全部已填配置与已有命名数据卷转为项目模式（修改已有单容器时自动原地迁移并保留原数据目录、自定义名称与更新策略） ([`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **残留目录清理与原名原目录全新重装**：选择保存文件夹时自动标出占用目录与已卸载遗留 `compose.yaml` / `.env` 的空闲残留目录，支持直接在目录行清理残留文件与孤立命名数据卷；按原名原目录重装时支持选择「清理旧残留并全新安装」或「保留旧数据直接覆盖」，部分清理失败时清晰列出原因 ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0))
- **多渠道通知管理与自动检查设置**：重构设置页「自动检查与通知渠道」卡片，后台自动检查频率点选即生效；支持同时管理并独立启停多个通知实例，覆盖 Bark（含内置及手机导入铃声、级别、分组与图标）、ntfy、Gotify、Telegram Bot、Server酱（Turbo / Server酱³）、PushPlus、企业微信、钉钉（加签）、飞书（签名校验）及自定义 HTTP 推送，凭据加密保存且支持草稿测试（旧版单渠道自动迁移） ([`d1880ce`](https://github.com/kukushouhou/DKStore/commit/d1880ce), [`a4f713e`](https://github.com/kukushouhou/DKStore/commit/a4f713e))
- **同版本镜像重推提示与版本更新卡片改版**：远端以相同版本号重推镜像时在目标版本旁展示问号提示与新旧 12 位哈希对比，忽略仅跳过该次构建；设置页「DKStore 版本更新」改为分列展示并默认收起更新设置（支持下载源与源码仓库快捷跳转、Markdown 排版渲染更新说明及外框顺时针升级进度）；同时支持测试版与正式版通道隔离，正式版发布在不低于当前活跃测试版时同步更新 `:beta` 镜像标签以便测试版平滑升级至正式版 ([`4f3294d`](https://github.com/kukushouhou/DKStore/commit/4f3294d), [`4b47986`](https://github.com/kukushouhou/DKStore/commit/4b47986), [`d288313`](https://github.com/kukushouhou/DKStore/commit/d288313), [`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))

### 问题修复
- **多容器项目更新页展示、健康状态与窄屏排版修复**：修复多容器项目存在待更新或忽略子服务时其余「无需更新」子服务缺失的问题，现各子服务独立成卡展示；健康检查未通过改为「不健康」标签并支持悬停查看失败次数、退出码与输出摘要，多容器项目折叠父行直接透出子容器不健康状态；修复首页卡片高度不齐及分屏/手机窄屏容器列表竖排挤压与按钮裁切问题 ([`7499f59`](https://github.com/kukushouhou/DKStore/commit/7499f59), [`4081e12`](https://github.com/kukushouhou/DKStore/commit/4081e12), [`d821e98`](https://github.com/kukushouhou/DKStore/commit/d821e98), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4))
- **下载解压进度与更新队列状态修复**：修复本地缓存分包导致进度条短暂满格 100%、解压阶段文字跳回「正在下载」、分层进度格宽无区分、队列收起瞬间消失跳动，以及断网重连、休眠恢复或切语言后卡片可能卡在「更新中」的问题；区分下载、解压与完成三色进度并按相对分包体积分配格宽，连接恢复时自动对账最新任务状态 ([`65ea74c`](https://github.com/kukushouhou/DKStore/commit/65ea74c), [`8e4013c`](https://github.com/kukushouhou/DKStore/commit/8e4013c), [`6f493f7`](https://github.com/kukushouhou/DKStore/commit/6f493f7), [`6c53f34`](https://github.com/kukushouhou/DKStore/commit/6c53f34), [`5dc86bf`](https://github.com/kukushouhou/DKStore/commit/5dc86bf), [`af80f2a`](https://github.com/kukushouhou/DKStore/commit/af80f2a), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf))
- **版本识别、谨慎更新文案与访问入口修复**：修复 `0.x` 跨中版本被误报为跨大版本、浮动标签升级后版本退化为短哈希、非 Docker Hub 镜像使用 `latest` 等滚动/浮动标签时被缓存阻断导致目标版本退化为短哈希及误标可按标签回退的问题；移除 `host` 主机网络基于 `EXPOSE` 的猜测访问链接并过滤回环及数据库等非网页端口，多容器项目自定义访问地址双向复用 ([`4a88002`](https://github.com/kukushouhou/DKStore/commit/4a88002), [`9ec9c3c`](https://github.com/kukushouhou/DKStore/commit/9ec9c3c), [`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570), [`d511389`](https://github.com/kukushouhou/DKStore/commit/d511389), [`2770434`](https://github.com/kukushouhou/DKStore/commit/2770434), [`72782f5`](https://github.com/kukushouhou/DKStore/commit/72782f5))
- **群晖免 SSH 卸载清理、会话复用与容器重建回滚修复**：修复群晖免 SSH 模式下误将普通项目子目录判为受保护共享根目录、Compose 模式下误报系统路径缺少文件夹、命令行创建单容器升级丢失共享文件夹挂载、无法清理命名数据卷、重复登录掉线、遗漏检测 UDP/回环/数据库端口占用、更新或改配 Compose 项目时触发群晖「容器意外停止」误报及重建临时前缀影响列表与访问按钮的问题；修复单项目异常（如 DSM `2105`）误将整台设备标离线或阻断删除预览、新建与清理流程，以及离线或本地镜像单容器迁移无条件拉取失败、群晖设备从 DSM 接口切为 SSH 残留旧地址无法保存，以及纯 WebAPI 端口冲突误算已停止容器、同名独立容器遮蔽 CLI Compose 项目与编辑单镜像凭证范围被误扩为命名空间级的问题；移除硬编码宿主目录黑名单，统一基于跨容器（含 DKStore 自身容器）真实挂载引用保护共用目录且独立容器挂载目录卸载默认不勾选；修复 `--mount`、`:rslave`/`:Z` 挂载选项、`--platform`、零缩进 YAML 列表项、随机宿主机端口与 IPv6 端口映射、NVIDIA/Intel CDI 设备语法写回、`shm_size`/`on-failure` 及默认网络反推丢失问题；单容器及 Compose 单服务升级、改配或原地转项目在前置校验通过后执行，失败时自动写回配置并恢复原容器，异常断电残留的临时备份容器在启动与同步时自动按更新前状态还原，任务重试载荷加密保存并自动脱敏日志敏感值 ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0), [`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56), [`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2), [`c1dc4cc`](https://github.com/kukushouhou/DKStore/commit/c1dc4cc), [`1ffaafa`](https://github.com/kukushouhou/DKStore/commit/1ffaafa), [`6c10b6f`](https://github.com/kukushouhou/DKStore/commit/6c10b6f), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d), [`aa138c1`](https://github.com/kukushouhou/DKStore/commit/aa138c1), [`8416424`](https://github.com/kukushouhou/DKStore/commit/8416424), [`9413b31`](https://github.com/kukushouhou/DKStore/commit/9413b31), [`aadec9f`](https://github.com/kukushouhou/DKStore/commit/aadec9f), [`41b0e14`](https://github.com/kukushouhou/DKStore/commit/41b0e14), [`54b8269`](https://github.com/kukushouhou/DKStore/commit/54b8269), [`75fe33f`](https://github.com/kukushouhou/DKStore/commit/75fe33f), [`237d349`](https://github.com/kukushouhou/DKStore/commit/237d349), [`319ed35`](https://github.com/kukushouhou/DKStore/commit/319ed35), [`30ea033`](https://github.com/kukushouhou/DKStore/commit/30ea033), [`3614b6a`](https://github.com/kukushouhou/DKStore/commit/3614b6a), [`87e2c75`](https://github.com/kukushouhou/DKStore/commit/87e2c75), [`e13fb6e`](https://github.com/kukushouhou/DKStore/commit/e13fb6e), [`436f9d0`](https://github.com/kukushouhou/DKStore/commit/436f9d0), [`f833e99`](https://github.com/kukushouhou/DKStore/commit/f833e99), [`79426fb`](https://github.com/kukushouhou/DKStore/commit/79426fb), [`dcf08f1`](https://github.com/kukushouhou/DKStore/commit/dcf08f1), [`c332522`](https://github.com/kukushouhou/DKStore/commit/c332522), [`158f926`](https://github.com/kukushouhou/DKStore/commit/158f926), [`8c35b91`](https://github.com/kukushouhou/DKStore/commit/8c35b91), [`93db7c8`](https://github.com/kukushouhou/DKStore/commit/93db7c8), [`e4ac532`](https://github.com/kukushouhou/DKStore/commit/e4ac532), [`070bb82`](https://github.com/kukushouhou/DKStore/commit/070bb82), [`5b1f8b7`](https://github.com/kukushouhou/DKStore/commit/5b1f8b7), [`81ac796`](https://github.com/kukushouhou/DKStore/commit/81ac796), [`8aeacc1`](https://github.com/kukushouhou/DKStore/commit/8aeacc1), [`4c7a716`](https://github.com/kukushouhou/DKStore/commit/4c7a716), [`e78fa56`](https://github.com/kukushouhou/DKStore/commit/e78fa56), [`d2fac5c`](https://github.com/kukushouhou/DKStore/commit/d2fac5c), [`3177801`](https://github.com/kukushouhou/DKStore/commit/3177801), [`a8ed4df`](https://github.com/kukushouhou/DKStore/commit/a8ed4df), [`293a908`](https://github.com/kukushouhou/DKStore/commit/293a908), [`ad990e7`](https://github.com/kukushouhou/DKStore/commit/ad990e7), [`cd8afa3`](https://github.com/kukushouhou/DKStore/commit/cd8afa3), [`e3ef819`](https://github.com/kukushouhou/DKStore/commit/e3ef819), [`bc4dc95`](https://github.com/kukushouhou/DKStore/commit/bc4dc95))
- **宿主设备鉴权、安全防护与多平台安装兼容修复**：强化群晖非 root 套件会话校验、飞牛 Unix Socket 权限隔离、写接口同源保护（兼容本机带端口反代）、登录阶梯工作量挑战防暴力猜密（兼容多标签页并发挑战）、改密清理免密会话、重启保留免密设备登录态、禁止仓库令牌交换降级为明文 HTTP、第三方镜像加速源凭据域严格隔离及图标沙箱隔离；修复群晖桌面 `/dkstore/` 反代上传离线包报 `413`、Docker 容器镜像补齐 `docker-cli-compose`、官方镜像源 Worker 路径规范化 `403`、大文件上传遗留临时文件、自定义 HTTP 表单模板未编码、千字节级下载进度丢失、通过加速源拉取镜像摘要丢失误报「本地镜像」、仅授权 `sudo docker` 的 SSH 主机读写自有目录报错、免打扰补发通知数据库锁冲突与重复推送、自更新未拦截进行中容器任务（支持任务卡死时二次确认强制更新）及升级失败自动回退保留上一可用二进制并忽略故障版本自动升级，以及 Linux `systemd` 首次启动自动创建 `/var/lib/dkstore`、飞牛与群晖套件启动探活及秒退报错返回、OpenWrt 独立安装首次设密引导、只读账号 LuCI 状态展示、LuCI 中文菜单翻译哈希失效、自动补齐 Compose 插件、升级保留配置与 BusyBox 兼容 `.run` 离线自更新、Windows 自更新失败回滚及多平台架构匹配问题 ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2), [`46d192e`](https://github.com/kukushouhou/DKStore/commit/46d192e), [`ee8d1da`](https://github.com/kukushouhou/DKStore/commit/ee8d1da), [`f0d1969`](https://github.com/kukushouhou/DKStore/commit/f0d1969), [`dc9ea81`](https://github.com/kukushouhou/DKStore/commit/dc9ea81), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d), [`1be8c35`](https://github.com/kukushouhou/DKStore/commit/1be8c35), [`0e418a3`](https://github.com/kukushouhou/DKStore/commit/0e418a3), [`fbe115f`](https://github.com/kukushouhou/DKStore/commit/fbe115f), [`42371b1`](https://github.com/kukushouhou/DKStore/commit/42371b1))

---

### Features
- **New Container Wizard & Live Port/Folder Checks**: Added `New Container` actions across the `Updates`, `Containers`, and `Devices` pages to deploy multi-service Compose projects or standalone containers on any online device (Local, SSH, or Synology DSM Web Admin) via public registry search, image names, `docker run` commands, or `compose.yaml`; automatically probes `:latest` or the newest stable tag, preloads image default ports, volumes, and environment variables, checks live host port conflicts (with one-click random free-port assignment), browses/creates remote folders, includes built-in Compose/CLI key-mapping popovers, and streams live setup and pull progress ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680), [`db4509d`](https://github.com/kukushouhou/DKStore/commit/db4509d), [`fcc13e5`](https://github.com/kukushouhou/DKStore/commit/fcc13e5))
- **Direct Config Editing & Old Config Diff Restore**: Added an `Edit Config` action on every row of the `Containers` page to edit ports, bind mounts (including `rw`/`ro` permission toggles), named volumes, environment variables, and devices anytime; config updates include a side-by-side `Compare Old Config` view with per-item restore, per-section restore, and one-click `Restore Personalized` ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **`.env` File Management & One-Step Local File Upload**: Added collapsible `.env` and `env_file` panels across container creation, config editing, and version updates with required-variable (`${VAR:?hint}`) prompts, one-click random secret generation, and one-step local file upload to the target host directory; visual edits write to `.env` while keeping `compose.yaml` variable expressions intact, and existing `.env` files are preserved on subsequent edits and upgrades ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **Scoped Private Registry Credentials & On-Demand Install Prompt**: Added paste-to-recognize image/registry credential setup (supporting automatic lowercase normalization for uppercase repository paths, bare official names like `nginx`, and local port registries) with registry-wide (including `docker.io` and isolated third-party mirror domains), namespace-level, and single-image scopes so multiple tokens coexist without overwriting, paired with a step-by-step guide, connection test, and private tag listing; prompts on demand during install or update when credentials are missing or expired and verifies before resuming automatically ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56), [`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2), [`9f766a8`](https://github.com/kukushouhou/DKStore/commit/9f766a8), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **Synology SSH-Free Standalone Parameter Prompts & One-Click Compose Switch**: Kept Synology SSH-free standalone container creation and editing clean for standard settings while highlighting Compose-only parameters (system bind paths, named volumes, hardware device passthrough, custom run user, or extra CLI flags) directly in red with inline explanations and a one-click `Switch to Compose Project` action that preserves every entered setting and existing named volumes (automatically migrating existing standalone containers in place while retaining existing data directories, custom aliases, and update rules) ([`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **Residual Directory Cleanup & Clean Reinstall**: The folder picker labels occupied directories alongside idle residual directories containing leftover `compose.yaml` or `.env` files with inline cleanup of residual files and orphaned named volumes; reinstalling with an existing project name and path offers `Clean Residuals & Fresh Install` or `Keep Old Data & Overwrite` with per-item failure details ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0))
- **Multi-Channel Notifications & Auto-Check Settings**: Redesigned the `Auto Check & Notification Channels` card on Settings with instant-save check intervals and independent multi-instance channel management across Bark (built-in & phone-imported sounds, level, group, icon), ntfy, Gotify, Telegram Bot, ServerChan (Turbo & v3), PushPlus, WeCom Bot, DingTalk Bot (HMAC signing), Feishu Bot (signature check), and Custom HTTP, with encrypted credential storage, draft testing, and automatic migration from legacy settings ([`d1880ce`](https://github.com/kukushouhou/DKStore/commit/d1880ce), [`a4f713e`](https://github.com/kukushouhou/DKStore/commit/a4f713e))
- **Same-Version Rebuild Tooltip & Version Update Card Redesign**: Added a hover tooltip with 12-character old/new image hash comparisons when upstream republishes an unchanged version tag (`Skip Version` skips only that build); redesigned the `DKStore Version Update` card with aligned status columns, collapsible update settings, clickable repository/mirror links, formatted Markdown release notes, and border progress tracking; isolated pre-release channels and advanced the `:beta` Docker tag on stable releases when equal to or newer than active pre-releases so beta users smoothly graduate to stable releases ([`4f3294d`](https://github.com/kukushouhou/DKStore/commit/4f3294d), [`4b47986`](https://github.com/kukushouhou/DKStore/commit/4b47986), [`d288313`](https://github.com/kukushouhou/DKStore/commit/d288313), [`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))

### Fixes
- **Multi-Container Updates Page, Health Tooltips & Responsive Layout Fix**: Fixed up-to-date services in multi-container projects disappearing when a sibling service had an update or ignore rule (each service now renders as its own card); clarified failed health checks as `Unhealthy` with hover failure details and surfaced child unhealthy badges on folded project rows; fixed uneven Home card heights and narrow/mobile container list text wrapping and clipped actions ([`7499f59`](https://github.com/kukushouhou/DKStore/commit/7499f59), [`4081e12`](https://github.com/kukushouhou/DKStore/commit/4081e12), [`d821e98`](https://github.com/kukushouhou/DKStore/commit/d821e98), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4))
- **Download/Extraction Progress & Update Queue Status Fix**: Fixed brief 100% full-bar flashes from cached parts, extraction text reverting to `Downloading`, uniform layered bar widths, abrupt queue collapse jumps, and cards staying stuck in `Updating` after network reconnects, tab sleep, or language switches; distinguished download, extraction, and completion states with size-tiered segment widths and automatically reconciled active jobs on reconnect ([`65ea74c`](https://github.com/kukushouhou/DKStore/commit/65ea74c), [`8e4013c`](https://github.com/kukushouhou/DKStore/commit/8e4013c), [`6f493f7`](https://github.com/kukushouhou/DKStore/commit/6f493f7), [`6c53f34`](https://github.com/kukushouhou/DKStore/commit/6c53f34), [`5dc86bf`](https://github.com/kukushouhou/DKStore/commit/5dc86bf), [`af80f2a`](https://github.com/kukushouhou/DKStore/commit/af80f2a), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf))
- **Version Detection, Caution Copy & Web Access Link Fix**: Fixed `0.x` minor upgrades being mislabeled as major jumps, floating-tag upgrades reverting to short hashes, rolling/floating tags on non-Docker-Hub OCI registries falling back to short hashes due to cache self-blocking, and false tag-rollback eligibility; removed `host`-network `EXPOSE` URL guessing, excluded loopback and non-HTTP database/cache ports, and shared custom access URLs across a project and its primary container ([`4a88002`](https://github.com/kukushouhou/DKStore/commit/4a88002), [`9ec9c3c`](https://github.com/kukushouhou/DKStore/commit/9ec9c3c), [`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570), [`d511389`](https://github.com/kukushouhou/DKStore/commit/d511389), [`2770434`](https://github.com/kukushouhou/DKStore/commit/2770434), [`72782f5`](https://github.com/kukushouhou/DKStore/commit/72782f5))
- **Synology SSH-Free Cleanup, Session Reuse & Container Rollback Fix**: Fixed Synology SSH-free connections falsely protecting regular project subdirectories, falsely flagging host system paths as missing folders in Compose mode, dropping CLI shared-folder bind mounts on standalone upgrades, missing named volume cleanup, redundant logins/2FA drops, missed UDP/loopback/database port occupancy checks, false Synology "container stopped unexpectedly" alerts during Compose project updates or config rebuilds, and recreate hash prefixes affecting listings or default open buttons; fixed single-project DSM errors (such as error `2105`) falsely marking the entire host offline or blocking delete previews, creation, and cleanup, offline/local-image standalone migrations failing on redundant pulls, switching a Synology host from DSM API to SSH leaving stale DSM fields behind, pure DSM WebAPI port checks counting stopped containers, same-name standalone containers shadowing CLI Compose projects, and editing single-image registry credentials silently widening scope to namespace level; replaced hardcoded host directory blacklists with exact cross-container (including DKStore self-container) mount reference checks and left standalone host bind mounts unchecked by default on uninstall; preserved `--mount`, `:rslave`/`:Z` volume modifiers, `--platform` CLI flags, zero-indented YAML sequence items, random host ports and IPv6 port bindings, NVIDIA/Intel CDI device syntax, and reconstructed `shm_size`/`on-failure` retry limits and implicit default Compose networks; added pre-flight validation before standalone-to-Compose migration alongside automatic standalone and single-service Compose rollback on recreate or startup/health verification failure, startup and sync reconciliation of orphaned backup containers by prior running state after power loss, encrypted task retry payloads, and redacted secrets in job logs ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0), [`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56), [`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2), [`c1dc4cc`](https://github.com/kukushouhou/DKStore/commit/c1dc4cc), [`1ffaafa`](https://github.com/kukushouhou/DKStore/commit/1ffaafa), [`6c10b6f`](https://github.com/kukushouhou/DKStore/commit/6c10b6f), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d), [`aa138c1`](https://github.com/kukushouhou/DKStore/commit/aa138c1), [`8416424`](https://github.com/kukushouhou/DKStore/commit/8416424), [`9413b31`](https://github.com/kukushouhou/DKStore/commit/9413b31), [`aadec9f`](https://github.com/kukushouhou/DKStore/commit/aadec9f), [`41b0e14`](https://github.com/kukushouhou/DKStore/commit/41b0e14), [`54b8269`](https://github.com/kukushouhou/DKStore/commit/54b8269), [`75fe33f`](https://github.com/kukushouhou/DKStore/commit/75fe33f), [`237d349`](https://github.com/kukushouhou/DKStore/commit/237d349), [`319ed35`](https://github.com/kukushouhou/DKStore/commit/319ed35), [`30ea033`](https://github.com/kukushouhou/DKStore/commit/30ea033), [`3614b6a`](https://github.com/kukushouhou/DKStore/commit/3614b6a), [`87e2c75`](https://github.com/kukushouhou/DKStore/commit/87e2c75), [`e13fb6e`](https://github.com/kukushouhou/DKStore/commit/e13fb6e), [`436f9d0`](https://github.com/kukushouhou/DKStore/commit/436f9d0), [`f833e99`](https://github.com/kukushouhou/DKStore/commit/f833e99), [`79426fb`](https://github.com/kukushouhou/DKStore/commit/79426fb), [`dcf08f1`](https://github.com/kukushouhou/DKStore/commit/dcf08f1), [`c332522`](https://github.com/kukushouhou/DKStore/commit/c332522), [`158f926`](https://github.com/kukushouhou/DKStore/commit/158f926), [`8c35b91`](https://github.com/kukushouhou/DKStore/commit/8c35b91), [`93db7c8`](https://github.com/kukushouhou/DKStore/commit/93db7c8), [`e4ac532`](https://github.com/kukushouhou/DKStore/commit/e4ac532), [`070bb82`](https://github.com/kukushouhou/DKStore/commit/070bb82), [`5b1f8b7`](https://github.com/kukushouhou/DKStore/commit/5b1f8b7), [`81ac796`](https://github.com/kukushouhou/DKStore/commit/81ac796), [`8aeacc1`](https://github.com/kukushouhou/DKStore/commit/8aeacc1), [`4c7a716`](https://github.com/kukushouhou/DKStore/commit/4c7a716), [`e78fa56`](https://github.com/kukushouhou/DKStore/commit/e78fa56), [`d2fac5c`](https://github.com/kukushouhou/DKStore/commit/d2fac5c), [`3177801`](https://github.com/kukushouhou/DKStore/commit/3177801), [`a8ed4df`](https://github.com/kukushouhou/DKStore/commit/a8ed4df), [`293a908`](https://github.com/kukushouhou/DKStore/commit/293a908), [`ad990e7`](https://github.com/kukushouhou/DKStore/commit/ad990e7), [`cd8afa3`](https://github.com/kukushouhou/DKStore/commit/cd8afa3), [`e3ef819`](https://github.com/kukushouhou/DKStore/commit/e3ef819), [`bc4dc95`](https://github.com/kukushouhou/DKStore/commit/bc4dc95))
- **Host Auth, Same-Origin Protection & Multi-Platform Packaging Fix**: Hardened non-root Synology SPK admin session checks, fnOS Unix socket gateway isolation, same-origin mutation validation (compatible with local port-forwarded reverse proxies), progressive login PoW challenge against brute-force attempts (supporting multi-tab concurrent logins), host-session invalidation on password changes, persisted passwordless device sessions across restarts, HTTPS-to-HTTP downgrade blocking during Bearer token exchange, strict credential domain isolation for third-party registry mirrors, and `/api/v1/icons` CSP sandboxing; fixed `413` errors uploading offline packages via Synology `/dkstore/` reverse proxy, bundled `docker-cli-compose` in the Docker image, fixed Cloudflare URL normalization `403` on the official release mirror worker, cleaned up multipart upload temp files, URL-encoded custom HTTP form templates, fixed lowercase `kB` layer pull progress parsing, fixed lost image digests via mirror proxies, user-writable file operations on `sudo docker`-restricted SSH hosts, SQLite lock contention and duplicate pushes when flushing deferred Quiet Hours notifications, self-updates interrupting running container tasks (with force-update confirmation if a task is stuck) and retaining the last working binary to automatically roll back and skip faulty versions, Linux `systemd` first-boot creation of `/var/lib/dkstore`, fnOS and Synology SPK startup readiness and crash exit codes, OpenWrt standalone first-time password setup vs. LuCI detection, read-only LuCI status fallback, OpenWrt LuCI Chinese `.lmo` translation hash mismatch, automatic Compose plugin installation, config retention and BusyBox-compatible `.run` offline self-updates, Windows self-update rollback, and multi-platform architecture matching ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2), [`46d192e`](https://github.com/kukushouhou/DKStore/commit/46d192e), [`ee8d1da`](https://github.com/kukushouhou/DKStore/commit/ee8d1da), [`f0d1969`](https://github.com/kukushouhou/DKStore/commit/f0d1969), [`dc9ea81`](https://github.com/kukushouhou/DKStore/commit/dc9ea81), [`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d), [`1be8c35`](https://github.com/kukushouhou/DKStore/commit/1be8c35), [`0e418a3`](https://github.com/kukushouhou/DKStore/commit/0e418a3), [`fbe115f`](https://github.com/kukushouhou/DKStore/commit/fbe115f), [`42371b1`](https://github.com/kukushouhou/DKStore/commit/42371b1))

## [v1.0.0-beta.11] - 2026-12-27

### 新功能
- **群晖免 SSH 独立容器参数提示与一键转项目**：在群晖免 SSH 独立单容器的新增与修改配置界面，填写仅 Compose 项目支持的参数（如系统路径挂载、命名数据卷、硬件直通、指定运行用户或额外命令行参数）时直接标红对应输入项并说明原因，支持点击顶部「切换为 Compose 项目」一键保留全部已填配置与已有命名数据卷转为项目模式（修改已有单容器时自动原地迁移并保留原数据目录、自定义名称与更新策略） ([`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **自更新异常自动回退与任务冲突保护**：升级失败时自动回退保留上一可用版本并在界面提示已忽略该故障版本（仍可点击立即更新重试）；有容器更新任务进行中时默认拦截自更新，任务异常卡死时支持二次确认强制更新 ([`ee8d1da`](https://github.com/kukushouhou/DKStore/commit/ee8d1da), [`f0d1969`](https://github.com/kukushouhou/DKStore/commit/f0d1969))
- **登录防暴力猜密保护**：新增按连续错误次数阶梯递增难度的登录工作量验证（支持多标签页并发登录与旧手机 1 秒内完成），在保留自定义修改能力的同时防止暴力猜密 ([`dc9ea81`](https://github.com/kukushouhou/DKStore/commit/dc9ea81))

### 问题修复
- **群晖免 SSH 项目更新、迁移与卸载清理稳定性修复**：修复更新或改配 Compose 项目时触发群晖「容器意外停止」误报、单项目异常（如 DSM `2105`）误将整台设备标离线或阻断删除预览与新建流程、群晖设备从 DSM 接口切为 SSH 残留旧地址无法保存、纯 WebAPI 端口冲突误算已停止容器、同名独立容器遮蔽 CLI Compose 项目及删除容器时误删同名运行中容器的问题；移除硬编码宿主目录黑名单并统一基于跨容器真实挂载引用保护共用目录，独立容器挂载目录卸载默认不勾选 ([`aa138c1`](https://github.com/kukushouhou/DKStore/commit/aa138c1), [`8416424`](https://github.com/kukushouhou/DKStore/commit/8416424), [`aadec9f`](https://github.com/kukushouhou/DKStore/commit/aadec9f), [`319ed35`](https://github.com/kukushouhou/DKStore/commit/319ed35), [`4c7a716`](https://github.com/kukushouhou/DKStore/commit/4c7a716), [`d2fac5c`](https://github.com/kukushouhou/DKStore/commit/d2fac5c), [`a8ed4df`](https://github.com/kukushouhou/DKStore/commit/a8ed4df), [`ad990e7`](https://github.com/kukushouhou/DKStore/commit/ad990e7))
- **容器重建回滚、纯改配与配置编辑器解析修复**：单容器及 Compose 单服务升级或改配失败时自动写回原配置并恢复原容器，异常断电残留的临时备份容器在启动与同步时自动按更新前状态还原；独立容器仅修改配置未换镜像时跳过远端拉取（兼容离线/本地镜像并保留原可用更新提示），批量更新预检中途失败时不再残留运行中任务；修复 `docker run` 组合短参数（如 `-dp`）、`--mount` 只读选项、相对宿主机路径重定位、随机宿主机端口与 IPv6 端口映射、CDI 设备语法、`.env` 绑定卷路径对比还原、群晖 2FA 验证码错误提示及多容器详情抽屉状态隔离 ([`1ffaafa`](https://github.com/kukushouhou/DKStore/commit/1ffaafa), [`6c10b6f`](https://github.com/kukushouhou/DKStore/commit/6c10b6f), [`30ea033`](https://github.com/kukushouhou/DKStore/commit/30ea033), [`8aeacc1`](https://github.com/kukushouhou/DKStore/commit/8aeacc1), [`e78fa56`](https://github.com/kukushouhou/DKStore/commit/e78fa56), [`3177801`](https://github.com/kukushouhou/DKStore/commit/3177801), [`293a908`](https://github.com/kukushouhou/DKStore/commit/293a908), [`cd8afa3`](https://github.com/kukushouhou/DKStore/commit/cd8afa3), [`bc4dc95`](https://github.com/kukushouhou/DKStore/commit/bc4dc95))
- **版本识别、镜像拉取进度与多平台安装包修复**：修复滚动/浮动标签及 `alpine`/`slim`/`lts` 等变体标签的版本号解析、编辑单镜像凭证范围误扩、第三方加速源凭据域隔离、断网重连或切语言后更新卡片卡在「更新中」与流式拉取提前截断未报错的问题；修复群晖 `/dkstore/` 反代上传离线包 `413`、Docker 镜像补齐 `docker-cli-compose`、OpenWrt LuCI 21.02+ 简体中文菜单翻译文件（`zh_Hans.lmo`）及 Linux `systemd` 首次启动自动创建数据目录 ([`af80f2a`](https://github.com/kukushouhou/DKStore/commit/af80f2a), [`72782f5`](https://github.com/kukushouhou/DKStore/commit/72782f5), [`46d192e`](https://github.com/kukushouhou/DKStore/commit/46d192e), [`1be8c35`](https://github.com/kukushouhou/DKStore/commit/1be8c35), [`42371b1`](https://github.com/kukushouhou/DKStore/commit/42371b1), [`e4ac532`](https://github.com/kukushouhou/DKStore/commit/e4ac532), [`070bb82`](https://github.com/kukushouhou/DKStore/commit/070bb82), [`e3ef819`](https://github.com/kukushouhou/DKStore/commit/e3ef819), [`bc4dc95`](https://github.com/kukushouhou/DKStore/commit/bc4dc95))

---

### Features
- **Synology SSH-Free Standalone Parameter Prompts & One-Click Compose Switch**: Highlighted Compose-only parameters (system bind paths, named volumes, hardware device passthrough, custom run user, or extra CLI flags) directly in red on Synology SSH-free standalone creation and config editing screens with a one-click `Switch to Compose Project` action that preserves every entered setting and existing named volumes (migrating existing standalone containers in place while retaining data directories, aliases, and update rules) ([`6072ccf`](https://github.com/kukushouhou/DKStore/commit/6072ccf), [`ca1e30d`](https://github.com/kukushouhou/DKStore/commit/ca1e30d))
- **Automatic Self-Update Rollback & Active-Task Guard**: Automatically retains the last working binary to roll back and skip faulty versions on upgrade failure (displaying the ignored version while still allowing manual retry), and blocks self-updates while container jobs are running with a secondary confirmation for force-updating stuck tasks ([`ee8d1da`](https://github.com/kukushouhou/DKStore/commit/ee8d1da), [`f0d1969`](https://github.com/kukushouhou/DKStore/commit/f0d1969))
- **Progressive Login PoW Protection**: Added progressive proof-of-work login challenges scaling with consecutive failed attempts (supporting multi-tab concurrent logins and sub-second solving on older phones) to deter brute-force attempts ([`dc9ea81`](https://github.com/kukushouhou/DKStore/commit/dc9ea81))

### Fixes
- **Synology SSH-Free Update, Migration & Cleanup Reliability Fix**: Fixed false Synology "container stopped unexpectedly" alerts during Compose project updates, single-project DSM errors (such as `2105`) marking the whole host offline or blocking delete previews and creation, stale DSM fields when switching a Synology host to SSH, pure WebAPI port checks counting stopped containers, same-name standalone containers shadowing CLI Compose projects, and destructive prefix-stripped container deletion; replaced hardcoded host directory blacklists with exact cross-container mount reference checks and left standalone bind mounts unchecked by default on uninstall ([`aa138c1`](https://github.com/kukushouhou/DKStore/commit/aa138c1), [`8416424`](https://github.com/kukushouhou/DKStore/commit/8416424), [`aadec9f`](https://github.com/kukushouhou/DKStore/commit/aadec9f), [`319ed35`](https://github.com/kukushouhou/DKStore/commit/319ed35), [`4c7a716`](https://github.com/kukushouhou/DKStore/commit/4c7a716), [`d2fac5c`](https://github.com/kukushouhou/DKStore/commit/d2fac5c), [`a8ed4df`](https://github.com/kukushouhou/DKStore/commit/a8ed4df), [`ad990e7`](https://github.com/kukushouhou/DKStore/commit/ad990e7))
- **Container Rollback, Config-Only Edits & Visual Editor Parsing Fix**: Added automatic rollback for standalone and single-service Compose failures along with startup/sync reconciliation of orphaned backup containers by prior running state; skipped remote pulls on unchanged-image standalone config edits (supporting offline/local images and preserving available-update findings) and prevented orphaned running jobs on batch precheck failure; fixed combined `docker run` short flags (such as `-dp`), `--mount` `readonly=0`, relative host mount relocation, random host ports and IPv6 bindings, CDI device syntax, `.env`-bound volume diff/restore, Synology 2FA invalid-OTP error feedback, and multi-service detail drawer isolation ([`1ffaafa`](https://github.com/kukushouhou/DKStore/commit/1ffaafa), [`6c10b6f`](https://github.com/kukushouhou/DKStore/commit/6c10b6f), [`30ea033`](https://github.com/kukushouhou/DKStore/commit/30ea033), [`8aeacc1`](https://github.com/kukushouhou/DKStore/commit/8aeacc1), [`e78fa56`](https://github.com/kukushouhou/DKStore/commit/e78fa56), [`3177801`](https://github.com/kukushouhou/DKStore/commit/3177801), [`293a908`](https://github.com/kukushouhou/DKStore/commit/293a908), [`cd8afa3`](https://github.com/kukushouhou/DKStore/commit/cd8afa3), [`bc4dc95`](https://github.com/kukushouhou/DKStore/commit/bc4dc95))
- **Version Resolution, Pull Stream Detection & Multi-Platform Packaging Fix**: Fixed rolling/floating and variant tag (`alpine`/`slim`/`lts`) version resolution, single-image credential scope widening, third-party registry mirror domain isolation, cards stuck in `Updating` after reconnects/language switches, and silent early-EOF pull truncation; fixed Synology `/dkstore/` proxy `413` offline upload errors, bundled `docker-cli-compose` in the Docker image, added OpenWrt LuCI 21.02+ Simplified Chinese translations (`zh_Hans.lmo`), and ensured Linux `systemd` creates the data directory on first boot ([`af80f2a`](https://github.com/kukushouhou/DKStore/commit/af80f2a), [`72782f5`](https://github.com/kukushouhou/DKStore/commit/72782f5), [`46d192e`](https://github.com/kukushouhou/DKStore/commit/46d192e), [`1be8c35`](https://github.com/kukushouhou/DKStore/commit/1be8c35), [`42371b1`](https://github.com/kukushouhou/DKStore/commit/42371b1), [`e4ac532`](https://github.com/kukushouhou/DKStore/commit/e4ac532), [`070bb82`](https://github.com/kukushouhou/DKStore/commit/070bb82), [`e3ef819`](https://github.com/kukushouhou/DKStore/commit/e3ef819), [`bc4dc95`](https://github.com/kukushouhou/DKStore/commit/bc4dc95))

## [v1.0.0-beta.10] - 2026-12-16

### 问题修复
- **按配置更新时自身运行端口误报占用及群晖端口检测修复**：修复编辑正在运行的容器或项目配置时，未修改的自身运行端口被误报为「已被占用」的问题；同时修复群晖免 SSH 模式下新建容器或随机分配端口时漏检数据库、UDP 与本机回环端口占用，以及容器重建后因群晖列表缓存临时前缀名（如 `4db1da2f4cf4_...`）导致默认网页打开入口丢失的问题 ([`c1dc4cc`](https://github.com/kukushouhou/DKStore/commit/c1dc4cc))

---

### Fixes
- **False Port Conflict on Running Containers & Synology Port Detection Fix**: Fixed unchanged ports of currently running containers or projects being falsely flagged as occupied when editing configurations; also fixed Synology SSH-free connections missing database, UDP, and loopback port occupancy during container creation or random free-port allocation, and restored missing default web open buttons when Synology Container Manager caches transient recreate hash prefixes (such as `4db1da2f4cf4_...`) ([`c1dc4cc`](https://github.com/kukushouhou/DKStore/commit/c1dc4cc))

## [v1.0.0-beta.9] - 2026-12-15

### 新功能
- **Docker Hub 整站与私有仓库凭证及裸镜像名识别**：支持为 `docker.io` 保存整站级或命名空间级访问令牌、拉取 Docker Hub 私有镜像版本列表，并支持直接粘贴裸官方镜像名（如 `nginx`）或本机端口仓库（如 `localhost:5000`）自动匹配凭证作用范围 ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))

### 问题修复
- **容器列表窄屏排版、折叠项目健康提示与筛选树形结构修复**：修复分屏窄窗口与手机窄屏下容器列表中文竖排挤压及操作按钮被裁切的问题（分屏自动横向滚动并固定右侧操作列，手机窄屏自动切换紧凑卡片）；在多容器项目折叠父行直接透出子容器「不健康」标签，并在搜索筛选仅命中单个子容器时保留项目父节点树形结构 ([`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4))
- **新增与修改配置编辑器校验、变量绑定与网络端口联动修复**：修复镜像默认匿名卷（如 `/data`）误报错阻断安装、`不重启 (no)` 策略被覆盖、切换 `host`/`none` 网络未自动移除不兼容端口映射、输入挂载路径偶发失焦、容器端口 `.env` 变量绑定、引号内 `#` 注释误截断，以及新建容器回退修改设备或运行模式后可通过顶部步骤条跳过校验直达的问题 ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))
- **群晖会话复用、容器重建失败自动回滚与按配置更新重试修复**：修复群晖免 SSH 模式下重复登录及两步验证令牌刷新导致掉线、SSH 模式下非 root 账号查询原生项目缺少提权、私有镜像拉取无权限时误触发 `sudo` 重复执行的问题；单容器升级或改配启动探活失败时自动恢复并重启原容器，按配置更新失败重试时完整保留加密的 `compose.yaml`、`.env` 与运行参数，单容器切换新仓库或 `@sha256:` 固定摘要镜像时准确校验目标镜像 ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))
- **宿主设备鉴权、同源防护、免打扰补发与多平台安装包兼容修复**：修复群晖套件模式下非 root 运行时向本机 DSM 实测校验管理员会话（兼容自定义端口、强制 HTTPS 跳转、残留旧 Cookie 回退与 `/dkstore/` 反向代理，同时拦截局域网伪造代理头）、飞牛与 OpenWrt 免密模式下首次设置独立密码、写接口同源校验、改密清理免密会话与图标沙箱隔离头；修复通过加速源（含飞牛加速源）代拉镜像后摘要丢失误报「本地镜像」、免打扰时段结束后补发通知的数据库锁冲突，以及 OpenWrt 升级保留 `/etc/dkstore` 配置与离线 `.run` 自更新、Windows 自更新失败回滚、飞牛 `.fpk` / OpenWrt `.apk` / 32 位 ARMv7 架构匹配与局域网剪贴板复制 ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))

---

### Features
- **Docker Hub Registry-Wide & Private Repo Credentials with Bare Image Recognition**: Added registry-wide and namespace-level token scopes for `docker.io` alongside authenticated private Docker Hub tag listing, and enabled automatic credential scope matching when pasting bare official image names (such as `nginx`) or local port registries (such as `localhost:5000`) ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))

### Fixes
- **Responsive Container List Layout, Folded Project Health Badges & Filtered Tree Hierarchy Fix**: Fixed narrow split-screen and mobile container list text wrapping vertically or clipping action buttons (adding horizontal scroll with a sticky right action column on narrow desktop windows and compact stacked cards on mobile), surfaced child `Unhealthy` status tags on folded multi-container project rows, and preserved project parent tree hierarchy when search or status filtering matches a single child container ([`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4))
- **Visual Config Editor Validation, Variable Binding & Network Port Sync Fix**: Fixed false validation blockers on image-default anonymous volumes (such as `/data`), preserved explicit `no` restart policies, automatically removed incompatible port mappings when switching to `host` or `none` networking, kept volume path input focus stable while typing, added `.env` variable binding for container ports, preserved `#` inside quoted YAML values, and prevented top stepper clicks from bypassing validation after changing target device or run mode ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))
- **Synology Session Reuse, Automatic Container Rollback & Config Retry Fix**: Fixed redundant DSM WebAPI logins and session drops during 2FA device-token rotation, added `sudo` privilege escalation for non-root SSH `synowebapi` queries without re-running private registry pull errors, automatically restored and restarted the original standalone container if a newly recreated container fails startup or health verification, preserved encrypted `compose.yaml`, `.env`, and runtime parameters when retrying failed config update jobs, and validated tags against the target repository or pinned `@sha256:` digest when switching images ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))
- **Host Auth, Same-Origin Protection, Deferred Notifications & Multi-Platform Packaging Fix**: Fixed non-root Synology SPK sessions verifying live `administrators` membership across custom DSM ports, forced HTTPS redirects, stale session cookies, and local `/dkstore/` reverse proxy while rejecting spoofed LAN proxy headers; enabled first-time standalone password setup in fnOS/OpenWrt host-session mode; added same-origin mutation checks, host-session invalidation on password changes, and strict CSP sandboxing on `/api/v1/icons`; preserved image digests when pulling via mirror proxies (including `docker.fnnas.com`); fixed SQLite lock contention when flushing deferred Quiet Hours notifications; and fixed `/etc/dkstore` retention across OpenWrt upgrades alongside `.run` offline self-updates, Windows self-update rollback, fnOS `.fpk` / OpenWrt `.apk` / 32-bit ARMv7 matching, and LAN `http://` clipboard copy ([`2e6d6af`](https://github.com/kukushouhou/DKStore/commit/2e6d6af), [`2b7a2e4`](https://github.com/kukushouhou/DKStore/commit/2b7a2e4), [`58f76d2`](https://github.com/kukushouhou/DKStore/commit/58f76d2))

## [v1.0.0-beta.8] - 2026-12-15

### 问题修复
- **容器健康检查未通过标签与悬停原因提示优化**：将容器列表中健康检查未通过的状态标签由笼统的「异常」改为与「健康」对应的「不健康」，并支持鼠标悬停查看连续未通过次数、退出码及最近一次健康检查输出摘要 ([`d821e98`](https://github.com/kukushouhou/DKStore/commit/d821e98))
- **参数配置顶栏展开入口高度不齐修复**：修复新增与更新容器的参数配置顶栏中，「项目配置 (compose.yaml)」「展开查看/编辑 compose.yaml」「.env 环境文件」与右侧「创建完成后立即启动」文字大小不一、上下错位的问题，统一顶栏及各参数卡片标题栏操作项的文字大小与水平对齐 ([`0172f35`](https://github.com/kukushouhou/DKStore/commit/0172f35))

---

### Fixes
- **Container Health Check Status Label & Hover Reason Tooltip**: Clarified the failed health-check status tag on running containers and added a hover tooltip displaying the consecutive failure count, exit code, and latest health-check output summary ([`d821e98`](https://github.com/kukushouhou/DKStore/commit/d821e98))
- **Config Editor Toolbar Action Alignment Fix**: Fixed uneven text sizes and vertical misalignment across the configuration title, `View / edit compose.yaml`, `.env file`, and `Start immediately after creation` controls in the container creation and update configuration toolbar, aligning all toolbar and card header actions on a uniform horizontal baseline ([`0172f35`](https://github.com/kukushouhou/DKStore/commit/0172f35))

## [v1.0.0-beta.7] - 2026-12-14

### 新功能
- **残留目录清理与原名原目录全新重装**：在选择保存文件夹弹窗中自动标出正在被其他项目或容器占用的目录，以及已卸载应用遗留 `compose.yaml` 或 `.env` 的空闲残留目录，支持直接在目录行展开清理面板一并删除残留文件与孤立命名数据卷；使用原项目名称和原存放目录重新安装时，支持选择「清理旧残留并全新安装」自动清空历史配置与勾选的旧数据卷，或选择「保留旧数据直接覆盖」，同时在部分文件或数据卷清理失败时在弹窗内清晰列出未清理项及原因 ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0))

### 问题修复
- **群晖免 SSH 连接下项目目录误判保护与数据卷无法清理修复**：修复群晖管理后台（免 SSH）连接模式下将共享文件夹内的普通项目子目录（如 `/volume1/docker/应用目录`）一律误判为不可删除的共享文件夹根目录，以及删除预览无法识别项目关联的命名数据卷与 `.env` 环境文件的问题；现仅保护真正的群晖共享文件夹根目录（如 `/volume1/docker`）及仍被其他容器共用的目录、数据卷与镜像，勾选「同时删除关联文件与数据」后可完整清理项目专属子目录、`compose.yaml`、`.env` 环境文件及命名数据卷，单服务移除与新建容器数据卷候选列表同步支持识别已有命名数据卷 ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0))
- **主机网络与非网页端口误生成访问入口修复**：移除 `host` 主机网络模式下根据镜像 `EXPOSE` 默认端口猜测访问地址的逻辑，仅依据明确的宿主机对外端口映射生成默认访问按钮，并直接剔除仅绑定本机回环地址（`127.0.0.1` / `::1`）及数据库、Redis、SSH、MQTT 等非网页协议端口；多容器项目在项目或主应用任意一处设置自定义访问地址后自动双向复用，无需重复填写 ([`d511389`](https://github.com/kukushouhou/DKStore/commit/d511389))

---

### Features
- **Residual Directory Cleanup & Clean Reinstall with Original Name and Path**: The folder picker now automatically labels directories occupied by active projects or containers alongside idle residual directories containing leftover `compose.yaml` or `.env` files, allowing one-click inline cleanup of residual files and orphaned named Docker volumes; reinstalling with the original project name and directory now offers `Clean Residuals & Fresh Install` (removing old configs and selected orphaned volumes) alongside `Keep Old Data & Overwrite`, and partial file or volume cleanup failures now display a clear per-item breakdown in the deletion modal ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0))

### Fixes
- **False Shared-Folder Protection & Missing Named Volume Cleanup on Synology SSH-Free Connections Fix**: Fixed Synology WebAPI (SSH-free) connections treating regular project subdirectories inside a shared folder (such as `/volume1/docker/<app>`) as protected shared-folder roots, and fixed delete previews failing to discover project-associated named Docker volumes and `.env` files; true shared-folder roots (such as `/volume1/docker`) and directories, volumes, or images still referenced by other containers remain strictly protected, while checking `Also remove associated files & data` now completely removes the project subdirectory, `compose.yaml`, `.env`, and selected named volumes (also enabling existing named volume discovery in service removal and container creation) ([`5fccca0`](https://github.com/kukushouhou/DKStore/commit/5fccca0))
- **False Web Access Links for Host Network & Non-Web Ports Fix**: Removed the fallback that guessed web access URLs from image `EXPOSE` metadata for `host`-network containers so default open buttons only appear for explicit host port mappings, and excluded loopback-only bindings (`127.0.0.1` / `::1`) as well as database, Redis, SSH, MQTT, and other non-HTTP protocol ports; setting a custom access URL on either a multi-container project or its primary application container now automatically applies across both without duplicate setup ([`d511389`](https://github.com/kukushouhou/DKStore/commit/d511389))

## [v1.0.0-beta.6] - 2026-12-14

### 新功能
- **`.env` 环境文件与本地文件一步上传**：在新增、修改及版本升级的容器配置界面提供默认收起的 `.env` 环境文件与 `env_file` 引入面板，直接显示可编辑的目标机器完整存储路径，并支持一步选择本机任意配置文件（如 `.env`、令牌文件或挂载配置）自动上传至目标机器目录并填好路径；自动识别模板中的必填变量（`${VAR:?提示}`）进行安装前提示与随机密钥生成，可视化修改变量值时同步写入 `.env` 并完整保留原始 `compose.yaml` 变量引用，后续修改配置与升级版本自动回读并保留既有 `.env` 内容 ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **私有镜像仓库凭证管理与安装按需引导**：支持直接粘贴完整镜像地址或拉取命令自动识别仓库类型与凭证作用范围（支持按整站仓库、命名空间或单个镜像隔离保存，同一平台下多个不同命名空间的访问令牌并存互不覆盖），并在弹窗右侧提供分步获取说明、直达官方令牌创建页与连接测试；接入多容器 Compose 项目新增、配置更新与版本升级的私有镜像拉取流程，配置过程中零打扰，点击安装或更新时若检测到私有镜像缺少凭证将自动弹窗并在保存后继续执行 ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))

### 问题修复
- **带变量表达式的端口解析截断与回写破坏修复**：修复 `ports` 等映射字段中包含 `${VAR:-默认值}` 变量语法或 IPv6 地址时被按冒号错误截断（如显示为 `-3306}` 并误标为「可用」），以及在可视化界面修改端口后回写破坏原始配置或丢失宿主机绑定地址（如 `127.0.0.1`）的问题；现统一在展开变量后执行真实端口占用校验，未解析或格式无效的端口明确报错拦截 ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **多服务 Compose 项目默认名称推导优化**：修复导入多服务 Compose 配置时直接取首个服务名（常为 `db`、`mysql`、`redis` 等基础组件）作为默认项目名称的问题；现优先读取顶层 `name` 字段，未声明时自动跳过数据库与缓存等基础依赖服务，从主业务服务的镜像仓库名推导默认项目名称 ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **任务重试配置加密保存与日志敏感值脱敏修复**：修复新增与更新任务记录中可能留存明文环境参数的问题，任务重试载荷统一加密落库，并在安装与更新输出日志中自动屏蔽密码、令牌与密钥内容 ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **更新队列刚开始拉取时进度条短暂显示 100% 修复**：修复更新任务刚启动、本地已有缓存分包先于待下载新分包返回时，更新队列进度条会短暂显示满格 100% 绿色或出现总分包格数回缩闪烁的问题；现统一在分层信息获取完毕前保持 `0%` 空进度槽等待，待全部分包列表就绪后一次性展开真实分层进度 ([`5dc86bf`](https://github.com/kukushouhou/DKStore/commit/5dc86bf))
- **谨慎更新与选择版本弹窗版本对比排版优化**：修复谨慎更新确认弹窗在版本号较长时折行悬在右下角留白错位的问题，并将谨慎更新确认弹窗与选择版本弹窗顶栏统一为应用图标、角色标识加左右对称的「当前版本 → 更新至 / 目标版本」对比布局，选择版本时实时联动展示目标镜像引用与版本号 ([`2770434`](https://github.com/kukushouhou/DKStore/commit/2770434))

---

### Features
- **`.env` File Management & One-Step Local File Upload**: Added collapsible `.env` and `env_file` panels across container creation, config editing, and version update views displaying concrete editable storage paths on the target machine, with one-step local file upload (for `.env`, token files, or bind-mounted configs) that automatically uploads to the target directory and fills in the full host path; required template variables (`${VAR:?hint}`) are detected before installation with one-click random secret generation, visual edits write to `.env` while keeping `compose.yaml` variable expressions intact, and existing `.env` files are automatically loaded and preserved during subsequent edits and updates ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **Private Registry Credential Scopes & On-Demand Install Prompt**: Added paste-to-recognize image/registry credential setup supporting registry-wide, namespace-level, and single-image scopes so tokens from multiple namespaces on the same platform coexist without overwriting, paired with a right-hand step-by-step token guide, direct official token creation link, and connection test; integrated saved registry credentials into multi-service Compose creation, config updates, and version upgrades, staying silent during configuration and prompting on demand upon clicking Install or Update before automatically resuming ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))

### Fixes
- **Port Variable Expression Truncation & Write-Back Corruption Fix**: Fixed `ports` and mount mappings containing `${VAR:-default}` expressions or IPv6 addresses being prematurely split on inner colons (e.g. rendering `-3306}` as `Available`), and fixed visual edits corrupting variable syntax or dropping host bind IPs such as `127.0.0.1`; port availability checks now run against resolved port numbers while blocking unresolved or invalid port expressions ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **Multi-Service Compose Default Project Name Derivation**: Fixed multi-service Compose imports defaulting the project name to the first service (often infrastructure services like `db`, `mysql`, or `redis`); project names now prefer top-level `name` and otherwise skip database/cache dependencies to derive the default name from the primary application image ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **Encrypted Task Retry Payloads & Log Secret Redaction Fix**: Fixed task retry records storing plaintext environment configurations by encrypting task creation payloads at rest and redacting passwords, tokens, and secret keys in job logs ([`65efb56`](https://github.com/kukushouhou/DKStore/commit/65efb56))
- **Update Queue Progress Bar Brief 100% Flash at Task Start Fix**: Fixed the update queue progress bar briefly flashing 100% full green or shrinking its total part count at task startup when locally cached parts were reported before newly queued parts; the queue now steadily displays an empty `0%` waiting bar until the part list is ready and then expands directly into the actual layered segments ([`5dc86bf`](https://github.com/kukushouhou/DKStore/commit/5dc86bf))
- **Caution Update & Version Picker Modal Layout Refinement**: Fixed long version numbers wrapping awkwardly to the bottom-right corner in the caution update confirmation modal, and unified both the caution update modal and version picker modal headers with the app icon, role badge, and side-by-side current vs. target version comparison panels ([`2770434`](https://github.com/kukushouhou/DKStore/commit/2770434))

## [v1.0.0-beta.5] - 2026-12-08

### 新功能
- **同版本镜像重推说明与哈希对比提示**：当远端重新构建发布了版本号未变的新镜像（如 `8.4 (8.4.13.1) → 8.4 (8.4.13.1)`）时，在目标版本号右侧提供问号提示图标，鼠标悬停可查看重推原因说明及前后新旧镜像的 12 位哈希变动对比；此时点击「忽略此版」仅跳过本次镜像构建，不影响后续再次更新提醒 ([`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570))

### 问题修复
- **已升级容器当前版本号退化为短哈希与浮动标签误判可回退修复**：修复使用浮动标签（如 `mysql:8.4`）升级至具体版本后，当上游重新推送同版本镜像时本地当前版本号丢失并退化显示为短哈希的问题；同时修复升级前未识别出具体旧补丁版本的系列浮动标签记录在历史页被误标为可按标签回退的问题 ([`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570))
- **多容器项目无需更新的服务在更新页缺失修复**：修复多容器项目在存在待更新或已忽略子服务时，项目内其余已是最新（或无法检查）的服务未出现在更新页的问题；现多容器项目下的每个服务在「可更新」「需谨慎更新」「无需更新」各分组中均独立成卡展示并标明所属项目，各自独立显示版本号、对应网页打开入口及更新进度，不会在单独更新某一子服务时连带将同项目其他服务卡误显示为更新中 ([`4081e12`](https://github.com/kukushouhou/DKStore/commit/4081e12))
- **更新队列分层进度格宽度无区分修复**：修复更新队列中容器各分包大小均超过或低于固定体积阈值（如多个中等分包加一个超大分包，或全部为小分包）时所有进度格显示成相同宽度的问题；现改为按当前容器内最大单个分包的相对比例分档分配格宽，清晰体现各分包的体积主次差异 ([`8e4013c`](https://github.com/kukushouhou/DKStore/commit/8e4013c))
- **更新解压完成后短暂跳回下载状态修复**：修复所有分包解压完至开始替换容器前的校验间隙内，进度文字会短暂跳回「正在下载新版镜像…」的问题，在真正进入容器重建步骤前稳稳保持显示「正在解压…」；同时修复多容器交错日志、网络断流自动续传、页面请求与实时推送乱序及新增容器初始阶段可能引起的进度文字或字节数短暂倒退闪烁 ([`6f493f7`](https://github.com/kukushouhou/DKStore/commit/6f493f7))
- **更新队列收起瞬间消失与镜像设置关闭浮层修复**：修复在首页、超宽屏或子页面收起更新队列时，队列面板与右上角「更新队列」按钮同时瞬间消失且下方卡片跳动的问题，同时修复子页面浮层中点击失败任务的「配置加速镜像」会误清空队列的问题；现统一支持新增任务与面板展开过渡，收起时先平滑折叠队列面板并让下方卡片顺滑补位，待面板收起完成后再平滑收拢消隐顶栏队列按钮 ([`6c53f34`](https://github.com/kukushouhou/DKStore/commit/6c53f34))

---

### Features
- **Same-Version Image Rebuild Tooltip & Hash Comparison**: When a rebuilt image is published under an unchanged version number (e.g. `8.4 (8.4.13.1) → 8.4 (8.4.13.1)`), a question-mark icon now appears next to the target version whose hover tooltip explains why an update is available and compares the 12-character hashes of the old and new images; clicking `Skip Version` skips only that specific image build without muting future updates ([`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570))

### Fixes
- **Upgraded Container Version Reverting to Short Hash & False Floating-Tag Rollback Fix**: Fixed containers on floating tags (such as `mysql:8.4`) losing their resolved current version and reverting to a short hash after upstream republishes the same version, and fixed history records on series floating tags without a specific prior patch version being mistakenly marked as eligible for tag rollback ([`f39b570`](https://github.com/kukushouhou/DKStore/commit/f39b570))
- **Missing Up-to-Date Services for Multi-Container Projects on Updates Page Fix**: Fixed up-to-date (or check-failed) services in multi-container projects disappearing from the Updates page whenever a sibling service had an available update or ignore rule; every service in a multi-container project now renders as its own card with its project name across `Available Updates`, `Caution Updates`, and `No Update Needed`, displaying its own version, web open link, and isolated update progress without marking sibling service cards as updating when a single service is updated ([`4081e12`](https://github.com/kukushouhou/DKStore/commit/4081e12))
- **Update Queue Layered Progress Segment Widths Fix**: Fixed layered progress segments in the update queue rendering at identical widths when a container's parts all exceeded or fell below fixed MB cutoffs (such as several medium parts paired with one huge part, or all small parts); segment widths are now tiered relative to the largest part within the current container to clearly reflect relative size differences ([`8e4013c`](https://github.com/kukushouhou/DKStore/commit/8e4013c))
- **Brief Reversion to Downloading State After Extraction Fix**: Fixed progress text briefly reverting to `Downloading new image…` during the verification gap after all parts finished extracting and before container recreation began, keeping the display steadily at `Extracting…` until container recreation actually starts; also fixed brief phase or byte-count regressions caused by interleaved multi-container logs, auto-resumed download retries, out-of-order HTTP vs. live SSE snapshots, and initial new-container progress rendering ([`6f493f7`](https://github.com/kukushouhou/DKStore/commit/6f493f7))
- **Update Queue Instant Disappearance & Mirror Modal Clear Fix**: Fixed collapsing the update queue across the Home page, ultrawide view, or sub-page popovers causing both the queue panel and the top-right `Queue` button to vanish abruptly at the same instant while shifting cards below, as well as clicking `Configure Mirror` on a failed task inside the sub-page popover unexpectedly clearing the queue; queue entry, task addition, and expansion now animate smoothly, while collapsing folds the queue panel first with smooth card reflow before fading and shrinking away the top-bar `Queue` button ([`6c53f34`](https://github.com/kukushouhou/DKStore/commit/6c53f34))

## [v1.0.0-beta.4] - 2026-12-04

### 新功能
- **更新策略下载源与源码仓库快捷跳转**：设置页「DKStore 版本更新」卡片「更新策略」中的 `GitHub`、官方镜像源与自定义镜像支持点击在新标签页快速打开对应源码仓库或镜像站点（域名替换模式下直达镜像仓库页），展开「更新设置」面板中的 `github.com/` 前缀同步支持点击前往源码仓库 ([`d288313`](https://github.com/kukushouhou/DKStore/commit/d288313))

### 问题修复
- **首页应用卡片高度不一致修复**：修复首页各分组中带角色（数据库/消息队列/中间件）、运行状态或自定义标签的卡片比相邻无标签卡片高出一截的问题；现将角色与运行状态标识右对齐展示在中部版本号行，用户自定义标签独立平铺展示，同行卡片高度与底部操作栏自动保持整齐对齐 ([`7499f59`](https://github.com/kukushouhou/DKStore/commit/7499f59), [`4582f70`](https://github.com/kukushouhou/DKStore/commit/4582f70))
- **更新下载与解压进度显示修复**：修复镜像压缩包全部下载完进入本地解压时，首页卡片、更新队列、历史记录与新增容器窗口仍显示「正在下载新版镜像…」及已满下载字节数，以及本地已有复用分包未计入镜像总大小导致首页进度条与更新队列进度不一致的问题；现统一计入容器完整真实总大小，用蓝色表示下载、紫罗兰色表示正在解压、绿色表示已完成，下载结束后自动切换为「正在解压…」并实时显示当前解压文件大小，更新队列分层进度格按文件大小分档分配宽度，同时修复等待下载分包暂未获取大小时字节数提前相等的问题 ([`65ea74c`](https://github.com/kukushouhou/DKStore/commit/65ea74c), [`1f12528`](https://github.com/kukushouhou/DKStore/commit/1f12528), [`0a5d1e6`](https://github.com/kukushouhou/DKStore/commit/0a5d1e6))
- **版本更新说明未按 Markdown 渲染修复**：修复设置页「DKStore 版本更新」展开版本说明时直接显示 `###`、`**` 等原始 Markdown 字符的问题，现改为排版清晰的只读 Markdown 文本框，支持标题、列表、行内代码、表格横向滚动及点击提交记录链接跳转 ([`d288313`](https://github.com/kukushouhou/DKStore/commit/d288313))
- **谨慎更新确认弹窗应用卡片头与提示排布优化**：谨慎更新确认弹窗顶部补齐应用图标、角色标签（数据库/消息队列/中间件）及所属设备与容器名副标题，并精简谨慎提示句与底部说明文案，消除提示框末尾单字孤行折行及上下句文案重复 ([`af42c81`](https://github.com/kukushouhou/DKStore/commit/af42c81), [`9e90c28`](https://github.com/kukushouhou/DKStore/commit/9e90c28))

---

### Features
- **Quick Links for Update Source & Repository**: `GitHub`, `Official Mirror`, and `Custom Mirror` under `Update Policy` in the `DKStore Version Update` card on the Settings page are now clickable links that open the corresponding repository or mirror site in a new tab (jumping directly to the mirrored repository page in host-replacement mode), alongside a clickable `github.com/` prefix inside the expanded `Update Settings` panel ([`d288313`](https://github.com/kukushouhou/DKStore/commit/d288313))

### Fixes
- **Home App Card Height Mismatch Fix**: Fixed app cards with role (`Database` / `Message Queue` / `Middleware`), runtime status, or custom tags appearing taller than adjacent untagged cards across home groups; role and runtime status badges are now right-aligned on the version row while custom user tags are displayed flat on their own row, keeping cards in the same row at uniform height with aligned bottom action bars ([`7499f59`](https://github.com/kukushouhou/DKStore/commit/7499f59), [`4582f70`](https://github.com/kukushouhou/DKStore/commit/4582f70))
- **Update Download & Extraction Progress Display Fix**: Fixed home cards, the update queue, history, and the new container modal continuing to display `Downloading new image…` alongside maxed-out download byte counts during local extraction, as well as cached parts being omitted from total image size and causing the home progress bar to diverge from the update queue; total image size now consistently includes already-present parts, distinguishing download, extraction, and completion in blue, violet, and green, automatically switching to `Extracting…` with live extracted byte progress once downloads finish, using size-tiered bar widths in the layered queue view, and preventing premature equal byte counts when pending part sizes are not yet known ([`65ea74c`](https://github.com/kukushouhou/DKStore/commit/65ea74c), [`1f12528`](https://github.com/kukushouhou/DKStore/commit/1f12528), [`0a5d1e6`](https://github.com/kukushouhou/DKStore/commit/0a5d1e6))
- **Release Notes Raw Markdown Display Fix**: Fixed expanded release notes in `DKStore Version Update` displaying raw `###`, `**`, and link syntax as plain text; release notes now render in a formatted read-only Markdown view supporting headings, lists, inline code, horizontally scrollable tables, and clickable commit links ([`d288313`](https://github.com/kukushouhou/DKStore/commit/d288313))
- **Caution Update Confirmation Header & Single-Line Copy Polish**: Upgraded the caution confirmation modal header to display the app icon, stateful role badge (`Database` / `Message Queue` / `Middleware`), and device/container subtitle matching the home app card, and tightened caution alert copy so notices stay cleanly on a single line without repetitive wording ([`af42c81`](https://github.com/kukushouhou/DKStore/commit/af42c81), [`9e90c28`](https://github.com/kukushouhou/DKStore/commit/9e90c28))

## [v1.0.0-beta.3] - 2026-12-03

### 新功能
- **多渠道通知管理与自动检查设置**：重构设置页「自动检查与通知渠道」卡片并统一设置页全部卡片标题图标，后台自动检查频率改为分段点选立即生效；新增支持同时添加并独立启停多个通知渠道，完整支持 Bark（含内置铃声搜索、手机导入铃声、通知级别、分组与图标）、ntfy、Gotify、Telegram Bot（支持自定义 API 地址）、Server酱（兼容 Turbo 与 Server酱³）、PushPlus、企业微信机器人、钉钉机器人（支持加签密钥）、飞书机器人（支持签名校验）及自定义 HTTP 推送（支持请求方法、参数、请求头与正文模板），渠道凭据加密保存且支持不保存直接发送草稿测试（旧版已配推送渠道自动迁移） ([`d1880ce`](https://github.com/kukushouhou/DKStore/commit/d1880ce), [`a4f713e`](https://github.com/kukushouhou/DKStore/commit/a4f713e))
- **版本更新卡片排布与设置收起展开**：设置页「DKStore 版本更新」改为按「当前版本 / 版本状态 / 更新策略」分列展示，默认收起更新配置表单（点击右上角「更新设置」按需展开，保存后自动收起，离线更新包上传入口移入展开面板）；升级进度改为沿卡片外框顺时针走满一圈，并在右侧实时显示当前阶段与已下载大小 ([`4b47986`](https://github.com/kukushouhou/DKStore/commit/4b47986))

### 问题修复
- **自更新进度条色差与 100% 显示不满格修复**：修复点击「立即更新」后进度条半截悬空、出现两截色差，以及进入平滑重启阶段已显示 `100%` 但进度条未填满的问题 ([`4b47986`](https://github.com/kukushouhou/DKStore/commit/4b47986))
- **谨慎更新提示文案与确认弹窗版本展示优化**：移除早期跨中版本、跨大版本及数据库跨系列升级提示句中拼接的括号版本号，统一改为通顺纯文字说明（如「早期阶段跨中版本更新可能包含较大变动，建议先查看新版更新说明。」），并在谨慎更新确认弹窗顶部以独立版本标签行清晰展示应用名称与起止版本号 ([`9ec9c3c`](https://github.com/kukushouhou/DKStore/commit/9ec9c3c), [`ae78ae5`](https://github.com/kukushouhou/DKStore/commit/ae78ae5))

---

### Features
- **Multi-Channel Notifications & Auto-Check Settings**: Redesigned the `Auto Check & Notification Channels` card on the Settings page and unified header icons across all Settings cards, featuring instant-save segmented check intervals and multi-channel management (independent enable/disable, test, edit, delete, encrypted credential storage, draft test without saving, and automatic migration from legacy single-channel settings), supporting Bark (built-in & phone-imported sounds, interruption level, group, and icon), ntfy, Gotify, Telegram Bot (custom API base URL), ServerChan (Turbo & v3), PushPlus, WeCom Bot, DingTalk Bot (HMAC signing), Feishu Bot (signature check), and Custom HTTP (method, parameters, query params, headers, and body templates) ([`d1880ce`](https://github.com/kukushouhou/DKStore/commit/d1880ce), [`a4f713e`](https://github.com/kukushouhou/DKStore/commit/a4f713e))
- **Version Update Card Layout & Collapsible Settings**: Redesigned the `DKStore Version Update` card on the Settings page with aligned `Current Version / Status / Update Policy` columns and collapsed configuration fields by default (expandable via `Update Settings` in the top-right corner with auto-collapse on save and offline package upload inside the panel); upgrade progress now traces clockwise around the card border alongside live phase and download size readouts ([`4b47986`](https://github.com/kukushouhou/DKStore/commit/4b47986))

### Fixes
- **Self-Update Progress Bar Color Split & Incomplete 100% Fill Fix**: Fixed the self-update progress bar floating half-width with a two-tone color split and failing to fill completely when reaching `100%` during smooth restart ([`4b47986`](https://github.com/kukushouhou/DKStore/commit/4b47986))
- **Caution Update Copy & Confirmation Modal Version Display**: Removed parenthetical version strings from early-stage minor, major, and cross-series database upgrade notices in favor of clean plain-language messages, and added a dedicated header row in the caution confirmation modal displaying the app name alongside source and target version badges ([`9ec9c3c`](https://github.com/kukushouhou/DKStore/commit/9ec9c3c), [`ae78ae5`](https://github.com/kukushouhou/DKStore/commit/ae78ae5))

## [v1.0.0-beta.2] - 2026-12-02

### 问题修复
- **新增容器向导版本选择排布与模式卡片遮挡修复**：将新增容器第 2 步的版本选择移至镜像输入框同行右侧（点击后紧贴首行下方展开版本搜索与快捷标签，不再被在线仓库搜索列表挤至底部）；修复第 3 步运行模式卡片及保存位置卡片因盒模型溢出遮挡下方「项目名称 / 容器名称」标题的问题，并将 Compose 模式下的项目名称与目标机器存放文件夹恢复为左右双列并排 ([`fcc13e5`](https://github.com/kukushouhou/DKStore/commit/fcc13e5))
- **0.x 中版本谨慎更新提示文案与同系列提示修正**：修复 `0.x` 版本应用跨第 2 段版本号更新（如 `0.8.5 → 0.9.0`）归入「需谨慎更新」时被误提示为「跨大版本升级」，且详情页同时出现「当前大版本内另有更新：0.9.0」自相矛盾提示的问题；现准确提示为「0.x 阶段跨中版本更新」，并在同中版本内确有小版本补丁时独立提示（`latest` 等滚动标签反查出对应版本变化时同步按相同口径提醒） ([`4a88002`](https://github.com/kukushouhou/DKStore/commit/4a88002))

---

### Fixes
- **New Container Wizard Version Selector Placement & Mode Card Overlap Fix**: Moved the version selector in Step 2 inline to the right of the image input (expanding tag search and quick tags right beneath the input instead of being pushed below public registry search results); fixed run-mode and save-location cards overflowing and partially covering the `Project Name / Container Name` label in Step 3, and restored side-by-side two-column placement for Project Name and Target Machine Folder in Compose mode ([`fcc13e5`](https://github.com/kukushouhou/DKStore/commit/fcc13e5))
- **0.x Minor Caution Update Copy & In-Series Hint Fix**: Fixed `0.x` containers upgrading across the second version segment (e.g. `0.8.5 → 0.9.0`) under `Caution Updates` being mislabeled as a major version jump alongside a contradictory `Update within current major version is also available: 0.9.0` hint; DKStore now clearly reports `0.x minor version upgrade` and shows a dedicated patch-in-series hint only when a newer `0.x` patch actually exists (applying consistently to rolling tags like `latest` when concrete versions are resolved) ([`4a88002`](https://github.com/kukushouhou/DKStore/commit/4a88002))

## [v1.0.0-beta.1] - 2026-12-02

### 新功能
- **新增容器向导**：在「更新」「容器」及「设备」卡片新增「新增容器」入口，支持选择任意在线设备（含本地直连、SSH 及群晖管理后台连接），直接输入关键词在线搜索公开镜像、粘贴完整镜像名、`docker run` 命令或 `compose.yaml` 配置创建 Compose 项目或独立单容器；未填写标签时自动探测 `:latest` 或匹配最新正式版，进入配置页自动读取镜像默认端口、挂载目录与环境变量，并在安装过程中实时展示目标机器目录准备、镜像拉取与容器创建进度 ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680))
- **目标机器端口与挂载目录实时检查**：新建容器与按配置更新统一支持实时检查目标机器端口占用（存在冲突时可点击端口框内随机图标一键分配空闲端口），支持切换本地目录挂载与命名数据卷、浏览目标机器文件夹并在挂载目录尚不存在时一键创建文件夹，同时内置网络模式、重启策略、运行用户、特权模式、端口映射、目录挂载、环境变量与硬件直通的 Compose / CLI 键名对照说明，并根据宽屏、分屏与窄屏窗口宽度自动调整卡片排布 ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680), [`db4509d`](https://github.com/kukushouhou/DKStore/commit/db4509d))
- **容器页直接修改配置与旧配置对比还原**：「容器」页面每行新增「修改配置」按钮，无需等待新版本即可随时调整现有项目或独立单容器参数；按配置更新时支持切换「对比旧配置」双栏对照视图，被改动或删除的参数在对应行下方清晰标注旧配置值并提供单项还原、分栏还原与一键「恢复个性化配置」 ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680))
- **测试版发布隔离与在线升级**：发布带 `-alpha` / `-beta` / `-rc` 后缀的测试版时不再覆盖 Docker `:latest` 镜像标签或正式版更新通道，正式版用户不会收到测试版提醒或被自动升级；已手动安装测试版的用户支持通过镜像源或 GitHub 在线检测并升级后续测试版（如 `beta.1` 升至 `beta.2`），并在正式版发布后自动升级回正式版，同时兼容群晖套件中心 Beta 标识与 OpenWrt 安装包版本校验 ([`4f3294d`](https://github.com/kukushouhou/DKStore/commit/4f3294d))

### 问题修复
- **群晖管理后台连接选择保存文件夹报错修复**：修复群晖设备使用管理后台连接（未开启 SSH）时，在文件夹选择器点击「确定选择」校验保存目录会提示不支持编辑的问题 ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc))

---

### Features
- **New Container Wizard**: Added `New Container` actions across the `Updates`, `Containers`, and `Devices` pages to create Compose projects or standalone containers on any online device (Local, SSH, or Synology DSM Web Admin connection) by searching public registries online or pasting an image name, `docker run` command, or `compose.yaml`; automatically probes `:latest` or falls back to the highest stable release when no tag is given, preloads image default ports, volumes, and environment variables, and streams live setup, layer pull, and container creation progress ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680))
- **Target Machine Port & Folder Checks**: Added live target-machine port conflict detection (with a quick random free-port button inside the port input), bind-mount vs. named-volume switching, remote folder browsing, one-click creation of missing target-machine folders, and built-in Compose / CLI key-mapping help popovers across runtime options, ports, volumes, environment variables, and hardware devices, with responsive card layouts across wide, split-screen, and narrow viewports ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680), [`db4509d`](https://github.com/kukushouhou/DKStore/commit/db4509d))
- **Direct Config Editing on Containers Page & Old Config Diff Restore**: Added an `Edit Config` action on every row of the `Containers` page to modify existing Compose projects or standalone containers anytime; config updates now provide a `Compare Old Config` side-by-side view alongside inline `Old ...` hints with per-item restore, per-section restore, and one-click `Restore Custom Settings` ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc), [`d966680`](https://github.com/kukushouhou/DKStore/commit/d966680))
- **Pre-release Isolation & Beta Online Updates**: Pre-release versions (`-alpha` / `-beta` / `-rc`) no longer overwrite the Docker `:latest` tag or stable update channel so stable users are never prompted or auto-upgraded to test builds; users running a pre-release build can check and upgrade to newer test builds online (e.g. `beta.1` to `beta.2`) via mirrors or GitHub and automatically graduate to the final stable release once published, alongside native Synology DSM Beta package metadata and OpenWrt version compatibility ([`4f3294d`](https://github.com/kukushouhou/DKStore/commit/4f3294d))

### Fixes
- **Synology Web Admin Folder Selection Check Fix**: Fixed selecting and confirming a save folder failing with an unsupported-edit error on Synology devices connected via DSM Web Admin API without SSH ([`519f5dc`](https://github.com/kukushouhou/DKStore/commit/519f5dc))

## [v0.9.0] - 2026-11-30

### 新功能
- **编辑信息支持设置更新提醒**：桌面端「编辑信息」弹窗改为左右分栏布局，无论在「更新」页还是「容器」页（包括当前暂无更新的容器），均可随时修改「正常提醒所有新版本」「锁定前面的版本号」或「不再提醒更新」；多容器项目支持按整个项目统一设置或切换单个子容器独立配置 ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))
- **忽略特定版本与一键忽略此版**：待更新卡片与项目更新弹窗新增一键「忽略此版」按钮，选择版本弹窗在鼠标悬停版本行时于版本号后方显示「忽略 / 取消忽略」按钮（顶部支持一键清空已忽略，底部在选择较低版本时支持勾选顺手忽略更高版本）；「无需更新」卡片中间行右侧以固定长度显示「已忽略 N 个版本」，点击即可查看或恢复 ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))

### 问题修复
- **锁定版本前缀与跳过版本互相覆盖修复**：修复在已锁定前面版本号（如锁住 `2.8`）的情况下忽略某个新版本时，会覆盖清空原有版本号锁定设置的问题；现已忽略版本列表与长期更新提醒设置独立生效、互不影响 ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))
- **应用卡片编辑信息按钮挤压遮挡修复**：移除应用卡片标题行右侧的状态与忽略标签，避免容器名称较长或忽略多个版本时把标题旁的「编辑信息」铅笔按钮挤藏 ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))

---

### Features
- **Update Reminder Settings in Edit Info**: Expanded the desktop `Edit Info` modal to a two-column layout so users can configure `Notify for all new versions`, `Lock leading version numbers`, or `Mute update reminders` anytime from either the `Updates` or `Containers` page (even when no update is available), with project-wide or per-container scope switching for multi-container projects ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))
- **Ignore Specific Versions & Quick Skip**: Added a one-click `Skip Version` button on updatable cards and project update rows, and a hover-only `Ignore / Unignore` button right after each version tag in the version picker modal (with `Clear ignored` in the list header and an optional `Also ignore newer version` checkbox when picking an older release); `No Update Needed` cards display a fixed-length `{count} version(s) ignored` link in the middle version row to inspect or restore ignored versions ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))

### Fixes
- **Version Prefix Lock Overwritten When Skipping Release**: Fixed skipping a specific release overwriting an existing leading version lock (such as locking `2.8`); ignored versions and long-term reminder settings are now saved independently without overwriting each other ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))
- **Edit Info Button Squeezed on App Cards**: Removed status and skip badges to the right of the `Edit Info` pencil button on app card title rows so long container names or multiple ignored versions never push or hide the edit button ([`9223535`](https://github.com/kukushouhou/DKStore/commit/9223535))

## [v0.8.5] - 2026-11-28

### 新功能
- **已下架仓库忽略提醒**：在「更新」页顶部无法检查提示条与下方应用卡片中，为远端仓库已不存在的服务新增「忽略提醒」快捷操作；点击后立即从顶部异常提示条移除，后续检查更新不再反复弹出警告（可随时在应用卡片上点击「恢复提醒」重新开启） ([`dc69f7f`](https://github.com/kukushouhou/DKStore/commit/dc69f7f))

### 问题修复
- **已删除仓库误报需要凭据修复**：修复 `ghcr.io`、`lscr.io` 等公共仓库镜像在上游源码仓库或镜像包已被删除（返回 `404`）时，被误报为「私有仓库需要登录凭据」的问题；现准确提示「远端仓库或镜像已不存在」，应用卡片状态同步显示为「仓库已不存在」 ([`dc69f7f`](https://github.com/kukushouhou/DKStore/commit/dc69f7f))
- **历史记录日志显示与镜像详情文案修复**：修复历史记录展开面板中的日志直接显示终端控制符乱码并把拉取镜像的中间百分比刷屏粘连成大段文字的问题，现统一改用终端文本框清晰渲染彩色日志（支持一键复制纯文本），只保存各步骤最新状态并自动清理旧历史记录中的冗余进度内容；同时将折叠标题与字段名称改写为通俗易懂的「镜像详情与执行日志」「镜像地址」「原镜像哈希」「目标镜像哈希」「原镜像对应标签」（详情抽屉同步更新为「当前镜像哈希」「新版镜像哈希」「新版对应标签」） ([`3c9104f`](https://github.com/kukushouhou/DKStore/commit/3c9104f))

---

### Features
- **Mute Alerts for Removed Repositories**: Added a quick `Mute` action in both the top failed-check notice bar and app card footer for services whose remote repository no longer exists; clicking `Mute` removes the service from the top warning bar across future update checks, and alerts can be re-enabled anytime via `Restore` on the card ([`dc69f7f`](https://github.com/kukushouhou/DKStore/commit/dc69f7f))

### Fixes
- **Removed Repository Credential Misreport Fix**: Fixed `ghcr.io`, `lscr.io`, and other public registry images whose upstream repository or package was deleted (`404`) being misreported as `Private registry requires login credentials`; DKStore now accurately reports `Remote repository or image no longer exists` and shows `Repo not found` on the app card ([`dc69f7f`](https://github.com/kukushouhou/DKStore/commit/dc69f7f))
- **History Log Display & Image Detail Labels Fix**: Fixed expanded history logs displaying raw terminal escape characters and concatenating intermediate pull percentages into an unreadable wall of text; inline logs now render cleanly in the terminal view with a quick copy button while storing only the latest state of each line and automatically cleaning redundant progress frames from existing history records, alongside clearer labels (`Image Details & Logs`, `Image`, `Previous Image Digest`, `Target Image Digest`, and `Previous Image Tags`) ([`3c9104f`](https://github.com/kukushouhou/DKStore/commit/3c9104f))

## [v0.8.4] - 2026-11-27

### 问题修复
- **顶栏新版本提醒与文案修正**：修复发现新版本时顶栏「设置」菜单上方圆点被视口顶边裁切成半圆的问题，移除菜单圆点并改为在顶栏右侧显示「↑ 新版本 vX.Y.Z」按钮（悬停显示版本对比，点击直达设置页）；同时将设置页、初始化向导与通知推送中的「商店更新」表述统一改为「DKStore 版本更新」，并修复英文界面下该项标签文字截断的问题 ([`196b1c6`](https://github.com/kukushouhou/DKStore/commit/196b1c6))
- **版本更新下载源提示遮挡修复**：修复切换至「自定义镜像」并点开镜像地址输入框时，弹出的预设节点下拉菜单会遮挡下方提示文字的问题；下载源说明现随「下载源」选项常驻显示，展开下拉菜单时仍可完整阅读 ([`6ab2462`](https://github.com/kukushouhou/DKStore/commit/6ab2462))

---

### Fixes
- **Top-Bar Update Prompt & Copy Fix**: Fixed the update dot above `Settings` in the top navigation bar being clipped into a half-circle at the top edge of the viewport, replacing it with a clear `↑ Update vX.Y.Z` button in the top-right toolbar (showing version comparison on hover and jumping to `Settings` on click); unified self-update copy across `Settings`, the setup wizard, and push notifications to `DKStore Version Update`, and fixed label truncation in the English `Settings` view ([`196b1c6`](https://github.com/kukushouhou/DKStore/commit/196b1c6))
- **Version Update Download Source Hint Overlap Fix**: Fixed the preset mirror dropdown covering the hint text underneath when clicking the custom mirror URL input; download source descriptions now stay visible alongside `Download Source` without being obscured when the dropdown opens ([`6ab2462`](https://github.com/kukushouhou/DKStore/commit/6ab2462))

## [v0.8.3] - 2026-11-27

### 新功能
- **设备连接失败提醒**：当设备连接或同步失败时记录具体失败原因（恢复在线后自动清除），在「更新」与「容器」页面顶部展示连接失败提示条（支持展开查看各离线设备的地址与原因并一键前往设备管理），同时在「设备」页面的离线设备卡片上直接显示具体失败原因 ([`acfc057`](https://github.com/kukushouhou/DKStore/commit/acfc057))

### 问题修复
- **顶部异常提示条重做**：重做「更新」页服务无法检查、Docker Hub 未登录限流及全局未连接本机提示条，修复原先展开多条报错时首尾错位与文案重复刷屏的问题；收起时单行展示数量与摘要，展开后对齐列出各服务的所属设备、仓库域名与失败原因，并按错误类型提供「设置仓库凭据」或「镜像源设置」快捷入口 ([`acfc057`](https://github.com/kukushouhou/DKStore/commit/acfc057))
- **容器外部降级或重建后旧版本号残留修复**：修复同名容器在外部被降级或重建为其他版本镜像且未命中远端标签反查时，卡片左侧当前版本号仍被上次升级残留的旧标签覆盖（如显示出 `0.8.5 → 0.8.5`）的问题 ([`d8623eb`](https://github.com/kukushouhou/DKStore/commit/d8623eb))

---

### Features
- **Device Connection Failure Prompts**: Records the specific failure reason whenever a device fails to connect or sync (automatically cleared once back online), showing a connection failure notice bar at the top of both the `Updates` and `Containers` pages (expandable to inspect each offline device's address and reason with a quick `Manage Devices` button) and displaying the failure reason directly on offline cards on the `Devices` page ([`acfc057`](https://github.com/kukushouhou/DKStore/commit/acfc057))

### Fixes
- **Top Notice Bar Redesign**: Redesigned the failed-check, Docker Hub anonymous rate-limit, and local Docker reminder bars to fix misaligned rows and repeated error copy when expanded; shows a single-line count and summary when collapsed, aligns each service's device, registry domain, and failure reason when expanded, and provides matching `Set Registry Credentials` or `Mirrors` quick actions ([`acfc057`](https://github.com/kukushouhou/DKStore/commit/acfc057))
- **Stale Current Version After External Container Rebuild**: Fixed the current version badge on app cards remaining overwritten by a previously cached tag (e.g. showing `0.8.5 → 0.8.5`) when a same-named container was downgraded or recreated externally and did not match remote tag lookup ([`d8623eb`](https://github.com/kukushouhou/DKStore/commit/d8623eb))

## [v0.8.2] - 2026-11-23

### 新功能
- **版本选择弹窗多版本快捷切换**：当同一镜像同时存在两个及以上更高版本候选时，在选择版本弹窗右栏顶部展示「可选更新版本」（小版本 / 中版本 / 大版本）快捷按钮并在左栏版本列表标注对应标签，点击即可切换目标镜像、自动滚动定位列表并与下方的提醒设置及分段版本锁定条联动（仅单档更新或已是最新时自动隐藏） ([`cc3fe53`](https://github.com/kukushouhou/DKStore/commit/cc3fe53), [`dfff9d5`](https://github.com/kukushouhou/DKStore/commit/dfff9d5))

### 问题修复
- **更新失败提示固化修复**：修复未配置镜像源时的更新失败记录在用户随后配置镜像源后，错误提示会自动变成「也可能是已配置的镜像源异常」的问题；失败原因现按任务执行当时的实际状态定性保留，未点击「重试」前不再随事后修改镜像源而变化 ([`1a2415c`](https://github.com/kukushouhou/DKStore/commit/1a2415c))
- **镜像源读取失败保护**：修复实时读取设备镜像源失败时可能返回空列表或被弹窗当作「未配置」展示的问题；读取失败时现明确提示「读取镜像源配置失败」并提供「重试」按钮，同时禁用「保存」以防误覆盖清空设备原有配置（正常读取后再主动删除最后一条镜像源仍可正常保存） ([`1a2415c`](https://github.com/kukushouhou/DKStore/commit/1a2415c))
- **版本选择弹窗列表底部留白修复**：修复桌面端选择版本弹窗在右栏展开更多选项时，左侧版本号列表下方出现空白的问题，现随右栏高度同步延展对齐 ([`60c35cd`](https://github.com/kukushouhou/DKStore/commit/60c35cd))
- **版本选择弹窗后缀过滤修复**：修复带系统后缀的镜像打开选择版本弹窗时，默认版本列表可能混入附带系统小版本号标签的问题 ([`cc3fe53`](https://github.com/kukushouhou/DKStore/commit/cc3fe53), [`70b411f`](https://github.com/kukushouhou/DKStore/commit/70b411f))

---

### Features
- **Quick Update Shortcuts in Version Picker**: Shows `Available updates:` (`Patch`, `Minor`, and `Major`) quick buttons at the top of the right column in the version picker modal with matching badges in the left tag list whenever two or more update candidates exist; clicking any option updates the target image, scrolls the list into view, and syncs with the reminder settings and segmented version lock bar below (automatically hidden when fewer than two candidates exist) ([`cc3fe53`](https://github.com/kukushouhou/DKStore/commit/cc3fe53), [`dfff9d5`](https://github.com/kukushouhou/DKStore/commit/dfff9d5))

### Fixes
- **Frozen Update Failure Prompts**: Fixed historical failed update jobs created without mirrors changing their error prompt to `configured mirrors may also be unavailable` after the user later configured mirrors; failure prompts are now determined and preserved at job failure time and do not change before clicking `Retry` ([`1a2415c`](https://github.com/kukushouhou/DKStore/commit/1a2415c))
- **Mirror Read Failure Safeguard**: Fixed live mirror config read failures returning an empty list or rendering as an unconfigured state in the mirror modal; read failures now show `Failed to load mirror settings` with a `Retry` button while disabling `Save` so existing host mirrors cannot be accidentally wiped (deleting the last mirror after a successful read remains savable as normal) ([`1a2415c`](https://github.com/kukushouhou/DKStore/commit/1a2415c))
- **Version Picker List Bottom Whitespace Fix**: Fixed blank space appearing below the desktop left tag list in the version picker modal when additional options expanded in the right column, stretching the list flush with the right column ([`60c35cd`](https://github.com/kukushouhou/DKStore/commit/60c35cd))
- **Version Picker Suffix Filtering Fix**: Fixed the default tag list in the version picker mixing in tags with appended OS version numbers when inspecting images that use plain OS suffixes ([`cc3fe53`](https://github.com/kukushouhou/DKStore/commit/cc3fe53), [`70b411f`](https://github.com/kukushouhou/DKStore/commit/70b411f))

## [v0.8.1] - 2026-11-22

### 问题修复
- **仓库访问报错与镜像源空状态修复**：将无法连通仓库时的错误标题统一修正为「无法访问容器仓库」（超时为「访问容器仓库超时」），未配置镜像源时仅正常提示检查设备网络连接并只保留「日志」入口，仅当该设备已配置镜像源时补充「也可能是已配置的镜像源异常」说明与「镜像源设置」快捷入口（修改或清空镜像源保存后首页卡片与更新队列同步刷新）；修复镜像源弹窗在设备未配置任何镜像源时仍默认预塞空 `docker.io` 编辑卡片的问题，新增清晰的未配置空状态与「+ 添加镜像源」按钮，并支持通过卡片右上角 `✕` 或删除最后一行网址回到未配置状态 ([`7d50c24`](https://github.com/kukushouhou/DKStore/commit/7d50c24))

---

### Fixes
- **Registry Access Error Copy & Mirror Modal Empty State**: Unified unreachable registry errors to `Cannot access container registry` (`Container registry timed out` on timeouts), showing plain network check wording with only the `Log` link when no mirrors are configured, and adding `configured mirrors may also be unavailable` plus the `Mirrors` quick link only when mirrors are configured (refreshing open failed cards and queue items immediately after saving mirror changes); replaced the pre-filled blank `docker.io` card on unconfigured devices with a clear empty state (`No mirrors configured on this device` + `+ Add Mirror`) and allowed removing the last card or URL row back to the empty state ([`7d50c24`](https://github.com/kukushouhou/DKStore/commit/7d50c24))

## [v0.8.0] - 2026-11-21

### 新功能
- **设备 Docker 镜像源管理**：在设备卡片的「Docker 版本」下方新增可点击的「Docker 镜像源」入口（上方增加分隔线与系统底层环境区分），支持为 `docker.io` 及其他镜像仓库分别配置加速网址（点击「为其他仓库添加镜像」自动展开过滤后的常用仓库候选并支持手动输入域名、多行粘贴自动拆分与上移调整优先级）；每张仓库卡片右侧配备分段闪电测速按钮，默认优先抽检本机该仓库容器执行真实拉取验证（换取拉取令牌、读取镜像清单与试读镜像层首字节，无本机容器时 `docker.io` 自动回退官方基础镜像，其他仓库区分显示基础连通），支持点开菜单指定本机容器或实时搜索、输入目标镜像精确验证，并以通俗说明区分「连接失败」「找不到镜像」与「拒绝拉取」；保存时支持勾选同时应用到其他设备，自动适配飞牛 fnOS（完整保留 `data-root` 与文件权限）、OpenWrt / iStoreOS（同步更新 `/etc/config/dockerd` 与运行时配置）、Docker 容器部署模式及远程非 `root` 管理员 SSH 提权写入，Linux 设备热重载生效且不重启运行中的容器，修改群晖 `docker.io` 镜像源时提前弹窗提示群晖系统会重启该设备上的所有容器，其他仓库的加速镜像同步维护 `certs.d` 配置并在删除时自动清理残留、更新时自动代拉并还原为原镜像名 ([`da33243`](https://github.com/kukushouhou/DKStore/commit/da33243), [`b333262`](https://github.com/kukushouhou/DKStore/commit/b333262), [`2b3d0d6`](https://github.com/kukushouhou/DKStore/commit/2b3d0d6), [`b5b1cad`](https://github.com/kukushouhou/DKStore/commit/b5b1cad), [`7d9bd4f`](https://github.com/kukushouhou/DKStore/commit/7d9bd4f))

### 问题修复
- **更新失败提示与错误卡片重写**：修复拉取镜像在连接握手阶段返回 `EOF` 时被误报为「网络连接中途断开，已下载的部分会保留」的问题，准确区分无法连接镜像源与下载中断，并在终端日志中附带当前设备已配置的镜像源列表与底层原始报错；重写应用卡片与更新队列的失败状态显示，去除重复冒号前缀、内部多余分割线与重复主按钮，统一展示简明错误标题、次要原因说明与右上角快捷入口（如「镜像源设置 · 日志」「仓库凭据 · 日志」），并将卡片底部主按钮自动切换为「重试」 ([`da33243`](https://github.com/kukushouhou/DKStore/commit/da33243))

---

### Features
- **Device Docker Mirror Management**: Added a clickable `Docker Mirrors` row right below `Docker Version` on each device card (separated from the host OS section by a divider), supporting per-registry mirror configuration (`Add Mirrors for Another Registry` opens a filtered preset dropdown while accepting any custom domain, alongside multi-line paste auto-splitting and priority ordering); each registry card includes a split lightning speed-test button that verifies real image pullability from the target device (Bearer token exchange, manifest read, and 1-byte layer probe using the device's own containers by default, falling back to official `alpine` on `docker.io` or basic connectivity on empty devices) with an optional popover to pick a local container or live-search/enter a target image and plain-language explanations distinguishing `Connection Failed`, `Image Not Found`, `Pull Refused`, and `Basic`; supports applying changes to selected devices on save across fnOS (preserving `data-root` and file permissions), OpenWrt / iStoreOS (syncing both `/etc/config/dockerd` UCI and active `--config-file`), containerized DKStore deployments, and remote non-`root` password-`sudo` SSH hosts, hot-reloading `dockerd` on Linux devices without restarting running containers, prompting a clear confirmation before saving `docker.io` mirror changes on Synology DSM (where Container Manager restarts all running containers on that NAS), and maintaining/cleaning `certs.d` configs as well as pulling non-`docker.io` mirrors with automatic re-tagging during updates ([`da33243`](https://github.com/kukushouhou/DKStore/commit/da33243), [`b333262`](https://github.com/kukushouhou/DKStore/commit/b333262), [`2b3d0d6`](https://github.com/kukushouhou/DKStore/commit/2b3d0d6), [`b5b1cad`](https://github.com/kukushouhou/DKStore/commit/b5b1cad), [`7d9bd4f`](https://github.com/kukushouhou/DKStore/commit/7d9bd4f))

### Fixes
- **Update Error Classification & Card Display Rewrite**: Fixed image pull `/v2/` handshake `EOF` failures being misclassified as mid-transfer disconnections, accurately distinguishing unreachable mirrors/registries from interrupted layer downloads and printing configured device mirrors alongside the raw Docker error in terminal logs; rewrote failed states on both app cards and the update queue panel to remove double-colon prefixes, redundant inner dividers, and duplicate primary `Retry` buttons in favor of a concise error title, secondary cause summary, inline quick links (`Mirrors · Log`, `Credentials · Log`), and switching the card footer primary button to `Retry` ([`da33243`](https://github.com/kukushouhou/DKStore/commit/da33243))

## [v0.7.1] - 2026-11-19

### 新功能
- **批量检查更新加速与按钮进度**：首页检查更新与多设备扫描由逐个排队改为并发执行——不同镜像仓库并行请求、互不阻塞，单个仓库独立控制并发上限以避免触发限流，同一轮检查内自动复用相同仓库的标签列表、镜像信息与鉴权令牌，并将非 Docker Hub 仓库的候选版本号反查改为并发探测；同时为右上角「正在检查…」按钮加入内嵌实时进度条，鼠标悬停时弹出气泡显示具体完成数量与百分比 ([`fd263b8`](https://github.com/kukushouhou/DKStore/commit/fd263b8), [`5d45078`](https://github.com/kukushouhou/DKStore/commit/5d45078))

### 问题修复
- **版本选择预发布开关与标签搜索修复**：打开选择版本弹窗时直接并发拉取仓库完整最新标签列表（不再提前过滤丢弃预发布版、变体后缀或截断 50 条），将「预发布」开关、「按版本号 / 按更新时间」排序与版本号搜索统一改为基于本地完整标签列表即时筛选，无需重复请求后端，修复开启预发布后被后台旧请求结果覆盖闪回的问题 ([`0de4504`](https://github.com/kukushouhou/DKStore/commit/0de4504))

---

### Features
- **Concurrent Update Checks & Progress Button**: Parallelized batch update checks and multi-device discovery so different image registries are queried concurrently without blocking each other while enforcing per-registry concurrency limits to avoid rate limiting, deduplicating same-repository tag lists, manifests, and auth token requests within each check run and parallelizing candidate tag HEAD lookups on non-Docker Hub registries; added an inline progress bar to the `Checking…` button with a hover tooltip showing the exact completed count and percentage ([`fd263b8`](https://github.com/kukushouhou/DKStore/commit/fd263b8), [`5d45078`](https://github.com/kukushouhou/DKStore/commit/5d45078))

### Fixes
- **Version Picker Pre-release Toggle & Tag Search Fix**: Fetches the complete latest repository tag list concurrently when opening the version picker modal instead of pre-discarding filtered items or truncating to 50 tags, unifying the `Pre-release` toggle, `By Version / By Time` sorting, and tag search into instant client-side filtering without extra backend requests and fixing the pre-release list flashing back to stable tags ([`0de4504`](https://github.com/kukushouhou/DKStore/commit/0de4504))

## [v0.7.0] - 2026-11-18

### 新功能
- **按配置更新与详情页操作完善**：统一全站文案为「按配置更新」，为项目模式（`compose.yaml`）与独立容器模式（默认展示当前生效的 `docker run` 命令）提供与上方文本实时双向同步的可视化表单（支持网络、重启策略、运行用户、特权模式、环境变量、端口映射、目录挂载与硬件设备直通）；当个性化配置值发生变动时展示黄色「恢复个性化配置」按钮及 `!` 三分类悬停对比说明（仅还原同名被改值的项并保留当前镜像版本号与新增项，同时提示新增与缺少的配置项）；在详情抽屉顶栏补齐「立即更新」主按钮，并结合容器/镜像标签与内置规则自动识别展示发行说明、源码仓库、官方网站、官方文档及镜像仓库链接 ([`cdaa7ca`](https://github.com/kukushouhou/DKStore/commit/cdaa7ca))
- **版本选择预发布开关与排序搜索优化**：将选择版本弹窗扩宽为左宽右精布局并支持超长版本号完整折行展示（不再截断末尾变体后缀），新增「预发布」开关（当前已运行 `alpha / beta / rc` 等预发布版本或预发布通道时自动默认开启）与「按版本号 / 按更新时间」排序切换，将 `latest` 固定置顶并标注滚动通道对应的具体版本号；打开弹窗后自动在后台同步云端最新标签，点击「搜索」时对所有镜像仓库强制绕过缓存直连云端拉取并按版本前缀优先排列结果，同时打通从预发布版升级到更新预发布版及正式版的检测提醒 ([`7d018ae`](https://github.com/kukushouhou/DKStore/commit/7d018ae), [`7ba454a`](https://github.com/kukushouhou/DKStore/commit/7ba454a))

### 问题修复
- **原配置文件缺失或无权限时的按配置更新**：当项目原 `compose.yaml` 文件已不存在或当前账号无读写权限时（同时补齐 SSH 普通账号读写受限文件时的自动 `sudo` 提权），不再直接报错，自动根据运行中的容器生成等效配置，并提供「按原位置保存」与可视化「选择保存文件夹」弹窗（支持远程与本机目录浏览、安全英文目录新建、按项目名建子文件夹，选定已有 `compose.yaml` 的目录时自动区分同项目、未运行容器与正在运行的容器并禁止覆盖运行中容器的配置，换目录另存时自动将相对挂载路径转为绝对路径） ([`75759b8`](https://github.com/kukushouhou/DKStore/commit/75759b8))
- **应用卡片更新进度排版修复**：将应用卡片的版本号行固定在标题正下方保持同行水平对称，并在执行更新时将底部操作栏直接切换为等高的实时进度、百分比与「查看日志」入口，消除更新过程中卡片增高及同行卡片拉伸错位的问题 ([`8a98302`](https://github.com/kukushouhou/DKStore/commit/8a98302))

---

### Features
- **Update with Config & Details Drawer Actions**: Unified UI wording to `Update with Config`, providing a visual form bidirectionally synced in real time with the top `compose.yaml` (project mode) or reconstructed `docker run` command (standalone mode) covering network, restart policy, user, privileged mode, environment variables, ports, volume mounts, and hardware devices; added a warning-yellow `Restore Custom Values` button (shown only when matching values change) with a 3-category `!` diff popover that restores only modified values while preserving the image tag and newly added items and listing added/missing entries; added a primary `Update Now` button to the details drawer header and enriched `Related Links` (Release Notes, Source Repo, Website, Docs, and Image Registry) from OCI image labels and built-in rules ([`cdaa7ca`](https://github.com/kukushouhou/DKStore/commit/cdaa7ca))
- **Version Picker Pre-release Toggle, Sorting & Search**: Widened the version picker modal with a wider version-list column and full multi-line wrapping for long tags (without truncating trailing variant suffixes), added a `Pre-release` toggle (enabled by default when the container already runs an `alpha / beta / rc` or pre-release channel tag) and a `By Version / By Time` sort switch, and pinned `latest` at the top while showing the concrete version behind rolling channels; opening the modal syncs the latest cloud tags in the background while clicking `Search` bypasses local cache across all registries with prefix-first ranking, and supports seamless update detection from pre-release tags to newer pre-releases and stable releases ([`7d018ae`](https://github.com/kukushouhou/DKStore/commit/7d018ae), [`7ba454a`](https://github.com/kukushouhou/DKStore/commit/7ba454a))

### Fixes
- **Update with Config When Original File Is Missing or Read-Only**: Instead of failing with a file read error when a project's original `compose.yaml` no longer exists or lacks read/write permission (also adding automatic `sudo` elevation fallback for SSH file access), DKStore now reconstructs an equivalent `compose.yaml` from the live containers and offers `Save to Original Location` alongside a visual `Choose Save Folder` picker (supporting remote/local directory browsing, ASCII-safe folder creation, optional project-named subfolder, 3-way existing `compose.yaml` ownership check that blocks overwriting running containers, and automatic conversion of relative mount paths when relocating) ([`75759b8`](https://github.com/kukushouhou/DKStore/commit/75759b8))
- **App Card Update Progress Layout Fix**: Anchored the version row directly below the card header for horizontal alignment across cards in the same row, and switched the bottom action bar in place to an equal-height live progress and `View Log` bar while updating so cards no longer grow taller or distort sibling cards ([`8a98302`](https://github.com/kukushouhou/DKStore/commit/8a98302))

## [v0.6.1] - 2026-11-17

### 问题修复
- **镜像异常挂载兼容与错误提示显示修复**：当上游镜像自带非绝对路径的异常匿名卷（如 `--net=host`）导致重建容器报错时，在确认项目配置自身无误的前提下自动先移除旧容器实例再重新构建，完整保留宿主机挂载目录数据；群晖相关错误提示改为按当前界面语言单语显示（同时兼容已有历史记录），并将应用卡片报错框调整为全宽上下布局（超长内容支持展开与收起），修复单张卡片展开进度或报错时将同行其他卡片等高拉长留白的问题 ([`da34e9e`](https://github.com/kukushouhou/DKStore/commit/da34e9e))

---

### Fixes
- **Invalid Image Volume Mount Compatibility & Error Display Fix**: Automatically removes the old container instance before a clean rebuild when an upstream image carries a non-absolute anonymous volume (such as `--net=host`) and the project YAML itself is valid, preserving host bind-mount data; localized Synology error messages to the active UI language without bilingual duplication (including existing history records), and switched card error alerts to a full-width stacked layout with expand/collapse support while preventing tall cards from stretching sibling cards in the same row ([`da34e9e`](https://github.com/kukushouhou/DKStore/commit/da34e9e))

## [v0.6.0] - 2026-11-17

### 新功能
- **容器启停管理与未运行更新选择**：在容器运行状态页操作列（双行紧凑纯图标布局）与首页应用卡片下拉菜单中新增单个容器、子容器及整项目的启动、停止、重启操作（均附带气泡二次确认，兼容 SSH、本机直连与群晖管理后台连接）；当对未运行的容器或包含未运行容器的项目发起更新、切换版本或按新配置更新时，弹出无默认倾向的确认框供选择「仅更新不启动 / 保持原状态」或「更新并启动」 ([`e047399`](https://github.com/kukushouhou/DKStore/commit/e047399))

### 问题修复
- **更新进度条修复**：移除任务刚启动及获取镜像层信息前硬编码的 `5%` / `10%` 假起步进度，未开始下载前真实保持 `0%`；拉取前从目标镜像清单预读全部层的真实压缩体积并区分下载与解压权重计算总进度，修复前几个小层先下完时总进度条提前跳到 `80%` 卡住的问题，同时让历史记录页实时同步阶段提示与层进度 ([`3c9b5e6`](https://github.com/kukushouhou/DKStore/commit/3c9b5e6))

---

### Features
- **Container Start/Stop/Restart & Stopped-Update Choice**: Added start, stop, and restart actions with popconfirm safeguards for standalone containers, child containers, and whole projects across the Containers list (compact two-line icon actions) and Home card menus (compatible with SSH, local socket, and Synology DSM WebAPI); updating a stopped container or a project with stopped containers now prompts an unbiased choice between `Update Only / Keep Current State` and `Update & Start` ([`e047399`](https://github.com/kukushouhou/DKStore/commit/e047399))

### Fixes
- **Update Progress Bar Fix**: Removed hardcoded `5%` / `10%` initial progress jumps so jobs stay at `0%` before layer downloads actually start; pre-fetched full compressed layer sizes from the target image manifest and separated download vs. extraction weights to stop the overall progress bar from jumping prematurely to `80%` after small early layers complete, while syncing live localized phase and layer stats on the History page ([`3c9b5e6`](https://github.com/kukushouhou/DKStore/commit/3c9b5e6))

## [v0.5.3] - 2026-11-17

### 问题修复
- **历史记录重试按钮修复**：同一容器仅在最新一条记录仍处于失败状态（且当前无正在执行的更新任务）时显示「重试」按钮，已被后续成功或新失败记录取代的旧记录及对应日志弹窗仅保留查看日志；同时修复在历史页查看过往日志会将旧记录重新带回顶栏更新队列的问题 ([`05ed794`](https://github.com/kukushouhou/DKStore/commit/05ed794))

---

### Fixes
- **History Retry Button Fix**: Restricted the `Retry` button so each container only shows it when its newest history record is still `failed` with no active update running, keeping `View Log` only on older superseded records and their log modals; fixed viewing historical logs on `/history` re-inserting old records into the header update queue ([`05ed794`](https://github.com/kukushouhou/DKStore/commit/05ed794))

## [v0.5.2] - 2026-11-17

### 新功能
- **更新失败提示与一键重试**：将下载断流（`EOF`）、连接超时、仓库限流、无访问权限、找不到版本、存储空间不足、端口占用等底层报错统一转为直白易懂的原因说明（同时兼容已有历史记录展示）；在更新队列卡片、日志弹窗顶栏、首页失败提示条与历史记录页新增「重试」主按钮，点击后原地接着已下载进度重新执行更新，并优化超长容器名称与长版本号的单行省略排版 ([`3311c0c`](https://github.com/kukushouhou/DKStore/commit/3311c0c))

### 问题修复
- **镜像下载断流自动续传与更新队列浮层修复**：镜像下载遇到临时网络中断时支持自动续传重试并同行刷新倒计时日志，为远程 SSH 连接补充心跳保活；修复非首页点击顶栏更新队列按钮无法展开浮层及打开日志弹窗时浮层遮挡弹窗的问题 ([`3311c0c`](https://github.com/kukushouhou/DKStore/commit/3311c0c))

---

### Features
- **Update Error Messages & One-Click Retry**: Replaced raw low-level error strings (`EOF`, timeouts, rate limits, auth failures, missing tags, insufficient disk space, and port conflicts) with clear plain-language explanations across live updates and existing history records; added a primary `Retry` button to update queue cards, the log modal header, Home failure alerts, and History cards with single-line ellipsis protection for long container names ([`3311c0c`](https://github.com/kukushouhou/DKStore/commit/3311c0c))

### Fixes
- **Auto-Resume on Image Download Drops & Queue Popover Fix**: Added automatic resume retries on transient image download interruptions, same-line countdown log updates, and SSH keepalive heartbeats; fixed the header update queue popover toggle on non-Home pages and hid the popover cleanly while viewing the log modal ([`3311c0c`](https://github.com/kukushouhou/DKStore/commit/3311c0c))

## [v0.5.1] - 2026-11-16

### 新功能
- **设备 Docker 版本显示**：设备卡片独立展示具体的 Docker 版本号（补齐群晖管理后台免 SSH 连接模式下的真实 Docker 版本读取，并在页面刷新时自动同步最新设备环境信息），当版本低于 `20.10.10` 时附带「版本过旧」提醒说明不支持解压新版镜像的 `zstd` 压缩层 ([`a559f76`](https://github.com/kukushouhou/DKStore/commit/a559f76))

### 问题修复
- **商店更新提醒推送修复**：修复「仅推送提醒」模式在尚未配置通知渠道时提前将新版本标记为已提醒、导致后续补配渠道后漏发推送的问题；保存通知渠道配置后支持即时补推待送达的新版本提醒，并支持自动升级重启后如遇临时网络错误保留通知重试 ([`1348471`](https://github.com/kukushouhou/DKStore/commit/1348471))

---

### Features
- **Device Docker Version Display**: Added a dedicated Docker version row on device cards (including real Docker version detection in SSH-free Synology DSM WebAPI mode and automatic host info sync on refresh), showing an `Outdated` warning badge with a `zstd` layer compatibility hint when the version is older than `20.10.10` ([`a559f76`](https://github.com/kukushouhou/DKStore/commit/a559f76))

### Fixes
- **Store Update Notification Fix**: Fixed `Notify Only` store update mode prematurely marking a new release as notified before any notification channel was configured; saving a notification channel now immediately delivers pending store update reminders, and post-auto-update notifications retry on transient network errors ([`1348471`](https://github.com/kukushouhou/DKStore/commit/1348471))

## [v0.5.0] - 2026-11-15

### 新功能
- **商店更新方式设置**：在初始化向导第 3 步与设置页新增「商店更新(非容器更新)」选项，支持切换「自动更新」（默认，无容器任务运行时自动升级商店并推送通知）、「仅推送提醒」（发现新版本时通过已配通知渠道提醒一次）与「手动更新」（不自动升级、不发通知推送，仅在页面展示待更新状态），并将向导页 GitHub 连通状态改为独立状态徽章展示 ([`3fd7e37`](https://github.com/kukushouhou/DKStore/commit/3fd7e37), [`a333586`](https://github.com/kukushouhou/DKStore/commit/a333586))

### 问题修复
- **自更新兼容与版本号显示**：兼容数据目录挂载带 `noexec` 标记的系统环境（如部分 OpenMediaVault / Linux 数据盘），保留数据盘持久化文件的同时自动拷入可执行目录运行；修复设置页等待远端版本检查返回前当前版本号短暂显示旧占位符的问题 ([`a66a25b`](https://github.com/kukushouhou/DKStore/commit/a66a25b))

---

### Features
- **Store Update Mode**: Added `Store Update (Not Containers)` mode selection to both Setup Wizard Step 3 and Settings, supporting `Auto Update` (default, upgrades DKStore when idle and sends a notification), `Notify Only` (pushes a notification once per new release without auto-upgrading), and `Manual Only` (shows update status in the UI without auto-upgrading or sending push notifications), with GitHub connectivity status displayed as a standalone badge in the wizard ([`3fd7e37`](https://github.com/kukushouhou/DKStore/commit/3fd7e37), [`a333586`](https://github.com/kukushouhou/DKStore/commit/a333586))

### Fixes
- **Self-Update Compatibility & Version Display**: Added automatic fallback execution staging when the data directory resides on a `noexec`-mounted volume while keeping update persistence intact, and fixed Settings briefly showing a stale current-version placeholder before remote update checks complete ([`a66a25b`](https://github.com/kukushouhou/DKStore/commit/a66a25b))

## [v0.4.0] - 2026-11-15

### 新功能
- **DKStore 自更新**：支持在「设置」页直接在线更新自身或上传本地更新包升级（兼容 Docker、群晖、飞牛、OpenWrt、Linux 与 Windows，升级保留全部数据与登录状态，重启容器不退回旧版，启动异常自动回退）；初始化向导与设置页支持配置 GitHub 镜像加速、测速及关联自己的 Fork 仓库 ([`1508ad4`](https://github.com/kukushouhou/DKStore/commit/1508ad4), [`445c9de`](https://github.com/kukushouhou/DKStore/commit/445c9de))
- **容器访问入口与备注标签**：首页卡片与容器列表新增一键打开容器网页入口（自动识别映射端口与 `host` 网络端口），支持为项目或单个容器设置备注名、标签、自定义访问地址与备注，并支持按标签筛选 ([`ce013de`](https://github.com/kukushouhou/DKStore/commit/ce013de))
- **容器列表显示优化**：容器列表改为双行排版并显示真实应用图标，状态与 CPU、内存信息对齐展示 ([`ce013de`](https://github.com/kukushouhou/DKStore/commit/ce013de))

---

### Features
- **DKStore Self-Update**: Upgrade DKStore directly in Settings or by uploading a local package across Docker, Synology, fnOS, OpenWrt, Linux, and Windows while keeping all data and login sessions intact (survives container restarts with automatic rollback on startup failure); supports GitHub mirrors, connectivity testing, and custom Fork repositories ([`1508ad4`](https://github.com/kukushouhou/DKStore/commit/1508ad4), [`445c9de`](https://github.com/kukushouhou/DKStore/commit/445c9de))
- **Container Web Links, Notes & Tags**: Added one-click container web links on Home cards and the Containers list, with per-project and per-container aliases, tags, custom URLs, notes, and tag filtering ([`ce013de`](https://github.com/kukushouhou/DKStore/commit/ce013de))
- **Container List Display Improvements**: Updated the Containers list with real app icons and a cleaner two-line layout ([`ce013de`](https://github.com/kukushouhou/DKStore/commit/ce013de))

## [v0.3.0] - 2026-11-14

### 新功能
- **设备管理实时资源与多盘空间监控**：设备卡片新增宿主机真实 CPU 占用、物理内存占用与存储空间剩余容量展示（全面兼容群晖管理后台免 SSH 连接、远程 SSH 与本机直连模式），支持本地快照秒开与定时/手动刷新；多存储空间设备采用同行多段进度条独立着色并支持悬停查看单卷明细，离线态保持同构等高骨架对齐 ([`971a7c8`](https://github.com/kukushouhou/DKStore/commit/971a7c8))

### 问题修复
- **按新版配置更新时的容器移除保护与清理确认**：按多配置文件组合核对新版配置是否减少原有容器（准确区分更换镜像地址、修改容器名称与移除容器），在多容器项目与单容器配置更新双入口实时给出客观提醒，并在提交时直接复用删除确认弹窗选择是否同步清理旧镜像与关联目录（已被新配置中其他容器或同设备其他应用引用的目录与子文件夹自动置灰禁用，并在路径后括号标明具体引用方）；未确认前服务端直接拦截改写、常规更新不再附带孤儿容器清理，同时补齐配置回退重建失败时的错误提示 ([`e554c82`](https://github.com/kukushouhou/DKStore/commit/e554c82))

---

### Features
- **Real-Time Device CPU, Memory & Multi-Disk Storage Metrics**: Added real-time host CPU usage, physical memory usage, and remaining disk capacity to device cards across Synology DSM WebAPI (SSH-free), remote SSH, and local socket modes, backed by instant SQLite snapshots plus periodic and manual refresh; multi-volume hosts render side-by-side segmented progress bars with per-volume hover details while keeping uniform card skeletons when offline ([`971a7c8`](https://github.com/kukushouhou/DKStore/commit/971a7c8))

### Fixes
- **Container Removal Protection & Reused Cleanup Confirmation on Config Updates**: Compare effective multi-file Compose container sets before applying updated configurations (accurately distinguishing image repository swaps, container renames, and container removals), show live objective reminders across both project and single-container config update modals, and reuse the deletion modal to choose optional image and folder cleanup while automatically disabling any parent/child folder or volume referenced by other containers with inline referencer labels; block unconfirmed container removals on the server, restrict orphan container cleanup strictly to confirmed removals, and report rebuild errors during automatic configuration rollback ([`e554c82`](https://github.com/kukushouhou/DKStore/commit/e554c82))

## [v0.2.0] - 2026-11-14

### 新功能
- **原生多平台发行包生态**：新增群晖 DSM 7 套件（`.spk`）、飞牛 fnOS 应用包（`.fpk`）与 OpenWrt / iStoreOS LuCI 插件（`.ipk` / `.apk` / `.run`），支持复用宿主管理员登录态免二次密码直进并自动接入本机容器 ([`2af488f`](https://github.com/kukushouhou/DKStore/commit/2af488f), [`934d007`](https://github.com/kukushouhou/DKStore/commit/934d007), [`adf4d2b`](https://github.com/kukushouhou/DKStore/commit/adf4d2b))
- **群晖免 SSH 接入与设备管理增强**：新增群晖 DSM WebAPI 免 SSH 接入模式（支持 2FA 动态码与设备令牌持久化），完善首次初始化向导，重构设备卡片展示（独立呈现连接地址、CPU 架构与系统环境）并补全编辑设备时的已存密码/私钥留空提示与解绑管理 ([`34b414a`](https://github.com/kukushouhou/DKStore/commit/34b414a), [`dc34423`](https://github.com/kukushouhou/DKStore/commit/dc34423), [`ced256b`](https://github.com/kukushouhou/DKStore/commit/ced256b), [`52f128f`](https://github.com/kukushouhou/DKStore/commit/52f128f))
- **单服务精准升级、分层进度与安全回退**：新增一键单服务升级（自动保留自定义镜像加速源前缀）、多段版本号前缀锁定、镜像分层流式进度、实时只读 `xterm` 更新日志、简洁直观的 YAML/容器配置在线修改更新（支持防覆盖风险检测与一键恢复原配置），以及基于结构化版本标签的安全回退与历史记录快捷清理 ([`a5833e4`](https://github.com/kukushouhou/DKStore/commit/a5833e4), [`d2855be`](https://github.com/kukushouhou/DKStore/commit/d2855be), [`08f614e`](https://github.com/kukushouhou/DKStore/commit/08f614e), [`6dab9c8`](https://github.com/kukushouhou/DKStore/commit/6dab9c8), [`389d6d6`](https://github.com/kukushouhou/DKStore/commit/389d6d6))
- **容器运行监控与一键移除**：新增树状项目/容器实时资源监控视图（内置本地 SQLite 快照与后台并发采样实现秒开，独立展示所属设备与当前镜像），支持独立容器与整项目的可选镜像及目录清理移除 ([`27349c0`](https://github.com/kukushouhou/DKStore/commit/27349c0), [`09f47ab`](https://github.com/kukushouhou/DKStore/commit/09f47ab), [`14b6c2b`](https://github.com/kukushouhou/DKStore/commit/14b6c2b), [`986e1fd`](https://github.com/kukushouhou/DKStore/commit/986e1fd))
- **私有仓库凭据原位快捷配置**：更新页私有仓库未授权提示支持当前页直接弹窗、自动带出目标仓库域名并在保存后立即触发重新检查 ([`f2421c6`](https://github.com/kukushouhou/DKStore/commit/f2421c6))

### 问题修复
- **鉴权会话与版本候选列表修复**：修复登录会话过期后前端未主动感知并跳转重登的问题，修正版本候选标签 SemVer 倒序排列与变体噪音过滤逻辑 ([`2600492`](https://github.com/kukushouhou/DKStore/commit/2600492), [`782a01c`](https://github.com/kukushouhou/DKStore/commit/782a01c))

---

### Features
- **Native Multi-Platform Packages**: Added native installers for Synology DSM 7 (`.spk`), fnOS App Center (`.fpk`), and OpenWrt / iStoreOS LuCI (`.ipk` / `.apk` / `.run`) with seamless host admin session reuse and automatic local Docker discovery ([`2af488f`](https://github.com/kukushouhou/DKStore/commit/2af488f), [`934d007`](https://github.com/kukushouhou/DKStore/commit/934d007), [`adf4d2b`](https://github.com/kukushouhou/DKStore/commit/adf4d2b))
- **SSH-Free Synology Access & Host Management**: Added direct Synology DSM WebAPI mode (with 2FA OTP and persistent device tokens), guided initial setup wizard, redesigned device cards (explicitly displaying connection address, CPU architecture, and OS/Docker environment), and added leave-blank credential hints for device editing alongside explicit unbinding ([`34b414a`](https://github.com/kukushouhou/DKStore/commit/34b414a), [`dc34423`](https://github.com/kukushouhou/DKStore/commit/dc34423), [`ced256b`](https://github.com/kukushouhou/DKStore/commit/ced256b), [`52f128f`](https://github.com/kukushouhou/DKStore/commit/52f128f))
- **Safe Service-Level Upgrades & Conditional Rollback**: Added one-click single-service upgrades (preserving custom registry mirror prefixes), multi-segment version prefix locking, real-time per-layer pull progress, read-only `xterm` live logs, streamlined in-place YAML/container config updates (with overwrite risk detection and one-click original config restore), structured-tag verified rollbacks, and quick history cleanup ([`a5833e4`](https://github.com/kukushouhou/DKStore/commit/a5833e4), [`d2855be`](https://github.com/kukushouhou/DKStore/commit/d2855be), [`08f614e`](https://github.com/kukushouhou/DKStore/commit/08f614e), [`6dab9c8`](https://github.com/kukushouhou/DKStore/commit/6dab9c8), [`389d6d6`](https://github.com/kukushouhou/DKStore/commit/389d6d6))
- **Runtime Container Tree & App Removal**: Added hierarchical project/container resource monitor (with persisted SQLite snapshots and concurrent sampling for instant cold loads, plus separate Device and Current Image columns) and container/project removal with optional image and directory cleanup ([`27349c0`](https://github.com/kukushouhou/DKStore/commit/27349c0), [`09f47ab`](https://github.com/kukushouhou/DKStore/commit/09f47ab), [`14b6c2b`](https://github.com/kukushouhou/DKStore/commit/14b6c2b), [`986e1fd`](https://github.com/kukushouhou/DKStore/commit/986e1fd))
- **Inline Private Registry Credentials**: Private registry auth prompts on the Updates page now open an inline modal with the target registry domain pre-filled and automatically trigger a recheck upon saving ([`f2421c6`](https://github.com/kukushouhou/DKStore/commit/f2421c6))

### Fixes
- **Auth Session & Version Picker Fixes**: Fixed expired login sessions not redirecting proactively on `401`, and corrected SemVer descending sort and noisy variant filtering in the version picker ([`2600492`](https://github.com/kukushouhou/DKStore/commit/2600492), [`782a01c`](https://github.com/kukushouhou/DKStore/commit/782a01c))

## [v0.1.0] - 2026-11-09

### 新功能
- **多设备远程直连容器更新检测**：支持通过本机 Unix Socket 与远程 SSH 只读扫描 Docker Compose 项目、群晖 Container Manager 项目及独立容器（被管设备无需安装客户端），直连远端镜像仓库执行 Digest 比对与镜像源归一化 ([`52ea8c5`](https://github.com/kukushouhou/DKStore/commit/52ea8c5), [`a84bdd3`](https://github.com/kukushouhou/DKStore/commit/a84bdd3))
- **智能版本识别与风险分级**：支持语义化版本与 `latest` 等浮动标签的真实版本号反查，自动识别跨大版本升级、数据库/中间件组件与同标签重推镜像，将待更新服务拆分为「常规更新」与「谨慎更新」展示 ([`52ea8c5`](https://github.com/kukushouhou/DKStore/commit/52ea8c5), [`f578be7`](https://github.com/kukushouhou/DKStore/commit/f578be7))
- **单二进制双语控制台与通知推送**：采用 Go 内嵌前端单二进制架构（SQLite 存储 + AES-GCM 凭据加密），内置管理员密码鉴权、版本忽略规则、定时巡检任务及 Webhook / Telegram / Bark 消息推送 ([`d0a0102`](https://github.com/kukushouhou/DKStore/commit/d0a0102), [`52ea8c5`](https://github.com/kukushouhou/DKStore/commit/52ea8c5))

---

### Features
- **Direct Multi-Host Update Detection**: Read-only discovery of Docker Compose projects, Synology Container Manager projects, and standalone containers via local Unix sockets and remote SSH without installing client daemons, with direct registry digest comparison and mirror normalization ([`52ea8c5`](https://github.com/kukushouhou/DKStore/commit/52ea8c5), [`a84bdd3`](https://github.com/kukushouhou/DKStore/commit/a84bdd3))
- **Smart Version Resolution & Risk Classification**: Automatic version label resolution for SemVer and floating tags (such as `latest`), classifying major bumps, databases/middleware, and republished tags into Normal and Caution update groups ([`52ea8c5`](https://github.com/kukushouhou/DKStore/commit/52ea8c5), [`f578be7`](https://github.com/kukushouhou/DKStore/commit/f578be7))
- **Single-Binary Bilingual Console & Notifications**: Self-contained Go binary with embedded web UI (SQLite storage + AES-GCM credential encryption), built-in admin authentication, ignore rules, scheduled scans, and Webhook / Telegram / Bark notifications ([`d0a0102`](https://github.com/kukushouhou/DKStore/commit/d0a0102), [`52ea8c5`](https://github.com/kukushouhou/DKStore/commit/52ea8c5))
