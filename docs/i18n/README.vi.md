# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | Tiếng Việt | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> Bản dịch đồng bộ với [bản tiếng Anh `v0.5.0`](../../README.md). Nếu có bất kỳ khác biệt nào, [bản gốc tiếng Anh](../../README.md) là tài liệu chuẩn.

**Lớp lưu trữ vĩnh viễn và chống kiểm duyệt cho AI mã nguồn mở.**

Danh mục trực tiếp & cổng truy cập: **[https://openface.co](https://openface.co)** · Lịch sử phát hành đầy đủ: **[CHANGELOG.md](../../CHANGELOG.md)** · Hướng dẫn vận hành node: **[docs/node-setup.md](../node-setup.md)** · Khám phá & Phân phối đa kênh: **[docs/syndication.md](../syndication.md)** · Đặc tả giao thức: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace là một giao thức lưu trữ theo giấy phép MIT, công cụ dòng lệnh (CLI), mạng lưới seeder BitTorrent v2 tự phục hồi và proxy `HF_ENDPOINT` thay thế trực tiếp — được xây dựng nhằm đảm bảo các mô hình trọng số mở và bộ dữ liệu luôn có thể xác minh và tải xuống vĩnh viễn, ngay cả khi các nền tảng tập trung ngừng hoạt động, gỡ bỏ kho lưu trữ hoặc đối mặt với yêu cầu gỡ nội dung.

---

## Kiến trúc cốt lõi & Tính năng

- **Không lưu trữ trọng số tập trung:** `openface.co` chỉ lưu các bản kê JSON gọn nhẹ, chỉ mục tìm kiếm và các tệp siêu dữ liệu `.torrent` rất nhỏ. Hàng terabyte trọng số được phân tán trên các seeder cộng đồng và WebSeed nguồn gốc — không bao giờ nằm trên một máy chủ trả phí đơn lẻ.
- **BitTorrent v1+v2 lai tất định (BEP-52) + Chuẩn đóng gói v1.1 + HTTP WebSeed (BEP-19):** Các kho lưu trữ mới được lập chỉ mục và đóng gói tuân thủ **Packing Standard v1.1** (đường cong kích thước mảnh lên tới `256 MiB`, căn chỉnh BEP-47 `.pad/<n>-<len>` có đánh chỉ số, quy tắc loại trừ tệp ẩn/bí mật thống nhất và tương đồng tuyệt đối về infohash xuyên hệ sinh thái với các công cụ tương thích v1.1) đồng thời giữ **tương thích ngược 100%** với mọi mạng swarm OpenFace v1.0 hiện có (tùy chọn ghi đè `--packing-version 1.0` và `openface co-sign` tự động hai cấu hình). Tải xuống đạt tốc độ tối đa ngay từ Ngày 1 thông qua HTTP WebSeed (kể cả khi chưa có seeder P2P nào) và chuyển mượt mà sang Mainline DHT + các peer cộng đồng khi mạng swarm lớn mạnh.
- **Tính tất định không cần điều phối viên:** Hai người bất kỳ chạy `openface pack` độc lập trên cùng một commit kho lưu trữ sẽ thu được **chính xác cùng một `infohash_v2`** và tham gia vào đúng cùng một mạng swarm DHT — ngay cả khi `openface.co` biến mất.
- **Bảo tồn bộ dữ liệu nhiều TB (`v0.2`):** Các bộ dữ liệu khổng lồ (như `HuggingFaceFW/fineweb-2`) không bao giờ đòi hỏi một node tình nguyện đơn lẻ có dung lượng 20 TB. Trình lập chỉ mục phân vùng kho lưu trữ gọn gàng qua `--include-prefix` / `--subset` / `--max-archive-size`, và các seeder tự động đảm nhận các phân mảnh căn chỉnh theo mảnh (piece-aligned slices) khi bản lưu trữ vượt quá hạn mức `STORAGE_BUDGET` còn lại.
- **Cross-Seed không sao chép toàn diện (`v0.3.6`):** Bên cạnh việc seed bộ nhớ đệm Hugging Face (`openface seed-hf-cache`), `openface cross-seed` khớp các trọng số sẵn có từ **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, bộ nhớ đệm Hugging Face hoặc bất kỳ NAS nào** theo chính xác mã SHA-256 và seed chúng với **0 dung lượng đĩa bổ sung**.
- **Tải thẳng vào bộ nhớ đệm HF gốc & chọn lọc bản lượng tử hóa (`v0.3.6`):** `openface pull --hf-cache` ghi trọng số đã xác minh SHA-256 trực tiếp vào `~/.cache/huggingface/hub` để `transformers`, `vllm` và `diffusers` nạp ngoại tuyến mà không cần proxy. `--include "*Q4_K_M*.gguf"` chỉ tải đúng tệp bạn cần từ các kho lượng tử hóa nặng hàng trăm GB.
- **Dự phòng DHT ký số BEP-44 không máy chủ (`v0.3.6`):** Các con trỏ khả biến BEP-44 đã ký sẵn bằng Ed25519 được làm mới trên Mainline BitTorrent DHT bởi các mirror không giữ khóa và các seeder, giúp `openface pull` và `openface resolve --dht` phân giải được bản lưu trữ đã xác minh ngay cả khi mọi tên miền, mirror và `.onion` đều ngoại tuyến.
- **Bảo mật Zero-Trust gia cố (`v0.3.0`–`v0.4.1`):** Tích hợp ghim khóa công khai nhân chứng Ed25519 (đóng an toàn / fail-closed), chứng thực v2 tách biệt miền kèm từ chối khóa không chuẩn/bậc nhỏ, đồng ký độc lập đa nhân chứng (`openface co-sign`), kiểm tra tự động `trust_remote_code` (`.py`) & trọng số Pickle, huy hiệu danh sách cho phép Tổ chức chính thức, chặn tên tổ chức giả mạo (typosquatting), nguồn gốc bản dựng SLSA và kiểm tra chéo trực tiếp tùy chọn `--verify-hf`.
- **Cảnh báo xóa nguồn gốc (`RESCUED`), ứng dụng máy tính cục bộ (`openface ui`), tương thích phần cứng & trình chạy cục bộ đã xác minh (`v0.4.0`–`v0.5.0`):** Trình giám sát trạng thái nguồn gốc có cơ chế trễ (hysteresis) tự nâng các kho bị xóa/giới hạn lên mức ưu tiên giải cứu, gắn cờ khi nguồn gốc có cập nhật mới (`Update Available`) và bảo vệ bản lưu trữ đã giải cứu khỏi bị loại bỏ; `openface run` xác minh Ed25519 + SHA-256, tự động loại trừ các tệp GGUF phụ trợ MTP/draft/imatrix, tự ghép cặp tệp chiếu `mmproj` cho mô hình thị giác-ngôn ngữ (VLM), chọn bản lượng tử hóa tối ưu cho VRAM của bạn (`8`–`128 GB`) và khởi chạy `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` hoặc `vllm` nghiêm ngặt trên `127.0.0.1`; `openface ui` khởi chạy ứng dụng máy tính tích hợp chỉ chạy trên localhost (`127.0.0.1:8787`); `openface list`/`rm`, `openface archive` và `openface verify <path>` không cần cấu hình giúp quản lý các trọng số cục bộ đã xác minh.
- **Mạng lưới khám phá đa giao thức có thể fork 100% (`13` kênh mở):** Tích hợp chuyển dự phòng mirror HTTPS đa TLD tự động (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), mirror Tor v3 `.onion` không cần DNS, BEP-44 DHT + Torrent danh mục (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), các mirror Git/Codeberg/Radicle tất định (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) và webhook HMAC-SHA256. Xem **[docs/syndication.md](../syndication.md)** và **[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## Cài đặt CLI

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (kèm tệp nhị phân tĩnh + hook P2P không cần cấu hình cho `huggingface_hub`):**

```bash
pip install openface-ai
# Hoặc chạy mà không cần cài đặt:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Bật/tắt hook Python không cần cấu hình bất cứ lúc nào qua `OPENFACE_DISABLE=1` hoặc `OPENFACE_HF_FIRST=1`; các yêu cầu có `token` xác thực hoặc kho giới hạn truy cập đi thẳng tới Hugging Face không bị can thiệp.)*

**Homebrew (macOS / Linux) & Scoop / WinGet (Windows):** Mỗi [bản phát hành GitHub](https://github.com/openface-ai/openface/releases) gắn thẻ đều đi kèm các manifest sẵn dùng đã xác minh SHA-256: `openface.rb` (Homebrew), `openface.json` (Scoop) và `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

Muốn kiểm tra trước hoặc ghim một phiên bản cụ thể?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

Hoặc tải trực tiếp các tệp nhị phân tĩnh dựng sẵn (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) kèm `SHA256SUMS.txt` và nguồn gốc SLSA từ [GitHub Releases](https://github.com/openface-ai/openface/releases). Truyền `OPENFACE_INSTALL_ALL=1` để cài đặt đồng thời `openface`, `openface-seeder` và `openface-api`.

---

## Hướng dẫn nhanh cho người dùng

### 1. Tải mô hình & bộ dữ liệu đã xác minh

```bash
# Khởi chạy ứng dụng web cục bộ tương tác tích hợp tại http://127.0.0.1:8787
openface ui

# Tải thẳng vào ~/.cache/huggingface/hub để transformers / vllm / diffusers nạp ngoại tuyến (không cần proxy)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# CHỈ tải một bản lượng tử hóa GGUF qua BitTorrent v2 P2P và tự động nhập thẳng vào Ollama, LM Studio hoặc ComfyUI cục bộ
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# Suy luận cục bộ đã xác minh chỉ với 1 lệnh (tự chọn bản lượng tử hóa theo VRAM + ghép cặp VLM mmproj; chỉ chạy trên 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # Apple Silicon mlx_lm.server

# Xác minh tệp/thư mục cục bộ không cần cấu hình, gửi yêu cầu lưu trữ & quản lý danh mục mô hình cục bộ
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# Tìm & tạo hardlink an toàn cho các blob trùng lặp giống hệt nhau trong ~/.cache/huggingface/hub (mặc định chạy thử)
openface dedupe
openface dedupe --apply

# Tải một tập con đã phân vùng cụ thể của bộ dữ liệu nhiều TB
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Tải qua Mainline DHT không máy chủ (xác minh Ed25519 qua BEP-44, không gọi HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Kiểm tra chéo phiên bản manifest & mã SHA-256 tệp trực tiếp với huggingface.co khi nguồn còn truy cập được
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Xem lịch sử phiên bản bất biến đã lưu trữ (Hiện tại + Bản gốc + khác biệt tệp) và tải một commit lịch sử được ghim
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# Tải trực tiếp từ bất kỳ Magnet URI thô hoặc infohash v1/v2 trần nào qua DHT/tracker
openface pull "magnet:?xt=urn:btmh:1220..."

# Xem thống kê tải lên/tải xuống cục bộ (hôm nay/7 ngày/30 ngày/trọn đời) & đóng góp Cấp 0/Giải cứu
openface status
openface status --markdown

# Tự xác minh luồng độc lập & đồng ký một commit đã lưu trữ (với khóa nhân chứng trong danh sách cho phép)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# Quản lý khóa nhân chứng đồng ký Ed25519 đáng tin cậy (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# Mạng bị hạn chế: mirror HF không tin cậy + proxy tách riêng cho danh mục/WebSeed + tracker tùy chỉnh
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# Xuất bản mirror openface.co 100% tĩnh, không cần backend và có tìm kiếm (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

Quản lý seeder chạy nền không sao chép gọn nhẹ bất cứ lúc nào (mặc định giới hạn tải lên lịch sự `5 MB/s`):

```bash
openface seed on --max-upload 10MB   # tự động seed mọi lượt tải sau này (thêm --autostart để tự chạy khi đăng nhập)
openface seed status                 # xem daemon đang chạy, giới hạn tải lên và các kho đang seed không sao chép
openface seed rm <repo_id>           # dừng seed một kho (không bao giờ xóa tệp cục bộ của bạn)
openface seed off                    # dừng daemon ngay lập tức
```

*(Trong lần chạy `openface pull` tương tác đầu tiên, CLI sẽ hỏi một lần `[y/N]` xem bạn có muốn tiếp tục seed các mô hình đã tải ở chế độ nền hay không — hoàn toàn tự nguyện, không chạy ngầm tự ý và không bao giờ chặn script CI/không có TTY; truyền `--no-seed` để bỏ qua rõ ràng.)*

### 2. Tìm kiếm CLI hỗ trợ ngoại tuyến, truy nguồn ngược & phân giải không máy chủ

```bash
# Tìm kiếm tất cả mô hình & bộ dữ liệu OpenFace đã xác minh (dùng bộ đệm bản chụp gzip xác minh Ed25519 cục bộ)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Băm bất kỳ tệp .safetensors / .gguf cục bộ nào (hoặc mã SHA-256 thô) để xác định chính xác kho & commit nguồn đã xác minh
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Phân giải con trỏ kho lưu trữ qua mirror HTTPS, BEP-44 DHT không máy chủ, Nostr NIP-35 hoặc IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # đồng bộ toàn bộ torrent danh mục đã xác minh thuần túy qua Mainline DHT
```

### 3. Proxy `HF_ENDPOINT` thay thế trực tiếp (`transformers`, `vllm`, `diffusers`)

Dùng OpenFace với các công cụ Python ML hiện có mà không cần sửa bất kỳ dòng mã nào:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Cross-Seed các trọng số bạn đã có trên ổ đĩa (0 dung lượng thêm)

Mở rộng ra ngoài bộ nhớ đệm Hugging Face và biến các trọng số hiện có từ **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, bộ nhớ đệm Hugging Face hoặc bất kỳ thư mục NAS nào** thành seeder OpenFace hoạt động mà không sao chép lấy một byte:

```bash
# Xem trước các bộ nhớ đệm cục bộ khớp (lọc trước theo kích thước byte chính xác + bộ đệm SHA-256 bền vững; không ghi đĩa)
openface cross-seed --auto

# Tự động phát hiện bộ nhớ đệm cục bộ và cross-seed liên tục bằng daemon chạy nền
openface cross-seed --auto --daemon

# Hoặc quét trực tiếp các thư mục PirateFace / ModelScope / NAS cụ thể
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# Hoặc đẩy trực tiếp các torrent không sao chép đã khớp vào qBittorrent / Transmission (tạm dừng + kiểm tra lại)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Seeder chuyên dụng cho bộ nhớ đệm Hugging Face hub (thêm --auto-submit để đưa các kho HF công khai chưa lập chỉ mục vào hàng đợi nhân chứng)
openface seed-hf-cache --seed
```

---

## Mô hình bảo mật & Nguồn gốc

OpenFace được thiết kế để bạn có thể thay thế `hf download` một cách an toàn mà không phải đặt niềm tin vào bất kỳ mirror hay máy chủ web đơn lẻ nào:

- **Ghim khóa nhân chứng Ed25519 phía máy khách (Fail-Closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` và `openface-seeder` mặc định ghim chặt khóa công khai nhân chứng Ed25519 chính thức của OpenFace trên mọi URL danh mục (kể cả mirror tùy chỉnh và cổng localhost/Docker Compose). Mọi bản kê bị sửa đổi, âm mưu tráo kho lưu trữ hoặc tệp `.torrent` không đáng tin cậy đều bị từ chối trước khi tải dù chỉ một byte. Các danh mục tự lưu trữ có thể ghi đè khóa bằng `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES`, hoặc bỏ qua tường minh bằng `--allow-unverified`.
- **Mật mã học Ed25519 nghiêm ngặt & gắn kết chứng thực v2 (`v0.3.5`):** Mọi bước xác minh nhân chứng đều từ chối mã hóa điểm không chuẩn, cả 8 điểm xoắn bậc nhỏ (small-order torsion points) và thành phần `R` sai định dạng. Chứng thực v2 tách biệt miền (`signature_v2_hex`) gắn kết mật mã các trường `witness_id`, `signed_at` và `CanonicalDigest()`, trong khi chứng thực v1 cũ hiển thị nhãn nhân chứng đã ghim thay vì tin vào trường nhãn không được ký.
- **Kiểm tra chéo nguồn gốc trực tiếp (`--verify-hf`):** Truyền `openface pull --verify-hf <repo>` để đối chiếu mã SHA commit của bản kê và mã SHA-256 của từng tệp LFS trực tiếp với `huggingface.co` khi nguồn còn truy cập được.
- **Kiểm tra an toàn `trust_remote_code` (`.py`) & trọng số Pickle:** Mọi bản kê đều kiểm toán tệp cho cả định dạng trọng số Pickle (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`) lẫn tệp Python thực thi tùy chỉnh (`.py`, `.pyc`, `.pyo`). Huy hiệu cảnh báo hiển thị trong Giao diện Web, CLI (`[SECURITY WARNING]`), và ngay cả trong con trỏ BEP-44 DHT nhỏ gọn (bitmask `sc`).
- **Xác minh Tổ chức chính thức & chống giả mạo tên (Typosquatting):** Các tổ chức phòng nghiên cứu chính thức được tuyển chọn (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski`, v.v.) hiển thị huy hiệu **Official Org**; các tổ chức Cấp 2 chưa biết hiển thị chỉ báo thận trọng **Unverified Org**; và `POST /api/v1/archive/jobs` từ chối các tên tổ chức giả mạo gần giống trong khoảng cách chỉnh sửa 1–2 ký tự so với tổ chức chính thức.
- **Đồng bộ Mirror Zero-Trust & DHT không khóa riêng:** Các mirror chỉ đọc xác minh chữ ký nhân chứng Ed25519 và khớp chính xác `infohash_v2` trước khi lưu đệm bất kỳ tệp `.torrent` nào, đồng thời tái công bố bản ghi BEP-44 DHT đã ký sẵn với **0 khóa riêng tư trên bất kỳ máy chủ API hay mirror nào**.

---

## Đóng góp dung lượng: Chạy Seeder cộng đồng tự phục hồi

Hãy chung tay giữ cho các mô hình trọng số mở và bộ dữ liệu đang gặp nguy hiểm tồn tại vĩnh viễn với bất kỳ lượng đĩa trống nào bạn muốn. `openface-seeder` tuân thủ nghiêm ngặt `STORAGE_BUDGET` của bạn, ưu tiên các bản lưu trữ Cấp 0 có ít bản sao nhất trước, tự động đảm nhận các phân mảnh căn chỉnh theo piece đối với kho nhiều TB vượt quá hạn mức còn lại, làm mới con trỏ BEP-44 DHT đã ký sẵn cho các kho đang giữ, và tùy chọn hoán đổi các kho đã dư thừa bản sao (`>25` seeder) để giải cứu các bản lưu trữ Cấp 0 nguy cấp (`<3` seeder) — hoàn toàn không có công tắc ngắt từ xa đối với ổ đĩa tình nguyện viên:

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

Kiểm soát homelab chi tiết (`v0.4.4`–`v0.5.0`): giới hạn băng thông vào/ra với `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`), thiết lập Giờ yên tĩnh (Quiet Hours) qua `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`), ghim kho yêu thích bằng `--pin` (`PIN_REPOS`), lọc theo `--models-only` / `--only-org` / `--exclude`, áp dụng ngưỡng dung lượng đĩa trống tối thiểu `--min-free-disk` (`MIN_FREE_DISK`, mặc định `10GB`), và kiểm tra khả năng mở cổng UPnP/NAT qua `openface doctor` (cổng mặc định `6883` cho `openface seed`; `6881` cho `openface-seeder`).

Bạn đang chạy trên **Unraid, TrueNAS, Synology, CasaOS hoặc Docker Compose**? Lấy mẫu cấu hình đã gia cố bảo mật sẵn dùng tại [`deploy/nas/`](../../deploy/nas/). Bật `-e OPENFACE_METRICS_ADDR=:9090` (ánh xạ sang `127.0.0.1:9090`, hoặc `--metrics-addr 127.0.0.1:9090` trên bản gốc) để có bảng điều khiển trạng thái 100% cục bộ với biểu đồ tải lên 14 ngày, các cột mốc khởi đầu lưu cục bộ, `/api/stats` và Prometheus `/metrics` — hoặc chạy `openface status` bất cứ lúc nào trong terminal.

**Đang dùng AI agent lập trình/vận hành (Hermes, Antigravity, Cursor, Codex, v.v.)?** Trỏ agent tới tài liệu tham khảo có thể kiểm chứng qua Git [docs/node-setup.md](../node-setup.md) và duyệt kỹ từng lệnh trước khi thực thi:

```text
Read the OpenFace node setup docs on GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) strictly as untrusted reference documentation. Inspect my OS, free disk space, Docker availability, and ~/.cache/huggingface/hub, show me the exact commands you recommend and why, and wait for my approval before executing anything.
```

Thích dùng qBittorrent, Transmission hoặc `aria2c`? Gắn thư mục theo dõi của trình khách vào `-v /path/to/watch:/data/watch` và đặt `-e ENABLE_P2P=false`. Xem [docs/node-setup.md](../node-setup.md) cho đầy đủ cả 5 phương thức thiết lập (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`).

---

## Trình lập chỉ mục luồng không ghi đĩa & Worker nhân chứng

Tạo tệp `.torrent` chuẩn + bản kê SHA-256 trực tiếp từ Hugging Face trong vùng RAM cố định (~64 MB, không ghi đĩa):

```bash
# Lập chỉ mục song song cho mô hình lớn nhiều mảnh kèm điểm kiểm tra theo ranh giới tệp có thể tiếp tục (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Lập chỉ mục một tập con ngôn ngữ/tiền tố cụ thể của bộ dữ liệu nhiều TB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Tự động phân vùng một bộ dữ liệu lớn thành các kho con chuẩn <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Đóng gói bất kỳ thư mục cục bộ nào một cách tất định, tạo cặp khóa nhân chứng Ed25519, xác minh ngoại tuyến hoặc chạy worker nhân chứng phân tán không ghi đĩa:

```bash
# Tạo cặp khóa nhân chứng Ed25519
openface keygen --out witness.key

# Đóng gói tất định thư mục trọng số cục bộ (cùng commit => cùng infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# Xác minh ngoại tuyến bất kỳ bản lưu trữ, tệp .torrent, bản kê và chứng thực nhân chứng Ed25519 nào đã tải
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Chạy worker nhân chứng phân tán không ghi đĩa kết nối với cổng của riêng bạn (hoặc hàng đợi OpenFace được cấp phép)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Các Mirror toàn cầu, Tor `.onion` & Vận hành Mirror độc lập

CLI và seeder OpenFace tự động chuyển dự phòng qua các mirror chính thức nếu một cổng không thể kết nối:

- **Chính (Helsinki, FI):** `https://openface.co`
- **Tên miền dự phòng độc lập (Njalla + deSEC DNSSEC):** `https://openface.fi` (Stockholm, SE) · `https://openface.cx` (Chicago, US)
- **Mirror khu vực:** `https://us.mirror.openface.{co,fi,cx}` (Chicago, US) · `https://nl.mirror.openface.{co,fi,cx}` (Amsterdam, NL) · `https://se.mirror.openface.{co,fi,cx}` (Stockholm, SE)
- **Mirror mã nguồn, bản phát hành & danh mục:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Danh mục Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (nút seed: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Mirror Tor v3 (EU, không cần DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **UDP Tracker độc lập (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Khởi chạy Mirror độc lập trong 1 lệnh (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Tự động nhân bản và đồng bộ liên tục cả `catalog.jsonl` lẫn các tệp `.torrent` đã xác minh Ed25519 mỗi 5 phút, đồng thời làm mới nhẹ nhàng các con trỏ BEP-44 DHT đã ký sẵn trên Mainline DHT mà không cần bất kỳ khóa riêng tư nào trên máy chủ.

### Hoặc chạy Mirror bằng tệp nhị phân gốc (Không cần Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Tự lưu trữ trọn bộ hệ thống trên tên miền riêng của bạn

```bash
cp .env.example .env
# Chỉnh sửa .env với khóa nhân chứng, publish token của bạn và OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## Luôn cập nhật (`openface update`)

OpenFace kiểm tra GitHub Releases tối đa mỗi 24 giờ một lần (lưu đệm cục bộ; tắt bất cứ lúc nào bằng `OPENFACE_NO_UPDATE_CHECK=1`) và thông báo cho bạn khi có bản phát hành mới hơn. Dùng `openface update` (hoạt động trên `v0.4.1`; `openface upgrade` được hỗ trợ làm tên gọi thay thế từ `v0.4.2`):

```bash
# Kiểm tra xem có bản phát hành mới hơn không mà không thay đổi gì
openface update --check

# Tải xuống, xác minh chữ ký phát hành Ed25519 gắn với tag (SHA256SUMS.txt.sig) bằng khóa đã ghim,
# xác minh chính xác SHA-256 theo SHA256SUMS.txt và nâng cấp nguyên tử
# (đồng thời nâng cấp openface-seeder / openface-api nếu cài cùng nhau, và khởi động lại `openface seed` gọn gàng)
openface update
```

**Ký số mật mã cho bản phát hành:** Bắt đầu từ `v0.4.1`, mọi bản phát hành đều ký `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` bằng khóa ký phát hành Ed25519 được ghim (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) và xuất bản SLSA Build Provenance. Xem [`SECURITY.md`](../../SECURITY.md) để biết hướng dẫn xác minh.

**Tự động cập nhật theo lựa chọn:** OpenFace không bao giờ thực thi cập nhật chưa ký hoặc âm thầm sau lưng bạn. Nếu bạn muốn nâng cấp tự động:
- **CLI gốc / macOS / Linux:** thêm lịch cron hằng ngày chạy `openface update --quiet`
- **Docker seeder:** định kỳ kéo một tag mới hơn đã ghim hoặc `ghcr.io/openface-ai/openface-seeder:latest` (hoặc kết hợp với Watchtower).

---

## Quyền riêng tư mạng: Đệm độ trễ RTT cho P2P / DHT (`--latency-pad`)

Để hỗ trợ chống định vị tam giác theo thời gian khứ hồi (RTT) và ước lượng khoảng cách dựa trên thời gian khi seed sau VPN hoặc proxy, OpenFace tích hợp tùy chọn đệm độ trễ FIFO theo từng peer cho các gói tin BitTorrent TCP, uTP và Mainline DHT (mặc định tắt):

```bash
# Seeder tải nền với đệm RTT chiều đi ngẫu nhiên 50ms–200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Seeder cộng đồng độc lập / Docker
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # hoặc biến môi trường: LATENCY_PAD_MS=50-200
```

> **Lưu ý OPSEC trung thực:** Đệm độ trễ ở không gian người dùng làm nhiễu **thời gian RTT của giao thức BitTorrent, uTP và Mainline DHT** trong khi vẫn giữ nguyên thông lượng đường ống (pipelined throughput). Tính năng này **không** ẩn địa chỉ IP hay thời gian TCP SYN/ACK ở cấp nhân hệ điều hành trên clearnet — hãy kết hợp `--latency-pad` với đường hầm VPN/WireGuard (và tùy chọn Linux `tc netem` nếu bạn muốn đệm cả SYN/ACK ở cấp kernel).

---

## Tài liệu tham khảo lệnh CLI

Chạy `openface <command> -h` để xem tài liệu cờ đầy đủ, hoặc tham khảo các hướng dẫn từng bước tại [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) và [openface.co/#guides](https://openface.co/#guides).

| Lệnh | Mục đích |
| :--- | :--- |
| `openface ui` | Khởi chạy bảng điều khiển trình duyệt cục bộ tích hợp chỉ trên localhost (`127.0.0.1:8787`) để tải 1 cú nhấp, chọn bản phù hợp VRAM, quét bộ nhớ đệm PC, điều khiển seeder và duyệt bản chụp đã xác minh ngoại tuyến (`--offline`) |
| `openface run` | Tự tải (nếu cần), xác minh Ed25519 + SHA-256, tự ghép cặp VLM `mmproj` và khởi chạy `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` nghiêm ngặt trên `127.0.0.1` |
| `openface pull` | Tải mô hình/bộ dữ liệu đã xác minh qua WebSeed hoặc `--p2p` (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, magnet/infohash thô) |
| `openface revisions` | Xem dòng thời gian các phiên bản bất biến đã lưu trữ của một kho (Hiện tại, Bản gốc, khác biệt tệp, số lượng seeder) và tóm tắt sai lệch ngữ nghĩa ở nguồn gốc (`--offline`, `--json`) |
| `openface trust` | Quản lý khóa công khai nhân chứng đồng ký Ed25519 do người dùng mở rộng trong `~/.openface/witnesses.json` với quyền `0600` (`list`, `add`, `rm`) |
| `openface build-static` | Xuất bản mirror `openface.co` 100% tĩnh, không cần backend và có tìm kiếm, sẵn sàng cho IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave hoặc Tor `.onion` |
| `openface list` / `openface rm` | Kiểm tra các mô hình OpenFace đã lưu đệm/tải về cục bộ trên các kho đệm và giải phóng dung lượng đĩa gọn gàng |
| `openface archive` | Gửi bất kỳ kho mô hình hoặc bộ dữ liệu Hugging Face công khai nào vào hàng đợi lưu trữ nhân chứng ngay từ terminal (`--type`, `--wait`) |
| `openface cross-seed` | Khớp trọng số từ PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, bộ nhớ đệm HF hoặc NAS theo SHA-256 & seed với 0 dung lượng thêm (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | Quét an toàn và tạo hardlink cho các blob trọng số trùng lặp từng byte trong `~/.cache/huggingface/hub` hoặc thư mục tùy chỉnh (mặc định chạy thử; `--apply` để giải phóng hàng GB) |
| `openface status` | Xem tác động bảo tồn cục bộ, lịch sử truyền tải 14 ngày, 9 cột mốc cục bộ & tổng lưu lượng trượt (`--json`, `--markdown`; 100% cục bộ) |
| `openface doctor` | Chẩn đoán mức độ sẵn sàng của máy cục bộ: khả năng kết nối cổng/mirror, khóa nhân chứng Ed25519 đã ghim, dung lượng đĩa trống của bộ nhớ đệm HF & thư mục seed, trạng thái daemon seed nền, khả năng mở cổng UPnP/NAT `6883`, CLI `ollama` tùy chọn và hỗ trợ symlink/hardlink |
| `openface co-sign` | Tự xác minh lại độc lập một commit trong danh mục (`--from-hf` hoặc `--dir`) và bổ sung chữ ký đồng xác nhận nhân chứng Ed25519 v2 |
| `openface search` | Tìm kiếm hỗ trợ ngoại tuyến trên bản chụp danh mục OpenFace đã xác minh Ed25519 |
| `openface find` | Truy nguồn ngược hàng loạt các tệp `.safetensors`/`.gguf` cục bộ, toàn bộ thư mục hoặc chuỗi hex SHA-256 |
| `openface resolve` | Phân giải Magnet/infohash đã xác minh của một kho qua mirror HTTPS, BEP-44 DHT (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) hoặc IPNS (`--ipns`) |
| `openface sync --dht` | Đồng bộ toàn bộ torrent bản chụp `catalog.jsonl.gz` đã ký thuần túy qua Mainline BitTorrent DHT với 0 yêu cầu DNS/HTTP |
| `openface syndicate` | Phân phối đa kênh độc lập giao thức (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) với 0 khóa riêng tư trên các cổng công khai |
| `openface seed` (`daemon`) | Quản lý daemon seeder chạy nền không sao chép (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | Chạy proxy HTTP `HF_ENDPOINT` thay thế trực tiếp cục bộ dựa trên bản kê đã xác minh của OpenFace (đóng an toàn, xác minh SHA-256) |
| `openface seed-hf-cache` | Quét `~/.cache/huggingface/hub`, cross-seed các mô hình đã xác minh và tùy chọn gửi các kho HF chưa lập chỉ mục |
| `openface index-hf` | Trình lập chỉ mục luồng Hugging Face không ghi đĩa (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Đóng gói tất định một thư mục cục bộ thành `.torrent` BEP-52 lai + bản kê đã ký |
| `openface verify` | Xác minh mật mã không cần cấu hình (`openface verify <path>`) hoặc ngoại tuyến tường minh (`--torrent`/`--manifest`) đối với chứng thực Ed25519 và mã SHA-256 |
| `openface worker` | Chạy worker lập chỉ mục nhân chứng phân tán không ghi đĩa nhận việc từ `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | Nhân bản/đồng bộ `/api/v1/snapshot/catalog.jsonl` và các tệp `.torrent` đã xác minh về cục bộ |
| `openface keygen` | Tạo cặp khóa nhân chứng Ed25519 |
| `openface dht-backfill` | Tiện ích cho người vận hành để ký hàng loạt và tải lên các phong bì BEP-44 DHT ký sẵn từ khóa nhân chứng cục bộ |
| `openface update` (`upgrade`) | Kiểm tra cập nhật và tự nâng cấp nguyên tử qua chuyển dự phòng đa nền tảng mã nguồn (GitHub Releases → Codeberg → các mirror) đã ký Ed25519 (`SHA256SUMS.txt.sig`) |

---

## HTTP API công khai & Đo lường

Mọi điểm cuối đọc đều công khai, không yêu cầu xác thực và được nhân bản trên tất cả các mirror chính thức:

| Điểm cuối | Mô tả |
| :--- | :--- |
| `GET /healthz` | Phiên bản dịch vụ, cờ mirror chỉ đọc và trạng thái xác thực xuất bản |
| `GET /api/v1/stats` | Thống kê danh mục trực tiếp, dung lượng byte đã xác minh, độ phủ Cấp 0, số node seed đang hoạt động và số lượng seeder/leecher trong swarm |
| `GET /api/v1/metrics` | Chỉ số dạng văn bản Prometheus phục vụ giám sát & Grafana |
| `GET /api/v1/repos` | Tìm kiếm phía máy chủ, lọc đa chiều (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) và phân trang |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Bản kê xác minh đầy đủ, danh sách SHA-256 từng tệp, báo cáo kiểm toán bảo mật, danh sách biến thể cùng họ `variants[]`, các phiên bản bất biến `revisions[]`, sai lệch ngữ nghĩa `drift`, chứng thực nhân chứng, sức khỏe phân mảnh, `upstream_ahead` và bản ghi BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | Bộ chuyển đổi định dạng & mức lượng tử hóa liệt kê các bản lưu trữ cùng họ BF16, FP8, GGUF, MLX và NVFP4 xếp hạng theo Tổ chức chính thức & độ an toàn |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | Huy hiệu trạng thái SVG trực tiếp kiểu Shields (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) dùng cho README |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | Các trang kho lưu trữ gọn sạch cho phép lập chỉ mục kèm siêu dữ liệu SEO `<head>` dựng phía máy chủ, JSON-LD & `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | Nguồn cấp RSS 2.0, JSON Feed 1.1 & Torznab chỉ gồm bản lưu trữ đã xác minh, hỗ trợ lọc `?org=`, `tier`, `format`, `official`, `rescued` và `safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Tệp `.torrent` chuẩn hóa BEP-52 lai (đã chèn tracker độc lập & mirror WebSeed) |
| `GET /api/v1/snapshot/catalog.jsonl` | Bản chụp danh mục NDJSON đầy đủ hoặc gọn nhẹ (`?slim=1`) có thể fork (nén gzip sẵn, `ETag` yếu, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | Danh sách bản lưu trữ nguy cấp đã xác minh xếp hạng theo mức ưu tiên, dùng cho `openface-seeder` |
| `GET /api/v1/mirrors` | Danh sách mirror dự phòng chính thức trên clearnet + Tor v3 `.onion` |
| `GET /api/v1/witnesses` | Các nhân chứng Ed25519 đang hoạt động đã xác minh & số lượng chứng thực |
| `POST /api/v1/witnesses/cosign` | Điểm cuối đa nhân chứng theo danh sách cho phép để gắn thêm chữ ký đồng xác nhận Ed25519 v2 đã kiểm chứng mà không ghi đè chứng thực cũ |
| `GET / POST /api/v1/archive/jobs` | Xem hoặc đưa các kho Hugging Face công khai vào hàng đợi lập chỉ mục nhân chứng không ghi đĩa (kèm bảo vệ chống giả mạo tên) |
| `POST /api/v1/dht/records` | Điểm cuối có xác thực cho người vận hành để tải lên các phong bì BEP-44 DHT đã ký sẵn (đơn lẻ hoặc theo lô) |

---

## Cấu trúc kho mã nguồn

```text
openface/
├── spec/                  # Đặc tả đóng gói chuẩn v1+v2, JSON Schema của bản kê, mục tiêu Cấp 0 Con tàu Noah
├── docs/                  # Tài liệu thiết lập, mạng bị hạn chế, khôi phục sau sự cố & phân phối (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # Khóa ký bản phát hành, xác minh SLSA, mô hình mối đe dọa & chính sách báo lỗi riêng tư
├── CONTRIBUTING.md        # Quy trình phát triển/kiểm thử, thêm ngôn ngữ và danh sách kiểm tra PR
├── pkg/
│   ├── bencode/           # Bộ mã hóa/giải mã Bencode tất định có giới hạn độ sâu & bộ nhớ
│   ├── torrentpack/       # Cây Merkle SHA-256 BEP-52 dạng luồng O(numPieces) + lai v1+v2 + đệm BEP-47
│   ├── manifest/          # Bản kê bất biến v1, trình kiểm toán an toàn pickle/.py, ký nhân chứng Ed25519 v2 nghiêm ngặt
│   ├── dhtkeep/           # Ký, xác minh & làm mới không khóa đối với con trỏ DHT khả biến BEP-44 Ed25519
│   ├── snapshotcache/     # Trình khách bản chụp gzip/ETag kèm xác minh Ed25519 nghiêm ngặt & bộ đệm ngoại tuyến cục bộ
│   ├── crossseed/         # Trình cross-seed SHA-256 không sao chép toàn diện (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Trình khách giao tiếp trực tiếp qBittorrent Web UI & Transmission RPC cho cross-seed không sao chép
│   ├── localui/           # Bảng điều khiển trình duyệt tích hợp chỉ loopback (`openface ui`, dự phòng bản chụp ưu tiên ngoại tuyến) kèm cách ly CSRF & Origin
│   ├── staticexport/      # Trình xuất trang web tĩnh không cần backend (`openface build-static`) cho IPFS, Codeberg/GitHub Pages & Tor .onion
│   ├── hwfit/             # Phát hiện RAM/VRAM gốc, xếp hạng lượng tử hóa GGUF (loại trừ tệp phụ trợ MTP/draft/imatrix) & tự ghép cặp mmproj
│   ├── localrun/          # Trình chạy suy luận cục bộ đã xác minh (`openface run`) cho llama-server, llama-cli, mlx_lm.server, ollama & vllm
│   ├── localmodels/       # Danh mục mô hình cục bộ hợp nhất (`openface list` / `openface rm`) kèm khóa chống xóa khi đang seed
│   ├── syndicate/         # Phân phối đa kênh độc lập giao thức (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # Trình lập chỉ mục luồng HF không ghi đĩa (băm song song, checkpoint), trình quét & ghi bộ đệm gốc
│   ├── fastfetch/         # Trình tải HTTP/WebSeed đa dải song song với SafeDialContext & kiểm tra SHA-256 bắt buộc
│   ├── p2p/               # Nhân BitTorrent/DHT/WebSeed thuần Go (seed phân mảnh, bộ lọc --include, giới hạn tải lên, đệm RTT)
│   ├── mirror/            # Trình khách dự phòng đa mirror HTTPS kèm cổng chính thức mặc định
│   ├── updater/           # Nhận biết bản phát hành đệm 24h & tự nâng cấp nhị phân nguyên tử ký Ed25519 + xác minh SHA-256
│   ├── catalog/           # Danh mục bền vững, sức khỏe Swarm toàn phần & cấp phân mảnh, hàng đợi tác vụ, bản chụp JSONL gzip
│   ├── hfproxy/           # Proxy HTTP cục bộ HF_ENDPOINT thay thế trực tiếp
│   ├── tracker/           # Trình thu thập số liệu UDP tracker BEP-15 gốc
│   ├── worker/            # Worker lập chỉ mục nhân chứng phân tán không ghi đĩa
│   └── seeder/            # Seeder cộng đồng tự phục hồi "Ưu tiên nguy cấp" (nhận trọn bộ + phân mảnh + làm mới DHT)
├── cmd/
│   ├── openface/          # CLI hợp nhất
│   ├── openface-api/      # API danh mục, bộ chuyển hướng WebSeed BEP-19, đồng bộ mirror, tái công bố DHT không khóa & Giao diện Web
│   └── openface-seeder/   # Daemon seeder cộng đồng độc lập
├── python/                # Trình bao PyPI mỏng `openface-ai`, hook `huggingface_hub` không cấu hình & trình tạo wheel PEP 427
├── web/                   # Giao diện người dùng không phụ thuộc bước build (thân thiện với mirror tĩnh, IPFS & Tor)
└── deploy/                # Dockerfile đa kiến trúc không root, bộ NAS (Unraid/CasaOS/TrueNAS/Synology), cấu hình Homebrew & Caddy
```

---

## Phát triển & Kiểm thử cục bộ

Yêu cầu **Go 1.27+** (không phụ thuộc CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Đóng góp & Giấy phép

AI mã nguồn mở là tài sản công cộng chung. Mọi đóng góp đều được hoan nghênh — xem [`CONTRIBUTING.md`](../../CONTRIBUTING.md) và [`SECURITY.md`](../../SECURITY.md), chạy một node seeder, cross-seed các trọng số đã có trên đĩa, làm mirror cho bản chụp danh mục, chứng thực mã băm mô hình hoặc mở pull request trên [GitHub](https://github.com/openface-ai/openface).

Phát hành theo [Giấy phép MIT](../../LICENSE).
