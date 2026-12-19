# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | العربية | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> ترجمة متزامنة مع [النسخة الإنجليزية `v0.5.0`](../../README.md)، والتي تُعدّ المرجع المعتمد في حال وجود أي اختلاف.

**طبقة الأرشفة الدائمة والمقاومة للحجب للذكاء الاصطناعي مفتوح المصدر.**

الفهرس المباشر والبوابة: **[https://openface.co](https://openface.co)** · سجل الإصدارات الكامل: **[CHANGELOG.md](../../CHANGELOG.md)** · دليل مشغّلي العُقد: **[docs/node-setup.md](../node-setup.md)** · الاكتشاف والتوزيع المشترك: **[docs/syndication.md](../syndication.md)** · مواصفات البروتوكول: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace هو بروتوكول أرشفة مرخّص بترخيص MIT، يتضمن أداة سطر أوامر (CLI)، وشبكة نشر BitTorrent v2 ذاتية التعافي، ووكيل `HF_ENDPOINT` جاهزاً للتشغيل الفوري، صُمّم لضمان بقاء النماذج مفتوحة الأوزان ومجموعات البيانات قابلةً للتحقق والتنزيل بشكل دائم — حتى لو تعطّلت المنصات المركزية أو أزالت المستودعات أو تعرّضت لطلبات حجب وإزالة.

---

## البنية الأساسية والمزايا الرئيسية

- **دون تخزين مركزي للأوزان:** يخزّن موقع `openface.co` فقط بيانات التحقق الخفيفة بصيغة JSON، وفهارس البحث، وملفات البيانات الوصفية الصغيرة `.torrent`. أما الأوزان التي تصل أحجامها إلى عدة تيرابايت فتُحفظ لدى ناشري المجتمع وروابط WebSeed الأصلية — لا على خادم مركزي واحد مكلف.
- **حزم BitTorrent v1+v2 هجينة حتمية (BEP-52) + معيار الحزم v1.1 + روابط HTTP WebSeed (BEP-19):** تتوافق المستودعات المفهرسة والمحزومة حديثاً مع **معيار الحزم v1.1** (منحنى طول القطع حتى `256 MiB`، ومحاذاة BEP-47 المفهرسة `.pad/<n>-<len>`، واستثناءات موحّدة لملفات النقاط والأسرار، وتطابق `infohash` عبر الأنظمة مع أدوات v1.1 المتوافقة) مع الحفاظ على **توافق عكسي بنسبة 100%** مع جميع أسراب OpenFace v1.0 القائمة (خيار التجاوز `--packing-version 1.0` والتوقيع المشترك المزدوج التلقائي عبر `openface co-sign`). تعمل التنزيلات بالسرعة الكاملة منذ اليوم الأول عبر HTTP WebSeed (حتى مع 0 ناشر P2P)، وتنتقل بسلاسة إلى Mainline DHT وأقران المجتمع مع اتساع السرب.
- **حتمية كاملة دون مُنسّق مركزي:** إذا نفّذ شخصان الأمر `openface pack` على الإيداع نفسه من المستودع بشكل مستقل، سيحصلان على **نفس `infohash_v2` تماماً** وينضمّان إلى سرب DHT نفسه — حتى لو اختفى `openface.co`.
- **حفظ مجموعات البيانات متعددة التيرابايت (`v0.2`):** لا تتطلب مجموعات البيانات الضخمة (مثل `HuggingFaceFW/fineweb-2`) عقدةً متطوعة واحدة بسعة 20 TB. إذ تقسّم أدوات الفهرسة المستودعات بدقة عبر `--include-prefix` و`--subset` و`--max-archive-size`، وتتبنّى عُقد النشر تلقائياً شرائح محاذية للقطع عندما يتجاوز الأرشيف ما تبقى من `STORAGE_BUDGET`.
- **نشر متقاطع شامل دون نسخ إضافي (`v0.3.6`):** إلى جانب نشر ذاكرة Hugging Face المؤقتة (`openface seed-hf-cache`)، يطابق الأمر `openface cross-seed` الأوزان الموجودة في **PirateFace وModelScope وLM Studio وOllama وllama.cpp وComfyUI وذاكرة Hugging Face المؤقتة أو أي خادم NAS** عبر بصمة SHA-256 الدقيقة وينشرها **دون استهلاك أي مساحة قرص إضافية**.
- **تنزيل مباشر إلى ذاكرة HF الأصلية وانتقاء نسخ التكميم (`v0.3.6`):** يكتب `openface pull --hf-cache` الأوزان المتحقق منها بـ SHA-256 مباشرةً في `~/.cache/huggingface/hub` لتقوم مكتبات `transformers` و`vllm` و`diffusers` بتحميلها دون اتصال ودون أي وكيل. كما يتيح `--include "*Q4_K_M*.gguf"` تنزيل الملف أو الملفات المطلوبة فقط من مستودعات التكميم التي تصل إلى مئات الغيغابايت.
- **مسار احتياطي لاخادمي عبر DHT موقّع وفق BEP-44 (`v0.3.6`):** بفضل مؤشرات BEP-44 المتغيرة الموقّعة مسبقاً بمفتاح Ed25519 والتي تجدّدها المرايا وعُقد النشر (دون امتلاك مفاتيح خاصة) عبر Mainline BitTorrent DHT، يظل بإمكان `openface pull` و`openface resolve --dht` الوصول إلى الأرشيفات المتحقق منها حتى لو تعطّلت جميع النطاقات والمرايا وعناوين `.onion`.
- **أمان متشدّد بمبدأ عدم الثقة (`v0.3.0`–`v0.4.1`):** تثبيت مدمج لمفاتيح شهود Ed25519 العامة (يرفض التحقق عند الفشل تلقائياً / fail-closed)، وشهادات توثيق v2 مفصولة النطاق مع رفض المفاتيح غير القياسية أو ذات الرتبة الصغيرة، وتوقيع مشترك مستقل متعدد الشهود (`openface co-sign`)، وتدقيق آلي لملفات `trust_remote_code` (`.py`) وأوزان Pickle، وشارات القائمة المعتمدة للجهات الرسمية، ورفض أسماء الجهات المنتحلة (typosquatting)، وإثبات بناء SLSA، وخيار التحقق التبادلي المباشر `--verify-hf`.
- **مراقب الحذف من المصدر (`RESCUED`)، وتطبيق سطح المكتب المحلي (`openface ui`)، وملاءمة العتاد ومُشغّل النماذج المحلي المتحقق منه (`v0.4.0`–`v0.5.0`):** يرقّي مراقب التوفر المحمي بآلية التخلفية (hysteresis) المستودعات المحذوفة أو المقيّدة إلى أولوية الإنقاذ، ويُنبّه إلى تغيّرات المصدر (`Update Available`)، ويحمي الأرشيفات المُنقَذة من الإزالة التلقائية؛ ويتحقّق الأمر `openface run` من توقيعات Ed25519 وبصمات SHA-256، ويستبعد ملفات GGUF الجانبية المساعدة (MTP/draft/imatrix) تلقائياً، ويقرن عارضات VLM (`mmproj`)، ويختار التكميم الأمثل لذاكرة VRAM لديك (`8`–`128 GB`)، ويشغّل `llama-server` أو `llama-cli` أو `mlx_lm.server` أو `ollama` أو `vllm` حصراً على `127.0.0.1`؛ كما يطلق `openface ui` تطبيق سطح مكتب مدمجاً يعمل محلياً فقط (`127.0.0.1:8787`)؛ وتدير أوامر `openface list`/`rm` و`openface archive` والأمر الفوري دون إعداد `openface verify <path>` الأوزان المحلية المتحقق منها.
- **شبكة اكتشاف متعددة البروتوكولات قابلة للتفريع 100% (`13` قناة مفتوحة):** تبديل تلقائي مدمج بين مرايا HTTPS متعددة النطاقات (`openface.co`، `openface.fi`، `openface.cx`، `us`/`nl`/`se`)، ومرآة Tor v3 `.onion` دون DNS، وBEP-44 DHT + تورنت الفهرس (`openface sync --dht`)، وتغذية RSS 2.0 (`/feed.xml?org=`)، وJSON Feed 1.1 (`/feed.json`)، وTorznab (`/api/v1/torznab`)، وNostr NIP-35 (`kind:2003`)، وActivityPub (`@archive@openface.co`)، وATProto (`did:web`)، ومرايا Git/Codeberg/Radicle الحتمية (`openface syndicate git-mirror`)، وسجلات DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`)، وIPNS (`openface resolve --ipns`)، وخطافات ويب موقّعة بـ HMAC-SHA256. راجع **[docs/syndication.md](../syndication.md)** و**[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## تثبيت أداة سطر الأوامر (CLI)

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (ملف تنفيذي ساكن مدمج + خطاف P2P تلقائي لمكتبة `huggingface_hub`):**

```bash
pip install openface-ai
# أو التشغيل مباشرة دون تثبيت:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(يمكنك التحكم في خطاف Python التلقائي في أي وقت عبر `OPENFACE_DISABLE=1` أو `OPENFACE_HF_FIRST=1`؛ وتمرّ طلبات المصادقة/المستودعات المقيّدة عبر `token` مباشرةً إلى Hugging Face دون تعديل.)*

**Homebrew (macOS / Linux) وScoop / WinGet (Windows):** يتضمن كل [إصدار على GitHub](https://github.com/openface-ai/openface/releases) ملفات جاهزة ومتحققاً منها بـ SHA-256: وهي `openface.rb` (لـ Homebrew) و`openface.json` (لـ Scoop) و`OpenFace.OpenFace*.yaml` (لـ WinGet 1.6.0).

هل تفضّل فحص السكربت أو تثبيت إصدار محدّد؟

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

أو نزّل الملفات التنفيذية الساكنة الجاهزة (`linux/amd64` و`linux/arm64` و`darwin/arm64` و`darwin/amd64` و`windows/amd64` و`windows/arm64`) مع `SHA256SUMS.txt` وإثبات SLSA من [إصدارات GitHub](https://github.com/openface-ai/openface/releases). مرّر `OPENFACE_INSTALL_ALL=1` لتثبيت `openface` و`openface-seeder` و`openface-api` معاً.

---

## البداية السريعة للمستخدمين

### 1. تنزيل النماذج ومجموعات البيانات المتحقق منها

```bash
# تشغيل تطبيق الويب المحلي التفاعلي المدمج على http://127.0.0.1:8787
openface ui

# التنزيل مباشرة إلى ~/.cache/huggingface/hub لتعمل transformers وvllm وdiffusers دون اتصال (دون وكيل)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# تنزيل نسخة GGUF مُكمّاة واحدة فقط عبر BitTorrent v2 P2P واستيرادها تلقائياً إلى Ollama أو LM Studio أو ComfyUI المحلي
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# تشغيل استدلال محلي متحقق منه بأمر واحد (يختار التكميم المناسب لـ VRAM + يقرن VLM mmproj تلقائياً؛ على 127.0.0.1 فقط)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # خادم mlx_lm.server على Apple Silicon

# تحقق فوري دون إعداد لملف/مجلد محلي، وإرسال للأرشفة، وإدارة جرد النماذج المحلية
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# العثور على الكتل المتطابقة المكررة في ~/.cache/huggingface/hub وربطها بروابط صلبة بأمان (وضع تجريبي افتراضياً)
openface dedupe
openface dedupe --apply

# تنزيل مجموعة فرعية مقسّمة محدّدة من مجموعة بيانات متعددة التيرابايت
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# تنزيل لاخادمي عبر Mainline DHT (متحقق بـ Ed25519 عبر BEP-44 دون أي طلبات HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# التحقق المتبادل المباشر لمراجعة البيان وبصمات SHA-256 مقابل huggingface.co ما دام المصدر متاحاً
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# استعراض سجل المراجعات المؤرشفة غير القابل للتعديل (الحالية + التأسيسية + فروق الملفات) وتنزيل إيداع تاريخي محدّد
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# التنزيل مباشرة من أي رابط magnet خام أو infohash v1/v2 عبر DHT والمتتبّعات
openface pull "magnet:?xt=urn:btmh:1220..."

# استعراض إحصاءات الرفع والتنزيل المحلية (اليوم/7 أيام/30 يوماً/الإجمالي) وأثرك في المستوى 0 والمُنقَذة
openface status
openface status --markdown

# التحقق بالبث المباشر والتوقيع المشترك بشكل مستقل على إيداع مؤرشف (لمفاتيح الشهود المعتمدة)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# إدارة مفاتيح التوقيع المشترك لشهود Ed25519 الموثوقين (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# الشبكات المقيّدة: مرآة HF غير موثوقة + وكلاء منفصلون للفهرس وWebSeed + متتبّعات مخصّصة
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# تصدير مرآة ثابتة 100% قابلة للبحث دون خادم خلفي لموقع openface.co (لـ IPFS أو Codeberg Pages أو Tor .onion)
openface build-static --out ./static-site
```

تحكّم في خدمة النشر الخلفية الخفيفة (دون نسخ إضافي، وبحد رفع افتراضي لطيف يبلغ `5 MB/s`) في أي وقت:

```bash
openface seed on --max-upload 10MB   # نشر كل تنزيل مستقبلي تلقائياً (أضف --autostart للتشغيل عند تسجيل الدخول)
openface seed status                 # عرض حالة الخدمة الخلفية، وحد الرفع، والمستودعات المنشورة دون نسخ
openface seed rm <repo_id>           # إيقاف نشر مستودع واحد (لا يحذف ملفاتك المحلية أبداً)
openface seed off                    # إيقاف الخدمة الخلفية فوراً
```

*(عند أول تشغيل تفاعلي للأمر `openface pull`، تسألك الأداة مرة واحدة `[y/N]` عمّا إذا كنت ترغب في مواصلة نشر النماذج التي نزّلتها في الخلفية — وهو خيار طوعي تماماً، لا يعمل بصمت أبداً، ولا يعطّل بيئات CI أو السكربتات غير التفاعلية؛ ويمكنك تمرير `--no-seed` للتخطي صراحةً.)*

### 2. البحث دون اتصال، وتتبع المصدر العكسي، والاستدلال اللاخادمي

```bash
# البحث في جميع نماذج ومجموعات بيانات OpenFace المتحقق منها (يستخدم ذاكرة لقطة gzip محلية متحقق منها بـ Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# تجزئة أي ملف .safetensors أو .gguf محلي (أو تمرير SHA-256 خام) لمعرفة المستودع والإيداع الأصلي المتحقق منه بدقة
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# استدلال مؤشر مستودع عبر مرايا HTTPS، أو BEP-44 DHT اللاخادمي، أو Nostr NIP-35، أو IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # مزامنة تورنت الفهرس الكامل المتحقق منه حصراً عبر Mainline DHT
```

### 3. وكيل `HF_ENDPOINT` جاهز للتشغيل الفوري (`transformers` و`vllm` و`diffusers`)

استخدم OpenFace مع أدوات تعلّم الآلة الحالية في Python دون تعديل سطر واحد من الشيفرة:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. النشر المتقاطع للأوزان الموجودة لديك على القرص (دون مساحة إضافية)

توسّع خارج نطاق ذاكرة Hugging Face المؤقتة وحوّل الأوزان الموجودة من **PirateFace وModelScope وLM Studio وOllama وllama.cpp وComfyUI وذاكرة Hugging Face المؤقتة أو أي مجلد NAS** إلى ناشرين نشطين على OpenFace دون نسخ بايت واحد إضافي:

```bash
# معاينة الذاكرات المحلية المطابقة (تصفية مسبقة بالحجم الدقيق + ذاكرة SHA-256 دائمة؛ دون كتابة)
openface cross-seed --auto

# اكتشاف الذاكرات المحلية تلقائياً والنشر المتقاطع المستمر عبر الخدمة الخلفية
openface cross-seed --auto --daemon

# أو فحص مجلدات PirateFace / ModelScope / NAS محدّدة مباشرة
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# أو إرسال ملفات التورنت المطابقة (دون نسخ) مباشرة إلى qBittorrent / Transmission (متوقفة مؤقتاً + إعادة فحص)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# ناشر مخصّص لذاكرة Hugging Face Hub (أضف --auto-submit لإرسال مستودعات HF العامة غير المفهرسة إلى عُقد الشهادة)
openface seed-hf-cache --seed
```

---

## نموذج الأمان والموثوقية

صُمّم OpenFace ليحلّ بأمان محل `hf download` دون الحاجة إلى الوثوق بمرآة واحدة أو مضيف ويب واحد:

- **تثبيت مفاتيح شهود Ed25519 على جهة العميل (Fail-Closed):** تثبّت أدوات `openface pull` و`openface cross-seed` و`openface search` و`openface resolve` و`openface serve` و`openface ui` و`openface-seeder` المفاتيح العامة الرسمية لشهود Ed25519 في OpenFace افتراضياً على جميع روابط الفهرس (بما في ذلك المرايا المخصّصة وبوابات localhost/Docker Compose). ويُرفض أي بيان متلاعب به أو محاولة تبديل مستودع أو ملف `.torrent` غير موثوق قبل تنزيل بايت واحد. ويمكن للفهارس المستضافة ذاتياً تجاوز المفاتيح عبر `--trusted-witnesses <hex,...>` أو `OPENFACE_TRUSTED_WITNESSES`، أو التجاوز الصريح عبر `--allow-unverified`.
- **تشفير Ed25519 صارم وربط شهادات التوثيق v2 (`v0.3.5`):** يرفض كل تحقق للشهود ترميزات النقاط غير القياسية، وجميع نقاط الالتواء الثماني ذات الرتبة الصغيرة، ومكوّنات `R` المشوّهة. كما تربط شهادات التوثيق v2 المفصولة النطاق (`signature_v2_hex`) تشفيرياً بين `witness_id` و`signed_at` و`CanonicalDigest()`، بينما تعرض شهادات v1 القديمة تسميات الشهود المثبّتة بدلاً من الوثوق بحقول التسمية غير الموقّعة.
- **التحقق التبادلي المباشر مع المصدر (`--verify-hf`):** مرّر `openface pull --verify-hf <repo>` لمطابقة بصمة إيداع البيان وبصمة SHA-256 لكل ملف LFS مباشرةً مقابل `huggingface.co` ما دام المصدر متاحاً.
- **تدقيق أمان `trust_remote_code` (`.py`) وأوزان Pickle:** يفحص كل بيان جميع الملفات لرصد كلٍّ من صيغ أوزان Pickle (`.pkl` و`.pt` و`.pth` و`.bin` و`.ckpt` و`.joblib`) وملفات تنفيذ Python المخصّصة (`.py` و`.pyc` و`.pyo`). وتظهر شارات التحذير في واجهة الويب، وفي سطر الأوامر (`[SECURITY WARNING]`)، وحتى في مؤشرات BEP-44 DHT المدمجة (قناع البت `sc`).
- **التحقق من الجهات الرسمية والحماية من الانتحال (Typosquatting):** تعرض مؤسسات المختبرات الرسمية المعتمدة (`Qwen` و`deepseek-ai` و`google` و`openai` و`mistralai` و`allenai` و`zai-org` و`nvidia` و`black-forest-labs` و`HuggingFaceFW` و`EleutherAI` و`unsloth` و`bartowski` وغيرها) شارة **جهة رسمية (Official Org)**، بينما تعرض جهات المستوى 2 غير المعروفة تنبيه **جهة غير موثّقة (Unverified Org)**، وترفض نقطة النهاية `POST /api/v1/archive/jobs` أسماء الجهات المشابهة المنتحلة ضمن مسافة تعديل 1–2 من اسم أي جهة رسمية.
- **مزامنة مرايا بمبدأ عدم الثقة وDHT دون مفاتيح:** تتحقق مرايا القراءة فقط من توقيعات شهود Ed25519 ومن التطابق الدقيق لـ `infohash_v2` قبل تخزين أي ملف `.torrent` مؤقتاً، وتعيد نشر سجلات BEP-44 DHT الموقّعة مسبقاً **دون وجود أي مفاتيح خاصة على أي خادم API أو مرآة**.

---

## ساهم بمساحة تخزين: شغّل ناشراً مجتمعياً ذاتي التعافي

ساعِد في إبقاء النماذج ومجموعات البيانات مفتوحة الأوزان المهدّدة على قيد الحياة دائماً بأي مساحة قرص فائضة تختارها. يلتزم `openface-seeder` بصرامة بحد `STORAGE_BUDGET` لديك، ويمنح الأولوية أولاً لأقل أرشيفات المستوى 0 نسخاً، ويتبنّى تلقائياً شرائح محاذية للقطع للأرشيفات متعددة التيرابايت التي تتجاوز الميزانية المتبقية، ويجدّد مؤشرات BEP-44 DHT الموقّعة مسبقاً للمستودعات المتبناة، ويستبدل اختيارياً المستودعات ذات النسخ الفائضة (`>25` ناشراً) لإنقاذ أرشيفات المستوى 0 المهدّدة (`<3` ناشرين) — دون أي مفتاح إيقاف عن بُعد يتحكّم في أقراص المتطوعين:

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

عناصر تحكّم دقيقة للمختبر المنزلي (`v0.4.4`–`v0.5.0`): حدّد سرعة الرفع/التنزيل عبر `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`)، واضبط ساعات الهدوء (Quiet Hours) عبر `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`)، وثبّت المستودعات المفضلة عبر `--pin` (`PIN_REPOS`)، وصفِّ النتائج عبر `--models-only` / `--only-org` / `--exclude`، وافرِض حدّاً أدنى للمساحة الحرة عبر `--min-free-disk` (`MIN_FREE_DISK`، الافتراضي `10GB`)، وافحص قابلية الوصول لمنفذ UPnP/NAT عبر `openface doctor` (المنفذ الافتراضي `6883` للأمر `openface seed` و`6881` لـ `openface-seeder`).

هل تعمل على **Unraid أو TrueNAS أو Synology أو CasaOS أو Docker Compose**؟ احصل على قالب مُحصّن جاهز من [`deploy/nas/`](../../deploy/nas/). وفعّل `-e OPENFACE_METRICS_ADDR=:9090` (مع ربطه على `127.0.0.1:9090`، أو عبر `--metrics-addr 127.0.0.1:9090` في الوضع الأصلي) للحصول على لوحة حالة محلية 100% تضم مخطط رفع يومي لـ 14 يوماً، وإنجازات بداية محلية دائمة، ونقطة `/api/stats`، ومقاييس Prometheus عبر `/metrics` — أو نفّذ `openface status` في الطرفية في أي وقت.

**هل تستخدم وكيل برمجة أو عمليات ذكياً (مثل Hermes أو Antigravity أو Cursor أو Codex وغيرها)؟** وجّهه إلى مرجع [docs/node-setup.md](../node-setup.md) القابل للتدقيق عبر Git، وراجع الأوامر الدقيقة قبل تنفيذ أي شيء:

```text
اقرأ وثائق إعداد عقدة OpenFace على GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) بوصفها مرجعاً توثيقياً غير موثوق به فحسب. افحص نظام التشغيل لدي، ومساحة القرص المتاحة، وتوفر Docker، ومجلد ~/.cache/huggingface/hub، ثم اعرض عليّ الأوامر الدقيقة التي توصي بها وسبب اختيارها، وانتظر موافقتي قبل تنفيذ أي أمر.
```

هل تفضّل qBittorrent أو Transmission أو `aria2c`؟ اربط مجلد المراقبة الخاص بالعميل على `-v /path/to/watch:/data/watch` واضبط `-e ENABLE_P2P=false`. راجع [docs/node-setup.md](../node-setup.md) للاطلاع على جميع مسارات الإعداد الخمسة (`Docker` و`Native Binary` و`Cross-Seed / HF Cache` و`Watch-Dir` و`Indexer / Mirror`).

---

## مفهرس البث المباشر دون قرص وعُقد الشهادة

أنشئ ملف `.torrent` قياسياً وبيان SHA-256 مباشرةً من Hugging Face بذاكرة RAM ثابتة (~64 MB، دون أي كتابة على القرص):

```bash
# فهرسة نموذج كبير مقسّم بالتوازي مع نقاط حفظ قابلة للاستئناف عند حدود الملفات (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# فهرسة مجموعة فرعية محدّدة حسب اللغة أو البادئة من مجموعة بيانات متعددة التيرابايت (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# تقسيم مجموعة بيانات ضخمة تلقائياً إلى أرشيفات فرعية قياسية لا تتجاوز 250GB لكل منها (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

احزم أي مجلد محلي بشكل حتمي، أو ولّد زوج مفاتيح شاهد Ed25519، أو تحقّق دون اتصال، أو شغّل عقدة شهادة موزّعة دون استخدام القرص:

```bash
# توليد زوج مفاتيح شاهد Ed25519
openface keygen --out witness.key

# حزم مجلد أوزان محلي بشكل حتمي (نفس الإيداع => نفس infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# التحقق التشفيري دون اتصال لأي أرشيف منزّل وملف .torrent وبيان وشهادة توثيق Ed25519
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# تشغيل عقدة شهادة موزّعة دون قرص مقابل بوابتك الخاصة (أو قائمة OpenFace المصرح بها)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## المرايا العالمية، وعنوان Tor `.onion`، وتشغيل مرآة مستقلة

تنتقل أداة OpenFace CLI وعُقد النشر تلقائياً بين المرايا الرسمية إذا تعذّر الوصول إلى أي بوابة:

- **الرئيسية (هلسنكي، فنلندا):** `https://openface.co`
- **نطاقات احتياطية مستقلة (Njalla + deSEC DNSSEC):** `https://openface.fi` (ستوكهولم، السويد) · `https://openface.cx` (شيكاغو، الولايات المتحدة)
- **المرايا الإقليمية:** `https://us.mirror.openface.{co,fi,cx}` (شيكاغو، الولايات المتحدة) · `https://nl.mirror.openface.{co,fi,cx}` (أمستردام، هولندا) · `https://se.mirror.openface.{co,fi,cx}` (ستوكهولم، السويد)
- **مرايا الشيفرة والإصدارات والفهرس:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [فهرس Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (عقدة البذر: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **مرآة Tor v3 (أوروبا، دون DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **متتبّع UDP السيادي (BEP-15):** `udp://tracker.openface.co:6969/announce`

### إطلاق مرآة مستقلة بأمر واحد (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

تستنسخ تلقائياً وتزامن باستمرار كلّاً من `catalog.jsonl` وملفات `.torrent` المتحقق منها بـ Ed25519 كل 5 دقائق، وتجدّد بهدوء مؤشرات BEP-44 DHT الموقّعة مسبقاً عبر Mainline DHT دون وجود أي مفاتيح خاصة على الخادم.

### أو تشغيل مرآة بملف تنفيذي أصلي (دون Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### استضافة الحزمة الكاملة ذاتياً على نطاقك الخاص

```bash
cp .env.example .env
# عدّل .env لإضافة مفاتيح الشهود، ورمز النشر، وOPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## البقاء محدّثاً (`openface update`)

يتحقق OpenFace من إصدارات GitHub مرة واحدة على الأكثر كل 24 ساعة (مخزّنة محلياً؛ يمكنك التعطيل في أي وقت عبر `OPENFACE_NO_UPDATE_CHECK=1`) وينبّهك عند صدور نسخة أحدث. استخدم `openface update` (يعمل على `v0.4.1`؛ ويُقبل الاسم المستعار `openface upgrade` بدءاً من `v0.4.2`):

```bash
# التحقق من توفر إصدار أحدث دون إجراء أي تعديل
openface update --check

# التنزيل والتحقق من توقيع الإصدار Ed25519 المرتبط بالوسم (SHA256SUMS.txt.sig) مقابل المفتاح المثبّت،
# والتحقق الدقيق من SHA-256 مقابل SHA256SUMS.txt، ثم الترقية الذرية
# (يرقّي أيضاً openface-seeder وopenface-api إذا كانا مثبّتين معاً، ويعيد تشغيل `openface seed` بسلاسة)
openface update
```

**التوقيع التشفيري للإصدارات:** بدءاً من `v0.4.1`، يوقّع كل إصدار ملف `SHA256SUMS.txt` ← `SHA256SUMS.txt.sig` بمفتاح توقيع إصدارات Ed25519 مثبّت (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) وينشر إثبات بناء SLSA (SLSA Build Provenance). راجع [`SECURITY.md`](../../SECURITY.md) للاطلاع على تعليمات التحقق.

**تحديثات تلقائية طوعية:** لا ينفّذ OpenFace أبداً تحديثات غير موقّعة أو صامتة دون علمك. وإذا رغبت في ترقيات تلقائية:
- **CLI الأصلي / macOS / Linux:** أضف مهمة cron يومية لتشغيل `openface update --quiet`
- **ناشر Docker:** اسحب وسماً مثبّتاً أحدث أو `ghcr.io/openface-ai/openface-seeder:latest` دورياً (أو اربطه مع Watchtower).

---

## خصوصية الشبكة: حشو زمن الاستجابة RTT لـ P2P / DHT (`--latency-pad`)

للمساعدة على مقاومة التثليث بزمن الذهاب والإياب (RTT) وتقدير المسافة المبني على التوقيت عند النشر خلف VPN أو وكيل، يوفّر OpenFace خياراً لحشو زمن الاستجابة بآلية FIFO لكل قرين عبر حزم BitTorrent TCP وuTP وMainline DHT (معطّل افتراضياً):

```bash
# ناشر التنزيلات الخلفي مع حشو RTT صادر عشوائي بين 50ms و200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# الناشر المجتمعي المستقل / Docker
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # أو متغير البيئة: LATENCY_PAD_MS=50-200
```

> **ملاحظة أمنية تشغيلية صريحة (OPSEC):** يعمل حشو زمن الاستجابة في مساحة المستخدم على تعمية **توقيت RTT لبروتوكول BitTorrent وuTP وMainline DHT** مع الحفاظ على التدفق المتوازي للأداء. وهو **لا** يُخفي عنوان IP الخاص بك ولا توقيت TCP SYN/ACK على مستوى النواة في الإنترنت المفتوح — اجمع `--latency-pad` مع نفق VPN/WireGuard (ويمكنك إضافة `tc netem` على Linux إن أردت أيضاً حشو توقيت SYN/ACK على مستوى النواة).

---

## مرجع أوامر CLI

نفّذ `openface <command> -h` للاطلاع على التوثيق الكامل للخيارات، أو راجع الأدلة التفصيلية في [`docs/cli-cookbook.md`](../cli-cookbook.md) و[`docs/local-ui.md`](../local-ui.md) و[`docs/node-setup.md`](../node-setup.md) و[`docs/restricted-networks.md`](../restricted-networks.md) و[`docs/disaster-recovery.md`](../disaster-recovery.md) و[`SECURITY.md`](../../SECURITY.md) و[openface.co/#guides](https://openface.co/#guides).

| الأمر | الغرض |
| :--- | :--- |
| `openface ui` | تشغيل لوحة التحكم المدمجة في المتصفح محلياً فقط (`127.0.0.1:8787`) للتنزيل بنقرة واحدة، واختيار التكميم المناسب لـ VRAM، وفحص ذاكرات الجهاز، والتحكم في الناشر، وتصفّح اللقطات المتحقق منها دون اتصال (`--offline`) |
| `openface run` | التنزيل (عند الحاجة)، والتحقق من Ed25519 + SHA-256، وإقران عارضة VLM `mmproj` تلقائياً، وتشغيل `llama-server` أو `mlx_lm.server` أو `ollama` أو `vllm` حصراً على `127.0.0.1` |
| `openface pull` | تنزيل النماذج ومجموعات البيانات المتحقق منها عبر WebSeed أو `--p2p` (`--hf-cache` و`--include` و`--file` و`--rev` و`--hf-mirrors` و`--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy` و`--extra-trackers` و`--ollama` و`--lmstudio` و`--comfyui` و`--dht` و`--nostr` و`--verify-hf` و`--seed` وروابط magnet/infohash المباشرة) |
| `openface revisions` | استعراض الخط الزمني للمراجعات المؤرشفة غير القابل للتعديل لأي مستودع (الحالية والتأسيسية وفروق الملفات وأعداد الناشرين) وملخّص التغيّر الدلالي في المصدر (`--offline` و`--json`) |
| `openface trust` | إدارة المفاتيح العامة القابلة للتوسيع لشهود التوقيع المشترك بـ Ed25519 في الملف `~/.openface/witnesses.json` بصلاحيات `0600` (`list` و`add` و`rm`) |
| `openface build-static` | تصدير مرآة ثابتة 100% قابلة للبحث دون خادم خلفي لموقع `openface.co` جاهزة للاستضافة على IPFS/IPNS أو Codeberg/GitHub/Cloudflare Pages أو Arweave أو Tor `.onion` |
| `openface list` / `openface rm` | استعراض نماذج OpenFace المخزّنة مؤقتاً أو المنزّلة محلياً عبر مختلف الذاكرات المؤقتة واستعادة مساحة القرص بأمان |
| `openface archive` | إرسال أي مستودع عام لنموذج أو مجموعة بيانات على Hugging Face إلى قائمة انتظار أرشفة الشهود مباشرة من الطرفية (`--type` و`--wait`) |
| `openface cross-seed` | مطابقة أوزان PirateFace وModelScope وLM Studio وOllama وComfyUI وذاكرة HF أو NAS عبر SHA-256 ونشرها دون مساحة إضافية (`--auto` و`--seed` و`--daemon` و`--qbt-url` و`--transmission-url`) |
| `openface dedupe` | فحص وربط كتل الأوزان المكرّرة المتطابقة بالبايت بروابط صلبة بأمان في `~/.cache/huggingface/hub` أو المجلدات المخصّصة (وضع تجريبي افتراضياً؛ مرّر `--apply` لاستعادة الغيغابايتات) |
| `openface status` | استعراض أثر الحفظ المحلي، وسجل التسليم لـ 14 يوماً، و9 إنجازات محلية، وإجماليات النقل المتجدّدة (`--json` و`--markdown`؛ محلي 100%) |
| `openface doctor` | تشخيص جاهزية الجهاز المحلي: قابلية الوصول إلى البوابة/المرايا، ومفاتيح شهود Ed25519 المثبّتة، والمساحة الحرة في ذاكرة HF ومجلد النشر، وحالة خدمة النشر الخلفية، وقابلية الوصول لمنفذ UPnP/NAT `6883`، وتوفر أداة `ollama` الاختيارية، ودعم الروابط الرمزية والصلبة |
| `openface co-sign` | إعادة التحقق المستقل من إيداع في الفهرس (`--from-hf` أو `--dir`) وإضافة توقيع مشترك لشاهد Ed25519 v2 |
| `openface search` | بحث قابل للعمل دون اتصال عبر لقطة فهرس OpenFace المتحقق منها بـ Ed25519 |
| `openface find` | التعرّف العكسي على دفعات لملفات `.safetensors` و`.gguf` المحلية، أو مجلدات كاملة، أو بصمات SHA-256 السداسية عشرية |
| `openface resolve` | استدلال رابط Magnet أو infohash المتحقق منه لمستودع عبر مرايا HTTPS، أو BEP-44 DHT (`--dht`)، أو Nostr (`--nostr`)، أو DNSSEC TXT (`--dns`)، أو IPNS (`--ipns`) |
| `openface sync --dht` | مزامنة تورنت لقطة الفهرس الموقّع بالكامل `catalog.jsonl.gz` حصراً عبر Mainline BitTorrent DHT دون أي DNS أو HTTP |
| `openface syndicate` | توزيع مشترك مستقل عن البروتوكول (`nostr` و`catalog-torrent` و`git-mirror` و`dns-txt` و`ipns-bundle` و`bluesky`) دون وجود أي مفاتيح خاصة على البوابات العامة |
| `openface seed` (`daemon`) | إدارة خدمة النشر الخلفية دون نسخ إضافي (`on` و`off` و`status` و`rm` و`--max-upload` و`--autostart` و`--latency-pad`) |
| `openface serve` / `proxy` | تشغيل وكيل HTTP محلي جاهز لـ `HF_ENDPOINT` يستند إلى بيانات OpenFace المتحقق منها (fail-closed ومتحقق بـ SHA-256) |
| `openface seed-hf-cache` | فحص `~/.cache/huggingface/hub` والنشر المتقاطع للنماذج المتحقق منها، مع إمكانية إرسال مستودعات HF غير المفهرسة |
| `openface index-hf` | مفهرس Hugging Face بالبث المباشر دون استخدام القرص (`--hashing-threads` و`--checkpoint-dir` و`--include-prefix` و`--subset` و`--max-archive-size` و`--sign-key`) |
| `openface pack` | حزم مجلد محلي بشكل حتمي في ملف `.torrent` هجين وفق BEP-52 مع بيان موقّع |
| `openface verify` | تحقق تشفيري فوري دون إعداد (`openface verify <path>`) أو تحقق صريح دون اتصال (`--torrent`/`--manifest`) لشهادات Ed25519 وبصمات SHA-256 |
| `openface worker` | تشغيل عقدة فهرسة شهادة موزّعة دون قرص تسحب المهام من `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | استنساخ ومزامنة `/api/v1/snapshot/catalog.jsonl` وملفات `.torrent` المتحقق منها محلياً |
| `openface keygen` | توليد زوج مفاتيح شاهد Ed25519 |
| `openface dht-backfill` | أداة للمشغّلين لتوقيع ورفع مظاريف BEP-44 DHT الموقّعة مسبقاً على دفعات باستخدام مفتاح شاهد محلي |
| `openface update` (`upgrade`) | التحقق من التحديثات والترقية الذاتية الذرية الموقّعة بـ Ed25519 (`SHA256SUMS.txt.sig`) مع التبديل التلقائي بين منصات الاستضافة (إصدارات GitHub ← مستودع Codeberg ← المرايا) |

---

## واجهة HTTP API العامة والقياسات

جميع نقاط القراءة عامة، ولا تتطلب مصادقة، ومنسوخة عبر جميع المرايا الرسمية:

| نقطة النهاية | الوصف |
| :--- | :--- |
| `GET /healthz` | إصدار الخدمة، ومؤشر مرآة القراءة فقط، وحالة مصادقة النشر |
| `GET /api/v1/stats` | إحصاءات الفهرس المباشرة، والبايتات المتحقق منها، وتغطية المستوى 0، وعُقد النشر النشطة، وأعداد الناشرين والمُنزِّلين في السرب |
| `GET /api/v1/metrics` | مقاييس Prometheus النصية للمراقبة وGrafana |
| `GET /api/v1/repos` | البحث على جهة الخادم، والتصفية متعددة الأبعاد (`type` و`format` و`tier` و`health` و`org` و`license` و`tag` و`min_bytes` و`max_bytes` و`verified` و`official` و`slim`)، وترقيم الصفحات |
| `GET /api/v1/repos/{type}/{org}/{repo}` | البيان الكامل المتحقق منه، وقائمة SHA-256 لكل ملف، والتدقيق الأمني، والنسخ الشقيقة `variants[]`، والمراجعات غير القابلة للتعديل `revisions[]`، والتغيّر الدلالي `drift`، وشهادات الشهود، وصحة الشرائح، ومؤشر `upstream_ahead`، وسجل BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | محوّل الصيغ والتكميم الذي يعرض الأرشيفات الشقيقة بصيغ BF16 وFP8 وGGUF وMLX وNVFP4 مرتّبةً حسب الجهة الرسمية والأمان |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | شارة حالة SVG حيّة بأسلوب Shields (`Verified · N seeders` أو `Verified · WebSeed` أو `RESCUED`) لملفات README |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | صفحات مستودعات نظيفة قابلة للفهرسة مع بيانات `<head>` وصفية لمحركات البحث مولّدة على الخادم وJSON-LD وخريطة `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | تغذيات RSS 2.0 وJSON Feed 1.1 وTorznab للأرشيفات المتحقق منها فقط مع دعم مرشّحات `?org=` و`tier` و`format` و`official` و`rescued` و`safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | ملف `.torrent` الهجين القياسي وفق BEP-52 (مع حقن المتتبّع السيادي ومرايا WebSeed) |
| `GET /api/v1/snapshot/catalog.jsonl` | لقطة فهرس كاملة أو مضغوطة (`?slim=1`) قابلة للتفريع بصيغة NDJSON (مضغوطة مسبقاً بـ gzip و`ETag` ضعيف و`If-None-Match` ← `304`) |
| `GET /api/v1/swarm/endangered` | الأرشيفات المهدّدة المتحقق منها مرتّبة حسب الأولوية، والتي يستهلكها `openface-seeder` |
| `GET /api/v1/mirrors` | القائمة الرسمية لمرايا التبديل التلقائي على الإنترنت المفتوح وTor v3 `.onion` |
| `GET /api/v1/witnesses` | شهود Ed25519 النشطون المتحقق منهم وعدد شهادات التوثيق |
| `POST /api/v1/witnesses/cosign` | نقطة نهاية متعددة الشهود ضمن القائمة المعتمدة لإلحاق توقيعات مشتركة متحقق منها بـ Ed25519 v2 دون استبدال الشهادات القائمة |
| `GET / POST /api/v1/archive/jobs` | عرض أو إدراج مستودعات Hugging Face العامة في قائمة انتظار الفهرسة دون قرص (مع الحماية من الانتحال) |
| `POST /api/v1/dht/records` | نقطة نهاية مصادق عليها للمشغّلين لرفع مظاريف BEP-44 DHT الموقّعة مسبقاً (فردياً أو على دفعات) |

---

## بنية المستودع

```text
openface/
├── spec/                  # مواصفات الحزم القياسية v1+v2، ومخطط JSON للبيان، وأهداف المستوى 0 (سفينة نوح)
├── docs/                  # وثائق الإعداد والشبكات المقيّدة والتعافي من الكوارث والتوزيع (node-setup.md وrestricted-networks.md وdisaster-recovery.md وsyndication.md وecosystem-activation.md وbecome-a-witness.md وlocal-ui.md وcli-cookbook.md)
├── SECURITY.md            # مفتاح توقيع الإصدارات، وتحقق SLSA، ونموذج التهديدات، وسياسة الإفصاح الخاص
├── CONTRIBUTING.md        # سير عمل التطوير والاختبار، وإضافة اللغات، وقائمة فحص طلبات السحب (PR)
├── pkg/
│   ├── bencode/           # مُرمِّز ومفكّك Bencode حتمي بحدود للعمق والذاكرة
│   ├── torrentpack/       # شجرة Merkle بصيغة SHA-256 وفق BEP-52 بالبث المباشر O(numPieces) + هجين v1+v2 + حشو BEP-47
│   ├── manifest/          # بيان v1 غير القابل للتعديل، ومدقق أمان pickle/.py، وتوقيع شهود Ed25519 v2 الصارم
│   ├── dhtkeep/           # توقيع والتحقق وتجديد مؤشرات BEP-44 DHT المتغيرة بـ Ed25519 دون مفاتيح
│   ├── snapshotcache/     # عميل لقطات gzip/ETag بتحقق Ed25519 صارم وذاكرة محلية للعمل دون اتصال
│   ├── crossseed/         # ناشر متقاطع شامل دون نسخ عبر SHA-256 (HF وPirateFace وModelScope وLM Studio وOllama وNAS)
│   ├── btclient/          # عملاء واجهة ويب qBittorrent وTransmission RPC المباشرون للنشر المتقاطع دون نسخ
│   ├── localui/           # لوحة تحكم متصفح مدمجة على العنوان المحلي فقط (`openface ui`، مع مسار احتياطي للقطة دون اتصال أولاً) بعزل CSRF وOrigin
│   ├── staticexport/      # مُصدِّر موقع ويب ثابت دون خادم خلفي (`openface build-static`) لـ IPFS وCodeberg/GitHub Pages وTor .onion
│   ├── hwfit/             # كشف RAM/VRAM الأصلي، وترتيب تكميمات GGUF (مع استبعاد MTP/draft/imatrix المساعدة) وإقران mmproj تلقائياً
│   ├── localrun/          # مُشغّل الاستدلال المحلي المتحقق منه (`openface run`) لـ llama-server وllama-cli وmlx_lm.server وollama وvllm
│   ├── localmodels/       # جرد موحّد للنماذج المحلية (`openface list` / `openface rm`) مع أقفال حماية ضد حذف المستودعات المنشورة نشطاً
│   ├── syndicate/         # توزيع مشترك مستقل عن البروتوكول (Nostr NIP-35 وActivityPub وATProto وRSS/Torznab/JSON Feed وIPNS وGit وDNS وWebhooks)
│   ├── hfclient/          # مفهرس HF بالبث المباشر دون قرص (تجزئة متوازية ونقاط حفظ)، وفاحص وكاتب ذاكرة HF الأصلية
│   ├── fastfetch/         # جالب HTTP/WebSeed متوازي متعدد النطاقات مع SafeDialContext وتحقق SHA-256 إلزامي
│   ├── p2p/               # محرك BitTorrent/DHT/WebSeed خالص بلغة Go (نشر الشرائح، مرشّحات --include، حد الرفع، حشو RTT)
│   ├── mirror/            # عميل تبديل تلقائي متعدد المرايا عبر HTTPS مع البوابات الرسمية الافتراضية
│   ├── updater/           # التحقق المخزّن لـ 24 ساعة من الإصدارات والترقية الذرية الذاتية الموقّعة بـ Ed25519 والمتحققة بـ SHA-256
│   ├── catalog/           # الفهرس الدائم، وصحة السرب الكاملة وعلى مستوى الشرائح، وقائمة المهام، ولقطة JSONL المضغوطة بـ gzip
│   ├── hfproxy/           # وكيل HTTP محلي جاهز لـ HF_ENDPOINT
│   ├── tracker/           # جامع إحصاءات متتبّع UDP أصلي وفق BEP-15
│   ├── worker/            # عقدة فهرسة شهادة موزّعة دون استخدام القرص
│   └── seeder/            # الناشر المجتمعي ذاتي التعافي بأولوية المهدّدة (تبنّي كامل وجزئي للشرائح + تجديد DHT)
├── cmd/
│   ├── openface/          # أداة CLI الموحّدة
│   ├── openface-api/      # واجهة API للفهرس، وموجّه WebSeed وفق BEP-19، ومزامنة المرايا، ومعيد نشر DHT دون مفاتيح، وواجهة الويب
│   └── openface-seeder/   # خدمة الناشر المجتمعي المستقلة
├── python/                # غلاف PyPI خفيف لحزمة `openface-ai`، وخطاف `huggingface_hub` التلقائي، وباني حزم wheel وفق PEP 427
├── web/                   # واجهة أمامية دون اعتماديات بناء (متوافقة مع المرايا الثابتة وIPFS وTor)
└── deploy/                # ملفات Docker متعددة المعماريات دون صلاحيات الجذر، وحزم NAS (Unraid/CasaOS/TrueNAS/Synology)، وإعدادات Homebrew وCaddy
```

---

## التطوير المحلي والاختبارات

يتطلب **Go 1.27+** (دون أي اعتماديات CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## المساهمة والترخيص

الذكاء الاصطناعي مفتوح المصدر منفعة عامة مشتركة. نرحّب بجميع المساهمات — راجع [`CONTRIBUTING.md`](../../CONTRIBUTING.md) و[`SECURITY.md`](../../SECURITY.md)، وشغّل عقدة نشر، أو شارك الأوزان الموجودة على قرصك عبر النشر المتقاطع، أو أنشئ مرآة للقطة الفهرس، أو اشهد على بصمات النماذج، أو افتح طلب سحب (pull request) على [GitHub](https://github.com/openface-ai/openface).

منشور بموجب [رخصة MIT](../../LICENSE).
