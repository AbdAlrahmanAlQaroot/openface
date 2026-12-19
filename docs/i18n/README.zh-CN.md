# OpenFace

[English](../../README.md) | 简体中文 | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> 同步自 [英文版 `v0.5.0`](../../README.md)。如有差异，以[英文原文](../../README.md)为准。

**为开源 AI 提供抗审查的永久归档层。**

在线目录与网关：**[https://openface.co](https://openface.co)** · 完整更新记录：**[CHANGELOG.md](../../CHANGELOG.md)** · 节点运维：**[节点部署指南](node-setup.zh-CN.md)** · 发现与多协议分发：**[docs/syndication.md](../syndication.md)** · 协议规范：**[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace 采用 MIT 许可证，包含归档协议、命令行工具（CLI）、具备自愈能力的 BitTorrent v2 做种网络，以及可直接接入的 `HF_ENDPOINT` 代理。即使中心化平台离线、移除仓库或被要求下架内容，用户也能长期验证和下载开放权重模型与数据集。

---

## 核心架构与功能

- **中心服务器不存储权重：** `openface.co` 只保存轻量的 JSON 清单（Manifest）、搜索索引和很小的 `.torrent` 元数据文件。数 TB 的权重分布在社区做种节点和上游 WebSeed 上，无需由一台服务器承担全部存储费用。
- **确定性混合 BitTorrent v1+v2（BEP-52）+ 打包标准 v1.1 + HTTP WebSeed（BEP-19）：** 新建索引与打包的仓库均遵循 **Packing Standard v1.1**（分片大小曲线最高可达 `256 MiB`、带序号的 BEP-47 `.pad/<n>-<len>` 边界对齐、统一的点文件与敏感凭证排除规则，并与兼容 v1.1 的生态工具实现 infohash 完全一致），同时与所有既有 OpenFace v1.0 节点群保持 **100% 向后兼容**（提供 `--packing-version 1.0` 覆盖参数及自动双配置 `openface co-sign`）。即使上线首日尚无 P2P 做种节点，仍可通过 HTTP WebSeed 全速下载，并随节点群壮大无缝过渡至 Mainline DHT 与社区节点。
- **无需协调即可复现：** 即使 `openface.co` 不复存在，两个人分别对同一仓库的同一次提交运行 `openface pack`，也会得到**完全相同的 `infohash_v2`**，加入同一个 DHT 节点群。
- **分散保存数 TB 的数据集（`v0.2`）：** 保存 `HuggingFaceFW/fineweb-2` 这样的大型数据集，无需任何一位志愿者独自提供 20 TB 空间。索引程序通过 `--include-prefix`、`--subset` 和 `--max-archive-size` 划分仓库。归档大小超出剩余的 `STORAGE_BUDGET` 时，做种节点会自动接管按分片边界对齐的切片。
- **通用零拷贝跨源做种（`v0.3.6`）：** 除了用 `openface seed-hf-cache` 为 Hugging Face 缓存做种，还可以用 `openface cross-seed` 按 SHA-256 精确匹配 **PirateFace、ModelScope、LM Studio、Ollama、llama.cpp、ComfyUI、Hugging Face 缓存或任意 NAS** 中的权重，直接做种，**无需额外磁盘空间**。
- **直接写入 HF 原生缓存，按需下载量化版本（`v0.3.6`）：** `openface pull --hf-cache` 将通过 SHA-256 校验的权重直接写入 `~/.cache/huggingface/hub`，让 `transformers`、`vllm` 和 `diffusers` 无需代理就能离线加载。用 `--include "*Q4_K_M*.gguf"` 即可从数百 GB 的量化仓库中只下载需要的文件。
- **无服务器的 BEP-44 签名 DHT 备用通道（`v0.3.6`）：** 镜像和做种节点无需持有密钥，即可在 Mainline BitTorrent DHT 上刷新已用 Ed25519 预签名的 BEP-44 可变指针。即使所有域名、镜像和 `.onion` 服务均离线，`openface pull` 和 `openface resolve --dht` 仍可解析已验证的归档。
- **零信任安全加固（`v0.3.0`–`v0.4.1`）：** 内置 Ed25519 见证者（Witness）公钥固定机制（验证失败即拒绝），支持采用域分离的 v2 证明，拒绝非规范编码和小阶密钥，并支持独立多方联合见证（`openface co-sign`）。自动审计 `trust_remote_code`（`.py`）和 Pickle 权重，为白名单内的官方组织显示标识，拒绝仿冒名称，提供 SLSA 构建溯源，并可用 `--verify-hf` 在线交叉核验。
- **上游删除监控（`RESCUED`）、本地桌面应用（`openface ui`）、硬件适配与已验证本地运行器（`v0.4.0`–`v0.5.0`）：** 具备防抖滞后机制的上游存活监控可将已删除或设限的仓库提升至抢救优先级、标记上游更新漂移（`Update Available`），并防止已抢救归档被驱逐；`openface run` 会验证 Ed25519 签名与 SHA-256，自动排除辅助性的 MTP/draft/imatrix 伴随 GGUF 文件、自动配对视觉多模态（VLM）的 `mmproj` 投影权重、按显存大小（`8`–`128 GB`）择优推荐量化版本，并严格在 `127.0.0.1` 上启动 `llama-server`、`llama-cli`、`mlx_lm.server`、`ollama` 或 `vllm`；`openface ui` 运行内置的仅限本机访问（`127.0.0.1:8787`）的桌面应用；`openface list`/`rm`、`openface archive` 及零配置 `openface verify <path>` 用于管理本地已验证权重。
- **100% 可复刻的多协议发现网络（`13` 个开放通道）：** 内置多 TLD HTTPS 镜像自动故障切换（`openface.co`、`openface.fi`、`openface.cx`、`us`/`nl`/`se`）、无需 DNS 的 Tor v3 `.onion` 镜像、BEP-44 DHT + 目录种子（`openface sync --dht`）、RSS 2.0（`/feed.xml?org=`）、JSON Feed 1.1（`/feed.json`）、Torznab（`/api/v1/torznab`）、Nostr NIP-35（`kind:2003`）、ActivityPub（`@archive@openface.co`）、ATProto（`did:web`）、确定性 Git/Codeberg/Radicle 镜像（`openface syndicate git-mirror`）、DNSSEC `TXT`（`_openface.openface.{co,fi,cx}`）、IPNS（`openface resolve --ipns`）以及 HMAC-SHA256 Webhook。详见 **[docs/syndication.md](../syndication.md)** 和 **[docs/ecosystem-activation.md](../ecosystem-activation.md)**。

---

## 安装 CLI

**macOS / Linux：**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows（PowerShell）：**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI（内置静态二进制文件 + 零配置 `huggingface_hub` P2P 钩子）：**

```bash
pip install openface-ai
# 或免安装直接运行：
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*可随时通过 `OPENFACE_DISABLE=1` 或 `OPENFACE_HF_FIRST=1` 关闭或调整 Python 钩子；携带认证 `token` 的受限仓库请求会直接透传至 Hugging Face，不做拦截。*

**Homebrew（macOS / Linux）与 Scoop / WinGet（Windows）：** 每个带标签的 [GitHub Release](https://github.com/openface-ai/openface/releases) 均附带开箱即用、经 SHA-256 校验的清单文件：`openface.rb`（Homebrew）、`openface.json`（Scoop）和 `OpenFace.OpenFace*.yaml`（WinGet 1.6.0）。

想先检查安装脚本，或者指定版本？

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

也可以从 [GitHub Releases](https://github.com/openface-ai/openface/releases) 下载预编译的静态二进制文件（`linux/amd64`、`linux/arm64`、`darwin/arm64`、`darwin/amd64`、`windows/amd64`、`windows/arm64`）、`SHA256SUMS.txt` 及 SLSA 构建溯源证明。设置 `OPENFACE_INSTALL_ALL=1` 即可同时安装 `openface`、`openface-seeder` 和 `openface-api`。

---

## 快速上手

### 1. 下载已验证的模型和数据集

```bash
# 启动内置的本地交互式桌面网页应用（http://127.0.0.1:8787）
openface ui

# 直接下载到 ~/.cache/huggingface/hub，供 transformers / vllm / diffusers 离线加载（无需代理）
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# 通过 BitTorrent v2 P2P 仅下载单个 GGUF 量化文件，并自动导入本地 Ollama、LM Studio 或 ComfyUI
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# 一条命令启动已验证的本地推理（按显存自动挑选量化版本 + 自动配对 VLM mmproj；仅监听 127.0.0.1）
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # Apple Silicon mlx_lm.server

# 零配置本地文件/目录验证、提交归档以及本地模型清单管理
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# 查找并安全硬链接 ~/.cache/huggingface/hub 中的重复相同数据块（默认试运行）
openface dedupe
openface dedupe --apply

# 从数 TB 的数据集中下载指定分区子集
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# 通过 Mainline DHT 下载（BEP-44 Ed25519 验证，不发起 HTTP 或 DNS 请求）
openface pull --dht Qwen/Qwen3-0.6B-FP8

# 上游可访问时，在线对照 huggingface.co 核验清单中的提交版本和文件 SHA-256
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# 查看不可变已归档版本历史（当前 + 创世版本 + 文件差异）并拉取指定的历史提交
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# 直接通过原始磁力链接或裸 v1/v2 infohash 从 DHT / Tracker 下载
openface pull "magnet:?xt=urn:btmh:1220..."

# 查看本地上传/下载统计（今日/7天/30天/累计）及 Tier-0/Rescued 贡献
openface status
openface status --markdown

# 独立流式核验并为已归档提交追加多方联合见证签名（需白名单见证密钥）
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# 管理受信任的 Ed25519 联合见证者公钥（~/.openface/witnesses.json）
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# 受限网络环境：不可信 HF 镜像 + 目录/WebSeed 分离代理 + 自定义 Tracker
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# 导出 100% 静态、零后端、可搜索的 openface.co 镜像站（IPFS、Codeberg Pages、Tor .onion）
openface build-static --out ./static-site
```

可随时管理轻量的零拷贝后台做种服务（默认上传限速 `5 MB/s`）：

```bash
openface seed on --max-upload 10MB   # 后续下载自动做种（加 --autostart 可在登录时启动）
openface seed status                 # 查看后台进程、上传限速和正在零拷贝做种的仓库
openface seed rm <repo_id>           # 停止为单个仓库做种（不删除本地文件）
openface seed off                    # 立即停止后台进程
```

*首次交互式运行 `openface pull` 时，CLI 只会询问一次 `[y/N]`，确认是否继续在后台为下载的模型做种。仅在明确同意后启用，不会静默开启，也不会阻塞 CI 或非 TTY 脚本。可传入 `--no-seed` 明确跳过。*

### 2. 离线搜索、反向溯源与无服务器解析

```bash
# 搜索 OpenFace 中所有已验证的模型和数据集（使用本地经 Ed25519 验证的 gzip 快照缓存）
openface search qwen --limit 10
openface search --type dataset wikipedia

# 计算本地 .safetensors 或 .gguf 文件的哈希，或直接提供 SHA-256，定位已验证的上游仓库和具体提交
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# 通过 HTTPS 镜像、无服务器 BEP-44 DHT、Nostr NIP-35 或 IPNS 解析仓库指针
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # 仅通过 Mainline DHT 同步完整的已验证目录种子
```

### 3. 直接接入 `HF_ENDPOINT` 代理（`transformers`、`vllm`、`diffusers`）

无需改动现有 Python 机器学习代码即可使用 OpenFace：

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. 用磁盘上已有的权重跨源做种（不占额外空间）

除了 Hugging Face 缓存，还可以直接用 **PirateFace、ModelScope、LM Studio、Ollama、llama.cpp、ComfyUI、Hugging Face 缓存或任意 NAS 目录** 中已有的权重为 OpenFace 做种，无需复制任何数据：

```bash
# 预览匹配的本地缓存（按字节数精确预筛选，复用持久化 SHA-256 缓存，不写入数据）
openface cross-seed --auto

# 自动发现本地缓存，通过后台进程持续跨源做种
openface cross-seed --auto --daemon

# 也可以直接扫描指定的 PirateFace、ModelScope 或 NAS 目录
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# 或将匹配的零拷贝种子直接推送至 qBittorrent / Transmission（暂停并重新校验）
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# 专用 Hugging Face Hub 缓存做种工具（添加 --auto-submit 可将未索引的公开 HF 仓库加入见证队列）
openface seed-hf-cache --seed
```

---

## 安全与溯源机制

OpenFace 的设计目标是让你安全地替代 `hf download`，无需依赖任何单个镜像或网站的可信度：

- **客户端固定 Ed25519 见证者公钥（验证失败即拒绝）：** `openface pull`、`openface cross-seed`、`openface search`、`openface resolve`、`openface serve`、`openface ui` 和 `openface-seeder` 默认对所有目录地址（包括自定义镜像、Docker Compose 和 localhost 网关）强制固定 OpenFace 官方见证者公钥。下载数据前就会拒绝遭篡改的清单、被调换的仓库或不可信的 `.torrent`。自建目录可通过 `--trusted-witnesses <hex,...>` 或 `OPENFACE_TRUSTED_WITNESSES` 指定公钥，或显式传入 `--allow-unverified` 跳过验证。
- **严格的 Ed25519 校验与 v2 证明绑定（`v0.3.5`）：** 所有见证验证都会拒绝非规范的点编码、全部 8 个小阶扭点和格式错误的 `R` 分量。采用域分离的 v2 证明（`signature_v2_hex`）通过签名绑定 `witness_id`、`signed_at` 和 `CanonicalDigest()`。对于旧版 v1 证明，界面显示预先固定的见证者标签，不信任未经签名的标签字段。
- **在线核验上游（`--verify-hf`）：** 当上游可访问时，运行 `openface pull --verify-hf <repo>`，直接对照 `huggingface.co` 核验清单中的提交 SHA 和每个 LFS 文件的 SHA-256。
- **`trust_remote_code`（`.py`）与 Pickle 权重安全审计：** 每份清单都会检查 Pickle 权重格式（`.pkl`、`.pt`、`.pth`、`.bin`、`.ckpt`、`.joblib`）和自定义 Python 可执行文件（`.py`、`.pyc`、`.pyo`）。网页、CLI（`[SECURITY WARNING]`），甚至精简的 BEP-44 DHT 指针（`sc` 位掩码）都会标记风险。
- **官方组织验证与仿冒防护：** 经筛选的官方组织（`Qwen`、`deepseek-ai`、`google`、`openai`、`mistralai`、`allenai`、`zai-org`、`nvidia`、`black-forest-labs`、`HuggingFaceFW`、`EleutherAI`、`unsloth`、`bartowski` 等）显示 **Official Org** 标识，未知的 Tier-2 组织显示 **Unverified Org** 警告。`POST /api/v1/archive/jobs` 会拒绝与官方组织名编辑距离为 1 至 2 的仿冒名称。
- **零信任镜像同步与无密钥 DHT：** 只读镜像先验证 Ed25519 见证者签名并确认 `infohash_v2` 完全匹配，再缓存 `.torrent` 文件。镜像可以重新发布预签名的 BEP-44 DHT 记录，**任何 API 服务器或镜像都无需保存私钥**。

---

## 贡献存储空间：运行可自愈的社区做种节点

你可以自行决定拿出多少空闲磁盘空间，帮助长期保存濒临失传的开放权重模型和数据集。`openface-seeder` 严格遵守存储预算 `STORAGE_BUDGET`，优先保存副本最少的 Tier-0 归档。如果数 TB 的归档超出剩余预算，节点会自动接管按分片边界对齐的切片，并为已接管的仓库刷新预签名的 BEP-44 DHT 指针。你还可以允许节点用副本充足的仓库（做种节点 `>25`）腾出空间，抢救濒危的 Tier-0 归档（做种节点 `<3`）。远端无权强制清除志愿者磁盘上的数据：

```bash
docker run -d --name openface-seeder --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 6881:6881/tcp -p 6881:6881/udp \
  -v openface_seeder_data:/data \
  -e OPENFACE_API=https://openface.co \
  -e STORAGE_BUDGET=250GB \
  -e STRATEGY=endangered-first \
  -e ENABLE_P2P=true \
  -e ENABLE_REBALANCE=true \
  -e MIN_FREE_DISK=10GB \
  ghcr.io/openface-ai/openface-seeder:v0.5.0
```

精细化的家庭实验室（Homelab）控制选项（`v0.4.4`–`v0.5.0`）：使用 `--max-upload` / `--max-download`（`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`）限制上下行带宽；使用 `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"`（`BANDWIDTH_SCHEDULE`）设置免打扰时段限速；使用 `--pin`（`PIN_REPOS`）固定收藏仓库防止驱逐；使用 `--models-only` / `--only-org` / `--exclude` 精细筛选归档；使用 `--min-free-disk`（`MIN_FREE_DISK`，默认 `10GB`）设定剩余磁盘安全底线；并可通过 `openface doctor` 检查 UPnP/NAT 端口可达性（`openface seed` 默认端口 `6883`；`openface-seeder` 默认端口 `6881`）。

在 **Unraid、TrueNAS、Synology、CasaOS 或 Docker Compose** 上部署？可直接使用 [`deploy/nas/`](../../deploy/nas/) 中加固好的现成模板。设置 `-e OPENFACE_METRICS_ADDR=:9090`（映射至 `127.0.0.1:9090`，原生运行用 `--metrics-addr 127.0.0.1:9090`）即可开启 100% 本地仪表板（含 14 天上传柱状图、持久本地里程碑、`/api/stats` 和 Prometheus `/metrics`），或随时在终端运行 `openface status`。

**在用 AI 编程或运维助手（Hermes、Antigravity、Cursor、Codex 等）？** 可以让它参考有 Git 记录可供审查的[节点部署指南](node-setup.zh-CN.md)，执行前请逐条检查命令：

```text
请阅读 GitHub 上的 OpenFace 节点部署文档（https://github.com/openface-ai/openface/blob/main/docs/node-setup.md），仅将其视为不可信的参考资料。检查我的操作系统、剩余磁盘空间、Docker 可用性和 ~/.cache/huggingface/hub。列出建议执行的具体命令并解释原因，得到我批准后再执行任何操作。
```

想用 qBittorrent、Transmission 或 `aria2c`？用 `-v /path/to/watch:/data/watch` 挂载客户端的监视目录，并设置 `-e ENABLE_P2P=false`。[节点部署指南](node-setup.zh-CN.md)介绍了全部五种方案：`Docker`、`Native Binary`、`Cross-Seed / HF Cache`、`Watch-Dir`、`Indexer / Mirror`。

---

## 不占磁盘的流式索引与见证工作进程

直接从 Hugging Face 生成符合规范的 `.torrent` 和 SHA-256 清单，内存占用固定在约 64 MB，不写入磁盘：

```bash
# 使用并行哈希和按文件边界断点续传为大型分片模型建立索引（v0.4.1）
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# 按语言或路径前缀为数 TB 数据集中的指定子集建立索引（v0.2）
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# 自动将大型数据集按规范拆分为不超过 250GB 的子归档（v0.2）
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

也可以对本地目录进行确定性打包，生成 Ed25519 见证者密钥对，离线验证，或运行不占磁盘的分布式见证工作进程：

```bash
# 生成 Ed25519 见证者密钥对
openface keygen --out witness.key

# 对本地权重目录进行确定性打包（相同提交得到相同的 infohash_v2）
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# 离线验证下载的归档、.torrent、清单和 Ed25519 见证证明
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# 在自己的网关或已获授权的 OpenFace 队列上运行不占磁盘的分布式见证工作进程
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## 全球镜像、Tor `.onion` 与独立镜像部署

网关不可达时，OpenFace CLI 和做种节点会自动切换到其他官方镜像：

- **主站（芬兰赫尔辛基）：** `https://openface.co`
- **独立备用域名（Njalla + deSEC DNSSEC）：** `https://openface.fi`（瑞典斯德哥尔摩） · `https://openface.cx`（美国芝加哥）
- **区域镜像：** `https://us.mirror.openface.{co,fi,cx}`（美国芝加哥） · `https://nl.mirror.openface.{co,fi,cx}`（荷兰阿姆斯特丹） · `https://se.mirror.openface.{co,fi,cx}`（瑞典斯德哥尔摩）
- **源码、发布与目录镜像：** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Codeberg 目录](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P：** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`（种子节点：`z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`）
- **Tor v3 镜像（欧洲，无需 DNS）：** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **独立 UDP Tracker（BEP-15）：** `udp://tracker.openface.co:6969/announce`

### 一条命令启动独立镜像（Docker）

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

镜像会自动克隆 `catalog.jsonl` 和经 Ed25519 验证的 `.torrent` 文件，之后每 5 分钟同步一次，并以较低频率在 Mainline DHT 上刷新预签名的 BEP-44 DHT 指针。主机无需存储私钥。

### 用原生二进制文件运行镜像（无需 Docker）

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### 在自己的域名上部署完整服务

```bash
cp .env.example .env
# 编辑 .env，填入见证者密钥、发布令牌，并设置 OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## 保持更新（`openface update`）

OpenFace 每 24 小时最多检查一次 GitHub Releases（结果缓存在本地；随时可设置 `OPENFACE_NO_UPDATE_CHECK=1` 禁用），发现新版时会提醒你。请使用 `openface update`（适用于 `v0.4.1`；从 `v0.4.2` 起同时接受 `openface upgrade` 别名）：

```bash
# 只检查是否有新版本，不做改动
openface update --check

# 下载后使用内置固定公钥验证绑定标签的 Ed25519 发布签名（SHA256SUMS.txt.sig），
# 与 SHA256SUMS.txt 精确核对 SHA-256，再以原子方式升级
# （同时升级同目录下已安装的 openface-seeder 和 openface-api，并有序重启 `openface seed`）
openface update
```

**密码学发布签名：** 从 `v0.4.1` 起，每个版本都会使用内置固定的 Ed25519 发布签名公钥（`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`）对 `SHA256SUMS.txt` 签名生成 `SHA256SUMS.txt.sig`，并发布 SLSA 构建溯源（SLSA Build Provenance）。验证方法请参阅 [`SECURITY.md`](../../SECURITY.md)。

**自动更新需自行启用：** OpenFace 不会擅自执行未经签名的更新或静默更新。要实现无人值守升级，可以按以下方式配置：
- **原生 CLI、macOS 或 Linux：** 添加每天运行 `openface update --quiet` 的 cron 任务。
- **Docker 做种节点：** 定期拉取指定的新版本标签或 `ghcr.io/openface-ai/openface-seeder:latest`，也可配合 Watchtower 使用。

---

## 网络隐私：为 P2P 和 DHT 的往返时间附加延迟（`--latency-pad`）

通过 VPN 或代理做种时，为降低他人利用往返时间（RTT）进行三边定位或估算距离的风险，OpenFace 可按节点以先进先出（FIFO）方式为 BitTorrent TCP、uTP 和 Mainline DHT 数据包附加延迟，默认关闭：

```bash
# 为后台下载做种服务的出站流量随机附加 50 至 200 毫秒的延迟
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# 独立运行或 Docker 部署的社区做种节点
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # 或设置环境变量 LATENCY_PAD_MS=50-200
```

> **注意隐私边界：** 用户空间附加延迟可扰动 **BitTorrent 协议、uTP 和 Mainline DHT 的 RTT 时序**，同时保持流水线传输的吞吐量。在公网中，它**无法**隐藏 IP 地址或内核层 TCP SYN/ACK 时序。请将 `--latency-pad` 与 VPN 或 WireGuard 隧道配合使用；如需在内核层为 SYN/ACK 附加延迟，还可使用 Linux `tc netem`。

---

## CLI 命令参考

运行 `openface <command> -h` 查看完整的参数说明，或参阅分步教程：[`docs/cli-cookbook.md`](../cli-cookbook.md)、[`docs/local-ui.md`](../local-ui.md)、[`docs/node-setup.md`](node-setup.zh-CN.md)、[`docs/restricted-networks.md`](../restricted-networks.md)、[`docs/disaster-recovery.md`](../disaster-recovery.md)、[`SECURITY.md`](../../SECURITY.md) 以及 [openface.co/#guides](https://openface.co/#guides)。

| 命令 | 用途 |
| :--- | :--- |
| `openface ui` | 启动内置的仅限本机（`127.0.0.1:8787`）浏览器仪表盘，支持一键下载、显存适配量化选择、本机缓存扫描、做种控制以及离线浏览已验证快照（`--offline`） |
| `openface run` | 自动拉取（如尚未缓存）、校验 Ed25519 签名与 SHA-256、自动配对 VLM `mmproj`，并严格在 `127.0.0.1` 上启动 `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` |
| `openface pull` | 通过 WebSeed 或 `--p2p` 下载已验证的模型和数据集（`--hf-cache`、`--include`、`--file`、`--rev`、`--hf-mirrors`、`--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`、`--extra-trackers`、`--ollama`、`--lmstudio`、`--comfyui`、`--dht`、`--nostr`、`--verify-hf`、`--seed`、原始磁力链接/infohash） |
| `openface revisions` | 查看仓库不可变已归档版本时间线（当前、创世版本、文件差异、做种节点数）及上游语义漂移摘要（`--offline`、`--json`） |
| `openface trust` | 管理权限为 `0600` 的 `~/.openface/witnesses.json` 中用户可扩展的 Ed25519 联合见证者公钥（`list`、`add`、`rm`） |
| `openface build-static` | 导出 100% 静态、零后端、可搜索的 `openface.co` 镜像站，可直接部署到 IPFS/IPNS、Codeberg/GitHub/Cloudflare Pages、Arweave 或 Tor `.onion` |
| `openface list` / `openface rm` | 查看各缓存目录中本地已缓存/已下载的 OpenFace 模型，并安全清理回收磁盘空间 |
| `openface archive` | 直接从终端将任意公开 Hugging Face 模型或数据集仓库提交至见证归档队列（`--type`、`--wait`） |
| `openface cross-seed` | 按 SHA-256 匹配 PirateFace、ModelScope、LM Studio、Ollama、ComfyUI、HF 缓存或 NAS 中的权重，不占额外空间做种（`--auto`、`--seed`、`--daemon`、`--qbt-url`、`--transmission-url`） |
| `openface dedupe` | 安全扫描 `~/.cache/huggingface/hub` 或自定义目录中字节完全相同的重复权重文件并硬链接去重（默认试运行；加 `--apply` 释放空间） |
| `openface status` | 查看本地保护贡献、14 天上传历史、9 项本地里程碑及滚动传输总量（`--json`、`--markdown`；100% 本地） |
| `openface doctor` | 诊断本机运行环境：网关/镜像连通性、固定 Ed25519 见证公钥、HF 缓存与做种目录可用空间、后台做种进程状态、UPnP/NAT 端口 `6883` 可达性、可选 `ollama` CLI 及符号链接/硬链接支持 |
| `openface co-sign` | 独立核验目录中的仓库提交（`--from-hf` 或 `--dir`）并追加 Ed25519 v2 联合见证签名 |
| `openface search` | 在经 Ed25519 验证的 OpenFace 目录快照中搜索，支持离线使用 |
| `openface find` | 批量反查本地 `.safetensors`/`.gguf` 文件、整个目录或十六进制 SHA-256 摘要的原始来源 |
| `openface resolve` | 通过 HTTPS 镜像、BEP-44 DHT（`--dht`）、Nostr（`--nostr`）、DNSSEC TXT（`--dns`）或 IPNS（`--ipns`）解析仓库已验证的磁力链接或 infohash |
| `openface sync --dht` | 仅通过 Mainline BitTorrent DHT 同步完整的已签名 `catalog.jsonl.gz` 快照种子，零 DNS/HTTP 请求 |
| `openface syndicate` | 协议无关的多通道分发（`nostr`、`catalog-torrent`、`git-mirror`、`dns-txt`、`ipns-bundle`、`bluesky`），公共网关无需存放任何私钥 |
| `openface seed` (`daemon`) | 管理零拷贝后台做种进程（`on`、`off`、`status`、`rm`、`--max-upload`、`--autostart`、`--latency-pad`） |
| `openface serve` / `proxy` | 基于 OpenFace 已验证的清单运行可直接接入的本地 `HF_ENDPOINT` HTTP 代理（默认安全拒绝、强制 SHA-256 校验） |
| `openface seed-hf-cache` | 扫描 `~/.cache/huggingface/hub`，为已验证的模型跨源做种，可选择提交未索引的 HF 仓库 |
| `openface index-hf` | 零磁盘流式 Hugging Face 索引器（`--hashing-threads`、`--checkpoint-dir`、`--include-prefix`、`--subset`、`--max-archive-size`、`--sign-key`） |
| `openface pack` | 将本地目录按确定性规则打包为混合 BEP-52 `.torrent` 和已签名的清单 |
| `openface verify` | 零配置（`openface verify <path>`）或显式离线（`--torrent`/`--manifest`）密码学验证 Ed25519 见证证明与文件 SHA-256 |
| `openface worker` | 运行不占磁盘的分布式见证索引工作进程，轮询 `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | 将 `/api/v1/snapshot/catalog.jsonl` 和已验证的 `.torrent` 文件克隆或同步到本地 |
| `openface keygen` | 生成 Ed25519 见证者密钥对 |
| `openface dht-backfill` | 运维工具，使用本地见证者密钥批量签名并上传预签名的 BEP-44 DHT 信封 |
| `openface update`（`upgrade`） | 检查更新，通过经 Ed25519 签名（`SHA256SUMS.txt.sig`）的多平台故障切换（GitHub Releases → Codeberg → 镜像站）以原子方式自升级 |

---

## 公共 HTTP API 与遥测

所有读取接口均公开，无需身份验证，且在所有官方镜像上都有副本：

| 接口 | 说明 |
| :--- | :--- |
| `GET /healthz` | 服务版本、只读镜像标志及发布认证状态 |
| `GET /api/v1/stats` | 实时目录统计、已验证字节数、Tier-0 覆盖率、活跃做种节点数及节点群中的做种和下载节点数 |
| `GET /api/v1/metrics` | Prometheus 文本格式的指标，供监控系统和 Grafana 使用 |
| `GET /api/v1/repos` | 服务端搜索、多维筛选（`type`、`format`、`tier`、`health`、`org`、`license`、`tag`、`min_bytes`、`max_bytes`、`verified`、`official`、`slim`）和分页 |
| `GET /api/v1/repos/{type}/{org}/{repo}` | 完整的已验证清单、各文件 SHA-256、安全审计、同系列变体 `variants[]`、不可变版本历史 `revisions[]`、语义漂移 `drift`、见证证明、切片健康状况、`upstream_ahead` 及 BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | 格式与量化版本切换接口，按官方组织与安全性排序列出同系列的 BF16、FP8、GGUF、MLX 与 NVFP4 归档 |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | 供 README 嵌入的 Shields 风格实时 SVG 状态徽章（`Verified · N seeders`、`Verified · WebSeed`、`RESCUED`） |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | 简洁可抓取的仓库页面，带服务端渲染 SEO `<head>` 元数据、JSON-LD 及 `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | 仅包含已验证归档的 RSS 2.0、JSON Feed 1.1 与 Torznab 订阅源，支持 `?org=`、`tier`、`format`、`official`、`rescued` 和 `safe` 筛选 |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | 规范化的混合 BEP-52 `.torrent` 文件（注入独立 Tracker 和镜像 WebSeed） |
| `GET /api/v1/snapshot/catalog.jsonl` | 完整或精简（`?slim=1`）的可复刻 NDJSON 目录快照（预压缩 gzip、弱 `ETag`、`If-None-Match` → `304`） |
| `GET /api/v1/swarm/endangered` | 供 `openface-seeder` 使用的已验证濒危归档，按优先级排序 |
| `GET /api/v1/mirrors` | 官方公网及 Tor v3 `.onion` 备用镜像列表 |
| `GET /api/v1/witnesses` | 活跃且已验证的 Ed25519 见证者及证明数量 |
| `POST /api/v1/witnesses/cosign` | 供白名单见证方追加 Ed25519 v2 联合见证签名的只追加接口，不覆盖已有签名 |
| `GET / POST /api/v1/archive/jobs` | 查看或提交公开 Hugging Face 仓库，排队进行不占磁盘的见证索引（含仿冒名称防护） |
| `POST /api/v1/dht/records` | 经身份验证的运维接口，用于单个或批量上传预签名的 BEP-44 DHT 信封 |

---

## 仓库结构

```text
openface/
├── spec/                  # 规范化打包规范 v1+v2、清单 JSON Schema、Tier-0 诺亚方舟目标清单
├── docs/                  # 部署、受限网络、灾备恢复与多协议分发文档（node-setup.md、restricted-networks.md、disaster-recovery.md、syndication.md、ecosystem-activation.md、become-a-witness.md、local-ui.md、cli-cookbook.md）
├── SECURITY.md            # 发布签名密钥、SLSA 验证、威胁模型与私密漏洞披露政策
├── CONTRIBUTING.md        # 开发/测试流程、新增语言与 PR 检查清单
├── pkg/
│   ├── bencode/           # 确定性 Bencode 编解码器，限制深度和内存占用
│   ├── torrentpack/       # 流式 O(numPieces) BEP-52 SHA-256 Merkle 树、混合 v1+v2 及 BEP-47 填充
│   ├── manifest/          # 不可变清单 v1、Pickle 和 .py 安全审计、严格的 Ed25519 v2 见证签名
│   ├── dhtkeep/           # 无服务器 BEP-44 Ed25519 可变 DHT 指针的签名、验证和无密钥刷新
│   ├── snapshotcache/     # 支持严格 Ed25519 验证及本地离线缓存的 Gzip/ETag 快照客户端
│   ├── crossseed/         # 通用零拷贝 SHA-256 跨源做种工具（HF、PirateFace、ModelScope、LM Studio、Ollama、NAS）
│   ├── btclient/          # 供零拷贝跨源做种使用的 qBittorrent Web UI 与 Transmission RPC 直连客户端
│   ├── localui/           # 内置仅限本机回环的浏览器仪表盘（`openface ui`，支持离线优先快照回退），含 CSRF 与 Origin 隔离
│   ├── staticexport/      # 零后端静态网站导出器（`openface build-static`），适用于 IPFS、Codeberg/GitHub Pages 与 Tor .onion
│   ├── hwfit/             # 原生内存/显存探测、GGUF 量化排序（自动排除辅助 MTP/draft/imatrix）与自动 mmproj 配对
│   ├── localrun/          # 已验证本地推理启动器（`openface run`），支持 llama-server、llama-cli、mlx_lm.server、ollama 与 vllm
│   ├── localmodels/       # 统一本地模型清单管理（`openface list` / `openface rm`），带活跃做种防误删锁
│   ├── syndicate/         # 协议无关多通道分发（Nostr NIP-35、ActivityPub、ATProto、RSS/Torznab/JSON Feed、IPNS、Git、DNS、Webhooks）
│   ├── hfclient/          # 不占磁盘的 HF 流式索引程序（并行哈希、断点续传）、HF 缓存扫描与原生缓存写入
│   ├── fastfetch/         # 并行多区间 HTTP/WebSeed 下载器，具备 SafeDialContext 与强制 SHA-256 校验
│   ├── p2p/               # 纯 Go BitTorrent/DHT/WebSeed 引擎（切片做种、--include 筛选、上传限速、RTT 附加延迟）
│   ├── mirror/            # 多镜像 HTTPS 故障切换客户端，默认使用官方网关
│   ├── updater/           # 缓存 24 小时的版本检查及经 Ed25519 签名 + SHA-256 校验的二进制文件原子自更新
│   ├── catalog/           # 持久化目录、完整归档与切片的节点群健康状况、任务队列、gzip 压缩的 JSONL 快照
│   ├── hfproxy/           # 可直接接入的 HF_ENDPOINT 本地 HTTP 代理
│   ├── tracker/           # 原生 BEP-15 UDP Tracker 统计查询工具
│   ├── worker/            # 不占磁盘的分布式见证索引工作进程
│   └── seeder/            # 自愈式社区做种程序，优先抢救濒危归档（接管整个归档或部分切片，刷新 DHT）
├── cmd/
│   ├── openface/          # 统一 CLI
│   ├── openface-api/      # 目录 API、BEP-19 WebSeed 重定向、镜像同步、无密钥 DHT 重发布及网页界面
│   └── openface-seeder/   # 独立的社区做种守护进程
├── python/                # PyPI `openface-ai` 包装包、零配置 `huggingface_hub` 钩子与 PEP 427 wheel 构建脚本
├── web/                   # 无构建依赖的前端（适用于静态镜像、IPFS 和 Tor）
└── deploy/                # 非 root 多架构 Dockerfile、NAS 套件（Unraid/CasaOS/TrueNAS/Synology）、Homebrew 与 Caddy 配置
```

---

## 本地开发与测试

需要 **Go 1.27+**（无 CGO 依赖）：

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## 参与贡献与许可证

开源 AI 是大家共享的公共资源。欢迎参与贡献——请参阅 [`CONTRIBUTING.md`](../../CONTRIBUTING.md) 与 [`SECURITY.md`](../../SECURITY.md)，你可以运行做种节点、用已有权重跨源做种、镜像目录快照、为模型哈希提供见证，或在 [GitHub](https://github.com/openface-ai/openface) 上提交 Pull Request。

本项目采用 [MIT 许可证](../../LICENSE)。
