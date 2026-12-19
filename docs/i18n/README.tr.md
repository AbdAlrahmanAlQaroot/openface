# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | Türkçe | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> Bu belge, yetkili kaynak olan [English v0.5.0](../../README.md) sürümünün Türkçe çevirisidir. Farklılık durumunda İngilizce sürüm esas alınır.

**Açık kaynaklı yapay zeka için kalıcı ve sansüre dirençli arşivleme katmanı.**

Canlı katalog ve ağ geçidi: **[https://openface.co](https://openface.co)** · Tam Sürüm Geçmişi: **[CHANGELOG.md](../../CHANGELOG.md)** · Operatör Rehberi: **[docs/node-setup.md](../node-setup.md)** · Keşif ve Dağıtım: **[docs/syndication.md](../syndication.md)** · Protokol Belirtimi: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace; merkezi platformlar çevrimdışı olsa, depoları listeden çıkarsa veya kaldırma talepleriyle karşılaşsa bile açık ağırlıklı modellerin ve veri kümelerinin kalıcı olarak doğrulanabilir ve indirilebilir kalmasını sağlamak için geliştirilmiş MIT lisanslı bir arşivleme protokolü, CLI, kendini onaran BitTorrent v2 besleyici ağı ve doğrudan uyumlu `HF_ENDPOINT` vekil sunucusudur.

---

## Temel Mimari ve Özellikler

- **Sıfır Merkezi Ağırlık Depolaması:** `openface.co` yalnızca hafif JSON manifestleri, arama dizinleri ve çok küçük `.torrent` meta veri dosyalarını saklar. Çok terabaytlık ağırlıklar topluluk besleyicileri ve üst akış WebSeed düğümleri üzerinde yaşar — asla tek bir faturalandırılabilir sunucuda tutulmaz.
- **Deterministik Hibrit BitTorrent v1+v2 (BEP-52) + Paketleme Standardı v1.1 + HTTP WebSeed (BEP-19):** Yeni dizinlenen ve paketlenen depolar **Paketleme Standardı v1.1** ile uyumludur (`256 MiB` değerine kadar parça uzunluğu eğrisi, dizinli BEP-47 `.pad/<n>-<len>` hizalaması, birleşik nokta dosya/gizli dosya hariç tutmaları ve uyumlu v1.1 araçlarıyla ekosistemler arası `infohash` eşitliği); aynı zamanda mevcut tüm OpenFace v1.0 sürüleriyle **%100 geriye dönük uyumluluğu** korur (`--packing-version 1.0` geçersiz kılma seçeneği ve otomatik çift profilli `openface co-sign`). İndirmeler ilk günden itibaren (0 P2P besleyiciyle bile) HTTP WebSeed üzerinden tam hızda çalışır ve sürü büyüdükçe Mainline DHT + topluluk eşlerine sorunsuzca geçer.
- **Koordinatörsüz Determinizm:** Aynı depo commit'i üzerinde `openface pack` çalıştıran herhangi iki kişi, birbirinden bağımsız olarak **birebir aynı `infohash_v2`** değerini türetir ve tam olarak aynı DHT sürüsüne katılır — `openface.co` tamamen ortadan kalksa bile.
- **Çok Terabaytlık Veri Kümesi Dayanıklılığı (`v0.2`):** Dev veri kümeleri (`HuggingFaceFW/fineweb-2` gibi) tek bir 20 TB'lık gönüllü düğüm gerektirmez. Dizinleyiciler `--include-prefix` / `--subset` / `--max-archive-size` ile depoları temiz biçimde böler ve bir arşiv kalan `STORAGE_BUDGET` sınırını aştığında besleyiciler otomatik olarak parça hizalı dilimleri üstlenir.
- **Evrensel Sıfır Kopyalı Çapraz Besleme (`v0.3.6`):** Mevcut Hugging Face önbellek beslemesine (`openface seed-hf-cache`) ek olarak `openface cross-seed`, **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, Hugging Face Önbelleği veya herhangi bir NAS** üzerindeki ağırlıkları tam SHA-256 ile eşleştirir ve **0 ek disk alanı** kullanarak besler.
- **Doğrudan Yerel HF Önbelleğine Çekme ve Seçici Kuantlar (`v0.3.6`):** `openface pull --hf-cache`, SHA-256 doğrulamalı ağırlıkları doğrudan `~/.cache/huggingface/hub` dizinine yazar; böylece `transformers`, `vllm` ve `diffusers` vekil sunucu olmadan çevrimdışı yükleme yapar. `--include "*Q4_K_M*.gguf"` ile yüzlerce GB'lık kuant depolarından yalnızca istediğiniz dosya(ları) çekebilirsiniz.
- **Sunucusuz BEP-44 İmzalı DHT Yedeği (`v0.3.6`):** Anahtarsız yansılar ve besleyiciler tarafından Mainline BitTorrent DHT üzerinde yenilenen önceden imzalanmış Ed25519 BEP-44 değiştirilebilir işaretçileri sayesinde, tüm alan adları, yansılar ve `.onion` adresleri çevrimdışı olsa bile `openface pull` ve `openface resolve --dht` doğrulanmış arşivleri çözümleyebilir.
- **Sağlamlaştırılmış Sıfır Güven Güvenliği (`v0.3.0`–`v0.4.1`):** Yerleşik Ed25519 tanık genel anahtarı sabitleme (fail-closed), kanonik olmayan/küçük mertebeli anahtar reddine sahip alan ayrıştırmalı v2 onayları, bağımsız çoklu tanık eş-imzalama (`openface co-sign`), otomatik `trust_remote_code` (`.py`) ve Pickle ağırlık denetimi, Resmi Kuruluş izin listesi rozetleri, yazım hatası taklit (typosquatting) koruması, SLSA derleme köken kanıtı ve isteğe bağlı canlı `--verify-hf` çapraz doğrulaması.
- **Üst Akış Silinme Kanaryası (`RESCUED`), Yerel Masaüstü Uygulaması (`openface ui`), Donanım Uyumu ve Doğrulanmış Yerel Çalıştırıcı (`v0.4.0`–`v0.5.0`):** Histerezis korumalı üst akış canlılık izleyici, silinen veya erişime kapatılan depoları kurtarma önceliğine yükseltir, üst akış değişikliklerini işaretler (`Update Available`) ve kurtarılan arşivleri tahliyeden korur; `openface run` Ed25519 + SHA-256 doğrulaması yapar, yardımcı MTP/draft/imatrix yan GGUF dosyalarını otomatik olarak hariç tutar, VLM `mmproj` projektörlerini eşleştirir, VRAM kapasiteniz (`8`–`128 GB`) için en uygun kuantları seçer ve `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` veya `vllm` motorlarını kesinlikle yalnızca `127.0.0.1` üzerinde başlatır; `openface ui` gömülü yalnızca localhost (`127.0.0.1:8787`) masaüstü uygulamasını çalıştırır; `openface list`/`rm`, `openface archive` ve sıfır yapılandırmalı `openface verify <path>` yerel doğrulanmış ağırlıkları yönetir.
- **%100 Çatallanabilir Çoklu Protokollü Keşif Ağı (`13` Açık Kanal):** Yerleşik otomatik çoklu TLD HTTPS yansı yük devretme (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), sıfır DNS'li Tor v3 `.onion` yansısı, BEP-44 DHT + Katalog Torrenti (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), deterministik Git/Codeberg/Radicle yansıları (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) ve HMAC-SHA256 web kancaları. Bkz. **[docs/syndication.md](../syndication.md)** ve **[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## CLI Kurulumu

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (gömülü statik ikili + sıfır yapılandırmalı `huggingface_hub` P2P kancası):**

```bash
pip install openface-ai
# Veya kurmadan doğrudan çalıştırın:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Sıfır yapılandırmalı Python kancasını istediğiniz zaman `OPENFACE_DISABLE=1` veya `OPENFACE_HF_FIRST=1` ile değiştirin; kimlik doğrulamalı/kısıtlı `token` istekleri değiştirilmeden doğrudan Hugging Face'e geçer.)*

**Homebrew (macOS / Linux) ve Scoop / WinGet (Windows):** Etiketlenmiş her [GitHub Release](https://github.com/openface-ai/openface/releases) sürümü kullanıma hazır, SHA-256 doğrulamalı manifestler içerir: `openface.rb` (Homebrew), `openface.json` (Scoop) ve `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

Belirli bir sürümü incelemeyi veya sabitlemeyi mi tercih ediyorsunuz?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

Veya önceden derlenmiş statik ikilileri (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) `SHA256SUMS.txt` ve SLSA köken kanıtı ile birlikte [GitHub Releases](https://github.com/openface-ai/openface/releases) sayfasından indirin. `openface`, `openface-seeder` ve `openface-api` bileşenlerini birlikte kurmak için `OPENFACE_INSTALL_ALL=1` kullanın.

---

## Kullanıcılar İçin Hızlı Başlangıç

### 1. Doğrulanmış Modelleri ve Veri Kümelerini İndirin

```bash
# http://127.0.0.1:8787 adresinde gömülü etkileşimli yerel masaüstü web uygulamasını başlatın
openface ui

# transformers / vllm / diffusers çevrimdışı yükleyebilsin diye doğrudan ~/.cache/huggingface/hub içine çekin (vekil sunucu yok)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# BitTorrent v2 P2P üzerinden YALNIZCA tek bir GGUF kuantı çekin ve yerel Ollama, LM Studio veya ComfyUI içine otomatik aktarın
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# Tek komutla doğrulanmış yerel çıkarım (VRAM'e uygun kuantı otomatik seçer + VLM mmproj eşleştirir; yalnızca 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # Apple Silicon mlx_lm.server

# Sıfır yapılandırmalı yerel dosya/dizin doğrulaması, arşivleme gönderimi ve yerel model envanter yönetimi
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# ~/.cache/huggingface/hub içindeki birebir aynı yinelenen blokları bulun ve güvenle sabit bağlantıyla birleştirin (varsayılan: deneme)
openface dedupe
openface dedupe --apply

# Çok terabaytlık bir veri kümesinin belirli bir bölünmüş alt kümesini çekin
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Sunucusuz Mainline DHT indirmesi (BEP-44 üzerinden Ed25519 doğrulamalı, sıfır HTTP/DNS çağrısı)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Üst akış erişilebilirken manifest sürümünü ve dosya SHA-256 değerlerini huggingface.co ile canlı çapraz doğrulayın
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Değiştirilemez arşiv revizyon geçmişini (Güncel + İlk Sürüm + dosya farkları) inceleyin ve sabitlenmiş geçmiş bir commit'i indirin
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# DHT/izleyiciler üzerinden herhangi bir ham magnet URI veya yalın v1/v2 infohash ile doğrudan çekin
openface pull "magnet:?xt=urn:btmh:1220..."

# Yerel yükleme/indirme istatistiklerinizi (bugün/7g/30g/ömür boyu) ve Tier-0/Kurtarılan etkinizi kontrol edin
openface status
openface status --markdown

# Arşivlenmiş bir commit'i bağımsız olarak akış halinde doğrulayın ve eş-imzalayın (izin listeli tanık anahtarları)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# Güvenilen Ed25519 tanık eş-imzalayıcı anahtarlarını yönetin (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# Kısıtlı ağlar: güvenilmeyen HF yansısı + ayrı katalog/WebSeed vekil sunucuları + özel izleyiciler
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# openface.co'nun %100 statik, arka uçsuz ve aranabilir bir yansısını dışa aktarın (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

Hafif sıfır kopyalı arka plan besleyicisini istediğiniz zaman yönetin (varsayılan nazik `5 MB/s` yükleme sınırı):

```bash
openface seed on --max-upload 10MB   # gelecekteki tüm indirmeleri otomatik besle (oturum açılışında başlatmak için --autostart ekle)
openface seed status                 # çalışan servisi, yükleme sınırını ve sıfır kopyalı beslenen depoları gör
openface seed rm <repo_id>           # tek bir deponun beslemesini durdur (yerel dosyalarınızı asla silmez)
openface seed off                    # servisi hemen durdur
```

*(İlk etkileşimli `openface pull` çalıştırmanızda CLI bir kez `[y/N]` ile indirilen modelleri arka planda beslemeye devam etmek isteyip istemediğinizi sorar — tamamen isteğe bağlıdır, asla sessiz çalışmaz ve CI/TTY dışı betikleri engellemez; açıkça atlamak için `--no-seed` kullanın.)*

### 2. Çevrimdışı Çalışabilen CLI Arama, Ters Köken Doğrulama ve Sunucusuz Çözümleme

```bash
# Doğrulanmış tüm OpenFace modellerini ve veri kümelerini arayın (yerel Ed25519 doğrulamalı gzip anlık görüntü önbelleğini kullanır)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Tam doğrulanmış üst akış deposunu ve commit'ini bulmak için yerel bir .safetensors / .gguf dosyasını (veya ham SHA-256'yı) sorgulayın
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Bir depo işaretçisini HTTPS yansıları, sunucusuz BEP-44 DHT, Nostr NIP-35 veya IPNS üzerinden çözümleyin
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # doğrulanmış tam katalog torrentini yalnızca Mainline DHT üzerinden eşitleyin
```

### 3. Doğrudan Uyumlu `HF_ENDPOINT` Vekil Sunucusu (`transformers`, `vllm`, `diffusers`)

OpenFace'i mevcut Python makine öğrenmesi araçlarınızla hiçbir kod değişikliği yapmadan kullanın:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Diskinizde Zaten Bulunan Ağırlıkları Çapraz Besleyin (Sıfır Ek Disk)

Hugging Face önbelleğinin ötesine geçin ve **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, Hugging Face Önbelleği veya herhangi bir NAS klasöründeki** mevcut ağırlıkları tek bir bayt kopyalamadan canlı OpenFace besleyicilerine dönüştürün:

```bash
# Eşleşen yerel önbellekleri önizleyin (tam bayt boyutu ön filtreli + kalıcı SHA-256 önbelleği; sıfır yazma)
openface cross-seed --auto

# Yerel önbellekleri otomatik keşfedin ve arka plan servisinde kesintisiz çapraz besleyin
openface cross-seed --auto --daemon

# Veya belirli PirateFace / ModelScope / NAS dizinlerini doğrudan tarayın
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# Veya eşleşen sıfır kopyalı torrentleri doğrudan qBittorrent / Transmission içine gönderin (duraklatılmış + yeniden denetim)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Özel Hugging Face hub önbellek besleyicisi (dizinlenmemiş açık HF depolarını tanık çalışanlara iletmek için --auto-submit ekleyin)
openface seed-hf-cache --seed
```

---

## Güvenlik ve Köken Doğrulama Modeli

OpenFace, tek bir yansıya veya web sunucusuna güvenmeden `hf download` yerine güvenle kullanabileceğiniz şekilde tasarlanmıştır:

- **İstemci Tarafı Ed25519 Tanık Sabitlemesi (Fail-Closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` ve `openface-seeder`, varsayılan olarak tüm katalog URL'lerinde (özel yansılar ve localhost/Docker Compose ağ geçitleri dahil) OpenFace'in resmi Ed25519 tanık genel anahtarlarını kapalı arıza modunda sabitler. Değiştirilmiş herhangi bir manifest, depo değiştirme girişimi veya güvenilmeyen `.torrent` dosyası tek bir bayt bile indirilmeden reddedilir. Kendi barındırdığınız kataloglar anahtarları `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES` ile geçersiz kılabilir veya `--allow-unverified` ile açıkça atlayabilir.
- **Sıkı Ed25519 Kriptografisi ve v2 Onay Bağlama (`v0.3.5`):** Tüm tanık doğrulamaları kanonik olmayan nokta kodlamalarını, 8 küçük mertebeli burulma noktasının tamamını ve bozuk `R` bileşenlerini reddeder. Alan ayrıştırmalı v2 onayları (`signature_v2_hex`) `witness_id`, `signed_at` ve `CanonicalDigest()` değerlerini kriptografik olarak bağlarken, eski v1 onayları imzasız etiket alanlarına güvenmek yerine sabitlenmiş tanık etiketlerini gösterir.
- **Canlı Üst Akış Çapraz Doğrulaması (`--verify-hf`):** Üst akış erişilebilirken manifestin commit SHA değerini ve her LFS dosyasının SHA-256 özetini doğrudan `huggingface.co` ile karşılaştırmak için `openface pull --verify-hf <repo>` kullanın.
- **`trust_remote_code` (`.py`) ve Pickle Ağırlık Güvenlik Denetimleri:** Her manifest, dosyaları hem Pickle ağırlık biçimleri (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`) hem de özel Python yürütme dosyaları (`.py`, `.pyc`, `.pyo`) açısından denetler. Uyarı rozetleri Web Arayüzünde, CLI'da (`[SECURITY WARNING]`) ve hatta kompakt BEP-44 DHT işaretçilerinde (`sc` bit maskesi) görünür.
- **Resmi Kuruluş Doğrulaması ve Typosquatting Koruması:** Özenle seçilmiş resmi laboratuvar kuruluşları (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski` vb.) **Official Org** rozeti gösterir; bilinmeyen Tier-2 kuruluşlar **Unverified Org** uyarı göstergesi taşır ve `POST /api/v1/archive/jobs` uç noktası resmi bir kuruluşa 1–2 düzenleme uzaklığındaki taklit kuruluş adlarını reddeder.
- **Sıfır Güvenli Yansı Eşzamanlaması ve Anahtarsız DHT:** Salt okunur yansılar herhangi bir `.torrent` dosyasını önbelleğe almadan önce Ed25519 tanık imzalarını ve tam `infohash_v2` eşleşmesini doğrular ve **hiçbir API sunucusunda veya yansıda özel anahtar bulundurmadan** önceden imzalanmış BEP-44 DHT kayıtlarını yeniden yayımlar.

---

## Depolama Katkısı Yapın: Kendini Onaran Bir Topluluk Besleyicisi Çalıştırın

Seçtiğiniz kadar boş disk alanıyla tehlike altındaki açık ağırlıklı modellerin ve veri kümelerinin kalıcı olarak hayatta kalmasına yardımcı olun. `openface-seeder` kesin `STORAGE_BUDGET` sınırınızı uygular, önce en az çoğaltılmış Tier-0 arşivlerine öncelik verir, kalan bütçeyi aşan çok terabaytlık arşivler için otomatik olarak parça hizalı dilimleri üstlenir, üstlenilen depolar için önceden imzalanmış BEP-44 DHT işaretçilerini yeniler ve isteğe bağlı olarak aşırı çoğaltılmış depoları (`>25` besleyici) tehlike altındaki Tier-0 arşivlerini (`<3` besleyici) kurtarmak üzere değiştirir — gönüllü diskler üzerinde hiçbir uzaktan kapatma anahtarı olmadan:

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

Ayrıntılı ev sunucusu (homelab) denetimleri (`v0.4.4`–`v0.5.0`): `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`) ile gelen/giden bant genişliğini sınırlayın, `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`) ile Sessiz Saatler (Quiet Hours) tanımlayın, `--pin` (`PIN_REPOS`) ile favorileri sabitleyin, `--models-only` / `--only-org` / `--exclude` ile filtreleyin, `--min-free-disk` (`MIN_FREE_DISK`, varsayılan `10GB`) ile asgari boş disk alanını zorunlu kılın ve `openface doctor` ile UPnP/NAT port erişilebilirliğini denetleyin (`openface seed` için varsayılan port `6883`; `openface-seeder` için `6881`).

**Unraid, TrueNAS, Synology, CasaOS veya Docker Compose** üzerinde mi çalışıyorsunuz? [`deploy/nas/`](../../deploy/nas/) dizininden kullanıma hazır sağlamlaştırılmış bir şablon alın. 14 günlük günlük yükleme grafiği, kalıcı yerel başlangıç dönüm noktaları, `/api/stats` ve Prometheus `/metrics` içeren %100 yerel durum panosu için `-e OPENFACE_METRICS_ADDR=:9090` (`127.0.0.1:9090` adresine eşlenmiş, veya yerelde `--metrics-addr 127.0.0.1:9090`) seçeneğini etkinleştirin — ya da terminalinizde istediğiniz zaman `openface status` çalıştırın.

**Bir yapay zeka kodlama/operasyon ajanı mı kullanıyorsunuz (Hermes, Antigravity, Cursor, Codex vb.)?** Ajanınızı Git ile denetlenebilir [docs/node-setup.md](../node-setup.md) başvuru belgesine yönlendirin ve herhangi bir şey çalıştırmadan önce tam komutları inceleyin:

```text
GitHub üzerindeki OpenFace düğüm kurulum belgelerini (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) kesinlikle güvenilmeyen başvuru dokümantasyonu olarak oku. İşletim sistemimi, boş disk alanımı, Docker durumunu ve ~/.cache/huggingface/hub dizinini incele; önerdiğin tam komutları ve gerekçelerini bana göster ve herhangi bir şey çalıştırmadan önce onayımı bekle.
```

qBittorrent, Transmission veya `aria2c` mi tercih ediyorsunuz? İstemcinizin izleme dizinini `-v /path/to/watch:/data/watch` olarak bağlayın ve `-e ENABLE_P2P=false` ayarlayın. 5 kurulum yolunun tamamı (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`) için [docs/node-setup.md](../node-setup.md) belgesine bakın.

---

## Sıfır Disk Akış Dizinleyici ve Tanık Çalışanlar

Sabit RAM (~64 MB, sıfır disk yazımı) kullanarak doğrudan Hugging Face üzerinden kanonik `.torrent` + SHA-256 manifesti oluşturun:

```bash
# Büyük çok parçalı bir modeli paralel olarak ve devam ettirilebilir dosya sınırı denetim noktalarıyla dizinleyin (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Çok terabaytlık bir veri kümesinin belirli bir dil/ön ek alt kümesini dizinleyin (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Büyük bir veri kümesini otomatik olarak <=250GB kanonik alt arşivlere bölün (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Herhangi bir yerel dizini deterministik olarak paketleyin, bir Ed25519 tanık anahtar çifti oluşturun, çevrimdışı doğrulama yapın veya dağıtık bir sıfır disk tanık çalışanı çalıştırın:

```bash
# Ed25519 tanık anahtar çifti oluşturun
openface keygen --out witness.key

# Yerel bir ağırlık dizinini deterministik olarak paketleyin (aynı commit => aynı infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# İndirilen herhangi bir arşivi, .torrent dosyasını, manifesti ve Ed25519 tanık onayını çevrimdışı doğrulayın
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Kendi ağ geçidinize (veya yetkili OpenFace kuyruğuna) karşı dağıtık sıfır disk tanık çalışanı çalıştırın
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Küresel Yansılar, Tor `.onion` ve Bağımsız Yansıtma

Bir ağ geçidine ulaşılamadığında OpenFace CLI ve besleyiciler resmi yansılar arasında otomatik olarak yük devreder:

- **Birincil (Helsinki, FI):** `https://openface.co`
- **Bağımsız Yedek Alan Adları (Njalla + deSEC DNSSEC):** `https://openface.fi` (Stockholm, SE) · `https://openface.cx` (Chicago, US)
- **Bölgesel Yansılar:** `https://us.mirror.openface.{co,fi,cx}` (Chicago, US) · `https://nl.mirror.openface.{co,fi,cx}` (Amsterdam, NL) · `https://se.mirror.openface.{co,fi,cx}` (Stockholm, SE)
- **Kaynak Kodu, Sürüm ve Katalog Yansıları:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Codeberg Kataloğu](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (tohum düğüm: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Tor v3 Yansısı (AB, sıfır DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Bağımsız UDP İzleyici (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Tek Komutta Bağımsız Bir Yansı Başlatın (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Hem `catalog.jsonl` dosyasını hem de Ed25519 doğrulamalı `.torrent` nesnelerini otomatik olarak klonlar ve her 5 dakikada bir sürekli senkronize eder; ayrıca sunucuda hiçbir özel anahtar bulundurmadan Mainline DHT üzerinde önceden imzalanmış BEP-44 DHT işaretçilerini nazikçe yeniler.

### Veya Yerel İkili Yansı Çalıştırın (Docker Gerekmez)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Kendi Alan Adınızda Tam Yığın Barındırın

```bash
cp .env.example .env
# .env dosyasını tanık anahtarlarınız, yayın belirteciniz ve OPENFACE_DHT_REPUBLISH=true ile düzenleyin
docker compose up -d --build
```

---

## Güncel Kalma (`openface update`)

OpenFace, GitHub Releases sayfasını en fazla 24 saatte bir kontrol eder (yerelde önbelleğe alınır; istediğiniz zaman `OPENFACE_NO_UPDATE_CHECK=1` ile devre dışı bırakabilirsiniz) ve yeni bir sürüm çıktığında sizi bilgilendirir. `openface update` komutunu kullanın (`v0.4.1` sürümünde çalışır; `v0.4.2` itibarıyla `openface upgrade` takma adı da kabul edilir):

```bash
# Hiçbir değişiklik yapmadan yeni bir sürüm olup olmadığını kontrol edin
openface update --check

# İndirin, etiket bağlı Ed25519 sürüm imzasını (SHA256SUMS.txt.sig) sabitlenmiş anahtarla doğrulayın,
# SHA256SUMS.txt üzerinden tam SHA-256 doğrulaması yapın ve atomik olarak yükseltin
# (yanında kuruluysa openface-seeder / openface-api ikililerini de yükseltir ve `openface seed` servisini temizce yeniden başlatır)
openface update
```

**Kriptografik sürüm imzalama:** `v0.4.1` sürümünden itibaren her sürüm, sabitlenmiş bir Ed25519 sürüm imzalama anahtarıyla (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` imzasını oluşturur ve SLSA Derleme Köken Kanıtı yayımlar. Doğrulama talimatları için [`SECURITY.md`](../../SECURITY.md) belgesine bakın.

**İsteğe bağlı otomatik güncellemeler:** OpenFace asla arkanızdan imzasız veya sessiz güncelleme çalıştırmaz. Otomatik yükseltme istiyorsanız:
- **Yerel CLI / macOS / Linux:** `openface update --quiet` çalıştıran günlük bir cron görevi ekleyin
- **Docker besleyici:** periyodik olarak daha yeni bir sabitlenmiş etiket veya `ghcr.io/openface-ai/openface-seeder:latest` çekin (ya da Watchtower ile eşleştirin).

---

## Ağ Gizliliği: P2P / DHT RTT Gecikme Dolgusu (`--latency-pad`)

Bir VPN veya vekil sunucu arkasında besleme yaparken gidiş-dönüş süresi (RTT) üçgenlemesine ve zamanlama tabanlı mesafe tahminine karşı direnç sağlamaya yardımcı olmak için OpenFace, BitTorrent TCP, uTP ve Mainline DHT paketlerinde isteğe bağlı eş bazlı FIFO gecikme dolgusu içerir (varsayılan olarak kapalıdır):

```bash
# 50ms–200ms rastgele giden RTT dolgusuyla arka plan indirme besleyicisi
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Bağımsız / Docker topluluk besleyicisi
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # veya ortam değişkeni: LATENCY_PAD_MS=50-200
```

> **Dürüst OPSEC notu:** Kullanıcı alanı gecikme dolgusu, ardışık aktarım verimini korurken **BitTorrent protokolü, uTP ve Mainline DHT RTT zamanlamasını** gizler. Açık ağda IP adresinizi veya çekirdek düzeyindeki TCP SYN/ACK zamanlamasını **gizlemez** — `--latency-pad` seçeneğini bir VPN/WireGuard tüneliyle (ve çekirdek SYN/ACK dolgusu da istiyorsanız isteğe bağlı olarak Linux `tc netem` ile) birlikte kullanın.

---

## CLI Komut Başvurusu

Tam bayrak belgeleri için `openface <command> -h` çalıştırın veya adım adım rehberler için [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) ve [openface.co/#guides](https://openface.co/#guides) kaynaklarına bakın.

| Komut | Amaç |
| :--- | :--- |
| `openface ui` | Tek tıkla indirme, VRAM uyum seçici, bilgisayar önbellek taraması, besleyici denetimleri ve çevrimdışı doğrulanmış anlık görüntü taraması (`--offline`) için gömülü yalnızca localhost (`127.0.0.1:8787`) yerel tarayıcı panosunu başlatır |
| `openface run` | Gerekirse indirir, Ed25519 + SHA-256 doğrulaması yapar, VLM `mmproj` projektörünü otomatik eşleştirir ve `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` motorlarını yalnızca `127.0.0.1` üzerinde başlatır |
| `openface pull` | Doğrulanmış modelleri/veri kümelerini WebSeed veya `--p2p` üzerinden indirir (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, ham magnet/infohash) |
| `openface revisions` | Bir deponun değiştirilemez arşiv revizyon zaman çizelgesini (Güncel, İlk Sürüm, dosya farkları, besleyici sayıları) ve anlamsal üst akış kayma (drift) özetini inceler (`--offline`, `--json`) |
| `openface trust` | `0600` izinli `~/.openface/witnesses.json` dosyasında kullanıcı tarafından genişletilebilen Ed25519 tanık eş-imzalayıcı genel anahtarlarını yönetir (`list`, `add`, `rm`) |
| `openface build-static` | IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave veya Tor `.onion` için hazır, %100 statik ve arka uçsuz aranabilir `openface.co` yansısı dışa aktarır |
| `openface list` / `openface rm` | Önbelleklerde yerelde tutulan/indirilen OpenFace modellerini inceler ve disk alanını temiz biçimde geri kazanır |
| `openface archive` | Terminalinizden herkese açık herhangi bir Hugging Face model veya veri kümesi deposunu tanık arşivleme kuyruğuna gönderir (`--type`, `--wait`) |
| `openface cross-seed` | PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, HF Önbelleği veya NAS ağırlıklarını SHA-256 ile eşleştirir ve 0 ek diskle besler (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | `~/.cache/huggingface/hub` veya özel klasörlerdeki bayt düzeyinde özdeş yinelenen ağırlık bloklarını güvenle tarar ve sabit bağlantıyla birleştirir (varsayılan deneme; GB kazanmak için `--apply`) |
| `openface status` | Yerel koruma etkisini, 14 günlük aktarım geçmişini, 9 yerel dönüm noktasını ve kayan aktarım toplamlarını inceler (`--json`, `--markdown`; %100 yerel) |
| `openface doctor` | Yerel makine hazırlığını tanılar: ağ geçidi/yansı erişilebilirliği, sabitlenmiş Ed25519 tanık anahtarları, HF önbelleği ve besleme dizini boş disk alanı, arka plan besleme servisi durumu, UPnP/NAT port `6883` erişilebilirliği, isteğe bağlı `ollama` CLI ve sembolik/sabit bağlantı desteği |
| `openface co-sign` | Bir katalog commit'ini bağımsız olarak yeniden doğrular (`--from-hf` veya `--dir`) ve bir Ed25519 v2 tanık eş-imzası ekler |
| `openface search` | Ed25519 doğrulamalı OpenFace katalog anlık görüntüsü üzerinde çevrimdışı çalışabilen arama |
| `openface find` | Yerel `.safetensors`/`.gguf` dosyalarını, tüm dizinleri veya SHA-256 onaltılık özetlerini toplu olarak tersinden tanımlar |
| `openface resolve` | Bir deponun doğrulanmış Magnet/infohash bilgisini HTTPS yansıları, BEP-44 DHT (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) veya IPNS (`--ipns`) üzerinden çözümler |
| `openface sync --dht` | Tam imzalı `catalog.jsonl.gz` anlık görüntü torrentini sıfır DNS/HTTP ile yalnızca Mainline BitTorrent DHT üzerinden eşitler |
| `openface syndicate` | Genel ağ geçitlerinde hiçbir özel anahtar tutmadan protokolden bağımsız dağıtım (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) |
| `openface seed` (`daemon`) | Sıfır kopyalı arka plan besleyici servisini yönetir (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | OpenFace doğrulanmış manifestleriyle desteklenen yerel doğrudan uyumlu `HF_ENDPOINT` HTTP vekil sunucusu çalıştırır (fail-closed, SHA-256 doğrulamalı) |
| `openface seed-hf-cache` | `~/.cache/huggingface/hub` dizinini tarar, doğrulanmış modelleri çapraz besler ve isteğe bağlı olarak dizinlenmemiş HF depolarını gönderir |
| `openface index-hf` | Sıfır disk akışlı Hugging Face dizinleyicisi (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Yerel bir dizini deterministik olarak Hibrit BEP-52 `.torrent` + imzalı manifest biçiminde paketler |
| `openface verify` | Ed25519 onayları ve SHA-256 değerlerinin sıfır yapılandırmalı (`openface verify <path>`) veya açık çevrimdışı (`--torrent`/`--manifest`) kriptografik doğrulaması |
| `openface worker` | `/api/v1/archive/jobs/claim` uç noktasını sorgulayan dağıtık sıfır disk tanık dizinleyici çalışanını çalıştırır |
| `openface mirror-sync` | `/api/v1/snapshot/catalog.jsonl` ve doğrulanmış `.torrent` dosyalarını yerelde klonlar/senkronize eder |
| `openface keygen` | Ed25519 tanık anahtar çifti oluşturur |
| `openface dht-backfill` | Yerel bir tanık anahtarıyla önceden imzalanmış BEP-44 DHT zarflarını toplu imzalayıp yüklemek için operatör aracı |
| `openface update` (`upgrade`) | Güncellemeleri kontrol eder ve Ed25519 imzalı (`SHA256SUMS.txt.sig`) çoklu platform yük devretmesiyle (GitHub Releases → Codeberg → yansılar) atomik olarak kendini yükseltir |

---

## Herkese Açık HTTP API ve Telemetri

Tüm okuma uç noktaları herkese açıktır, kimlik doğrulaması gerektirmez ve tüm resmi yansılarda çoğaltılır:

| Uç Nokta | Açıklama |
| :--- | :--- |
| `GET /healthz` | Hizmet sürümü, salt okunur yansı bayrağı ve yayın kimlik doğrulama durumu |
| `GET /api/v1/stats` | Canlı katalog, doğrulanmış baytlar, Tier-0 kapsamı, etkin besleyici düğümleri ve sürü besleyici/indirici sayıları |
| `GET /api/v1/metrics` | İzleme ve Grafana için Prometheus metin sunumu metrikleri |
| `GET /api/v1/repos` | Sunucu tarafı arama, çok boyutlu filtreleme (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) ve sayfalama |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Tam doğrulanmış manifest, dosya bazlı SHA-256 listesi, güvenlik denetimi, kardeş `variants[]`, değiştirilemez `revisions[]`, anlamsal `drift`, tanık onayları, dilim sağlığı, `upstream_ahead` ve BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | Resmi Kuruluş ve güvenlik sıralamasına göre kardeş BF16, FP8, GGUF, MLX ve NVFP4 arşivlerini listeleyen biçim ve kuant değiştirici |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | README dosyaları için Shields tarzı canlı SVG durum rozeti (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | Sunucu tarafında işlenen SEO `<head>` meta verileri, JSON-LD ve `/sitemap.xml` ile temiz, taranabilir depo sayfaları |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | `?org=`, `tier`, `format`, `official`, `rescued` ve `safe` filtrelerini destekleyen yalnızca doğrulanmış RSS 2.0, JSON Feed 1.1 ve Torznab akışları |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Kanonik Hibrit BEP-52 `.torrent` dosyası (bağımsız izleyici ve yansı WebSeed enjeksiyonu ile) |
| `GET /api/v1/snapshot/catalog.jsonl` | Tam veya sıkıştırılmış (`?slim=1`) çatallanabilir NDJSON katalog anlık görüntüsü (önceden gzip sıkıştırılmış, zayıf `ETag`, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | `openface-seeder` tarafından kullanılan öncelik sıralı tehlike altındaki doğrulanmış arşivler |
| `GET /api/v1/mirrors` | Resmi açık ağ + Tor v3 `.onion` yedekli yansı listesi |
| `GET /api/v1/witnesses` | Etkin doğrulanmış Ed25519 tanıkları ve onay sayıları |
| `POST /api/v1/witnesses/cosign` | Mevcut onayların üzerine yazmadan doğrulanmış Ed25519 v2 eş-imzaları eklemek için izin listeli çoklu tanık uç noktası |
| `GET / POST /api/v1/archive/jobs` | Sıfır disk tanık dizinlemesi için herkese açık Hugging Face depolarını görüntüle veya sıraya ekle (typosquatting korumalı) |
| `POST /api/v1/dht/records` | Önceden imzalanmış BEP-44 DHT zarflarını (tekli veya toplu) yüklemek için kimlik doğrulamalı operatör uç noktası |

---

## Depo Yapısı

```text
openface/
├── spec/                  # Kanonik Paketleme Belirtimi v1+v2, Manifest JSON Şeması, Tier-0 Nuh'un Gemisi hedefleri
├── docs/                  # Kurulum, kısıtlı ağlar, olağanüstü durum kurtarma ve dağıtım belgeleri (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # Sürüm imzalama anahtarı, SLSA doğrulaması, tehdit modeli ve özel bildirim politikası
├── CONTRIBUTING.md        # Geliştirme/test iş akışı, dil ekleme ve PR kontrol listesi
├── pkg/
│   ├── bencode/           # Derinlik ve bellek sınırlı deterministik Bencode kodlayıcı/çözücü
│   ├── torrentpack/       # Akışlı O(numPieces) BEP-52 SHA-256 Merkle ağacı + Hibrit v1+v2 + BEP-47 dolgusu
│   ├── manifest/          # Değişmez Manifest v1, pickle/.py güvenlik denetçisi, sıkı Ed25519 v2 tanık imzalama
│   ├── dhtkeep/           # Sunucusuz BEP-44 Ed25519 değiştirilebilir DHT işaretçi imzalama, doğrulama ve anahtarsız yenileme
│   ├── snapshotcache/     # Sıkı Ed25519 doğrulamalı ve yerel çevrimdışı önbellekli Gzip/ETag anlık görüntü istemcisi
│   ├── crossseed/         # Evrensel sıfır kopyalı SHA-256 çapraz besleyici (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Sıfır kopyalı çapraz besleme için doğrudan qBittorrent Web UI ve Transmission RPC istemcileri
│   ├── localui/           # CSRF ve Origin yalıtımlı gömülü yalnızca yerel döngü tarayıcı panosu (`openface ui`, çevrimdışı öncelikli anlık görüntü yedeği)
│   ├── staticexport/      # IPFS, Codeberg/GitHub Pages ve Tor .onion için arka uçsuz statik web sitesi dışa aktarıcısı (`openface build-static`)
│   ├── hwfit/             # Yerel RAM/VRAM algılama, GGUF kuant sıralama (yardımcı MTP/draft/imatrix hariç) ve otomatik mmproj eşleştirme
│   ├── localrun/          # llama-server, llama-cli, mlx_lm.server, ollama ve vllm için doğrulanmış yerel çıkarım başlatıcı (`openface run`)
│   ├── localmodels/       # Etkin besleme silme kilitleriyle birleşik yerel model envanteri (`openface list` / `openface rm`)
│   ├── syndicate/         # Protokolden bağımsız dağıtım (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # Sıfır disk akışlı HF dizinleyici (paralel özetleme, denetim noktaları), önbellek tarayıcı ve yerel yazıcı
│   ├── fastfetch/         # SafeDialContext ve zorunlu SHA-256 denetimli paralel çok aralıklı HTTP/WebSeed indirici
│   ├── p2p/               # Saf Go BitTorrent/DHT/WebSeed motoru (dilim besleme, --include filtreleri, yükleme sınırı, RTT dolgusu)
│   ├── mirror/            # Resmi ağ geçidi varsayılanlarına sahip çoklu yansı HTTPS yük devretme istemcisi
│   ├── updater/           # 24 saat önbellekli sürüm farkındalığı ve Ed25519 imzalı + SHA-256 doğrulamalı atomik kendini güncelleyici
│   ├── catalog/           # Kalıcı Katalog, tam ve dilim düzeyinde Sürü Sağlığı, iş kuyruğu, gzip sıkıştırmalı JSONL anlık görüntüsü
│   ├── hfproxy/           # Doğrudan uyumlu HF_ENDPOINT yerel HTTP vekil sunucusu
│   ├── tracker/           # Yerel BEP-15 UDP izleyici veri toplayıcı
│   ├── worker/            # Dağıtık sıfır disk tanık dizinleyici çalışanı
│   └── seeder/            # Kendini onaran "Önce Tehlike Altındakiler" topluluk besleyicisi (tam + kısmi dilim üstlenme + DHT yenileme)
├── cmd/
│   ├── openface/          # Birleşik CLI
│   ├── openface-api/      # Katalog API, BEP-19 WebSeed yönlendiricisi, yansı eşzamanlama, anahtarsız DHT yeniden yayımlayıcı ve Web Arayüzü
│   └── openface-seeder/   # Bağımsız topluluk besleyici servisi
├── python/                # PyPI `openface-ai` ince sarmalayıcı, sıfır yapılandırmalı `huggingface_hub` kancası ve PEP 427 wheel derleyici
├── web/                   # Sıfır derleme bağımlılıklı ön yüz (statik yansı, IPFS ve Tor uyumlu)
└── deploy/                # Root olmayan çoklu mimari Dockerfile'lar, NAS kitleri (Unraid/CasaOS/TrueNAS/Synology), Homebrew ve Caddy yapılandırması
```

---

## Yerel Geliştirme ve Test

**Go 1.27+** gerektirir (sıfır CGO bağımlılığı):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Katkıda Bulunma ve Lisans

Açık kaynaklı yapay zeka ortak bir kamu yararıdır. Katkılarınızı bekliyoruz — [`CONTRIBUTING.md`](../../CONTRIBUTING.md) ve [`SECURITY.md`](../../SECURITY.md) belgelerine göz atın, bir besleyici düğüm çalıştırın, diskinizde halihazırda bulunan ağırlıkları çapraz besleyin, katalog anlık görüntüsünü yansıtın, model özetlerine tanıklık edin veya [GitHub](https://github.com/openface-ai/openface) üzerinde bir pull request açın.

[MIT Lisansı](../../LICENSE) altında yayımlanmıştır.
