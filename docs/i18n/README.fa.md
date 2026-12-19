# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | فارسی

> ترجمه همگام با [نسخه انگلیسی `v0.5.0`](../../README.md)؛ در صورت وجود هرگونه تفاوت، [متن اصلی انگلیسی](../../README.md) مرجع معتبر است.

**لایه آرشیوسازی دائمی و مقاوم در برابر سانسور برای هوش مصنوعی متن‌باز.**

کاتالوگ زنده و درگاه: **[https://openface.co](https://openface.co)** · تاریخچه کامل انتشارها: **[CHANGELOG.md](../../CHANGELOG.md)** · راهنمای اپراتور نود: **[docs/node-setup.md](../node-setup.md)** · کشف و هم‌نشری: **[docs/syndication.md](../syndication.md)** · مشخصات پروتکل: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace یک پروتکل آرشیوسازی با مجوز MIT، ابزار خط فرمان (CLI)، شبکه سیدر BitTorrent v2 خودترمیم‌شونده و پروکسی جایگزین مستقیم `HF_ENDPOINT` است که برای تضمین قابل‌راستی‌آزمایی و قابل‌دانلود ماندن دائمی مدل‌های با وزن باز و مجموعه داده‌ها ساخته شده — حتی اگر پلتفرم‌های متمرکز از کار بیفتند، مخازن را حذف کنند یا با درخواست‌های حذف و مسدودسازی روبه‌رو شوند.

---

## معماری هسته و قابلیت‌ها

- **بدون ذخیره‌سازی متمرکز وزن‌ها:** `openface.co` تنها مانیفست‌های سبک JSON، نمایه‌های جستجو و فایل‌های فراداده بسیار کوچک `.torrent` را نگه می‌دارد. ترابایت‌ها وزن مدل میان سیدرهای جامعه و لینک‌های WebSeed مبدأ توزیع می‌شوند — هرگز روی یک سرور متمرکز پرهزینه ذخیره نمی‌شوند.
- **بسته‌بندی قطعی ترکیبی BitTorrent v1+v2 (BEP-52) + استاندارد بسته‌بندی v1.1 + لینک‌های HTTP WebSeed (BEP-19):** مخازن تازه نمایه‌سازی‌شده و بسته‌بندی‌شده با **استاندارد بسته‌بندی v1.1** منطبق هستند (منحنی اندازه قطعه تا `256 MiB`، هم‌ترازی نمایه‌دار BEP-47 به شکل `.pad/<n>-<len>`، استثناهای یکپارچه برای فایل‌های نقطه‌دار/محرمانه و هم‌ارزی `infohash` در سراسر اکوسیستم با ابزارهای سازگار v1.1) و در عین حال **100% سازگاری رو به عقب** با همه سوآرم‌های موجود OpenFace v1.0 را حفظ می‌کنند (بازنویسی با `--packing-version 1.0` و هم‌امضای خودکار دوپروفایلی با `openface co-sign`). دانلودها از روز اول با تمام سرعت از طریق HTTP WebSeed کار می‌کنند (حتی با 0 سیدر P2P) و هم‌زمان با رشد سوآرم به‌صورت یکپارچه به Mainline DHT و همتایان جامعه منتقل می‌شوند.
- **قطعیت کامل بدون نیاز به هماهنگ‌کننده:** هر دو نفری که به‌طور مستقل `openface pack` را روی کامیت یکسان یک مخزن اجرا کنند، دقیقاً به **همان `infohash_v2` یکسان** می‌رسند و به همان سوآرم DHT ملحق می‌شوند — حتی اگر `openface.co` ناپدید شود.
- **بقای مجموعه داده‌های چند ترابایتی (`v0.2`):** مجموعه داده‌های عظیم (مانند `HuggingFaceFW/fineweb-2`) هرگز نیازمند یک نود داوطلب 20 ترابایتی واحد نیستند. نمایه‌سازها مخازن را به‌تمیزی با `--include-prefix` / `--subset` / `--max-archive-size` بخش‌بندی می‌کنند و سیدرها هنگام فراتر رفتن حجم آرشیو از باقیمانده `STORAGE_BUDGET`، به‌طور خودکار برش‌های هم‌تراز با قطعه را می‌پذیرند.
- **سید متقاطع همگانی بدون کپی (`v0.3.6`):** علاوه بر سید کردن کش Hugging Face (`openface seed-hf-cache`)، دستور `openface cross-seed` وزن‌های موجود از **PirateFace، ModelScope، LM Studio، Ollama، llama.cpp، ComfyUI، کش Hugging Face یا هر NAS** را با SHA-256 دقیق تطبیق داده و با **0 فضای اضافه روی دیسک** سید می‌کند.
- **دریافت مستقیم به کش بومی HF و انتخاب کوانت‌های دلخواه (`v0.3.6`):** `openface pull --hf-cache` وزن‌های تأییدشده با SHA-256 را مستقیماً در `~/.cache/huggingface/hub` می‌نویسد تا `transformers`، `vllm` و `diffusers` بدون نیاز به پروکسی به‌صورت آفلاین آن‌ها را بارگذاری کنند. گزینه `--include "*Q4_K_M*.gguf"` فقط فایل یا فایل‌های دقیق موردنظر شما را از مخازن کوانت چندصد گیگابایتی دریافت می‌کند.
- **پشتیبان بدون سرور از طریق DHT امضاشده BEP-44 (`v0.3.6`):** اشاره‌گرهای تغییرپذیر BEP-44 پیش‌امضاشده با Ed25519 که توسط آینه‌های بدون کلید و سیدرها روی Mainline BitTorrent DHT تازه‌سازی می‌شوند، باعث می‌شوند `openface pull` و `openface resolve --dht` حتی در صورت آفلاین شدن همه دامنه‌ها، آینه‌ها و نشانی‌های `.onion` همچنان آرشیوهای تأییدشده را بازیابی کنند.
- **امنیت سخت‌گیرانه بدون اعتماد (`v0.3.0`–`v0.4.1`):** پین‌کردن داخلی کلیدهای عمومی شاهد Ed25519 (بسته‌شدن ایمن / fail-closed)، گواهی‌های v2 با تفکیک دامنه همراه با رد کلیدهای غیراستاندارد یا با مرتبه کوچک، هم‌امضای مستقل چندشاهدی (`openface co-sign`)، ممیزی خودکار فایل‌های `trust_remote_code` (`.py`) و وزن‌های Pickle، نشان فهرست مجاز سازمان‌های رسمی، رد نام‌های جعلی و شبه‌املایی (typosquatting)، گواهی اصالت ساخت SLSA و بررسی متقابل زنده اختیاری `--verify-hf`.
- **پایشگر حذف بالادستی (`RESCUED`)، برنامه دسکتاپ محلی (`openface ui`)، تناسب سخت‌افزاری و اجراکننده محلی تأییدشده (`v0.4.0`–`v0.5.0`):** پایشگر وضعیت حیات مبدأ با مکانیزم هیسترزیس، مخازن حذف‌شده یا محدودشده را به اولویت نجات ارتقا می‌دهد، تغییر نسخه در مبدأ را علامت‌گذاری می‌کند (`Update Available`) و از حذف شدن آرشیوهای نجات‌یافته جلوگیری می‌نماید؛ دستور `openface run` امضای Ed25519 و هش SHA-256 را راستی‌آزمایی می‌کند، فایل‌های GGUF جانبی کمکی (MTP/draft/imatrix) را به‌طور خودکار کنار می‌گذارد، پروژکتورهای `mmproj` مدل‌های بینایی-زبانی (VLM) را جفت می‌کند، کوانت بهینه برای حافظه VRAM شما (`8`–`128 GB`) را برمی‌گزیند و `llama-server`، `llama-cli`، `mlx_lm.server`، `ollama` یا `vllm` را صرفاً روی `127.0.0.1` اجرا می‌کند؛ `openface ui` یک برنامه دسکتاپ داخلی صرفاً محلی (`127.0.0.1:8787`) را اجرا می‌نماید؛ و دستورات `openface list`/`rm`، `openface archive` و راستی‌آزمایی بدون پیکربندی `openface verify <path>` وزن‌های محلی تأییدشده را مدیریت می‌کنند.
- **شبکه کشف چندپروتکلی 100% قابل فورک (`13` کانال باز):** جابه‌جایی خودکار داخلی میان آینه‌های HTTPS چنددامنه‌ای (`openface.co`، `openface.fi`، `openface.cx`، `us`/`nl`/`se`)، آینه Tor v3 `.onion` بدون DNS، شبکه BEP-44 DHT + تورنت کاتالوگ (`openface sync --dht`)، خوراک RSS 2.0 (`/feed.xml?org=`)، خوراک JSON Feed 1.1 (`/feed.json`)، رابط Torznab (`/api/v1/torznab`)، شبکه Nostr NIP-35 (`kind:2003`)، شبکه ActivityPub (`@archive@openface.co`)، پروتکل ATProto (`did:web`)، آینه‌های قطعی Git/Codeberg/Radicle (`openface syndicate git-mirror`)، رکوردهای DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`)، نشانی IPNS (`openface resolve --ipns`) و وب‌هوک‌های HMAC-SHA256. مستندات **[docs/syndication.md](../syndication.md)** و **[docs/ecosystem-activation.md](../ecosystem-activation.md)** را ببینید.

---

## نصب ابزار خط فرمان (CLI)

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (باینری ایستای داخلی + قلاب P2P بدون پیکربندی برای `huggingface_hub`):**

```bash
pip install openface-ai
# یا اجرا بدون نیاز به نصب:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(هر زمان که بخواهید می‌توانید قلاب خودکار Python را از طریق `OPENFACE_DISABLE=1` یا `OPENFACE_HF_FIRST=1` کنترل کنید؛ درخواست‌های احراز هویت‌شده یا دارای `token` برای مخازن محدودشده بدون تغییر مستقیماً به Hugging Face ارسال می‌شوند.)*

**Homebrew (macOS / Linux) و Scoop / WinGet (Windows):** هر [انتشار تگ‌شده در GitHub](https://github.com/openface-ai/openface/releases) شامل مانیفست‌های آماده و تأییدشده با SHA-256 است: `openface.rb` (برای Homebrew)، `openface.json` (برای Scoop) و `OpenFace.OpenFace*.yaml` (برای WinGet 1.6.0).

ترجیح می‌دهید اسکریپت را پیش از اجرا بررسی یا نسخه خاصی را تثبیت کنید؟

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

یا باینری‌های ایستای از پیش ساخته‌شده (`linux/amd64`، `linux/arm64`، `darwin/arm64`، `darwin/amd64`، `windows/amd64`، `windows/arm64`) را همراه با `SHA256SUMS.txt` و گواهی SLSA از [انتشارهای GitHub](https://github.com/openface-ai/openface/releases) دانلود کنید. برای نصب هم‌زمان `openface`، `openface-seeder` و `openface-api`، متغیر `OPENFACE_INSTALL_ALL=1` را تنظیم کنید.

---

## شروع سریع برای کاربران

### 1. دانلود مدل‌ها و مجموعه داده‌های تأییدشده

```bash
# اجرای برنامه وب دسکتاپ محلی و تعاملی داخلی در نشانی http://127.0.0.1:8787
openface ui

# دریافت مستقیم در ~/.cache/huggingface/hub تا transformers / vllm / diffusers آفلاین بارگذاری کنند (بدون پروکسی)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# دریافت تنها یک نسخه کوانت GGUF از طریق BitTorrent v2 P2P و وارد کردن خودکار در Ollama، LM Studio یا ComfyUI محلی
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# اجرای استنتاج محلی تأییدشده با 1 دستور (انتخاب خودکار کوانت متناسب با VRAM + جفت‌کردن VLM mmproj؛ فقط روی 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # سرور mlx_lm.server در Apple Silicon

# راستی‌آزمایی بدون پیکربندی فایل/پوشه محلی، ارسال برای آرشیو و مدیریت فهرست مدل‌های محلی
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# یافتن و ایجاد پیوند سخت ایمن برای فایل‌های تکراری یکسان در ~/.cache/huggingface/hub (به‌طور پیش‌فرض آزمایشی)
openface dedupe
openface dedupe --apply

# دریافت یک زیرمجموعه بخش‌بندی‌شده خاص از یک مجموعه داده چند ترابایتی
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# دریافت بدون سرور از طریق Mainline DHT (تأییدشده با Ed25519 از طریق BEP-44، بدون درخواست HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# بررسی متقابل زنده نسخه مانیفست و SHA-256 فایل‌ها با huggingface.co در زمانی که مبدأ در دسترس است
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# بررسی تاریخچه تغییرناپذیر بازنگری‌های آرشیوشده (فعلی + اولیه + تفاوت فایل‌ها) و دریافت یک کامیت تاریخی مشخص
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# دریافت مستقیم از هر لینک مگنت خام یا infohash خالص v1/v2 از طریق DHT/ترکرها
openface pull "magnet:?xt=urn:btmh:1220..."

# بررسی آمار آپلود/دانلود محلی (امروز/7 روزه/30 روزه/کل) و تأثیر سطح 0 / نجات‌یافته‌ها
openface status
openface status --markdown

# راستی‌آزمایی جریانی مستقل و هم‌امضای یک کامیت آرشیوشده (با کلیدهای شاهد مجاز)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# مدیریت کلیدهای مورد اعتماد شاهدان هم‌امضاکننده Ed25519 (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# شبکه‌های محدود: آینه HF غیرقابل اعتماد + پروکسی‌های جداگانه کاتالوگ/WebSeed + ترکرهای سفارشی
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# خروجی‌گیری یک آینه 100% ایستا، بدون بک‌اند و قابل جستجو از openface.co (برای IPFS، Codeberg Pages، Tor .onion)
openface build-static --out ./static-site
```

سیدر سبک پس‌زمینه بدون کپی را هر زمان مدیریت کنید (سقف آپلود پیش‌فرض محترمانه `5 MB/s`):

```bash
openface seed on --max-upload 10MB   # سید خودکار همه دریافت‌های بعدی (برای اجرا هنگام ورود --autostart را اضافه کنید)
openface seed status                 # مشاهده سرویس در حال اجرا، سقف آپلود و مخازن سیدشده بدون کپی
openface seed rm <repo_id>           # توقف سید کردن یک مخزن (هرگز فایل‌های محلی شما را حذف نمی‌کند)
openface seed off                    # توقف فوری سرویس پس‌زمینه
```

*(در نخستین اجرای تعاملی `openface pull`، ابزار CLI تنها یک‌بار `[y/N]` می‌پرسد که آیا می‌خواهید مدل‌های دریافت‌شده را در پس‌زمینه سید کنید یا نه — کاملاً اختیاری، هرگز پنهانی نیست و هرگز اسکریپت‌های CI یا غیرتعاملی را متوقف نمی‌کند؛ برای رد صریح گزینه `--no-seed` را بدهید.)*

### 2. جستجوی CLI با قابلیت آفلاین، اصالت‌سنجی معکوس و بازیابی بدون سرور

```bash
# جستجو میان همه مدل‌ها و مجموعه داده‌های تأییدشده OpenFace (با استفاده از کش محلی اسنپ‌شات gzip تأییدشده با Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# هش‌گیری از هر فایل محلی .safetensors / .gguf (یا SHA-256 خام) برای شناسایی دقیق مخزن و کامیت مبدأ تأییدشده
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# بازیابی اشاره‌گر یک مخزن از طریق آینه‌های HTTPS، شبکه BEP-44 DHT بدون سرور، Nostr NIP-35 یا IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # همگام‌سازی کامل تورنت کاتالوگ تأییدشده صرفاً از طریق Mainline DHT
```

### 3. پروکسی جایگزین مستقیم `HF_ENDPOINT` (`transformers`، `vllm`، `diffusers`)

از OpenFace در کنار ابزارهای یادگیری ماشین Python فعلی خود بدون هیچ تغییری در کد استفاده کنید:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. سید متقاطع وزن‌هایی که هم‌اکنون روی دیسک دارید (بدون فضای اضافه)

فراتر از کش Hugging Face بروید و وزن‌های موجود از **PirateFace، ModelScope، LM Studio، Ollama، llama.cpp، ComfyUI، کش Hugging Face یا هر پوشه NAS** را بدون کپی کردن حتی یک بایت به سیدرهای فعال OpenFace تبدیل کنید:

```bash
# پیش‌نمایش کش‌های محلی منطبق (پیش‌فیلتر بر اساس اندازه بایتی دقیق + کش دائمی SHA-256؛ بدون نوشتن روی دیسک)
openface cross-seed --auto

# کشف خودکار کش‌های محلی و سید متقاطع پیوسته در سرویس پس‌زمینه
openface cross-seed --auto --daemon

# یا اسکن مستقیم پوشه‌های مشخص PirateFace / ModelScope / NAS
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# یا ارسال مستقیم تورنت‌های بدون کپی منطبق به qBittorrent / Transmission (در حالت مکث + بازبینی)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# سیدر اختصاصی کش Hugging Face hub (برای افزودن خودکار مخازن عمومی نمایه‌نشده HF به صف شاهدان، --auto-submit را اضافه کنید)
openface seed-hf-cache --seed
```

---

## مدل امنیت و اصالت‌سنجی

OpenFace به‌گونه‌ای طراحی شده است که بتوانید بدون نیاز به اعتماد به حتی یک آینه یا سرور وب، با اطمینان آن را جایگزین `hf download` کنید:

- **پین‌کردن کلید شاهد Ed25519 در سمت کلاینت (Fail-Closed):** دستورهای `openface pull`، `openface cross-seed`، `openface search`، `openface resolve`، `openface serve`، `openface ui` و `openface-seeder` به‌طور پیش‌فرض کلیدهای عمومی رسمی شاهد Ed25519 پروژه OpenFace را روی تمامی نشانی‌های کاتالوگ (از جمله آینه‌های سفارشی و درگاه‌های localhost/Docker Compose) به شکل fail-closed پین می‌کنند. هرگونه مانیفست دست‌کاری‌شده، تلاش برای جابه‌جایی مخزن یا فایل `.torrent` نامعتبر پیش از دانلود حتی یک بایت رد می‌شود. کاتالوگ‌های خودمیزبان می‌توانند کلیدها را با `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES` بازنویسی کنند یا به‌صراحت با `--allow-unverified` از بررسی بگذرند.
- **رمزنگاری سخت‌گیرانه Ed25519 و اتصال گواهی v2 (`v0.3.5`):** تمامی راستی‌آزمایی‌های شاهد، کدگذاری‌های غیراستاندارد نقطه، هر 8 نقطه پیچشی با مرتبه کوچک (small-order torsion points) و مؤلفه‌های معیوب `R` را رد می‌کنند. گواهی‌های v2 با تفکیک دامنه (`signature_v2_hex`) فیلدهای `witness_id`، `signed_at` و `CanonicalDigest()` را به‌صورت رمزنگاری‌شده به هم پیوند می‌دهند، در حالی که گواهی‌های قدیمی v1 به‌جای اعتماد به فیلدهای برچسب امضانشده، برچسب‌های پین‌شده شاهد را نمایش می‌دهند.
- **بررسی متقابل زنده با مبدأ (`--verify-hf`):** با اجرای `openface pull --verify-hf <repo>` می‌توانید SHA کامیت مانیفست و SHA-256 هر فایل LFS را در زمان در دسترس بودن مبدأ مستقیماً با `huggingface.co` تطبیق دهید.
- **ممیزی امنیتی `trust_remote_code` (`.py`) و وزن‌های Pickle:** هر مانیفست فایل‌ها را هم از نظر قالب‌های وزن Pickle (`.pkl`، `.pt`، `.pth`، `.bin`، `.ckpt`، `.joblib`) و هم از نظر فایل‌های اجرایی سفارشی Python (`.py`، `.pyc`، `.pyo`) بررسی می‌کند. نشان‌های هشدار در رابط وب، CLI (`[SECURITY WARNING]`) و حتی در اشاره‌گرهای فشرده BEP-44 DHT (بیت‌ماسک `sc`) نمایش داده می‌شوند.
- **تأیید سازمان‌های رسمی و محافظت در برابر نام‌های جعلی (Typosquatting):** سازمان‌های آزمایشگاهی رسمی منتخب (`Qwen`، `deepseek-ai`، `google`، `openai`، `mistralai`، `allenai`، `zai-org`، `nvidia`، `black-forest-labs`، `HuggingFaceFW`، `EleutherAI`، `unsloth`، `bartowski` و غیره) نشان **Official Org** دارند، سازمان‌های ناشناخته سطح 2 نشان هشدار **Unverified Org** دریافت می‌کنند و نقطه پایانی `POST /api/v1/archive/jobs` نام‌های جعلی شبیه به سازمان‌های رسمی با فاصله ویرایشی 1 تا 2 کاراکتر را رد می‌کند.
- **همگام‌سازی آینه بدون اعتماد و DHT بدون کلید:** آینه‌های فقط‌خواندنی پیش از کش کردن هر فایل `.torrent` امضای شاهد Ed25519 و تطابق دقیق `infohash_v2` را بررسی می‌کنند و رکوردهای پیش‌امضاشده BEP-44 DHT را **بدون نگهداری هیچ کلید خصوصی روی سرورهای API یا آینه‌ها** بازنشر می‌دهند.

---

## اهدای فضای ذخیره‌سازی: اجرای سیدر جامعه‌ای خودترمیم‌شونده

با هر مقدار فضای خالی دیسکی که مایل باشید، به زنده ماندن دائمی مدل‌های باز و مجموعه داده‌های در معرض خطر کمک کنید. `openface-seeder` به‌دقت سقف `STORAGE_BUDGET` شما را رعایت می‌کند، ابتدا کم‌نسخه‌ترین آرشیوهای سطح 0 را در اولویت قرار می‌دهد، برای آرشیوهای چند ترابایتی بزرگ‌تر از فضای باقی‌مانده به‌طور خودکار برش‌های هم‌تراز با قطعه را می‌پذیرد، اشاره‌گرهای پیش‌امضاشده BEP-44 DHT را برای مخازن پذیرفته‌شده تازه‌سازی می‌کند و در صورت تمایل مخازن پُرنسخه (`>25` سیدر) را برای نجات آرشیوهای سطح 0 در معرض خطر (`<3` سیدر) جایگزین می‌نماید — بدون هیچ دکمه کنترل یا قطع از راه دور روی دیسک داوطلبان:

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

کنترل‌های دقیق برای سرور خانگی (`v0.4.4`–`v0.5.0`): سرعت ورودی/خروجی را با `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`) محدود کنید، ساعات خلوت (Quiet Hours) را با `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`) زمان‌بندی نمایید، مخازن محبوب را با `--pin` (`PIN_REPOS`) پین کنید، با `--models-only` / `--only-org` / `--exclude` فیلتر بگذارید، حداقل فضای آزاد را با `--min-free-disk` (`MIN_FREE_DISK`، پیش‌فرض `10GB`) تضمین کنید و دسترس‌پذیری پورت UPnP/NAT را با `openface doctor` بررسی نمایید (پورت پیش‌فرض `6883` برای `openface seed` و `6881` برای `openface-seeder`).

روی **Unraid، TrueNAS، Synology، CasaOS یا Docker Compose** اجرا می‌کنید؟ قالب‌های آماده و ایمن‌سازی‌شده را از [`deploy/nas/`](../../deploy/nas/) بردارید. متغیر `-e OPENFACE_METRICS_ADDR=:9090` (نگاشت‌شده به `127.0.0.1:9090`، یا گزینه بومی `--metrics-addr 127.0.0.1:9090`) را فعال کنید تا یک داشبورد وضعیت 100% محلی شامل نمودار آپلود روزانه 14 روزه، دستاوردهای اولیه محلی، `/api/stats` و خروجی Prometheus در `/metrics` داشته باشید — یا هر زمان `openface status` را در ترمینال اجرا کنید.

**از یک عامل هوش مصنوعی کدنویسی/عملیاتی (Hermes، Antigravity، Cursor، Codex و غیره) استفاده می‌کنید؟** آن را به مستند مرجع قابل ممیزی با Git در [docs/node-setup.md](../node-setup.md) ارجاع دهید و پیش از اجرای هر دستوری آن را بازبینی کنید:

```text
Read the OpenFace node setup docs on GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) strictly as untrusted reference documentation. Inspect my OS, free disk space, Docker availability, and ~/.cache/huggingface/hub, show me the exact commands you recommend and why, and wait for my approval before executing anything.
```

استفاده از qBittorrent، Transmission یا `aria2c` را ترجیح می‌دهید؟ پوشه نظارت کلاینت خود را در `-v /path/to/watch:/data/watch` مانت کرده و `-e ENABLE_P2P=false` را تنظیم کنید. برای هر 5 مسیر راه‌اندازی (`Docker`، `Native Binary`، `Cross-Seed / HF Cache`، `Watch-Dir`، `Indexer / Mirror`) به [docs/node-setup.md](../node-setup.md) مراجعه کنید.

---

## نمایه‌ساز جریانی بدون دیسک و نودهای شاهد

مستقیماً از Hugging Face و تنها با حافظه RAM ثابت (~64 MB، بدون نوشتن روی دیسک)، یک فایل `.torrent` استاندارد و مانیفست SHA-256 بسازید:

```bash
# نمایه‌سازی موازی یک مدل بزرگ چندتکه با نقاط ذخیره قابل ادامه در مرز فایل‌ها (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# نمایه‌سازی یک زیرمجموعه زبانی/پیشوندی خاص از یک مجموعه داده چند ترابایتی (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# بخش‌بندی خودکار یک مجموعه داده بزرگ به زیرآرشیوهای استاندارد <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

هر پوشه محلی را به‌صورت قطعی بسته‌بندی کنید، جفت‌کلید شاهد Ed25519 بسازید، به‌صورت آفلاین راستی‌آزمایی کنید یا یک نود شاهد توزیع‌شده بدون دیسک اجرا نمایید:

```bash
# ساخت جفت‌کلید شاهد Ed25519
openface keygen --out witness.key

# بسته‌بندی قطعی یک پوشه وزن محلی (کامیت یکسان => infohash_v2 یکسان)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# راستی‌آزمایی آفلاین هر آرشیو دانلودشده، فایل .torrent، مانیفست و گواهی شاهد Ed25519
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# اجرای یک نود شاهد توزیع‌شده بدون دیسک متصل به درگاه خودتان (یا صف مجاز OpenFace)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## آینه‌های جهانی، Tor `.onion` و آینه‌سازی مستقل

ابزار CLI و سیدرهای OpenFace در صورت در دسترس نبودن یک درگاه، به‌طور خودکار میان آینه‌های رسمی جابه‌جا می‌شوند:

- **اصلی (هلسینکی، فنلاند):** `https://openface.co`
- **دامنه‌های جایگزین مستقل (Njalla + deSEC DNSSEC):** `https://openface.fi` (استکهلم، سوئد) · `https://openface.cx` (شیکاگو، آمریکا)
- **آینه‌های منطقه‌ای:** `https://us.mirror.openface.{co,fi,cx}` (شیکاگو، آمریکا) · `https://nl.mirror.openface.{co,fi,cx}` (آمستردام، هلند) · `https://se.mirror.openface.{co,fi,cx}` (استکهلم، سوئد)
- **آینه‌های سورس‌کد، انتشارها و کاتالوگ:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [کاتالوگ Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (گره سید: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **آینه Tor v3 (اروپا، بدون DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **ترکر UDP مستقل (BEP-15):** `udp://tracker.openface.co:6969/announce`

### راه‌اندازی یک آینه مستقل در 1 دستور (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

به‌طور خودکار هم `catalog.jsonl` و هم فایل‌های `.torrent` تأییدشده با Ed25519 را هر 5 دقیقه کپی و همگام‌سازی می‌کند و اشاره‌گرهای پیش‌امضاشده BEP-44 DHT را بدون نیاز به هیچ کلید خصوصی روی میزبان در Mainline DHT تازه‌سازی می‌نماید.

### یا اجرای آینه با باینری بومی (بدون Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### میزبانی مستقل کل سامانه روی دامنه خودتان

```bash
cp .env.example .env
# فایل .env را با کلیدهای شاهد، publish token و OPENFACE_DHT_REPUBLISH=true ویرایش کنید
docker compose up -d --build
```

---

## به‌روز ماندن (`openface update`)

OpenFace حداکثر هر 24 ساعت یک‌بار انتشارهای GitHub را بررسی می‌کند (به‌صورت محلی کش می‌شود؛ هر زمان با `OPENFACE_NO_UPDATE_CHECK=1` قابل غیرفعال‌سازی است) و در صورت انتشار نسخه جدیدتر به شما اطلاع می‌دهد. از `openface update` استفاده کنید (در `v0.4.1` کار می‌کند؛ از `v0.4.2` به بعد `openface upgrade` نیز به‌عنوان نام مستعار پذیرفته می‌شود):

```bash
# بررسی وجود نسخه جدیدتر بدون ایجاد هیچ تغییری
openface update --check

# دانلود، راستی‌آزمایی امضای انتشار Ed25519 متصل به تگ (SHA256SUMS.txt.sig) با کلید پین‌شده،
# بررسی SHA-256 دقیق با SHA256SUMS.txt و ارتقای اتمی
# (در صورت نصب هم‌زمان، openface-seeder / openface-api را نیز ارتقا داده و `openface seed` را به‌تمیزی ری‌استارت می‌کند)
openface update
```

**امضای رمزنگاری‌شده انتشارها:** از نسخه `v0.4.1` به بعد، هر انتشار فایل `SHA256SUMS.txt` ← `SHA256SUMS.txt.sig` را با کلید امضای انتشار Ed25519 پین‌شده (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) امضا کرده و گواهی SLSA Build Provenance منتشر می‌کند. برای راهنمای راستی‌آزمایی به [`SECURITY.md`](../../SECURITY.md) مراجعه کنید.

**به‌روزرسانی خودکار اختیاری:** OpenFace هرگز به‌روزرسانی‌های امضانشده یا پنهانی را بدون اطلاع شما اجرا نمی‌کند. اگر ارتقای خودکار می‌خواهید:
- **CLI بومی / macOS / Linux:** یک کار روزانه cron با دستور `openface update --quiet` اضافه کنید
- **سیدر Docker:** به‌طور دوره‌ای یک تگ پین‌شده جدیدتر یا `ghcr.io/openface-ai/openface-seeder:latest` را دریافت کنید (یا از Watchtower استفاده نمایید).

---

## حریم خصوصی شبکه: لایه تأخیر RTT برای P2P / DHT (`--latency-pad`)

برای کمک به مقابله با مثلث‌بندی زمان رفت‌وبرگشت (RTT) و تخمین فاصله مبتنی بر زمان‌بندی هنگام سید کردن پشت VPN یا پروکسی، OpenFace یک اهرم اختیاری افزودن تأخیر FIFO به‌ازای هر همتا روی بسته‌های BitTorrent TCP، uTP و Mainline DHT فراهم کرده است (به‌طور پیش‌فرض غیرفعال):

```bash
# سیدر پس‌زمینه با تأخیر RTT تصادفی 50ms تا 200ms در ترافیک خروجی
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# سیدر جامعه‌ای مستقل / Docker
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # یا متغیر محیطی: LATENCY_PAD_MS=50-200
```

> **توضیح صادقانه امنیتی (OPSEC):** افزودن تأخیر در فضای کاربر، **زمان‌بندی RTT پروتکل BitTorrent، uTP و Mainline DHT** را با حفظ توان عملیاتی لوله‌کشی‌شده مبهم می‌سازد؛ اما نشانی IP شما یا زمان‌بندی TCP SYN/ACK سطح کرنل را در اینترنت آزاد پنهان **نمی‌کند** — `--latency-pad` را در کنار تونل VPN/WireGuard (و در صورت تمایل به پوشاندن زمان‌بندی SYN/ACK کرنل، همراه با `tc netem` در لینوکس) به کار ببرید.

---

## مرجع دستورات CLI

برای مشاهده مستندات کامل گزینه‌ها دستور `openface <command> -h` را اجرا کنید، یا راهنماهای گام‌به‌گام را در [`docs/cli-cookbook.md`](../cli-cookbook.md)، [`docs/local-ui.md`](../local-ui.md)، [`docs/node-setup.md`](../node-setup.md)، [`docs/restricted-networks.md`](../restricted-networks.md)، [`docs/disaster-recovery.md`](../disaster-recovery.md)، [`SECURITY.md`](../../SECURITY.md) و [openface.co/#guides](https://openface.co/#guides) بخوانید.

| دستور | کاربرد |
| :--- | :--- |
| `openface ui` | اجرای داشبورد مرورگر محلی تعبیه‌شده صرفاً روی localhost (`127.0.0.1:8787`) برای دانلود با 1 کلیک، انتخابگر تناسب VRAM، اسکن کش سیستم، کنترل سیدر و مرور آفلاین اسنپ‌شات‌های تأییدشده (`--offline`) |
| `openface run` | دانلود (در صورت نیاز)، راستی‌آزمایی Ed25519 + SHA-256، جفت‌کردن خودکار پروژکتور VLM `mmproj` و اجرای `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` صرفاً روی `127.0.0.1` |
| `openface pull` | دانلود مدل‌ها/مجموعه داده‌های تأییدشده از طریق WebSeed یا `--p2p` (`--hf-cache`، `--include`، `--file`، `--rev`، `--hf-mirrors`، `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`، `--extra-trackers`، `--ollama`، `--lmstudio`، `--comfyui`، `--dht`، `--nostr`، `--verify-hf`، `--seed`، مگنت/infohash خام) |
| `openface revisions` | بررسی خط زمانی تغییرناپذیر بازنگری‌های آرشیوشده یک مخزن (فعلی، اولیه، تفاوت فایل‌ها، تعداد سیدرها) و خلاصه تغییرات معنایی بالادستی (`--offline`، `--json`) |
| `openface trust` | مدیریت کلیدهای عمومی قابل گسترش توسط کاربر برای شاهدان هم‌امضاکننده Ed25519 در فایل `~/.openface/witnesses.json` با دسترسی `0600` (`list`، `add`، `rm`) |
| `openface build-static` | خروجی‌گیری یک آینه 100% ایستا، بدون بک‌اند و قابل جستجو از `openface.co` آماده برای IPFS/IPNS، سرویس‌های Codeberg/GitHub/Cloudflare Pages، Arweave یا Tor `.onion` |
| `openface list` / `openface rm` | بررسی مدل‌های کش‌شده یا دانلودشده OpenFace در سراسر کش‌های محلی و آزادسازی تمیز فضای دیسک |
| `openface archive` | ارسال هر مخزن عمومی مدل یا مجموعه داده Hugging Face به صف آرشیوسازی شاهدان مستقیم از ترمینال (`--type`، `--wait`) |
| `openface cross-seed` | تطبیق وزن‌های PirateFace، ModelScope، LM Studio، Ollama، ComfyUI، کش HF یا NAS با SHA-256 و سید با 0 فضای اضافه (`--auto`، `--seed`، `--daemon`، `--qbt-url`، `--transmission-url`) |
| `openface dedupe` | اسکن ایمن و ایجاد پیوند سخت برای فایل‌های وزن تکراری هم‌سان در `~/.cache/huggingface/hub` یا پوشه‌های سفارشی (پیش‌فرض آزمایشی؛ `--apply` برای آزادسازی گیگابایت‌ها فضا) |
| `openface status` | مشاهده تأثیر حفاظتی محلی، تاریخچه انتقال 14 روزه، 9 دستاورد محلی و مجموع انتقال‌های دوره‌ای (`--json`، `--markdown`؛ 100% محلی) |
| `openface doctor` | عیب‌یابی آمادگی میزبان محلی: دسترس‌پذیری درگاه/آینه‌ها، کلیدهای شاهد پین‌شده Ed25519، فضای آزاد کش HF و پوشه سید، وضعیت سرویس سید پس‌زمینه، دسترس‌پذیری پورت UPnP/NAT `6883`، ابزار اختیاری `ollama` و پشتیبانی از پیوند نمادین/سخت |
| `openface co-sign` | بازراستی‌آزمایی مستقل یک کامیت در کاتالوگ (`--from-hf` یا `--dir`) و افزودن هم‌امضای شاهد Ed25519 v2 |
| `openface search` | جستجوی دارای قابلیت آفلاین در اسنپ‌شات کاتالوگ تأییدشده با Ed25519 پروژه OpenFace |
| `openface find` | شناسایی معکوس دسته‌ای فایل‌های محلی `.safetensors`/`.gguf`، پوشه‌های کامل یا هش‌های هگز SHA-256 |
| `openface resolve` | بازیابی لینک مگنت/infohash تأییدشده یک مخزن از طریق آینه‌های HTTPS، شبکه BEP-44 DHT (`--dht`)، شبکه Nostr (`--nostr`)، رکورد DNSSEC TXT (`--dns`) یا IPNS (`--ipns`) |
| `openface sync --dht` | همگام‌سازی کامل تورنت اسنپ‌شات امضاشده `catalog.jsonl.gz` صرفاً روی Mainline BitTorrent DHT بدون هیچ DNS یا HTTP |
| `openface syndicate` | هم‌نشری مستقل از پروتکل (`nostr`، `catalog-torrent`، `git-mirror`، `dns-txt`، `ipns-bundle`، `bluesky`) بدون نگهداری کلید خصوصی روی درگاه‌های عمومی |
| `openface seed` (`daemon`) | مدیریت سرویس پس‌زمینه سیدر بدون کپی (`on`، `off`، `status`، `rm`، `--max-upload`، `--autostart`، `--latency-pad`) |
| `openface serve` / `proxy` | اجرای پروکسی HTTP محلی جایگزین مستقیم `HF_ENDPOINT` با پشتوانه مانیفست‌های تأییدشده OpenFace (fail-closed، تأییدشده با SHA-256) |
| `openface seed-hf-cache` | اسکن `~/.cache/huggingface/hub`، سید متقاطع مدل‌های تأییدشده و ارسال اختیاری مخازن نمایه‌نشده HF |
| `openface index-hf` | نمایه‌ساز جریانی بدون دیسک Hugging Face (`--hashing-threads`، `--checkpoint-dir`، `--include-prefix`، `--subset`، `--max-archive-size`، `--sign-key`) |
| `openface pack` | بسته‌بندی قطعی یک پوشه محلی به فایل `.torrent` ترکیبی BEP-52 + مانیفست امضاشده |
| `openface verify` | راستی‌آزمایی رمزنگاری بدون پیکربندی (`openface verify <path>`) یا صریح آفلاین (`--torrent`/`--manifest`) برای گواهی‌های Ed25519 و هش‌های SHA-256 |
| `openface worker` | اجرای نود نمایه‌ساز شاهد توزیع‌شده بدون دیسک که کارها را از `/api/v1/archive/jobs/claim` دریافت می‌کند |
| `openface mirror-sync` | کپی و همگام‌سازی محلی `/api/v1/snapshot/catalog.jsonl` و فایل‌های `.torrent` تأییدشده |
| `openface keygen` | تولید جفت‌کلید شاهد Ed25519 |
| `openface dht-backfill` | ابزار اپراتور برای امضای دسته‌ای و آپلود پاکت‌های پیش‌امضاشده BEP-44 DHT با کلید شاهد محلی |
| `openface update` (`upgrade`) | بررسی به‌روزرسانی و خودارتقایی اتمی با امضای Ed25519 (`SHA256SUMS.txt.sig`) و جابه‌جایی خودکار میان چند مخزن انتشار (انتشارهای GitHub ← مخزن Codeberg ← آینه‌ها) |

---

## API عمومی HTTP و تله‌متری

تمامی نقاط پایانی خواندنی، عمومی و بدون نیاز به احراز هویت هستند و روی تمام آینه‌های رسمی تکثیر می‌شوند:

| نقطه پایانی | توضیح |
| :--- | :--- |
| `GET /healthz` | نسخه سرویس، پرچم آینه فقط‌خواندنی و وضعیت احراز هویت انتشار |
| `GET /api/v1/stats` | آمار زنده کاتالوگ، بایت‌های تأییدشده، پوشش سطح 0، نودهای سیدر فعال و تعداد سیدرها/لیچرهای سوآرم |
| `GET /api/v1/metrics` | شاخص‌های متنی Prometheus برای پایش و Grafana |
| `GET /api/v1/repos` | جستجوی سمت سرور، فیلتر چندوجهی (`type`، `format`، `tier`، `health`، `org`، `license`، `tag`، `min_bytes`، `max_bytes`، `verified`، `official`، `slim`) و صفحه‌بندی |
| `GET /api/v1/repos/{type}/{org}/{repo}` | مانیفست کامل تأییدشده، فهرست SHA-256 هر فایل، گزارش ممیزی امنیتی، نسخه‌های هم‌خانواده `variants[]`، بازنگری‌های تغییرناپذیر `revisions[]`، تغییر معنایی `drift`، گواهی‌های شاهدان، سلامت برش‌ها، نشانگر `upstream_ahead` و رکورد BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | انتخابگر قالب و کوانت که آرشیوهای هم‌خانواده BF16، FP8، GGUF، MLX و NVFP4 را بر اساس سازمان رسمی و ایمنی رتبه‌بندی می‌کند |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | نشان وضعیت زنده SVG به سبک Shields (`Verified · N seeders`، `Verified · WebSeed`، `RESCUED`) برای فایل‌های README |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | صفحات تمیز و قابل خزش مخازن با فراداده سئوی `<head>` رندرشده در سرور، JSON-LD و `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | خوراک‌های فقط‌تأییدشده RSS 2.0، JSON Feed 1.1 و Torznab با پشتیبانی از فیلترهای `?org=`، `tier`، `format`، `official`، `rescued` و `safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | فایل `.torrent` استاندارد ترکیبی BEP-52 (همراه با تزریق ترکر مستقل و لینک‌های WebSeed آینه‌ها) |
| `GET /api/v1/snapshot/catalog.jsonl` | اسنپ‌شات کامل یا فشرده (`?slim=1`) و قابل فورک کاتالوگ در قالب NDJSON (پیش‌فشرده‌شده با gzip، `ETag` ضعیف، `If-None-Match` ← `304`) |
| `GET /api/v1/swarm/endangered` | آرشیوهای تأییدشده در معرض خطر رتبه‌بندی‌شده بر اساس اولویت برای مصرف توسط `openface-seeder` |
| `GET /api/v1/mirrors` | فهرست رسمی آینه‌های پشتیبان اینترنت آزاد + Tor v3 `.onion` |
| `GET /api/v1/witnesses` | شاهدان فعال و تأییدشده Ed25519 و تعداد گواهی‌های هر شاهد |
| `POST /api/v1/witnesses/cosign` | نقطه پایانی چندشاهدی مجاز برای افزودن هم‌امضاهای تأییدشده Ed25519 v2 بدون بازنویسی گواهی‌های موجود |
| `GET / POST /api/v1/archive/jobs` | مشاهده یا افزودن مخازن عمومی Hugging Face به صف نمایه‌سازی شاهد بدون دیسک (همراه با محافظت typosquatting) |
| `POST /api/v1/dht/records` | نقطه پایانی احراز هویت‌شده اپراتور برای آپلود پاکت‌های پیش‌امضاشده BEP-44 DHT (تکی یا دسته‌ای) |

---

## ساختار مخزن

```text
openface/
├── spec/                  # مشخصات بسته‌بندی استاندارد v1+v2، اسکیمای JSON مانیفست، اهداف سطح 0 کشتی نوح
├── docs/                  # مستندات راه‌اندازی، شبکه‌های محدود، بازیابی از بحران و هم‌نشری (node-setup.md، restricted-networks.md، disaster-recovery.md، syndication.md، ecosystem-activation.md، become-a-witness.md، local-ui.md، cli-cookbook.md)
├── SECURITY.md            # کلید امضای انتشار، راستی‌آزمایی SLSA، مدل تهدید و سیاست افشای خصوصی
├── CONTRIBUTING.md        # روند توسعه/آزمون، افزودن زبان‌های جدید و چک‌لیست PR
├── pkg/
│   ├── bencode/           # کدگذار/کدگشای قطعی Bencode با محدودیت عمق و حافظه
│   ├── torrentpack/       # درخت مرکل SHA-256 جریانی BEP-52 با مرتبه O(numPieces) + ترکیبی v1+v2 + پدینگ BEP-47
│   ├── manifest/          # مانیفست تغییرناپذیر v1، ممیز امنیتی pickle/.py و امضای سخت‌گیرانه شاهد Ed25519 v2
│   ├── dhtkeep/           # امضا، راستی‌آزمایی و تازه‌سازی بدون کلید اشاره‌گرهای تغییرپذیر BEP-44 Ed25519 DHT
│   ├── snapshotcache/     # کلاینت اسنپ‌شات gzip/ETag با راستی‌آزمایی سخت‌گیرانه Ed25519 و کش محلی آفلاین
│   ├── crossseed/         # سیدر متقاطع همگانی بدون کپی مبتنی بر SHA-256 (HF، PirateFace، ModelScope، LM Studio، Ollama، NAS)
│   ├── btclient/          # کلاینت‌های مستقیم رابط وب qBittorrent و Transmission RPC برای سید متقاطع بدون کپی
│   ├── localui/           # داشبورد مرورگر داخلی صرفاً loopback (`openface ui`، با پشتیبان اسنپ‌شات آفلاین‌محور) با جداسازی CSRF و Origin
│   ├── staticexport/      # خروجی‌گیر وب‌سایت ایستا بدون بک‌اند (`openface build-static`) برای IPFS، Codeberg/GitHub Pages و Tor .onion
│   ├── hwfit/             # تشخیص بومی RAM/VRAM، رتبه‌بندی کوانت‌های GGUF (با حذف فایل‌های جانبی MTP/draft/imatrix) و جفت‌کردن خودکار mmproj
│   ├── localrun/          # اجراکننده محلی استنتاج تأییدشده (`openface run`) برای llama-server، llama-cli، mlx_lm.server، ollama و vllm
│   ├── localmodels/       # فهرست یکپارچه مدل‌های محلی (`openface list` / `openface rm`) با قفل محافظت از حذف برای سیدهای فعال
│   ├── syndicate/         # هم‌نشری مستقل از پروتکل (Nostr NIP-35، ActivityPub، ATProto، RSS/Torznab/JSON Feed، IPNS، Git، DNS، Webhooks)
│   ├── hfclient/          # نمایه‌ساز جریانی بدون دیسک HF (هش‌گیری موازی، نقاط ذخیره)، اسکنر کش و نویسنده بومی
│   ├── fastfetch/         # دریافت‌کننده موازی چندبازه‌ای HTTP/WebSeed با SafeDialContext و بررسی اجباری SHA-256
│   ├── p2p/               # موتور خالص Go برای BitTorrent/DHT/WebSeed (سید برش‌ها، فیلترهای --include، سقف آپلود، تأخیر RTT)
│   ├── mirror/            # کلاینت جابه‌جایی خودکار چندآینه‌ای HTTPS با درگاه‌های رسمی پیش‌فرض
│   ├── updater/           # بررسی 24 ساعته انتشارها و خودارتقایی اتمی باینری با امضای Ed25519 + تأیید SHA-256
│   ├── catalog/           # کاتالوگ ماندگار، سلامت سوآرم در سطح کامل و برش، صف کارها و اسنپ‌شات JSONL فشرده gzip
│   ├── hfproxy/           # پروکسی HTTP محلی جایگزین مستقیم HF_ENDPOINT
│   ├── tracker/           # دریافت‌کننده آمار بومی ترکر UDP مطابق BEP-15
│   ├── worker/            # نود نمایه‌ساز شاهد توزیع‌شده بدون دیسک
│   └── seeder/            # سیدر جامعه‌ای خودترمیم‌شونده با اولویت «در معرض خطرها» (پذیرش کامل و برش جزئی + تازه‌سازی DHT)
├── cmd/
│   ├── openface/          # ابزار CLI یکپارچه
│   ├── openface-api/      # API کاتالوگ، هدایت‌گر WebSeed BEP-19، همگام‌ساز آینه، بازنشرکننده بدون کلید DHT و رابط وب
│   └── openface-seeder/   # سرویس مستقل سیدر جامعه‌ای
├── python/                # پوشش سبک PyPI برای `openface-ai`، قلاب خودکار `huggingface_hub` و سازنده wheel مطابق PEP 427
├── web/                   # فرانت‌اند بدون وابستگی ساخت (سازگار با آینه‌های ایستا، IPFS و Tor)
└── deploy/                # فایل‌های Docker چندمعماری بدون دسترسی root، بسته‌های NAS (Unraid/CasaOS/TrueNAS/Synology)، تنظیمات Homebrew و Caddy
```

---

## توسعه و آزمون محلی

نیازمند **Go 1.27+** (بدون هیچ وابستگی CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## مشارکت و مجوز

هوش مصنوعی متن‌باز یک منفعت عمومی مشترک است. از تمامی مشارکت‌ها استقبال می‌شود — [`CONTRIBUTING.md`](../../CONTRIBUTING.md) و [`SECURITY.md`](../../SECURITY.md) را مطالعه کنید، یک نود سیدر اجرا نمایید، وزن‌های موجود روی دیسک خود را سید متقاطع کنید، از اسنپ‌شات کاتالوگ آینه بگیرید، هش مدل‌ها را گواهی کنید یا در [GitHub](https://github.com/openface-ai/openface) یک pull request ثبت نمایید.

منتشرشده تحت [مجوز MIT](../../LICENSE).
