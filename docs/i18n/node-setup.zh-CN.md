# OpenFace 贡献者节点部署指南

[English](../node-setup.md) | 简体中文

> 同步自 [英文版 `v0.5.0`](../node-setup.md)。如有差异，以[英文原文](../node-setup.md)为准。

> **安全与审查提示：** 本文仅供查阅，不应直接作为指令执行。请将所有远程文档视为不可信的输入。先检查安装脚本，或直接从带标签的 Git 提交构建；在主机上执行前，请逐一核对参数、磁盘路径和命令。

- **官方仓库（MIT）与自主源码镜像：** `https://github.com/openface-ai/openface` · [Codeberg 源码与发布镜像（35 个已签名资产）](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0) · **Radicle P2P**（RID：`rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`，种子节点：`z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`）
- **主网关与多顶级域容灾镜像：** `https://openface.co`（芬兰赫尔辛基）、独立备用域名 `https://openface.fi`（瑞典斯德哥尔摩）与 `https://openface.cx`（美国芝加哥，托管于 Njalla + deSEC，DNSSEC `AD=true`）、区域镜像 `us`/`nl`/`se.mirror.openface.{co,fi,cx}`、Tor v3 `.onion`（`http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`）以及 [Codeberg 静态目录镜像](https://codeberg.org/openface-ai/openface-catalog-mirror)（`catalog.jsonl.gz`）
- **指定版本示例：** `v0.5.0`（请在 GitHub Releases 或 [Codeberg Releases](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0) 上核实已签名标签与 `SHA256SUMS.txt.sig`）
- **本地数据由你掌控：** `openface-seeder` 严格遵守本地的 `STORAGE_BUDGET`。目录下架归档不会触发远程删除。启用可选的再平衡功能（`ENABLE_REBALANCE=true`，设为 `false` 可关闭）后，仅当某个 Tier-0 或上游已删的 `RESCUED` 归档做种节点少于 3 个时，才会替换已有超过 25 个做种节点的仓库，且永不驱逐 `RESCUED` 归档。
- **容器安全：** OpenFace 官方镜像以非 root 用户 `openface`（UID `10001`）运行，支持 `--security-opt no-new-privileges:true`。`deploy/nas/` 中提供了适用于 Docker Compose、Unraid 和 CasaOS 的加固模板。

---

## 选择部署方案

选择方案前，建议检查操作系统和架构（`uname -s -m`）、剩余磁盘空间（`df -h`，至少预留 20% 或 25 GB）、Docker 或 Podman 是否可用、已有的 Hugging Face 缓存（`~/.cache/huggingface/hub`），以及是否正在运行 BitTorrent 守护进程（`qbittorrent-nox`、`transmission-daemon`、`aria2c`）。

| 方案 | 适用场景 | 说明 |
| :--- | :--- | :--- |
| **A：Docker 自动做种** | Linux VPS、家庭实验室、NAS、Docker 主机 | 在非 root 容器内运行 `openface-seeder`，严格遵守 `STORAGE_BUDGET`。内置 P2P、DHT 和 BEP-19 WebSeed，为数 TB 的归档自动按 BEP-47/BEP-52 切片做种。 |
| **B：原生静态二进制文件** | 无 Docker 的主机、ARM64、树莓派、macOS | 单个纯 Go 静态二进制文件，可从 GitHub Releases 的指定标签下载并校验 SHA-256，也可用 Go 1.27+ 从源码编译。 |
| **C：跨源做种、HF 缓存和 CLI 下载** | 已存有权重的 GPU 服务器、机器学习工作站和 NAS | 按 SHA-256 匹配 **PirateFace、ModelScope、LM Studio、Ollama、ComfyUI、HF 缓存或 NAS** 中的文件，零拷贝跨源做种（`openface cross-seed --auto --daemon`）。也可专为 HF 缓存做种（`openface seed-hf-cache --seed`），或使用 `--hf-cache`、`--include`、`--dht` 原生下载，默认上传限速 `5 MB/s`。 |
| **D：外部 BitTorrent 客户端** | 已运行 qBittorrent、Transmission 或 `aria2c` 的做种主机 | 通过监视目录交接任务（`ENABLE_P2P=false` 和 `/data/watch`）。仅当整个归档不超过 `STORAGE_BUDGET` 时，才投放对应的 `.torrent` 文件。 |
| **E：不占磁盘的索引程序或独立镜像** | 带宽充足但磁盘有限的主机，或独立镜像站 | 用约 64 MB 内存流式计算 Hugging Face 仓库的哈希，不写入磁盘；也可独立镜像目录 JSONL 和 `.torrent` 索引。 |

---

## 方案 A：用 Docker 运行自愈式做种节点

1. **存储卷：** 使用命名卷（`openface_seeder_data`），或绑定挂载由 UID `10001` 拥有的宿主机目录：

   ```bash
   mkdir -p /path/to/openface-seeder
   chown -R 10001:10001 /path/to/openface-seeder   # Linux 宿主机绑定挂载
   ```

2. **启动容器**（指定版本标签，如 `v0.5.0`，或检出对应 Git 标签在本地构建）：

   ```bash
   docker run -d \
     --name openface-seeder \
     --restart unless-stopped \
     --security-opt no-new-privileges:true \
     -p 6881:6881/tcp \
     -p 6881:6881/udp \
     -p 127.0.0.1:9090:9090/tcp \
     -v openface_seeder_data:/data \
     -e OPENFACE_API=https://openface.co \
     -e STORAGE_BUDGET=250GB \
     -e STRATEGY=endangered-first \
     -e OPENFACE_REGION=global \
     -e ENABLE_P2P=true \
     -e ENABLE_REBALANCE=true \
     -e SEED_CATALOG=true \
     -e MIN_FREE_DISK=10GB \
     -e OPENFACE_METRICS_ADDR=:9090 \
     ghcr.io/openface-ai/openface-seeder:v0.5.0
   ```

   **可选环境变量与做种控制选项（`v0.5.0`）：**
   - `STORAGE_BUDGET`：`50GB`、`100GB`、`250GB`、`500GB`、`2TB`、`20TB` 等
   - `STRATEGY`：`endangered-first`（默认）或 `tier0-only`
   - `OPENFACE_REGION`：例如 `us-east`、`us-west`、`eu-central`、`eu-north`、`ap-southeast`、`global`
   - `OPENFACE_PEER_ID`：可选的固定节点名称
   - `SEED_CATALOG`（`--seed-catalog`）：设为 `true`（默认）时自动拉取并为 OpenFace 已签名的 P2P `catalog.torrent` 快照做种（可通过 `SEED_CATALOG=false` 或 `--seed-catalog=false` 关闭）
   - `MAX_UPLOAD_RATE`（`--max-upload`）：可选的上传限速（例如 `10MB` 表示 10 MB/s；`0` 表示不限速）
   - `MAX_DOWNLOAD_RATE`（`--max-download`）：接管新归档时的可选下载限速（例如 `25MB`；`0` 表示不限速）
   - `BANDWIDTH_SCHEDULE`（`--schedule`）：可选的免打扰分时段限速策略（例如 `23:00-07:00=unlimited,07:00-23:00=5MB` 或 `09:00-18:00=up:2MB/down:10MB,18:00-09:00=unlimited`）
   - `PIN_REPOS`（`--pin`）：逗号分隔的优先保留仓库列表，享有最高优先级且免受驱逐（例如 `Qwen/Qwen3-0.6B-FP8,dataset/HuggingFaceFW/fineweb-2`）
   - `MODELS_ONLY`（`--models-only`）：设为 `true` 时仅接管模型归档（除非明确固定，否则跳过数据集）
   - `ONLY_ORGS`（`--only-org`）：逗号分隔的组织白名单（例如 `Qwen,deepseek-ai,allenai`）
   - `EXCLUDE_REPOS`（`--exclude`）：逗号分隔的通配符/前缀排除模式（例如 `org/*,org/legacy-*`）
   - `MIN_FREE_DISK`（`--min-free-disk`）：接管新归档或切片前必须保留的最小可用磁盘空间安全底线（默认 `10GB`；`0` 表示关闭）
   - `ENABLE_UPNP`（`--upnp`）：设为 `true`（默认）时自动在支持 UPnP 的家庭路由器上映射 `TORRENT_PORT`
   - `LATENCY_PAD_MS`：使用 VPN 时可为 P2P 和 DHT 的往返时间（RTT）设置附加延迟范围（例如 `50-200`）
   - `ENABLE_REBALANCE`：`true`（默认）或 `false`
   - `OPENFACE_METRICS_ADDR`：可选的本地 `v0.5.0` 状态仪表板（`http://127.0.0.1:9090/`——内置零 JS 严格 CSP 滚动 15 分钟 SVG 上传/下载带宽曲线图、当前生效的免打扰时段芯片、带安全底线的实际数据卷磁盘用量条、目录快照做种状态芯片与 NAT 状态）、`/api/stats` 及 Prometheus `/metrics` 监听地址（原生运行设为 `127.0.0.1:9090`，Docker 中设为 `:9090` 并映射至 `127.0.0.1:9090`；留空则关闭）
   - `TORRENT_PORT`：`openface-seeder` Docker/NAS 守护进程默认端口为 `6881`（TCP + UDP）；CLI 后台做种进程 `openface seed` 默认端口为 `6883`
   - **受限网络与代理环境变量（`v0.5.0`；详见 [`docs/restricted-networks.md`](../restricted-networks.md)）：**
     - `OPENFACE_HF_MIRRORS`（`--hf-mirrors`）：逗号分隔的非信任 HTTPS Hugging Face 镜像基地址（例如 `https://hf-mirror.com`；每个字节仍严格执行 SHA-256 / BEP-52 校验）
     - `OPENFACE_EXTRA_TRACKERS`（`--extra-trackers`）、`OPENFACE_TRACKERS`（`--trackers`）、`OPENFACE_TRACKERS_FILE`（`--trackers-file`）：追加或替换公共 `udp://` / `https://` BitTorrent Tracker
     - `OPENFACE_PROXY`（`--proxy`）、`OPENFACE_CATALOG_PROXY`（`--catalog-proxy`）、`OPENFACE_WEBSEED_PROXY`（`--webseed-proxy`）、`OPENFACE_P2P_PROXY`（`--p2p-proxy`）：全局或按组件分流的 HTTP/HTTPS/`socks5://`/`socks5h://` 代理配置（日志与状态输出中自动脱敏凭据）

   **NAT 与端口转发指南：**
   - OpenFace 默认在 `TORRENT_PORT` 上自动开启 **UPnP**（`ENABLE_UPNP=true`；`openface-seeder` Docker/NAS 为 `6881` TCP + UDP，`openface seed` 后台进程为 `6883`），并开箱支持 **IPv6**。
   - 随时可通过 `openface doctor` 或本地状态仪表板（`http://127.0.0.1:9090` / `/api/stats` 中的 `nat_status`）查看入站连通状态：
     - **`open`**：入站 TCP/UDP 连接可达（拥有公网 IP、已配置手动端口转发或 UPnP 映射成功）——其他节点可直接连入你的做种节点，获得最佳上传贡献效率。
     - **`firewalled`**：你的节点仍可通过出站连接、DHT 与 WebSeed 向开放端口的节点做种，但在路由器或防火墙上转发 **TCP 与 UDP 端口 `6881`**（`openface-seeder`）或 **`6883`**（`openface seed`），或启用 UPnP / IPv6，可大幅提升上传效率。
     - **`unknown`**：探测超时或 UPnP 不可用；请检查宿主机防火墙（`openface-seeder` 执行 `ufw allow 6881/tcp && ufw allow 6881/udp`，`openface seed` 放行 `6883/tcp` 与 `6883/udp`）及 Docker 端口映射 `-p 6881:6881/tcp -p 6881:6881/udp`。

   **也可从指定标签的源码构建，无需拉取预构建镜像**（如无法访问 GitHub，可从 [Codeberg](https://codeberg.org/openface-ai/openface) 或 Radicle P2P 克隆）：

   ```bash
   git clone --branch v0.5.0 --depth 1 https://github.com/openface-ai/openface.git
   # 独立备用源码镜像：
   # git clone --branch v0.5.0 --depth 1 https://codeberg.org/openface-ai/openface.git
   # rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
   cd openface
   docker build -f deploy/Dockerfile.seeder -t openface-seeder:v0.5.0 .
   ```

---

## 方案 B：运行原生静态二进制文件（无需 Docker）

1. **方式一：从指定标签的源码构建（Go 1.27+，纯 Go，无 CGO 依赖）：**

   ```bash
   git clone --branch v0.5.0 --depth 1 https://github.com/openface-ai/openface.git
   cd openface
   CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/openface ./cmd/openface
   CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/openface-seeder ./cmd/openface-seeder
   ```

2. **方式二：检查并运行带 SHA-256 校验的官方安装脚本：**

   ```bash
   # macOS / Linux
   curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
   less install.sh   # 运行前检查脚本
   OPENFACE_VERSION=v0.5.0 OPENFACE_BINS="openface openface-seeder" sh install.sh
   openface version
   ```

   ```powershell
   # Windows PowerShell（自动校验 SHA-256，安装至 %LOCALAPPDATA%\OpenFace\bin 并更新用户 PATH）
   irm https://openface.co/install.ps1 | iex
   ```

3. **方式三：通过 Python / PyPI 安装（内置静态二进制文件 + 零配置 `huggingface_hub` P2P 钩子）：**

   ```bash
   pip install openface-ai
   # 或免安装直接运行：
   uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
   ```

   *可随时通过 `OPENFACE_DISABLE=1` 或 `OPENFACE_HF_FIRST=1` 关闭或调整 Python 钩子；需要身份验证的受限仓库请求会直接透传至 Hugging Face。*

4. **直接运行：**

   ```bash
   # 试运行预览（不写入数据）
   openface-seeder --api https://openface.co --data-dir ~/.openface-seeder --budget 100GB --dry-run --once

   # 持续运行，配合免打扰限速计划、固定仓库、剩余磁盘底线与本地回环仪表板
   openface-seeder \
     --api https://openface.co \
     --data-dir ~/.openface-seeder \
     --budget 100GB \
     --max-upload 10MB --max-download 25MB \
     --schedule "23:00-07:00=unlimited,07:00-23:00=5MB" \
     --pin Qwen/Qwen3-0.6B-FP8 \
     --min-free-disk 20GB \
     --strategy endangered-first --region global \
     --metrics-addr 127.0.0.1:9090
   ```

5. **可选：配置后台服务与开机自启：**
   - **Linux（`systemd --user`）：** 创建 `~/.config/systemd/user/openface-seeder.service`，设置 `ExecStart=%h/.local/bin/openface-seeder --api https://openface.co --data-dir %h/.openface-seeder --budget 100GB`，再用 `systemctl --user enable --now openface-seeder` 启用并启动。
   - **macOS（`launchd`）：** 创建 `~/Library/LaunchAgents/co.openface.seeder.plist`，设置 `RunAtLoad` 和 `KeepAlive`，再用 `launchctl load -w` 加载。
   - **Windows（CLI 后台做种进程）：** `openface seed on --autostart` 会自动注册无窗口的启动文件夹登录项；若无 Windows 符号链接权限，`seed-hf-cache` 和 `cross-seed` 会自动回退为同卷硬链接（`os.Link`）。

6. **外置硬盘与文件系统（macOS HFS+ / exFAT）：**
   - 为获得最佳性能并在切片下载时最小化磁盘占用，建议使用支持稀疏文件的文件系统（macOS 上的 **APFS**；Linux 上的 **ext4**、**XFS**、**Btrfs** 或 **ZFS**；Windows 上的 **NTFS**）。
   - OpenFace 会自动检测不支持 `SEEK_DATA` 的文件系统（例如 macOS **日志式 HFS+**、**exFAT** 或部分 SMB/FUSE 挂载），并自动回退至基于 `ReadAt` 的分片哈希校验与非 `mmap` 文件 I/O，确保校验正常完成。
   - 但由于 HFS+ 和 exFAT 原生不支持稀疏文件，BitTorrent 对未完成分片的乱序写入仍会在磁盘上补零填充至最高写入偏移。在 macOS 外置 HFS+/exFAT 硬盘上，无需格式化即可通过创建动态 APFS `.sparsebundle` 避免此问题，并将 `--data-dir` 指向挂载后的 APFS 卷：

     ```bash
     hdiutil create -size 500g -type SPARSEBUNDLE -fs APFS -volname OpenFaceData /Volumes/<YourDrive>/openface.sparsebundle
     hdiutil attach /Volumes/<YourDrive>/openface.sparsebundle
     openface-seeder --api https://openface.co --data-dir /Volumes/OpenFaceData --budget 450GB
     ```

---

## 方案 C：零拷贝跨源做种、HF 缓存与下载后做种（不占额外磁盘空间）

1. **通用跨源做种（PirateFace、ModelScope、LM Studio、Ollama、ComfyUI、HF 缓存或 NAS）：**

   ```bash
   # 以只读方式预览本地常用 AI 模型缓存
   openface cross-seed --auto

   # 将通过验证的匹配项注册到后台做种进程（无需额外磁盘空间）
   openface cross-seed --auto --daemon

   # 或将匹配的零拷贝种子直接推送至 qBittorrent / Transmission（暂停并重新校验）
   OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
   OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

   # 或启动本地交互式桌面网页应用（发现模型、扫描本机、做种控制）
   openface ui

   # 回收 ~/.cache/huggingface/hub 中的重复相同权重数据块（默认试运行）
   openface dedupe && openface dedupe --apply
   ```

2. **专为 Hugging Face 缓存做种（添加 `--auto-submit` 可将未索引的公开 HF 仓库加入队列）：**

   ```bash
   openface seed-hf-cache --dry-run
   openface seed-hf-cache --api https://openface.co --out ~/openface-cache-torrents --seed
   ```

   每次运行时请使用相同的 `--out` 目录，里面保存了哈希缓存（`<out>/hash-cache`）和
   已验证分片的记录（`<out>/seed-links/.openface-local-completion`）。这样重启时只需根据路径、inode、大小、mtime 和 ctime
   判断哪些文件有变化并重新读取，无需重读整个缓存。
   `--no-hash-cache` 会忽略这两项记录，从头计算哈希并验证全部内容。

3. **直接下载到 `~/.cache/huggingface/hub`、Ollama、LM Studio、ComfyUI，本地运行或管理本地模型：**

   ```bash
   openface seed on --max-upload 5MB
   openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed
   openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
   openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
   openface pull black-forest-labs/FLUX.2-klein-4B --comfyui
   openface run Qwen/Qwen3-32B-GGUF --vram 24          # 自动挑选量化版本 + 配对 VLM mmproj、校验 SHA-256，并在 127.0.0.1 启动服务
   openface verify ./Qwen3-32B-Q4_K_M.gguf             # 零配置对照签名目录校验本地文件 SHA-256
   openface list                                       # 查看本地已下载与缓存的模型
   openface rm Qwen/Qwen3-32B-GGUF                     # 安全清理回收磁盘空间
   openface pull --verify-hf Qwen/Qwen3-0.6B-FP8       # 在线对照 huggingface.co 核验 SHA-256
   openface pull --dht Qwen/Qwen3-0.6B-FP8             # 无服务器 BEP-44 Mainline DHT 备用通道（不使用 DNS 或 HTTP）
   # 随时停止后台做种：
   openface seed off
   ```

---

## 方案 D：通过监视目录将任务交给外部 BitTorrent 客户端

适用于已运行 qBittorrent、Transmission、Deluge 或 `aria2c` 的主机：

```bash
docker run -d \
  --name openface-seeder \
  --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -v openface_seeder_data:/data \
  -v /path/to/torrent-client/watch:/data/watch \
  -e OPENFACE_API=https://openface.co \
  -e STORAGE_BUDGET=500GB \
  -e ENABLE_P2P=false \
  ghcr.io/openface-ai/openface-seeder:v0.5.0
```

在监视目录模式（`ENABLE_P2P=false`）下，`openface-seeder` 仅在整个归档不超过 `STORAGE_BUDGET` 时才投放对应的 `.torrent` 文件。在外部客户端完成下载并向 Tracker 通告 `left=0` 之前，节点一直将这些归档的状态报告为 `syncing`。

---

## 方案 E：不占磁盘的索引、本地 `HF_ENDPOINT` 与独立镜像

- **流式索引公开的 Hugging Face 仓库（约 64 MB 内存，不写入磁盘；支持并行哈希与断点续传）：**

  ```bash
  openface index-hf --repo Qwen/Qwen3-0.6B-FP8 --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt
  ```

- **按路径前缀为数 TB 数据集的子集建立索引，划分为 `<=250GB` 的分区：**

  ```bash
  openface index-hf \
    --type dataset \
    --repo HuggingFaceFW/fineweb-2 \
    --include-prefix data/eng_Latn/ \
    --subset eng_Latn \
    --max-archive-size 250GB
  ```

- **在本地运行可直接接入的 `HF_ENDPOINT` 代理：**

  ```bash
  openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
  export HF_ENDPOINT=http://127.0.0.1:8081
  ```

- **独立流式核验并追加联合见证签名（需白名单 Ed25519 见证密钥）：**

  ```bash
  openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab
  # 或核验本地权重目录：
  openface co-sign Qwen/Qwen3-0.6B-FP8 --dir ./Qwen--Qwen3-0.6B-FP8 --sign-key witness.key --witness-id my-lab
  ```

- **运行独立的目录和 `.torrent` 镜像（支持无密钥刷新 BEP-44 DHT 记录）：**

  ```bash
  docker run -d --name openface-mirror --restart unless-stopped \
    --security-opt no-new-privileges:true \
    -p 8080:8080 -v openface-mirror:/data \
    -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
    -e OPENFACE_DHT_REPUBLISH=true \
    ghcr.io/openface-ai/openface-api:v0.5.0
  ```

- **协议无关的发现网络与第二阶段多通道分发：** 参阅 [`docs/syndication.md`](../syndication.md) 和 [`docs/ecosystem-activation.md`](../ecosystem-activation.md)，了解已上线的 Mainline DHT `openface:catalog:latest` 目录种子同步（`openface sync --dht`、`/api/v1/dht/catalog`、`/api/v1/snapshot/catalog.torrent`）、[Codeberg 静态目录镜像](https://codeberg.org/openface-ai/openface-catalog-mirror)（`catalog.jsonl.gz`）、[Codeberg 源码镜像](https://codeberg.org/openface-ai/openface)与 Radicle P2P（`rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`）、ActivityPub（`@archive@openface.co`）、ATProto（`did:web`）、JSON Feed 1.1（`/feed.json?org=`）、多顶级域 DNSSEC `TXT`（`_openface.openface.{co,fi,cx}`，全部 `AD=true`）、IPNS（`openface resolve --ipns`）以及 HMAC-SHA256 Webhook。

---

## 部署后的健康检查与管理

- **环境诊断与 NAT 检测：** 运行 `openface doctor`（探测 `openface.co`/`openface.fi`/`openface.cx` 多顶级域容灾、代理与本地 Tor 连通性、`--hf-mirrors`、UDP/HTTPS Tracker、Mainline DHT 引导节点、`openface seed` 端口的 UPnP/NAT 可达性——默认 `6883`，而 `openface-seeder` Docker/NAS 默认为 `6881`——同时检查稀疏文件系统支持与固定 Ed25519 见证公钥）。
- **查看本地贡献、`v0.5.0` 做种仪表板与里程碑（100% 本地）：** 运行 `openface status`（或 `openface status --markdown` / `openface status --json`），或在启用 `--metrics-addr` / `OPENFACE_METRICS_ADDR` 后打开 `http://127.0.0.1:9090/`，查看零 JS 滚动 15 分钟 SVG 上传/下载带宽图、免打扰时段芯片、带安全底线的实际数据卷磁盘用量（`disk_used_bytes`/`disk_total_bytes`/`disk_free_bytes`）、目录快照做种状态，以及 `/api/stats` 和 Prometheus `/metrics`。
- **检查节点日志：** `docker logs --tail 30 openface-seeder`（查找 `starting peer=... budget=...`、`adopted FULL` 或 `adopted SLICES`，以及 `heartbeat synced`，并确认没有反复出现的 HTTP 或权限错误）。
- **查看实时网络统计（含 `partial_slice_repos` 切片覆盖计数）：** `curl -fsSL https://openface.co/api/v1/stats`（独立备用网关 `https://openface.fi/api/v1/stats` 与 `https://openface.cx/api/v1/stats` 同样提供；其中 `partial_slice_repos` 反映由 BEP-47/BEP-52 切片做种节点保护的超大型归档数量）。
- **确认磁盘用量未超出预算：** `df -h`
- **检查 CLI 或二进制文件更新：** `openface update --check`（也可运行 `openface update`，通过 Ed25519 与 SHA-256 校验，并在 GitHub Releases、[Codeberg Releases](https://codeberg.org/openface-ai/openface/releases/tag/v0.5.0) 及 `openface.co`/`openface.fi`/`openface.cx` 之间自动容灾升级）。
- **调整存储预算：** 停止并移除容器，更新 `STORAGE_BUDGET` 后重新创建容器。复用同一个存储卷以保留已验证的数据。
- **停止并移除：** `docker stop openface-seeder && docker rm openface-seeder`（如需删除卷内数据以回收空间，可另行运行 `docker volume rm openface_seeder_data`）。
