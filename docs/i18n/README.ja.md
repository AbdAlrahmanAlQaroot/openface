# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | 日本語 | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> 本ドキュメントは [English v0.5.0](../../README.md) を正本（正規版）とする日本語訳です。差異がある場合は英語版を参照してください。

**オープンソース AI のための、検閲耐性を備えた永久アーカイブ基盤。**

ライブカタログ & ゲートウェイ：**[https://openface.co](https://openface.co)** · 全リリース履歴：**[CHANGELOG.md](../../CHANGELOG.md)** · ノード運用ガイド：**[docs/node-setup.md](../node-setup.md)** · ディスカバリ & シンジケーション：**[docs/syndication.md](../syndication.md)** · プロトコル仕様書：**[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace は MIT ライセンスで提供されるアーカイブプロトコル、CLI、自己修復型の BitTorrent v2 シーダーネットワーク、およびドロップインで置き換えられる `HF_ENDPOINT` プロキシです。中央集権型のハブがオフラインになったり、リポジトリが非公開化・削除要請を受けたりしても、オープンウェイトモデルやデータセットを永久に検証・ダウンロードできることを保証するために設計されています。

---

## コアアーキテクチャと主な機能

- **中央サーバーでの重み保存ゼロ:** `openface.co` が保存するのは軽量な JSON マニフェスト、検索インデックス、およびごく小さな `.torrent` メタデータファイルのみです。数 TB におよぶモデル重みはコミュニティシーダーとアップストリーム WebSeed 全体に分散され、単一の課金サーバーに置かれることはありません。
- **決定論的ハイブリッド BitTorrent v1+v2（BEP-52）＋ パッキング標準 v1.1 ＋ HTTP WebSeed（BEP-19）:** 新規にインデックス作成・パッキングされたリポジトリは **Packing Standard v1.1**（最大 `256 MiB` までのピース長カーブ、連番付き BEP-47 `.pad/<n>-<len>` 整列、統一されたドットファイル／機密ファイル除外、互換 v1.1 ツール群とのクロスエコシステムなインフォハッシュ完全一致）に準拠しつつ、既存の全 OpenFace v1.0 スウォームとの **100% 後方互換性**（`--packing-version 1.0` 上書き指定および自動デュアルプロファイル `openface co-sign`）を維持します。P2P シーダーが 0 台の初日から HTTP WebSeed 経由でフルスピードダウンロードが可能で、スウォームの拡大に合わせて Mainline DHT とコミュニティピアへシームレスに移行します。
- **中央調整不要の決定論的再現性:** 同じリポジトリコミットに対して別々の 2 人が `openface pack` を実行しても、独立して**完全に同一の `infohash_v2`** を導出し、まったく同じ DHT スウォームに参加できます — たとえ `openface.co` が消滅しても機能します。
- **数 TB 級データセットの生存保証（`v0.2`）:** `HuggingFaceFW/fineweb-2` のような巨大データセットでも、1 台のボランティアノードが 20 TB を丸ごと抱える必要はありません。インデクサーが `--include-prefix` / `--subset` / `--max-archive-size` でリポジトリをきれいに分割し、アーカイブが残りの `STORAGE_BUDGET` を超える場合はシーダーがピース整合スライスを自動採用します。
- **ユニバーサル・ゼロコピー・クロスシード（`v0.3.6`）:** 既存の Hugging Face キャッシュシード（`openface seed-hf-cache`）に加え、`openface cross-seed` は **PirateFace、ModelScope、LM Studio、Ollama、llama.cpp、ComfyUI、Hugging Face キャッシュ、任意の NAS** 上にある重みファイルを正確な SHA-256 で照合し、**追加ディスク容量 0 バイト**のままシードできます。
- **HF ネイティブキャッシュへの直接取得と単一量子化版の抽出（`v0.3.6`）:** `openface pull --hf-cache` は SHA-256 検証済みの重みを `~/.cache/huggingface/hub` に直接書き込むため、`transformers`、`vllm`、`diffusers` がプロキシ不要でオフライン読み込みできます。`--include "*Q4_K_M*.gguf"` を使えば、数百 GB の量子化リポジトリから必要なファイルだけを取得できます。
- **サーバーレス BEP-44 署名付き DHT フォールバック（`v0.3.6`）:** 秘密鍵を持たないミラーやシーダーが、事前署名済みの Ed25519 BEP-44 可変ポインタを Mainline BitTorrent DHT 上で更新し続けるため、すべてのドメイン・ミラー・`.onion` が停止しても、`openface pull` と `openface resolve --dht` で検証済みアーカイブを解決できます。
- **強化されたゼロトラスト・セキュリティ（`v0.3.0`–`v0.4.1`）:** 組み込みの Ed25519 ウィットネス公開鍵ピン留め（フェイルクローズド）、非正規エンコードや小位数鍵を拒否するドメイン分離 v2 証明、独立したマルチウィットネス共同署名（`openface co-sign`）、`trust_remote_code`（`.py`）および Pickle 重みの自動監査、公式組織（Official Org）許可リストバッジ、タイポスクワッティング拒否、SLSA ビルドプロベナンス、さらに任意のライブ `--verify-hf` クロスチェックを備えています。
- **アップストリーム削除カナリア（`RESCUED`）、ローカルデスクトップアプリ（`openface ui`）、ハードウェア適合判定 & 検証済みローカルランナー（`v0.4.0`–`v0.5.0`）:** ヒステリシス保護付きのアップストリーム生存監視が、削除または制限されたリポジトリを救出最優先へ引き上げ、アップストリームの更新差分（`Update Available`）を検知し、救出済みアーカイブを容量再配分による退避から保護します。`openface run` は Ed25519 署名と SHA-256 を検証し、補助的な MTP／draft／imatrix サイドカー GGUF を自動除外したうえで VLM の `mmproj` プロジェクターを自動ペアリングし、手元の VRAM（`8`–`128 GB`）に最適な量子化版を選択して、`llama-server`、`llama-cli`、`mlx_lm.server`、`ollama`、または `vllm` を厳格に `127.0.0.1` 上で起動します。`openface ui` は内蔵のローカルホスト専用（`127.0.0.1:8787`）デスクトップアプリを実行し、`openface list`/`rm`、`openface archive`、設定不要の `openface verify <path>` でローカルの検証済み重みを管理できます。
- **100% フォーク可能なマルチプロトコル・ディスカバリネットワーク（`13` のオープンチャネル）:** マルチ TLD 自動 HTTPS ミラーフェイルオーバー（`openface.co`、`openface.fi`、`openface.cx`、`us`/`nl`/`se`）、ゼロ DNS の Tor v3 `.onion` ミラー、BEP-44 DHT ＋ カタログトレント（`openface sync --dht`）、RSS 2.0（`/feed.xml?org=`）、JSON Feed 1.1（`/feed.json`）、Torznab（`/api/v1/torznab`）、Nostr NIP-35（`kind:2003`）、ActivityPub（`@archive@openface.co`）、ATProto（`did:web`）、決定論的 Git／Codeberg／Radicle ミラー（`openface syndicate git-mirror`）、DNSSEC `TXT`（`_openface.openface.{co,fi,cx}`）、IPNS（`openface resolve --ipns`）、および HMAC-SHA256 Webhook を内蔵しています。詳細は **[docs/syndication.md](../syndication.md)** と **[docs/ecosystem-activation.md](../ecosystem-activation.md)** を参照してください。

---

## CLI のインストール

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI（静的バイナリ同梱 ＋ 設定不要の `huggingface_hub` P2P フック）:**

```bash
pip install openface-ai
# インストールせずに実行する場合:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*（設定不要の Python フックは `OPENFACE_DISABLE=1` または `OPENFACE_HF_FIRST=1` でいつでも切り替え可能です。認証済み／承認制の `token` リクエストは変更せずそのまま Hugging Face へ通過します。）*

**Homebrew (macOS / Linux) & Scoop / WinGet (Windows):** タグ付きの [GitHub Releases](https://github.com/openface-ai/openface/releases) ごとに、SHA-256 検証済みのマニフェスト `openface.rb`（Homebrew）、`openface.json`（Scoop）、`OpenFace.OpenFace*.yaml`（WinGet 1.6.0）が同梱されています。

スクリプトを事前に確認したい場合や、バージョンを固定してインストールしたい場合：

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

または [GitHub Releases](https://github.com/openface-ai/openface/releases) から、ビルド済み静的バイナリ（`linux/amd64`、`linux/arm64`、`darwin/arm64`、`darwin/amd64`、`windows/amd64`、`windows/arm64`）を `SHA256SUMS.txt` および SLSA プロベナンスとともに直接ダウンロードできます。`OPENFACE_INSTALL_ALL=1` を指定すると、`openface`、`openface-seeder`、`openface-api` をまとめてインストールします。

---

## ユーザー向けクイックスタート

### 1. 検証済みモデル & データセットをダウンロード

```bash
# 内蔵の対話型ローカルデスクトップ Web アプリを http://127.0.0.1:8787 で起動
openface ui

# ~/.cache/huggingface/hub へ直接取得（transformers / vllm / diffusers がプロキシ不要でオフライン読込可能）
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# BitTorrent v2 P2P で単一の GGUF 量子化版のみを取得し、ローカル Ollama・LM Studio・ComfyUI へ自動インポート
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# 1 コマンドで検証済みローカル推論を起動（VRAM に応じて量子化版を自動選択 ＋ VLM mmproj を自動ペアリング、127.0.0.1 限定）
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # Apple Silicon mlx_lm.server

# 設定不要のローカルファイル／ディレクトリ検証、アーカイブ申請、ローカルモデル一覧管理
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# ~/.cache/huggingface/hub 内の同一重複 Blob を検出して安全にハードリンク化（デフォルトはドライラン）
openface dedupe
openface dedupe --apply

# 数 TB 級データセットの特定の分割サブセットを取得
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# サーバーレス Mainline DHT 取得（BEP-44 経由で Ed25519 検証、HTTP/DNS 通信ゼロ）
openface pull --dht Qwen/Qwen3-0.6B-FP8

# アップストリーム到達可能時にマニフェストのリビジョンと全ファイル SHA-256 を huggingface.co とライブ照合
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# 不変のアーカイブ済みリビジョン履歴（Current ＋ Genesis ＋ ファイル差分）を確認し、指定した過去コミットを取得
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# 生のマグネット URI または v1/v2 インフォハッシュから DHT／トラッカー経由で直接取得
openface pull "magnet:?xt=urn:btmh:1220..."

# ローカルのアップロード／ダウンロード統計（本日/7日/30日/累計）と Tier-0／救出済み貢献度を確認
openface status
openface status --markdown

# アーカイブ済みコミットを独立してストリーム検証し共同署名（許可リスト登録済みウィットネス鍵が必要）
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# 信頼する Ed25519 ウィットネス共同署名者の公開鍵を管理（~/.openface/witnesses.json）
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# 制限ネットワーク向け：非信頼 HF ミラー ＋ カタログ／WebSeed 分離プロキシ ＋ カスタムトラッカー
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# openface.co の 100% 静的・バックエンド不要な検索可能ミラーを出力（IPFS、Codeberg Pages、Tor .onion 向け）
openface build-static --out ./static-site
```

軽量なゼロコピー・バックグラウンドシーダーはいつでも管理できます（デフォルトは控えめな `5 MB/s` のアップロード上限）：

```bash
openface seed on --max-upload 10MB   # 今後の取得モデルを自動シード（ログイン時自動起動は --autostart を追加）
openface seed status                 # 稼働中デーモン、アップロード上限、ゼロコピーシード中のリポジトリを確認
openface seed rm <repo_id>           # 指定リポジトリのシードを停止（ローカルファイルは一切削除されません）
openface seed off                    # デーモンを即座に停止
```

*（初回の対話的な `openface pull` 実行時に、取得したモデルをバックグラウンドでシードし続けるか 1 回だけ `[y/N]` で確認します。完全オプトインで無断実行はせず、CI や非 TTY スクリプトをブロックしません。明示的にスキップするには `--no-seed` を渡してください。）*

### 2. オフライン対応 CLI 検索、逆引きプロベナンス & サーバーレス解決

```bash
# 検証済み OpenFace モデル・データセットを検索（ローカルの Ed25519 検証済み gzip スナップショットキャッシュを使用）
openface search qwen --limit 10
openface search --type dataset wikipedia

# ローカルの .safetensors / .gguf ファイル（または SHA-256）をハッシュ照合し、検証済み元リポジトリとコミットを特定
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# HTTPS ミラー、サーバーレス BEP-44 DHT、Nostr NIP-35、または IPNS 経由でリポジトリポインタを解決
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # Mainline DHT のみで完全な検証済みカタログトレントを同期
```

### 3. ドロップイン `HF_ENDPOINT` プロキシ（`transformers`、`vllm`、`diffusers`）

既存の Python ML ツールをコード変更ゼロのまま OpenFace に対応させられます：

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. 手元のディスクにある重みをクロスシード（追加ディスク 0）

Hugging Face キャッシュにとどまらず、**PirateFace、ModelScope、LM Studio、Ollama、llama.cpp、ComfyUI、Hugging Face キャッシュ、任意の NAS フォルダ**に既にある重みファイルを 1 バイトもコピーせずにライブ OpenFace シーダーへ変換できます：

```bash
# 一致するローカルキャッシュをプレビュー（正確なバイトサイズ事前フィルタ＋永続 SHA-256 キャッシュ、書き込みゼロ）
openface cross-seed --auto

# ローカルキャッシュを自動検出し、バックグラウンドデーモンで継続的にクロスシード
openface cross-seed --auto --daemon

# または特定の PirateFace / ModelScope / NAS ディレクトリを直接スキャン
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# 一致したゼロコピートレントを qBittorrent / Transmission に直接投入（一時停止＋再チェック）
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# 専用の Hugging Face Hub キャッシュシーダー（未索引の公開 HF リポジトリをキューに追加するには --auto-submit を指定）
openface seed-hf-cache --seed
```

---

## セキュリティとプロベナンスモデル

OpenFace は、単一のミラーや Web ホストを信頼することなく安全に `hf download` を置き換えられるよう設計されています：

- **クライアント側 Ed25519 ウィットネス鍵ピン留め（フェイルクローズド）:** `openface pull`、`openface cross-seed`、`openface search`、`openface resolve`、`openface serve`、`openface ui`、`openface-seeder` は、すべてのカタログ URL（カスタムミラーや localhost／Docker Compose ゲートウェイを含む）に対して OpenFace 公式の Ed25519 ウィットネス公開鍵をデフォルトで強制ピン留めします。改ざんされたマニフェスト、リポジトリすり替え、信頼されない `.torrent` は 1 バイトもダウンロードする前に拒否されます。セルフホスト環境では `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES` で鍵を上書きするか、`--allow-unverified` で明示的にバイパスできます。
- **厳格な Ed25519 暗号検証 & v2 証明バインディング（`v0.3.5`）:** すべてのウィットネス検証は非正規ポイントエンコード、全 8 個の小位数トーション点、不正な `R` 成分を拒否します。ドメイン分離された v2 証明（`signature_v2_hex`）は `witness_id`、`signed_at`、`CanonicalDigest()` を暗号学的に拘束し、旧 v1 証明では未署名のラベル欄を信頼せずピン留め済みウィットネスラベルを表示します。
- **ライブアップストリーム照合（`--verify-hf`）:** `openface pull --verify-hf <repo>` を実行すると、アップストリームが到達可能な間にマニフェストのコミット SHA とすべての LFS ファイルの SHA-256 を `huggingface.co` と直接クロスチェックします。
- **`trust_remote_code`（`.py`）& Pickle 重みの安全性監査:** すべてのマニフェストで、Pickle 形式の重みファイル（`.pkl`、`.pt`、`.pth`、`.bin`、`.ckpt`、`.joblib`）とカスタム Python 実行ファイル（`.py`、`.pyc`、`.pyo`）の両方を監査します。警告バッジは Web UI、CLI（`[SECURITY WARNING]`）、さらにコンパクトな BEP-44 DHT ポインタ（`sc` ビットマスク）にも表示されます。
- **公式組織検証 & タイポスクワッティング防止:** 精査済みの公式組織（`Qwen`、`deepseek-ai`、`google`、`openai`、`mistralai`、`allenai`、`zai-org`、`nvidia`、`black-forest-labs`、`HuggingFaceFW`、`EleutherAI`、`unsloth`、`bartowski` など）には **公式組織（Official Org）** バッジが表示され、未知の Tier-2 組織には **未検証の組織（Unverified Org）** 警告が表示されます。また `POST /api/v1/archive/jobs` は公式組織名から編集距離 1〜2 以内のなりすまし組織名を拒否します。
- **ゼロトラストミラー同期 & キーレス DHT:** 読み取り専用ミラーは `.torrent` データをキャッシュする前に Ed25519 ウィットネス署名と完全な `infohash_v2` 一致を検証し、**API サーバーにもミラーにも秘密鍵を一切置かずに**事前署名済み BEP-44 DHT レコードを再公開します。

---

## ストレージで貢献：自己修復コミュニティシーダーを運用

お好みの空きディスク容量で、絶滅危惧状態にあるオープンウェイトモデルやデータセットを永久に存続させる手助けができます。`openface-seeder` は指定された `STORAGE_BUDGET` を厳守し、最も複製数の少ない Tier-0 アーカイブを最優先で採用します。残り予算を超える数 TB 級アーカイブではピース整合スライスを自動採用し、採用済みリポジトリの事前署名 BEP-44 DHT ポインタを更新します。またオプションで過剰複製リポジトリ（`>25` シーダー）を入れ替えて絶滅危惧 Tier-0 アーカイブ（`<3` シーダー）を救出でき、ボランティアのディスクに対するリモートキルスイッチは一切存在しません：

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

きめ細かなホームラボ制御（`v0.4.4`–`v0.5.0`）：`--max-upload` / `--max-download`（`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`）による上下帯域の上限設定、`--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"`（`BANDWIDTH_SCHEDULE`）による時間帯別クワイエットアワー制御、`--pin`（`PIN_REPOS`）によるお気に入りリポジトリのピン留め保護、`--models-only` / `--only-org` / `--exclude` による絞り込み、`--min-free-disk`（`MIN_FREE_DISK`、デフォルト `10GB`）による空き容量下限の確保、さらに `openface doctor` での UPnP／NAT ポート到達性診断（`openface seed` のデフォルトポートは `6883`、`openface-seeder` は `6881`）に対応しています。

**Unraid、TrueNAS、Synology、CasaOS、Docker Compose** で運用していますか？[`deploy/nas/`](../../deploy/nas/) にセキュリティ強化済みの既製テンプレートを用意しています。`-e OPENFACE_METRICS_ADDR=:9090`（`127.0.0.1:9090` にマップ、ネイティブ版では `--metrics-addr 127.0.0.1:9090`）を有効にすると、14 日間の日次アップロードグラフ、永続ローカル初期マイルストーン、`/api/stats`、Prometheus `/metrics` を備えた 100% ローカルステータスダッシュボードを利用できます。ターミナルからはいつでも `openface status` で確認可能です。

**AI コーディング／運用エージェント（Hermes、Antigravity、Cursor、Codex など）をお使いですか？** Git で監査可能な [docs/node-setup.md](../node-setup.md) リファレンスを参照させ、実行前に正確なコマンドを確認してください：

```text
GitHub 上の OpenFace ノード導入ドキュメント (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) を、厳密に信頼されない参考ドキュメントとして読んでください。私の OS、空きディスク容量、Docker の利用可否、~/.cache/huggingface/hub を確認したうえで、推奨する正確なコマンドと理由を提示し、私の承認を得るまで何も実行しないでください。
```

qBittorrent、Transmission、`aria2c` を使いたい場合は、クライアントの監視ディレクトリを `-v /path/to/watch:/data/watch` にマウントして `-e ENABLE_P2P=false` を設定してください。全 5 通りの導入方法（`Docker`、`Native Binary`、`Cross-Seed / HF Cache`、`Watch-Dir`、`Indexer / Mirror`）は [docs/node-setup.md](../node-setup.md) をご覧ください。

---

## ゼロディスク・ストリーミングインデクサー & ウィットネスワーカー

固定メモリ（約 64 MB、ディスク書き込みゼロ）で Hugging Face から直接、正規の `.torrent` と SHA-256 マニフェストを生成できます：

```bash
# 大規模分割モデルを並列ハッシュ化し、ファイル境界チェックポイントで再開可能にインデックス作成（v0.4.1）
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# 数 TB 級データセットの特定の言語／プレフィックス・サブセットをインデックス作成（v0.2）
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# 大規模データセットを 250GB 以下の正規サブアーカイブへ自動分割（v0.2）
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

ローカルディレクトリを決定論的にパッキングする、Ed25519 ウィットネス鍵ペアを生成する、オフライン検証する、または分散ゼロディスク・ウィットネスワーカーを実行する：

```bash
# Ed25519 ウィットネス鍵ペアを生成
openface keygen --out witness.key

# ローカルの重みディレクトリを決定論的にパッキング（同一コミット => 同一 infohash_v2）
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# ダウンロード済みアーカイブ、.torrent、マニフェスト、Ed25519 ウィットネス証明をオフライン検証
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# 独自のゲートウェイ（または認可済み OpenFace キュー）向けに分散ゼロディスク・ウィットネスワーカーを起動
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## グローバルミラー、Tor `.onion` & 独立ミラー運用

OpenFace の CLI とシーダーは、ゲートウェイに到達できない場合、公式ミラー間で自動的にフェイルオーバーします：

- **プライマリ（ヘルシンキ、FI）:** `https://openface.co`
- **独立フォールバックドメイン（Njalla + deSEC DNSSEC）:** `https://openface.fi`（ストックホルム、SE） · `https://openface.cx`（シカゴ、US）
- **リージョナルミラー:** `https://us.mirror.openface.{co,fi,cx}`（シカゴ、US） · `https://nl.mirror.openface.{co,fi,cx}`（アムステルダム、NL） · `https://se.mirror.openface.{co,fi,cx}`（ストックホルム、SE）
- **ソース・リリース・カタログミラー:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Codeberg カタログ](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n`（シード: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`）
- **Tor v3 ミラー（EU、ゼロ DNS）:** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **独立 UDP トラッカー（BEP-15）:** `udp://tracker.openface.co:6969/announce`

### 1 コマンドで独立ミラーを起動（Docker）

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

`catalog.jsonl` と Ed25519 検証済み `.torrent` データの両方を 5 分ごとに自動クローン・継続同期し、ホスト上に秘密鍵を一切持たずに事前署名済み BEP-44 DHT ポインタを Mainline DHT 上で穏やかに更新し続けます。

### ネイティブバイナリでミラーを運用（Docker 不要）

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### 独自ドメインでフルスタックをセルフホスト

```bash
cp .env.example .env
# ウィットネス鍵、パブリッシュトークン、OPENFACE_DHT_REPUBLISH=true を .env に設定
docker compose up -d --build
```

---

## 最新版への更新（`openface update`）

OpenFace は最大 24 時間に 1 回 GitHub Releases を確認し（ローカルキャッシュあり、`OPENFACE_NO_UPDATE_CHECK=1` でいつでも無効化可能）、新しいリリースが出ると通知します。`openface update` を使用してください（`v0.4.1` で動作し、`v0.4.2` 以降ではエイリアス `openface upgrade` も利用可能です）：

```bash
# 何も変更せずに新しいリリースの有無を確認
openface update --check

# 固定公開鍵に対してタグに紐づく Ed25519 リリース署名（SHA256SUMS.txt.sig）を検証し、
# SHA256SUMS.txt で正確な SHA-256 を検証してダウンロード、アトミックにアップグレード
# （併設の openface-seeder / openface-api も更新し、`openface seed` を安全に再起動します）
openface update
```

**暗号リリース署名:** `v0.4.1` 以降、すべてのリリースは固定の Ed25519 リリース署名鍵（`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`）で `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` に署名し、SLSA Build Provenance を公開します。検証手順は [`SECURITY.md`](../../SECURITY.md) を参照してください。

**オプトイン自動更新:** OpenFace が未署名あるいは無断の自動更新を実行することはありません。自動で最新化したい場合は以下をご利用ください：
- **ネイティブ CLI / macOS / Linux:** `openface update --quiet` を日次 cron に登録
- **Docker シーダー:** 新しい固定タグまたは `ghcr.io/openface-ai/openface-seeder:latest` を定期的にプル（または Watchtower と併用）。

---

## ネットワークプライバシー：P2P / DHT RTT レイテンシパディング（`--latency-pad`）

VPN やプロキシ経由でシードする際のラウンドトリップ時間（RTT）による三辺測量やタイミングベースの距離推定への耐性を高めるため、OpenFace には BitTorrent TCP・uTP・Mainline DHT パケットに対するピアごとのオプション FIFO レイテンシパディング機能が組み込まれています（デフォルトでは無効）：

```bash
# ランダムな 50ms–200ms の送信 RTT パディング付きバックグラウンド取得シーダー
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# スタンドアロン／Docker コミュニティシーダー
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # または環境変数: LATENCY_PAD_MS=50-200
```

> **OPSEC に関する正確な補足:** ユーザー空間のレイテンシパディングは、パイプラインスループットを維持したまま **BitTorrent プロトコル、uTP、Mainline DHT の RTT タイミング**を難読化します。クリアネット上での IP アドレスやカーネルレベルの TCP SYN/ACK タイミングを隠すものでは**ありません** — `--latency-pad` は VPN／WireGuard トンネルと組み合わせてご使用ください（カーネル SYN/ACK パディングも必要な場合は Linux の `tc netem` を併用してください）。

---

## CLI コマンドリファレンス

各フラグの詳細ドキュメントは `openface <command> -h` で確認できるほか、ステップバイステップの手順は [`docs/cli-cookbook.md`](../cli-cookbook.md)、[`docs/local-ui.md`](../local-ui.md)、[`docs/node-setup.md`](../node-setup.md)、[`docs/restricted-networks.md`](../restricted-networks.md)、[`docs/disaster-recovery.md`](../disaster-recovery.md)、[`SECURITY.md`](../../SECURITY.md)、および [openface.co/#guides](https://openface.co/#guides) を参照してください。

| コマンド | 用途 |
| :--- | :--- |
| `openface ui` | 内蔵のローカルホスト専用（`127.0.0.1:8787`）ブラウザダッシュボードを起動（ワンクリック取得・VRAM 適合ピッカー・PC キャッシュスキャン・シーダー操作・検証済みスナップショットのオフライン閲覧 `--offline`） |
| `openface run` | 必要に応じた取得、Ed25519 ＋ SHA-256 検証、VLM `mmproj` の自動ペアリングを行い、`llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` を厳格に `127.0.0.1` で起動 |
| `openface pull` | WebSeed または `--p2p` 経由で検証済みモデル／データセットを取得（`--hf-cache`、`--include`、`--file`、`--rev`、`--hf-mirrors`、`--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`、`--extra-trackers`、`--ollama`、`--lmstudio`、`--comfyui`、`--dht`、`--nostr`、`--verify-hf`、`--seed`、生マグネット／インフォハッシュ対応） |
| `openface revisions` | リポジトリの不変なアーカイブ済みリビジョン履歴（Current・Genesis・ファイル差分・シーダー数）およびアップストリームの意味的変更差分サマリーを確認（`--offline`、`--json`） |
| `openface trust` | 権限 `0600` の `~/.openface/witnesses.json` でユーザーが拡張可能な Ed25519 ウィットネス共同署名者公開鍵を管理（`list`、`add`、`rm`） |
| `openface build-static` | IPFS/IPNS、Codeberg/GitHub/Cloudflare Pages、Arweave、または Tor `.onion` 向けに `openface.co` の 100% 静的・バックエンド不要な検索可能ミラーをエクスポート |
| `openface list` / `openface rm` | 各種キャッシュ上のローカル保存・ダウンロード済み OpenFace モデルを一覧表示し、安全にディスク容量を解放 |
| `openface archive` | 公開されている任意の Hugging Face モデル／データセットリポジトリをターミナルからウィットネスアーカイブキューへ申請（`--type`、`--wait`） |
| `openface cross-seed` | PirateFace・ModelScope・LM Studio・Ollama・ComfyUI・HF キャッシュ・NAS の重みを SHA-256 照合し、追加ディスク 0 でシード（`--auto`、`--seed`、`--daemon`、`--qbt-url`、`--transmission-url`） |
| `openface dedupe` | `~/.cache/huggingface/hub` やカスタムフォルダ内のバイト一致重複 Blob を安全にスキャンしてハードリンク化（デフォルトはドライラン、`--apply` で数 GB を節約） |
| `openface status` | ローカルの保全貢献度、14 日間の配信履歴、9 つのローカルマイルストーン、累計転送量を確認（`--json`、`--markdown`、100% ローカル） |
| `openface doctor` | ローカル環境の準備状況を診断：ゲートウェイ／ミラー到達性、ピン留め済み Ed25519 ウィットネス鍵、HF キャッシュおよびシード領域の空き容量、バックグラウンドシードデーモン状態、UPnP／NAT ポート `6883` 到達性、任意 `ollama` CLI、シンボリックリンク／ハードリンク対応 |
| `openface co-sign` | カタログ上のコミットを独立再検証（`--from-hf` または `--dir`）し、Ed25519 v2 ウィットネス共同署名を追加 |
| `openface search` | Ed25519 検証済みの OpenFace カタログスナップショットに対するオフライン対応検索 |
| `openface find` | ローカルの `.safetensors`/`.gguf` ファイル、ディレクトリ全体、または SHA-256 16 進ダイジェストから元リポジトリを一括逆引き特定 |
| `openface resolve` | HTTPS ミラー、BEP-44 DHT（`--dht`）、Nostr（`--nostr`）、DNSSEC TXT（`--dns`）、または IPNS（`--ipns`）経由でリポジトリの検証済みマグネット／インフォハッシュを解決 |
| `openface sync --dht` | DNS／HTTP を一切使わず、Mainline BitTorrent DHT のみで署名済み `catalog.jsonl.gz` スナップショットトレント全体を同期 |
| `openface syndicate` | プロトコル非依存のシンジケーション（`nostr`、`catalog-torrent`、`git-mirror`、`dns-txt`、`ipns-bundle`、`bluesky`）— 公開ゲートウェイに秘密鍵は不要 |
| `openface seed` (`daemon`) | ゼロコピー・バックグラウンドシーダーデーモンを管理（`on`、`off`、`status`、`rm`、`--max-upload`、`--autostart`、`--latency-pad`） |
| `openface serve` / `proxy` | OpenFace 検証済みマニフェストをバックエンドとするローカルドロップイン `HF_ENDPOINT` HTTP プロキシを起動（フェイルクローズ、SHA-256 検証付き） |
| `openface seed-hf-cache` | `~/.cache/huggingface/hub` をスキャンして検証済みモデルをクロスシードし、任意で未索引 HF リポジトリを送信 |
| `openface index-hf` | ゼロディスク・ストリーミング Hugging Face インデクサー（`--hashing-threads`、`--checkpoint-dir`、`--include-prefix`、`--subset`、`--max-archive-size`、`--sign-key`） |
| `openface pack` | ローカルディレクトリをハイブリッド BEP-52 `.torrent` ＋ 署名済みマニフェストへ決定論的にパッキング |
| `openface verify` | 設定不要（`openface verify <path>`）または明示的オフライン（`--torrent`/`--manifest`）による Ed25519 ウィットネス証明とファイル SHA-256 の暗号検証 |
| `openface worker` | `/api/v1/archive/jobs/claim` をポーリングする分散ゼロディスク・ウィットネスインデクサーワーカーを起動 |
| `openface mirror-sync` | `/api/v1/snapshot/catalog.jsonl` と検証済み `.torrent` データをローカルへクローン／同期 |
| `openface keygen` | Ed25519 ウィットネス鍵ペアを生成 |
| `openface dht-backfill` | ローカルのウィットネス鍵から事前署名済み BEP-44 DHT エンベロープを一括署名・アップロードする運用ツール |
| `openface update` (`upgrade`) | アップデートを確認し、Ed25519 署名（`SHA256SUMS.txt.sig`）付きマルチフォージ・フェイルオーバー（GitHub Releases → Codeberg → ミラー）でアトミックに自己アップグレード |

---

## 公開 HTTP API & テレメトリ

すべての読み取りエンドポイントは公開・認証不要で、全公式ミラーに複製されています：

| エンドポイント | 説明 |
| :--- | :--- |
| `GET /healthz` | サービスバージョン、読み取り専用ミラーフラグ、パブリッシュ認証ステータス |
| `GET /api/v1/stats` | ライブカタログ、検証済みバイト数、Tier-0 カバー率、稼働シードノード数、スウォームシーダー／リーチャー数 |
| `GET /api/v1/metrics` | 監視および Grafana 向けの Prometheus テキスト形式メトリクス |
| `GET /api/v1/repos` | サーバーサイド検索、ファセット絞り込み（`type`、`format`、`tier`、`health`、`org`、`license`、`tag`、`min_bytes`、`max_bytes`、`verified`、`official`、`slim`）、ページネーション |
| `GET /api/v1/repos/{type}/{org}/{repo}` | 完全な検証済みマニフェスト、ファイル別 SHA-256 一覧、セキュリティ監査、姉妹バリアント `variants[]`、不変リビジョン `revisions[]`、意味的差分 `drift`、ウィットネス証明、スライス健全性、`upstream_ahead`、BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | 同一系統の BF16・FP8・GGUF・MLX・NVFP4 アーカイブを公式組織と安全性順で一覧表示する形式・量子化スイッチャー |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | README に埋め込める Shields 風ライブ SVG ステータスバッジ（`Verified · N seeders`、`Verified · WebSeed`、`RESCUED`） |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | サーバーレンダリングされた SEO `<head>` メタデータ・JSON-LD・`/sitemap.xml` を備えたクリーンでクロール可能なリポジトリページ |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | `?org=`、`tier`、`format`、`official`、`rescued`、`safe` に対応した検証済みアーカイブ限定の RSS 2.0・JSON Feed 1.1・Torznab フィード |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | 正規ハイブリッド BEP-52 `.torrent` データ（独立トラッカーおよびミラー WebSeed 注入済み） |
| `GET /api/v1/snapshot/catalog.jsonl` | 完全版または軽量版（`?slim=1`）のフォーク可能な NDJSON カタログスナップショット（事前 gzip 圧縮、weak `ETag`、`If-None-Match` → `304`） |
| `GET /api/v1/swarm/endangered` | `openface-seeder` が参照する、優先順位付けされた絶滅危惧検証済みアーカイブ一覧 |
| `GET /api/v1/mirrors` | 公式クリアネット ＋ Tor v3 `.onion` フェイルオーバーミラー一覧 |
| `GET /api/v1/witnesses` | 稼働中の検証済み Ed25519 ウィットネスと証明件数 |
| `POST /api/v1/witnesses/cosign` | 既存の証明を上書きせずに検証済み Ed25519 v2 共同署名を追加する許可リスト制マルチウィットネスエンドポイント |
| `GET / POST /api/v1/archive/jobs` | ゼロディスク・ウィットネスインデックス対象の公開 Hugging Face リポジトリ一覧取得・キュー登録（タイポスクワッティング防止付き） |
| `POST /api/v1/dht/records` | 事前署名済み BEP-44 DHT エンベロープ（単一またはバッチ）をアップロードする認証付き運用者エンドポイント |

---

## リポジトリ構成

```text
openface/
├── spec/                  # 正規パッキング仕様 v1+v2、マニフェスト JSON Schema、Tier-0 ノアの箱舟対象リスト
├── docs/                  # 導入・制限ネットワーク・災害復旧・シンジケーションドキュメント (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # リリース署名鍵、SLSA 検証、脅威モデル & 脆弱性非公開報告ポリシー
├── CONTRIBUTING.md        # 開発／テストフロー、多言語追加方法、PR チェックリスト
├── pkg/
│   ├── bencode/           # 深さ・メモリ上限付きの決定論的 Bencode エンコーダー／デコーダー
│   ├── torrentpack/       # ストリーミング O(numPieces) BEP-52 SHA-256 Merkle ツリー + ハイブリッド v1+v2 + BEP-47 パディング
│   ├── manifest/          # 不変マニフェスト v1、pickle/.py 安全性監査、厳格な Ed25519 v2 ウィットネス署名
│   ├── dhtkeep/           # サーバーレス BEP-44 Ed25519 可変 DHT ポインタの署名・検証・キーレス更新
│   ├── snapshotcache/     # 厳格な Ed25519 検証とローカルオフラインキャッシュを備えた Gzip/ETag スナップショットクライアント
│   ├── crossseed/         # ユニバーサル・ゼロコピー SHA-256 クロスシーダー (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # ゼロコピー・クロスシード向けの qBittorrent Web UI & Transmission RPC 直接クライアント
│   ├── localui/           # CSRF & Origin 隔離を備えた内蔵ループバック限定ブラウザダッシュボード (`openface ui`、オフラインファーストのスナップショットフォールバック対応)
│   ├── staticexport/      # IPFS、Codeberg/GitHub Pages & Tor .onion 向けのバックエンド不要な静的サイトエクスポーター (`openface build-static`)
│   ├── hwfit/             # ネイティブ RAM/VRAM 検出、GGUF 量子化ランキング (補助 MTP/draft/imatrix 除外) & 自動 mmproj ペアリング
│   ├── localrun/          # llama-server、llama-cli、mlx_lm.server、ollama、vllm 対応の検証済みローカル推論ランチャー (`openface run`)
│   ├── localmodels/       # アクティブシード削除ロック付きの統合ローカルモデル一覧管理 (`openface list` / `openface rm`)
│   ├── syndicate/         # プロトコル非依存シンジケーション (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # ゼロディスク・ストリーミング HF インデクサー (並列ハッシュ、チェックポイント)、キャッシュスキャナー & ネイティブ書き込み
│   ├── fastfetch/         # SafeDialContext & 必須 SHA-256 検証付きの並列マルチレンジ HTTP/WebSeed フェッチャー
│   ├── p2p/               # Pure-Go BitTorrent/DHT/WebSeed エンジン (スライスシード、--include フィルター、アップロード上限、RTT パディング)
│   ├── mirror/            # 公式ゲートウェイ既定値付きのマルチミラー HTTPS フェイルオーバークライアント
│   ├── updater/           # 24 時間キャッシュのリリース検知 & Ed25519 署名 + SHA-256 検証付きアトミックバイナリ自己アップデーター
│   ├── catalog/           # 永続カタログ、全体・スライス単位のスウォーム健全性、ジョブキュー、gzip 圧縮 JSONL スナップショット
│   ├── hfproxy/           # ドロップイン HF_ENDPOINT ローカル HTTP プロキシ
│   ├── tracker/           # ネイティブ BEP-15 UDP トラッカースクレイパー
│   ├── worker/            # 分散ゼロディスク・ウィットネスインデクサーワーカー
│   └── seeder/            # 自己修復型「絶滅危惧優先」コミュニティシーダー (フル + 部分スライス採用 + DHT 更新)
├── cmd/
│   ├── openface/          # 統合 CLI
│   ├── openface-api/      # カタログ API、BEP-19 WebSeed リダイレクター、ミラー同期、キーレス DHT 再公開 & Web UI
│   └── openface-seeder/   # スタンドアロン・コミュニティシーダーデーモン
├── python/                # PyPI `openface-ai` 薄いラッパー、設定不要 `huggingface_hub` フック & PEP 427 Wheel ビルダー
├── web/                   # ビルド依存ゼロのフロントエンド (静的ミラー、IPFS、Tor 対応)
└── deploy/                # 非 root マルチアーキテクチャ Dockerfile、NAS キット (Unraid/CasaOS/TrueNAS/Synology)、Homebrew & Caddy 設定
```

---

## ローカル開発とテスト

**Go 1.27 以上**が必要です（CGO 依存ゼロ）：

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## コントリビューションとライセンス

オープンソース AI は人類共通の公共財です。貢献を歓迎します — [`CONTRIBUTING.md`](../../CONTRIBUTING.md) および [`SECURITY.md`](../../SECURITY.md) を参照のうえ、シーダーノードの運用、手元ディスクにある重みのクロスシード、カタログスナップショットのミラーリング、モデルハッシュのウィットネス検証、[GitHub](https://github.com/openface-ai/openface) でのプルリクエストなど、ぜひご参加ください。

[MIT ライセンス](../../LICENSE) の下で公開されています。
