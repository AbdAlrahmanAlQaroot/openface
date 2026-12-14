# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | Bahasa Indonesia | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> Terjemahan ini disinkronkan dari [versi bahasa Inggris `v0.4.1`](../../README.md). Jika terdapat perbedaan, [versi bahasa Inggris](../../README.md) menjadi acuan utama.

**Lapisan pengarsipan permanen dan tahan sensor untuk AI sumber terbuka.**

Katalog & gateway langsung: **[https://openface.co](https://openface.co)** · Riwayat Rilis Lengkap: **[CHANGELOG.md](../../CHANGELOG.md)** · Panduan Operator: **[docs/node-setup.md](../node-setup.md)** · Spesifikasi Protokol: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace adalah protokol pengarsipan berlisensi MIT, CLI, jaringan seeder BitTorrent v2 dengan pemulihan otomatis, dan proxy `HF_ENDPOINT` siap pakai yang dibangun untuk menjamin model bobot terbuka dan dataset tetap dapat diverifikasi serta diunduh secara permanen—bahkan jika hub terpusat luring, menghapus repositori, atau terkena permintaan penghapusan konten.

---

## Arsitektur Inti & Fitur

- **Tanpa Penyimpanan Bobot Terpusat:** `openface.co` hanya menyimpan manifes JSON ringan, indeks pencarian, dan berkas metadata `.torrent` berukuran kecil. Bobot berukuran multi-terabyte tersebar di seluruh seeder komunitas dan WebSeed upstream—tidak pernah bertumpu pada satu server berbayar.
- **BitTorrent Hibrida Deterministik v1+v2 (BEP-52) + HTTP WebSeed (BEP-19):** Setiap commit repositori dikemas secara kanonis dengan berkas yang sejajar piece (BEP-47) dan pohon Merkle SHA-256 per berkas. Unduhan langsung berjalan dengan kecepatan penuh sejak Hari ke-1 melalui HTTP WebSeed (bahkan saat belum ada seeder P2P) dan beralih mulus ke Mainline DHT + peer komunitas seiring bertumbuhnya swarm.
- **Determinisme Tanpa Koordinator:** Dua orang mana pun yang menjalankan `openface pack` pada commit repositori yang sama akan menghasilkan **`infohash_v2` yang persis sama** secara independen dan bergabung ke swarm DHT yang sama—bahkan jika `openface.co` menghilang.
- **Kelangsungan Dataset Multi-TB (`v0.2`):** Dataset raksasa (seperti `HuggingFaceFW/fineweb-2`) tidak pernah menuntut satu node sukarelawan berkapasitas 20 TB. Pengindeks mempartisi repositori secara rapi menggunakan `--include-prefix` / `--subset` / `--max-archive-size`, dan seeder otomatis mengadopsi irisan sejajar piece ketika suatu arsip melampaui sisa `STORAGE_BUDGET`.
- **Cross-Seeding Universal Tanpa Salin (`v0.3.6`):** Melengkapi seeding cache Hugging Face (`openface seed-hf-cache`), `openface cross-seed` mencocokkan bobot dari **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, Cache Hugging Face, atau NAS mana pun** berdasarkan SHA-256 persis dan melakukan seeding dengan **0 ruang disk tambahan**.
- **Unduhan Langsung ke Cache HF Native & Quant Selektif (`v0.3.6`):** `openface pull --hf-cache` menulis bobot terverifikasi SHA-256 langsung ke `~/.cache/huggingface/hub` agar `transformers`, `vllm`, dan `diffusers` memuat secara luring tanpa proxy. `--include "*Q4_K_M*.gguf"` hanya menarik berkas persis yang Anda inginkan dari repositori quant berukuran ratusan GB.
- **Fallback DHT BEP-44 Bertanda Tangan Tanpa Server (`v0.3.6`):** Penunjuk mutabel BEP-44 prapenandatanganan Ed25519 yang diperbarui di seluruh Mainline BitTorrent DHT oleh mirror tanpa kunci dan seeder memastikan `openface pull` dan `openface resolve --dht` tetap dapat menyelesaikan arsip terverifikasi meski semua domain, mirror, dan `.onion` luring.
- **Keamanan Zero-Trust yang Diperkeras (`v0.3.0`–`v0.4.1`):** Penyematan kunci publik saksi Ed25519 bawaan (fail-closed), atestasi v2 dengan pemisahan domain beserta penolakan kunci non-kanonis/orde kecil, co-signing multi-saksi independen (`openface co-sign`), audit otomatis `trust_remote_code` (`.py`) & bobot Pickle, lencana daftar izin Organisasi Resmi, penolakan typosquatting, provenans build SLSA, serta pemeriksaan silang langsung opsional `--verify-hf`.
- **Pemantau Penghapusan Upstream (`RESCUED`), Aplikasi Desktop Lokal (`openface ui`) & Analitik Lokal (`v0.4.0`–`v0.4.1`):** Pemantau ketersediaan upstream berpelindung histeresis mempromosikan repositori yang dihapus atau dibatasi ke prioritas penyelamatan, melindunginya dari penghapusan otomatis, dan langsung mengalihkan `openface pull` ke BitTorrent P2P; `openface ui` meluncurkan aplikasi desktop khusus localhost (`127.0.0.1:8787`) untuk unduhan GGUF/Ollama 1 klik, pemindaian cache PC, dan kontrol seeder; `openface status` serta `--metrics-addr` opsional menyajikan telemetri transfer harian/7h/30h/seumur hidup 100% lokal tanpa pelacakan terpusat.
- **Jaringan Multi-Mirror 100% Dapat Di-fork:** Failover mirror HTTPS otomatis bawaan (`openface.co`, `us`, `nl`, `se` — termasuk failover blokir hukum/geografis HTTP `451`/`403`), mirror Tor v3 `.onion` Uni Eropa tanpa DNS, tracker UDP BEP-15 khusus, serta snapshot katalog terkompresi gzip dengan cache ETag di [`/api/v1/snapshot/catalog.jsonl`](https://openface.co/api/v1/snapshot/catalog.jsonl).

---

## Pasang CLI

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (biner statis bawaan + hook P2P `huggingface_hub` tanpa konfigurasi):**

```bash
pip install openface-ai
# Atau jalankan tanpa memasang:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Alihkan atau matikan hook Python tanpa konfigurasi kapan saja lewat `OPENFACE_DISABLE=1` atau `OPENFACE_HF_FIRST=1`; permintaan repositori terbatas dengan `token` autentikasi diteruskan langsung ke Hugging Face tanpa diubah.)*

**Homebrew (macOS / Linux) & Scoop / WinGet (Windows):** Setiap [GitHub Release](https://github.com/openface-ai/openface/releases) bertag menyertakan manifes siap pakai terverifikasi SHA-256: `openface.rb` (Homebrew), `openface.json` (Scoop), dan `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

Ingin memeriksa skrip atau mengunci versi tertentu terlebih dahulu?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.4.3/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.4.3 sh install.sh
```

Atau unduh biner statis siap pakai (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) lengkap dengan `SHA256SUMS.txt` dan provenans SLSA dari [GitHub Releases](https://github.com/openface-ai/openface/releases). Berikan `OPENFACE_INSTALL_ALL=1` untuk memasang `openface`, `openface-seeder`, dan `openface-api` sekaligus.

---

## Panduan Cepat Pengguna

### 1. Unduh Model & Dataset Terverifikasi

```bash
# Luncurkan aplikasi web desktop lokal interaktif bawaan di http://127.0.0.1:8787
openface ui

# Unduh langsung ke ~/.cache/huggingface/hub agar transformers / vllm / diffusers memuat secara luring (tanpa proxy)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# Unduh HANYA satu quant GGUF lewat BitTorrent v2 P2P lalu impor otomatis ke Ollama lokal
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama bartowski/Qwen3-32B-GGUF

# Temukan & buat hardlink secara aman untuk blob identik duplikat di ~/.cache/huggingface/hub (uji coba secara bawaan)
openface dedupe
openface dedupe --apply

# Unduh subset terpartisi tertentu dari dataset multi-TB
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Unduhan Mainline DHT tanpa server (terverifikasi Ed25519 via BEP-44, tanpa panggilan HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Periksa silang revisi manifes & SHA-256 berkas secara langsung ke huggingface.co saat upstream dapat diakses
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Unduh langsung dari URI magnet mentah atau infohash v1/v2 murni lewat DHT/tracker
openface pull "magnet:?xt=urn:btmh:1220..."

# Periksa statistik unggah/unduh lokal Anda (hari ini/7h/30h/seumur hidup) & dampak Tier-0/Rescued
openface status
openface status --markdown

# Verifikasi streaming & tanda tangani bersama commit terarsip secara independen (kunci saksi dalam daftar izin)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab
```

Kelola seeder latar belakang tanpa salin yang ringan kapan saja (batas unggah bawaan yang sopan `5 MB/s`):

```bash
openface seed on --max-upload 10MB   # auto-seed setiap unduhan berikutnya (tambahkan --autostart untuk jalan saat login)
openface seed status                 # lihat daemon yang berjalan, batas unggah, dan repo yang di-seed tanpa salin
openface seed rm <repo_id>           # hentikan seeding satu repo (tidak pernah menghapus berkas lokal Anda)
openface seed off                    # hentikan daemon seketika
```

*(Pada `openface pull` interaktif pertama Anda, CLI menanyakan sekali `[y/N]` apakah Anda ingin tetap melakukan seeding model yang diunduh di latar belakang—sepenuhnya opt-in, tidak pernah diam-diam, dan tidak pernah menghambat skrip CI/non-TTY; berikan `--no-seed` untuk melewatinya secara eksplisit.)*

### 2. Pencarian CLI Berkemampuan Luring, Provenans Balik & Resolusi Tanpa Server

```bash
# Cari semua model & dataset OpenFace terverifikasi (memakai cache snapshot gzip lokal terverifikasi Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Hitung hash berkas lokal .safetensors / .gguf (atau SHA-256 mentah) untuk mengenali repo & commit upstream terverifikasi
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Selesaikan penunjuk repo via mirror HTTPS atau murni melalui BEP-44 Mainline DHT tanpa server
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
```

### 3. Proxy `HF_ENDPOINT` Siap Pakai (`transformers`, `vllm`, `diffusers`)

Gunakan OpenFace bersama perangkat ML Python yang sudah ada tanpa mengubah satu baris kode pun:

```bash
openface serve --addr 127.0.0.1:8081 --catalog https://openface.co
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Cross-Seed Bobot yang Sudah Ada di Disk Anda (0 Disk Tambahan)

Perluas melampaui cache Hugging Face dan ubah bobot yang sudah ada dari **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, Cache Hugging Face, atau folder NAS mana pun** menjadi seeder aktif OpenFace tanpa menyalin satu byte pun:

```bash
# Pratinjau cache lokal yang cocok (filter awal ukuran byte persis + cache SHA-256 persisten; tanpa tulis)
openface cross-seed --auto

# Temukan cache lokal secara otomatis lalu lakukan cross-seed berkelanjutan di daemon latar belakang
openface cross-seed --auto --daemon

# Atau pindai direktori PirateFace / ModelScope / NAS tertentu secara langsung
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# Atau kirim torrent tanpa salin yang cocok langsung ke qBittorrent / Transmission (jeda + cek ulang)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Seeder khusus cache Hugging Face hub (tambahkan --auto-submit untuk mengantrekan repo publik HF yang belum terindeks)
openface seed-hf-cache --seed
```

---

## Model Keamanan & Provenans

OpenFace dirancang agar Anda dapat menggantikan `hf download` secara aman tanpa harus mempercayai satu pun mirror atau host web:

- **Penyematan Saksi Ed25519 di Sisi Klien (Fail-Closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui`, dan `openface-seeder` menyematkan kunci publik saksi Ed25519 resmi OpenFace secara fail-closed di semua URL katalog secara bawaan (termasuk mirror kustom dan gateway localhost/Docker Compose). Setiap manifes yang dimanipulasi, upaya penukaran repo, atau `.torrent` tidak tepercaya langsung ditolak sebelum mengunduh satu byte pun. Katalog yang dihosting mandiri dapat menimpa kunci lewat `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES`, atau melewatinya secara eksplisit dengan `--allow-unverified`.
- **Kriptografi Ed25519 Ketat & Pengikatan Atestasi v2 (`v0.3.5`):** Semua verifikasi saksi menolak penyandian titik non-kanonis, seluruh 8 titik torsi orde kecil, serta komponen `R` yang cacat. Atestasi v2 terpisah domain (`signature_v2_hex`) mengikat secara kriptografis `witness_id`, `signed_at`, dan `CanonicalDigest()`, sementara atestasi v1 lama menampilkan label saksi yang disematkan alih-alih mempercayai kolom label tanpa tanda tangan.
- **Pemeriksaan Silang Upstream Langsung (`--verify-hf`):** Jalankan `openface pull --verify-hf <repo>` untuk memeriksa silang commit SHA manifes dan SHA-256 setiap berkas LFS secara langsung terhadap `huggingface.co` selama upstream masih dapat dijangkau.
- **Audit Keamanan `trust_remote_code` (`.py`) & Bobot Pickle:** Setiap manifes mengaudit berkas untuk format bobot Pickle (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`) maupun berkas eksekusi Python kustom (`.py`, `.pyc`, `.pyo`). Lencana peringatan tampil di Web UI, CLI (`[SECURITY WARNING]`), hingga penunjuk DHT BEP-44 ringkas (bitmask `sc`).
- **Verifikasi Organisasi Resmi & Perlindungan Typosquatting:** Organisasi lab resmi terkurasi (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski`, dll.) menampilkan lencana **Official Org**, organisasi Tier-2 tidak dikenal menampilkan indikator kewaspadaan **Unverified Org**, dan `POST /api/v1/archive/jobs` menolak nama organisasi tiruan (typosquatting) dalam jarak edit 1–2 dari organisasi resmi.
- **Sinkronisasi Mirror Zero-Trust & DHT Tanpa Kunci:** Mirror hanya-baca memverifikasi tanda tangan saksi Ed25519 dan kecocokan persis `infohash_v2` sebelum menyimpan cache blob `.torrent`, serta menerbitkan ulang catatan DHT BEP-44 prapenandatanganan dengan **nol kunci privat di server API atau mirror mana pun**.

---

## Sumbangkan Penyimpanan: Jalankan Seeder Komunitas Pemulihan Otomatis

Bantu menjaga model bobot terbuka dan dataset yang terancam tetap hidup secara permanen dengan ruang disk luang berapa pun pilihan Anda. `openface-seeder` menegakkan batas ketat `STORAGE_BUDGET` Anda, memprioritaskan arsip Tier-0 dengan replikasi paling sedikit terlebih dahulu, otomatis mengadopsi irisan sejajar piece untuk arsip multi-TB yang melebihi sisa anggaran, memperbarui penunjuk DHT BEP-44 prapenandatanganan untuk repo yang diadopsi, dan secara opsional menukar repo yang sudah berlebih replikasinya (`>25` seeder) demi menyelamatkan arsip Tier-0 yang terancam (`<3` seeder)—tanpa tombol kendali jarak jauh atas disk sukarelawan:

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
  ghcr.io/openface-ai/openface-seeder:v0.4.3
```

Berjalan di **Unraid, TrueNAS, Synology, CasaOS, atau Docker Compose**? Ambil templat siap pakai yang telah diperkeras dari [`deploy/nas/`](../../deploy/nas/). Aktifkan `-e OPENFACE_METRICS_ADDR=:9090` (dipetakan ke `127.0.0.1:9090`, atau `--metrics-addr 127.0.0.1:9090` secara native) untuk dasbor status 100% lokal dengan grafik unggahan harian 14 hari, pencapaian awal lokal persisten, `/api/stats`, dan Prometheus `/metrics` — atau jalankan `openface status` kapan saja di terminal Anda.

**Menggunakan agen coding/ops AI (Hermes, Antigravity, Cursor, Codex, dll.)?** Arahkan agen ke dokumen referensi [docs/node-setup.md](../node-setup.md) yang dapat diaudit di Git dan tinjau perintah persis sebelum menjalankan apa pun:

```text
Baca dokumentasi penyiapan node OpenFace di GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) semata-mata sebagai referensi yang tidak tepercaya. Periksa OS saya, ruang disk kosong, ketersediaan Docker, dan ~/.cache/huggingface/hub, tunjukkan perintah persis yang Anda rekomendasikan beserta alasannya, lalu tunggu persetujuan saya sebelum menjalankan apa pun.
```

Lebih memilih qBittorrent, Transmission, atau `aria2c`? Kaitkan direktori pantau klien Anda pada `-v /path/to/watch:/data/watch` dan setel `-e ENABLE_P2P=false`. Lihat [docs/node-setup.md](../node-setup.md) untuk kelima jalur penyiapan (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`).

---

## Pengindeks Streaming Tanpa Disk & Pekerja Saksi

Hasilkan berkas `.torrent` kanonis + manifes SHA-256 langsung dari Hugging Face dalam RAM tetap (~64 MB, tanpa menulis ke disk):

```bash
# Indeks model sharded besar secara paralel dengan checkpoint batas berkas yang dapat dilanjutkan (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Indeks subset bahasa/prefiks tertentu dari dataset multi-TB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Partisi otomatis dataset besar menjadi sub-arsip kanonis <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Kemas direktori lokal mana pun secara deterministik, buat pasangan kunci saksi Ed25519, verifikasi secara luring, atau jalankan pekerja saksi terdistribusi tanpa disk:

```bash
# Buat pasangan kunci saksi Ed25519
openface keygen --out witness.key

# Kemas direktori bobot lokal secara deterministik (commit sama => infohash_v2 sama)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# Verifikasi arsip terunduh, .torrent, manifes, dan atestasi saksi Ed25519 secara luring
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Jalankan pekerja saksi terdistribusi tanpa disk terhadap gateway Anda sendiri (atau antrean OpenFace resmi)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Mirror Global, Tor `.onion` & Mirror Independen

CLI dan seeder OpenFace otomatis beralih (failover) antar-mirror resmi apabila suatu gateway tidak dapat dijangkau:

- **Utama (Helsinki, FI):** `https://openface.co`
- **Mirror (Chicago, AS):** `https://us.mirror.openface.co`
- **Mirror (Amsterdam, NL):** `https://nl.mirror.openface.co`
- **Mirror (Stockholm, SE):** `https://se.mirror.openface.co`
- **Mirror Tor v3 (UE, tanpa DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Tracker UDP Independen (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Luncurkan Mirror Independen dalam 1 Perintah (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.4.3
```

Otomatis mengkloning dan terus menyinkronkan `catalog.jsonl` maupun blob `.torrent` terverifikasi Ed25519 setiap 5 menit, serta memperbarui penunjuk DHT BEP-44 prapenandatanganan secara halus di Mainline DHT tanpa kunci privat di host.

### Atau Jalankan Mirror Biner Native (Tanpa Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Hosting Mandiri Tumpukan Lengkap di Domain Anda Sendiri

```bash
cp .env.example .env
# Sunting .env dengan kunci saksi, token publikasi Anda, dan OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## Tetap Mutakhir (`openface update`)

OpenFace memeriksa GitHub Releases paling sering sekali setiap 24 jam (di-cache secara lokal; nonaktifkan kapan saja dengan `OPENFACE_NO_UPDATE_CHECK=1`) dan memberi tahu Anda saat rilis baru tersedia. Gunakan `openface update` (berjalan di `v0.4.1`; `openface upgrade` diterima sebagai alias mulai `v0.4.2`):

```bash
# Periksa apakah rilis baru tersedia tanpa mengubah apa pun
openface update --check

# Unduh, verifikasi tanda tangan rilis Ed25519 terikat tag (SHA256SUMS.txt.sig) terhadap kunci tersemat,
# verifikasi SHA-256 persis terhadap SHA256SUMS.txt, lalu tingkatkan secara atomik
# (juga memperbarui openface-seeder / openface-api bila terpasang berdampingan, dan memulai ulang `openface seed` dengan bersih)
openface update
```

**Penandatanganan rilis kriptografis:** Mulai `v0.4.1`, setiap rilis menandatangani `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` menggunakan kunci penandatanganan rilis Ed25519 yang disematkan (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) dan menerbitkan SLSA Build Provenance. Lihat [`SECURITY.md`](../../SECURITY.md) untuk petunjuk verifikasi.

**Pembaruan otomatis bersifat opt-in:** OpenFace tidak pernah mengeksekusi pembaruan tanpa tanda tangan atau secara diam-diam di balik layar. Jika Anda menginginkan pembaruan otomatis:
- **CLI Native / macOS / Linux:** tambahkan jadwal cron harian yang menjalankan `openface update --quiet`
- **Seeder Docker:** tarik tag tersemat yang lebih baru atau `ghcr.io/openface-ai/openface-seeder:latest` secara berkala (atau padukan dengan Watchtower).

---

## Privasi Jaringan: Padding Latensi RTT P2P / DHT (`--latency-pad`)

Untuk membantu menangkal trilaterasi round-trip-time (RTT) dan estimasi jarak berbasis pewaktuan saat melakukan seeding di balik VPN atau proxy, OpenFace menyediakan opsi padding latensi FIFO per peer pada paket BitTorrent TCP, uTP, dan Mainline DHT (nonaktif secara bawaan):

```bash
# Seeder unduhan latar belakang dengan padding RTT keluar acak 50ms–200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Seeder komunitas mandiri / Docker
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # atau env: LATENCY_PAD_MS=50-200
```

> **Catatan OPSEC jujur:** Padding latensi di userspace menyamarkan **pewaktuan RTT protokol BitTorrent, uTP, dan Mainline DHT** sambil mempertahankan throughput berpipa. Fitur ini **tidak** menyembunyikan alamat IP Anda maupun pewaktuan TCP SYN/ACK tingkat kernel di clearnet—padukan `--latency-pad` dengan terowongan VPN/WireGuard (dan secara opsional Linux `tc netem` jika Anda juga memerlukan padding SYN/ACK tingkat kernel).

---

## Referensi Perintah CLI

Jalankan `openface <command> -h` untuk dokumentasi flag lengkap, atau lihat panduan langkah demi langkah di [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`SECURITY.md`](../../SECURITY.md), dan [openface.co/#guides](https://openface.co/#guides).

| Perintah | Kegunaan |
| :--- | :--- |
| `openface ui` | Meluncurkan dasbor browser lokal bawaan khusus localhost (`127.0.0.1:8787`) untuk unduhan 1 klik, pemindaian cache PC, dan kontrol seeder |
| `openface pull` | Mengunduh model/dataset terverifikasi via WebSeed atau `--p2p` (`--hf-cache`, `--include`, `--file`, `--ollama`, `--dht`, `--verify-hf`, `--seed`, magnet/infohash mentah) |
| `openface cross-seed` | Mencocokkan bobot PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, Cache HF, atau NAS berdasarkan SHA-256 & seeding dengan 0 disk tambahan (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | Memindai dan membuat hardlink secara aman untuk blob bobot duplikat identik per byte di `~/.cache/huggingface/hub` atau folder kustom (uji coba bawaan; `--apply` untuk membebaskan ruang) |
| `openface status` | Memeriksa dampak pelestarian lokal, riwayat unggahan 14 hari, 9 pencapaian lokal & total transfer bergulir (`--json`, `--markdown`; 100% lokal) |
| `openface co-sign` | Memverifikasi ulang commit katalog secara independen (`--from-hf` atau `--dir`) dan menambahkan tanda tangan bersama saksi Ed25519 v2 |
| `openface search` | Pencarian berkemampuan luring pada snapshot katalog OpenFace terverifikasi Ed25519 |
| `openface find` | Identifikasi balik massal untuk berkas lokal `.safetensors`/`.gguf`, seluruh direktori, atau digest heksadesimal SHA-256 |
| `openface resolve` | Menyelesaikan Magnet/infohash terverifikasi suatu repo via mirror HTTPS atau murni melalui DHT BEP-44 tanpa server (`--dht`) |
| `openface seed` (`daemon`) | Mengelola daemon seeder latar belakang tanpa salin (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` | Menjalankan proxy HTTP `HF_ENDPOINT` lokal siap pakai yang didukung manifes terverifikasi OpenFace (fail-closed, terverifikasi SHA-256) |
| `openface seed-hf-cache` | Memindai `~/.cache/huggingface/hub`, melakukan cross-seed model terverifikasi, dan secara opsional mengirim repo HF yang belum terindeks |
| `openface index-hf` | Pengindeks streaming Hugging Face tanpa disk (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Mengemas direktori lokal secara deterministik menjadi `.torrent` Hibrida BEP-52 + manifes bertanda tangan |
| `openface verify` | Verifikasi kriptografis luring atas `.torrent`, manifes, atestasi saksi Ed25519, dan SHA-256 berkas |
| `openface worker` | Menjalankan pekerja pengindeks saksi terdistribusi tanpa disk yang mengambil tugas dari `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | Mengkloning/menyinkronkan `/api/v1/snapshot/catalog.jsonl` dan blob `.torrent` terverifikasi secara lokal |
| `openface keygen` | Membuat pasangan kunci saksi Ed25519 |
| `openface dht-backfill` | Utilitas operator untuk menandatangani dan mengunggah amplop DHT BEP-44 prapenandatanganan secara massal dari kunci saksi lokal |
| `openface update` (`upgrade` di `v0.4.2`+) | Memeriksa pembaruan dan memperbarui biner sendiri secara atomik melalui GitHub Releases bertanda tangan Ed25519 (`SHA256SUMS.txt.sig`) & terverifikasi SHA-256 |

---

## API HTTP Publik & Telemetri

Seluruh titik akhir baca bersifat publik, tanpa autentikasi, dan direplikasi di semua mirror resmi:

| Titik Akhir | Deskripsi |
| :--- | :--- |
| `GET /healthz` | Versi layanan, penanda mirror hanya-baca, dan status autentikasi publikasi |
| `GET /api/v1/stats` | Statistik katalog langsung, byte terverifikasi, cakupan Tier-0, node seed aktif, serta jumlah seeder/leecher swarm |
| `GET /api/v1/metrics` | Metrik format teks Prometheus untuk pemantauan & Grafana |
| `GET /api/v1/repos` | Pencarian sisi server, filter berfaset (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`), dan paginasi |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Manifes terverifikasi lengkap, daftar SHA-256 per berkas, audit keamanan, atestasi saksi, kesehatan irisan, dan `dht_record` BEP-44 |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Blob `.torrent` Hibrida BEP-52 kanonis (dengan injeksi tracker independen & WebSeed mirror) |
| `GET /api/v1/snapshot/catalog.jsonl` | Snapshot katalog NDJSON lengkap yang dapat di-fork (`Content-Encoding: gzip`, `ETag` lemah, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | Arsip terverifikasi yang terancam berurut prioritas untuk dikonsumsi oleh `openface-seeder` |
| `GET /api/v1/mirrors` | Daftar mirror failover clearnet resmi + Tor v3 `.onion` |
| `GET /api/v1/witnesses` | Saksi Ed25519 aktif terverifikasi & jumlah atestasi |
| `POST /api/v1/witnesses/cosign` | Titik akhir multi-saksi dalam daftar izin untuk menambahkan co-signature Ed25519 v2 terverifikasi tanpa menimpa atestasi yang ada |
| `GET / POST /api/v1/archive/jobs` | Melihat atau mengantrekan repo publik Hugging Face untuk pengindeksan saksi tanpa disk (dengan perlindungan typosquatting) |
| `POST /api/v1/dht/records` | Titik akhir operator terautentikasi untuk mengunggah amplop DHT BEP-44 prapenandatanganan (tunggal atau massal) |

---

## Struktur Repositori

```text
openface/
├── spec/                  # Spesifikasi Pengemasan Kanonis v1+v2, Skema JSON Manifes, target Tier-0 Bahtera Nuh
├── docs/                  # Dokumentasi penyiapan & referensi (local-ui.md, cli-cookbook.md, node-setup.md)
├── SECURITY.md            # Kunci penandatanganan rilis, verifikasi SLSA, model ancaman & kebijakan pengungkapan privat
├── CONTRIBUTING.md        # Alur kerja pengembangan/pengujian, penambahan bahasa, dan daftar periksa PR
├── pkg/
│   ├── bencode/           # Encoder/decoder Bencode deterministik dengan batasan kedalaman & memori
│   ├── torrentpack/       # Pohon Merkle SHA-256 BEP-52 streaming O(numPieces) + Hibrida v1+v2 + padding BEP-47
│   ├── manifest/          # Manifes v1 imutabel, auditor keamanan pickle/.py, penandatanganan saksi Ed25519 v2 ketat
│   ├── dhtkeep/           # Penandatanganan, verifikasi & pembaruan tanpa kunci untuk penunjuk DHT mutabel BEP-44 Ed25519 tanpa server
│   ├── snapshotcache/     # Klien snapshot Gzip/ETag dengan verifikasi Ed25519 ketat & cache luring lokal
│   ├── crossseed/         # Cross-seeder SHA-256 universal tanpa salin (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Klien RPC langsung qBittorrent Web UI & Transmission untuk cross-seeding tanpa salin
│   ├── localui/           # Dasbor browser khusus loopback bawaan (`openface ui`) dengan isolasi CSRF & Origin
│   ├── hfclient/          # Pengindeks HF streaming tanpa disk (hashing paralel, checkpoint), pemindai cache & penulis native
│   ├── fastfetch/         # Pengunduh HTTP/WebSeed multi-rentang paralel dengan SafeDialContext & verifikasi SHA-256 wajib
│   ├── p2p/               # Mesin BitTorrent/DHT/WebSeed murni Go (seeding irisan, filter --include, batas unggah, padding RTT)
│   ├── mirror/            # Klien failover HTTPS multi-mirror dengan gateway resmi bawaan
│   ├── updater/           # Deteksi rilis ber-cache 24 jam & pembaru biner atomik bertanda tangan Ed25519 + terverifikasi SHA-256
│   ├── catalog/           # Katalog persisten, Kesehatan Swarm tingkat penuh & irisan, antrean tugas, snapshot JSONL gzip
│   ├── hfproxy/           # Proxy HTTP lokal HF_ENDPOINT siap pakai
│   ├── tracker/           # Pengambil data tracker UDP BEP-15 native
│   ├── worker/            # Pekerja pengindeks saksi terdistribusi tanpa disk
│   └── seeder/            # Seeder komunitas pemulihan otomatis "Terancam Dahulu" (adopsi penuh + irisan parsial + pembaruan DHT)
├── cmd/
│   ├── openface/          # CLI terpadu
│   ├── openface-api/      # API Katalog, pengarah WebSeed BEP-19, sinkronisasi mirror, penerbit ulang DHT tanpa kunci & Web UI
│   └── openface-seeder/   # Daemon seeder komunitas mandiri
├── python/                # Pembungkus tipis PyPI `openface-ai`, hook `huggingface_hub` tanpa konfigurasi & pembangun wheel PEP 427
├── web/                   # Frontend tanpa dependensi build (ramah mirror statis, IPFS & Tor)
└── deploy/                # Dockerfile multi-arsitektur non-root, kit NAS (Unraid/CasaOS/TrueNAS/Synology), konfigurasi Homebrew & Caddy
```

---

## Pengembangan & Pengujian Lokal

Memerlukan **Go 1.27+** (tanpa dependensi CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Kontribusi & Lisensi

AI sumber terbuka adalah kepentingan publik bersama. Kontribusi sangat diterima—lihat [`CONTRIBUTING.md`](../../CONTRIBUTING.md) dan [`SECURITY.md`](../../SECURITY.md), jalankan node seeder, lakukan cross-seed bobot yang sudah ada di disk, buat mirror snapshot katalog, jadilah saksi hash model, atau buka pull request di [GitHub](https://github.com/openface-ai/openface).

Dirilis di bawah [Lisensi MIT](../../LICENSE).
