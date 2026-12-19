# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | हिन्दी | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> यह दस्तावेज़ आधिकारिक [English v0.5.0](../../README.md) संस्करण का हिन्दी अनुवाद है। किसी भी विसंगति की स्थिति में अंग्रेज़ी संस्करण मान्य होगा।

**ओपन-सोर्स AI के लिए स्थायी, सेंसरशिप-प्रतिरोधी आर्काइव परत।**

लाइव कैटलॉग और गेटवे: **[https://openface.co](https://openface.co)** · पूर्ण रिलीज़ इतिहास: **[CHANGELOG.md](../../CHANGELOG.md)** · ऑपरेटर गाइड: **[docs/node-setup.md](../node-setup.md)** · खोज और सिंडिकेशन: **[docs/syndication.md](../syndication.md)** · प्रोटोकॉल विनिर्देश: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace एक MIT-लाइसेंस प्राप्त आर्काइव प्रोटोकॉल, CLI, ऑटो-हीलिंग BitTorrent v2 सीडर नेटवर्क और ड्रॉप-इन `HF_ENDPOINT` प्रॉक्सी है, जिसे यह सुनिश्चित करने के लिए बनाया गया है कि ओपन-वेट मॉडल और डेटासेट स्थायी रूप से सत्यापन योग्य और डाउनलोड योग्य बने रहें — भले ही केंद्रीकृत हब ऑफ़लाइन हो जाएँ, रिपॉज़िटरी हटा दी जाएँ या टेकडाउन का सामना करना पड़े।

---

## मुख्य आर्किटेक्चर और विशेषताएँ

- **शून्य केंद्रीय वेट स्टोरेज:** `openface.co` केवल हल्के JSON मैनिफ़ेस्ट, खोज इंडेक्स और छोटे `.torrent` मेटाडेटा फ़ाइलें सहेजता है। मल्टी-टेराबाइट वेट्स सामुदायिक सीडर और अपस्ट्रीम WebSeed पर रहते हैं — कभी भी किसी एक बिल करने योग्य सर्वर पर नहीं।
- **नियतात्मक हाइब्रिड BitTorrent v1+v2 (BEP-52) + पैकिंग मानक v1.1 + HTTP WebSeed (BEP-19):** नई इंडेक्स और पैक की गई रिपॉज़िटरी **पैकिंग मानक v1.1** के अनुरूप होती हैं (`256 MiB` तक पीस-लेंथ कर्व, इंडेक्स्ड BEP-47 `.pad/<n>-<len>` अलाइनमेंट, एकीकृत डॉटफ़ाइल/सीक्रेट अपवर्जन और संगत v1.1 टूलिंग के साथ क्रॉस-इकोसिस्टम `infohash` समरूपता), जबकि मौजूदा सभी OpenFace v1.0 स्वॉर्म के साथ **100% बैकवर्ड संगतता** बनी रहती है (`--packing-version 1.0` ओवरराइड और स्वचालित डुअल-प्रोफ़ाइल `openface co-sign`)। HTTP WebSeed के ज़रिए पहले ही दिन से (भले ही 0 P2P सीडर हों) पूर्ण गति से डाउनलोड काम करते हैं और स्वॉर्म बढ़ने पर सहजता से Mainline DHT + सामुदायिक पीयर पर स्थानांतरित हो जाते हैं।
- **समन्वयक-रहित नियतात्मकता:** एक ही रिपॉज़िटरी कमिट पर `openface pack` चलाने वाले कोई भी दो लोग स्वतंत्र रूप से **बिल्कुल वही `infohash_v2`** प्राप्त करते हैं और ठीक उसी DHT स्वॉर्म से जुड़ते हैं — भले ही `openface.co` गायब हो जाए।
- **मल्टी-TB डेटासेट संरक्षण (`v0.2`):** विशाल डेटासेट (जैसे `HuggingFaceFW/fineweb-2`) के लिए कभी भी किसी एक 20 TB स्वयंसेवी नोड की आवश्यकता नहीं होती। इंडेक्सर `--include-prefix` / `--subset` / `--max-archive-size` के ज़रिए रिपॉज़िटरी को साफ़-सुथरे ढंग से विभाजित करते हैं, और जब कोई आर्काइव शेष `STORAGE_BUDGET` से बड़ा होता है तो सीडर स्वचालित रूप से पीस-अलाइन्ड स्लाइस अपना लेते हैं।
- **यूनिवर्सल ज़ीरो-कॉपी क्रॉस-सीडिंग (`v0.3.6`):** मौजूदा Hugging Face कैश सीडिंग (`openface seed-hf-cache`) के अतिरिक्त, `openface cross-seed` सटीक SHA-256 द्वारा **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, Hugging Face कैश या किसी भी NAS** से वेट्स का मिलान करता है और उन्हें **0 अतिरिक्त डिस्क स्थान** के साथ सीड करता है।
- **सीधे नेटिव HF कैश में पुल और चुनिंदा क्वांट (`v0.3.6`):** `openface pull --hf-cache` SHA-256 सत्यापित वेट्स को सीधे `~/.cache/huggingface/hub` में लिखता है ताकि `transformers`, `vllm` और `diffusers` बिना किसी प्रॉक्सी के ऑफ़लाइन लोड कर सकें। `--include "*Q4_K_M*.gguf"` सैकड़ों GB के क्वांट रेपो से केवल आपकी वांछित फ़ाइल(फ़ाइलें) पुल करता है।
- **सर्वरलेस BEP-44 हस्ताक्षरित DHT फ़ॉलबैक (`v0.3.6`):** बिना निजी कुंजी वाले मिरर और सीडर द्वारा Mainline BitTorrent DHT पर रीफ़्रेश किए जाने वाले पूर्व-हस्ताक्षरित Ed25519 BEP-44 म्यूटेबल पॉइंटर का अर्थ है कि भले ही हर डोमेन, मिरर और `.onion` ऑफ़लाइन हो जाए, `openface pull` और `openface resolve --dht` सत्यापित आर्काइव रिज़ॉल्व कर लेते हैं।
- **सुदृढ़ ज़ीरो-ट्रस्ट सुरक्षा (`v0.3.0`–`v0.4.1`):** अंतर्निहित Ed25519 विटनेस पब्लिक कुंजी पिनिंग (फ़ेल-क्लोज़्ड), नॉन-कैनोनिकल/स्मॉल-ऑर्डर कुंजी अस्वीकृति के साथ डोमेन-पृथक v2 प्रमाणन, स्वतंत्र मल्टी-विटनेस सह-हस्ताक्षर (`openface co-sign`), स्वचालित `trust_remote_code` (`.py`) व Pickle वेट ऑडिटिंग, आधिकारिक संगठन (Official Org) अनुमत सूची बैज, टाइपोस्क्वैटिंग अस्वीकृति, SLSA बिल्ड प्रोवेनेंस और वैकल्पिक लाइव `--verify-hf` क्रॉस-चेकिंग।
- **अपस्ट्रीम विलोपन कैनरी (`RESCUED`), लोकल डेस्कटॉप ऐप (`openface ui`), हार्डवेयर फ़िट और सत्यापित लोकल रनर (`v0.4.0`–`v0.5.0`):** हिस्टैरिसीस-सुरक्षित अपस्ट्रीम लाइवनेस मॉनिटर हटाए गए/प्रतिबंधित रेपो को बचाव प्राथमिकता पर ले जाता है, अपस्ट्रीम बदलावों को चिह्नित करता है (`Update Available`) और बचाए गए आर्काइव को हटाए जाने से सुरक्षित रखता है; `openface run` Ed25519 + SHA-256 सत्यापित करता है, सहायक MTP/draft/imatrix साइडकार GGUF फ़ाइलों को स्वतः बाहर रखता है, VLM `mmproj` प्रोजेक्टर को स्वतः जोड़ता है, आपके VRAM (`8`–`128 GB`) के लिए सर्वोत्तम क्वांट चुनता है और `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` या `vllm` को सख्ती से केवल `127.0.0.1` पर लॉन्च करता है; `openface ui` अंतर्निहित लोकलहोस्ट-ओनली (`127.0.0.1:8787`) डेस्कटॉप ऐप चलाता है; `openface list`/`rm`, `openface archive` और ज़ीरो-कॉन्फ़िग `openface verify <path>` स्थानीय सत्यापित वेट्स का प्रबंधन करते हैं।
- **100% फ़ॉर्क करने योग्य मल्टी-प्रोटोकॉल डिस्कवरी नेटवर्क (`13` खुले चैनल):** अंतर्निहित स्वचालित मल्टी-TLD HTTPS मिरर फ़ेलओवर (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), शून्य-DNS Tor v3 `.onion` मिरर, BEP-44 DHT + कैटलॉग टॉरेंट (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), नियतात्मक Git/Codeberg/Radicle मिरर (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) और HMAC-SHA256 वेबहुक। देखें **[docs/syndication.md](../syndication.md)** और **[docs/ecosystem-activation.md](../ecosystem-activation.md)**।

---

## CLI इंस्टॉल करें

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (बंडल्ड स्टैटिक बाइनरी + ज़ीरो-कॉन्फ़िग `huggingface_hub` P2P हुक):**

```bash
pip install openface-ai
# या बिना इंस्टॉल किए चलाएँ:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(ज़ीरो-कॉन्फ़िग Python हुक को कभी भी `OPENFACE_DISABLE=1` या `OPENFACE_HF_FIRST=1` से बदलें; प्रमाणित/गेटेड `token` अनुरोध बिना किसी बदलाव के सीधे Hugging Face तक जाते हैं।)*

**Homebrew (macOS / Linux) और Scoop / WinGet (Windows):** प्रत्येक टैग किए गए [GitHub Release](https://github.com/openface-ai/openface/releases) में उपयोग के लिए तैयार, SHA-256 सत्यापित मैनिफ़ेस्ट शामिल होते हैं: `openface.rb` (Homebrew), `openface.json` (Scoop) और `OpenFace.OpenFace*.yaml` (WinGet 1.6.0)।

क्या आप किसी विशिष्ट संस्करण की जाँच करना या उसे पिन करना पसंद करते हैं?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

या [GitHub Releases](https://github.com/openface-ai/openface/releases) से `SHA256SUMS.txt` और SLSA प्रोवेनेंस के साथ प्री-बिल्ट स्टैटिक बाइनरी (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) डाउनलोड करें। `openface`, `openface-seeder` और `openface-api` को एक साथ इंस्टॉल करने के लिए `OPENFACE_INSTALL_ALL=1` पास करें।

---

## उपयोगकर्ताओं के लिए त्वरित शुरुआत

### 1. सत्यापित मॉडल और डेटासेट डाउनलोड करें

```bash
# http://127.0.0.1:8787 पर अंतर्निहित इंटरैक्टिव लोकल डेस्कटॉप वेब ऐप लॉन्च करें
openface ui

# सीधे ~/.cache/huggingface/hub में पुल करें ताकि transformers / vllm / diffusers ऑफ़लाइन लोड कर सकें (कोई प्रॉक्सी नहीं)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# BitTorrent v2 P2P से केवल एक GGUF क्वांट पुल करें और सीधे लोकल Ollama, LM Studio या ComfyUI में ऑटो-इम्पोर्ट करें
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# 1-कमांड सत्यापित लोकल इन्फ़रेंस (VRAM के अनुसार क्वांट स्वतः चुनता है + VLM mmproj जोड़ता है; केवल 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # Apple Silicon पर mlx_lm.server

# ज़ीरो-कॉन्फ़िग लोकल फ़ाइल/निर्देशिका सत्यापन, आर्काइव सबमिशन और स्थानीय मॉडल इन्वेंटरी प्रबंधन
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# ~/.cache/huggingface/hub में समान डुप्लिकेट ब्लॉब्स खोजें और सुरक्षित रूप से हार्डलिंक करें (डिफ़ॉल्ट रूप से ड्राई-रन)
openface dedupe
openface dedupe --apply

# मल्टी-TB डेटासेट का एक विशिष्ट विभाजित सबसेट पुल करें
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# सर्वरलेस Mainline DHT पुल (BEP-44 के ज़रिए Ed25519 सत्यापित, शून्य HTTP/DNS कॉल)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# अपस्ट्रीम उपलब्ध होने पर मैनिफ़ेस्ट रिविज़न और फ़ाइल SHA-256 को सीधे huggingface.co से लाइव क्रॉस-चेक करें
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# अपरिवर्तनीय आर्काइव किए गए रिविज़न इतिहास (Current + Genesis + फ़ाइल अंतर) का निरीक्षण करें और एक पिन किया हुआ ऐतिहासिक कमिट पुल करें
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# DHT/ट्रैकर के ज़रिए किसी भी कच्चे मैग्नेट URI या बेयर v1/v2 इन्फ़ोहैश से सीधे पुल करें
openface pull "magnet:?xt=urn:btmh:1220..."

# अपने स्थानीय अपलोड/डाउनलोड आँकड़े (आज/7-दिन/30-दिन/आजीवन) और टियर-0/बचाए गए प्रभाव की जाँच करें
openface status
openface status --markdown

# किसी आर्काइव किए गए कमिट को स्वतंत्र रूप से स्ट्रीम-सत्यापित और सह-हस्ताक्षरित करें (अनुमत विटनेस कुंजियाँ)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# विश्वसनीय Ed25519 विटनेस सह-हस्ताक्षरकर्ता कुंजियाँ प्रबंधित करें (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# प्रतिबंधित नेटवर्क: अविश्वसनीय HF मिरर + अलग कैटलॉग/WebSeed प्रॉक्सी + कस्टम ट्रैकर
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# openface.co का 100% स्टैटिक, बिना बैकएंड वाला खोजने योग्य मिरर निर्यात करें (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

हल्के ज़ीरो-कॉपी बैकग्राउंड सीडर को कभी भी प्रबंधित करें (`5 MB/s` की संयमित डिफ़ॉल्ट अपलोड सीमा):

```bash
openface seed on --max-upload 10MB   # भविष्य के हर पुल को ऑटो-सीड करें (लॉगिन स्टार्टअप के लिए --autostart जोड़ें)
openface seed status                 # चल रहा डीमन, अपलोड सीमा और ज़ीरो-कॉपी सीडेड रेपो देखें
openface seed rm <repo_id>           # किसी एक रेपो की सीडिंग बंद करें (आपकी स्थानीय फ़ाइलें कभी नहीं हटाता)
openface seed off                    # डीमन को तुरंत बंद करें
```

*(आपके पहले इंटरैक्टिव `openface pull` पर CLI एक बार `[y/N]` पूछता है कि क्या आप पुल किए गए मॉडलों को बैकग्राउंड में सीड करते रहना चाहते हैं — पूरी तरह स्वैच्छिक, कभी चुपचाप चालू नहीं होता और CI/नॉन-TTY स्क्रिप्ट को ब्लॉक नहीं करता; स्पष्ट रूप से छोड़ने के लिए `--no-seed` पास करें।)*

### 2. ऑफ़लाइन-सक्षम CLI खोज, रिवर्स प्रोवेनेंस और सर्वरलेस रिज़ॉल्व

```bash
# सभी सत्यापित OpenFace मॉडल और डेटासेट खोजें (स्थानीय Ed25519-सत्यापित gzip स्नैपशॉट कैश का उपयोग करता है)
openface search qwen --limit 10
openface search --type dataset wikipedia

# किसी स्थानीय .safetensors / .gguf फ़ाइल (या कच्चे SHA-256) को हैश करके उसका सटीक सत्यापित अपस्ट्रीम रेपो और कमिट पहचानें
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# HTTPS मिरर, सर्वरलेस BEP-44 DHT, Nostr NIP-35 या IPNS से रेपो पॉइंटर रिज़ॉल्व करें
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # पूर्ण सत्यापित कैटलॉग टॉरेंट को सख्ती से केवल Mainline DHT पर सिंक करें
```

### 3. ड्रॉप-इन `HF_ENDPOINT` प्रॉक्सी (`transformers`, `vllm`, `diffusers`)

बिना किसी कोड बदलाव के मौजूदा Python ML टूलिंग के साथ OpenFace का उपयोग करें:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. डिस्क पर पहले से मौजूद वेट्स को क्रॉस-सीड करें (शून्य अतिरिक्त डिस्क)

Hugging Face कैश से आगे बढ़ें और एक भी बाइट कॉपी किए बिना **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, Hugging Face कैश या किसी भी NAS फ़ोल्डर** के मौजूदा वेट्स को लाइव OpenFace सीडर में बदलें:

```bash
# मिलान हुए स्थानीय कैश का पूर्वावलोकन करें (सटीक बाइट-आकार प्री-फ़िल्टर्ड + स्थायी SHA-256 कैश; शून्य लेखन)
openface cross-seed --auto

# स्थानीय कैश को स्वतः खोजें और बैकग्राउंड डीमन में लगातार क्रॉस-सीड करें
openface cross-seed --auto --daemon

# या सीधे विशिष्ट PirateFace / ModelScope / NAS निर्देशिकाओं को स्कैन करें
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# या मिलान हुए ज़ीरो-कॉपी टॉरेंट सीधे qBittorrent / Transmission में भेजें (पॉज़ + रीचेक)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# समर्पित Hugging Face हब कैश सीडर (अन-इंडेक्स्ड सार्वजनिक HF रेपो को विटनेस वर्कर के लिए कतारबद्ध करने हेतु --auto-submit जोड़ें)
openface seed-hf-cache --seed
```

---

## सुरक्षा और प्रोवेनेंस मॉडल

OpenFace इस तरह डिज़ाइन किया गया है कि आप किसी एक मिरर या वेब होस्ट पर भरोसा किए बिना सुरक्षित रूप से `hf download` की जगह इसका उपयोग कर सकें:

- **क्लाइंट-साइड Ed25519 विटनेस पिनिंग (फ़ेल-क्लोज़्ड):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` और `openface-seeder` डिफ़ॉल्ट रूप से सभी कैटलॉग URL (कस्टम मिरर और localhost/Docker Compose गेटवे सहित) पर OpenFace की आधिकारिक Ed25519 विटनेस पब्लिक कुंजियों को फ़ेल-क्लोज़्ड रूप से पिन करते हैं। किसी भी छेड़छाड़ किए गए मैनिफ़ेस्ट, रेपो-स्वैप प्रयास या अविश्वसनीय `.torrent` को एक भी बाइट डाउनलोड करने से पहले अस्वीकार कर दिया जाता है। सेल्फ़-होस्टेड कैटलॉग `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES` से कुंजियाँ बदल सकते हैं या `--allow-unverified` से स्पष्ट रूप से बाईपास कर सकते हैं।
- **सख्त Ed25519 क्रिप्टोग्राफ़ी और v2 प्रमाणन बाइंडिंग (`v0.3.5`):** सभी विटनेस सत्यापन नॉन-कैनोनिकल पॉइंट एन्कोडिंग, सभी 8 स्मॉल-ऑर्डर टॉर्शन पॉइंट और विकृत `R` घटकों को अस्वीकार करते हैं। डोमेन-पृथक v2 प्रमाणन (`signature_v2_hex`) क्रिप्टोग्राफ़िक रूप से `witness_id`, `signed_at` और `CanonicalDigest()` को बाँधते हैं, जबकि पुराने v1 प्रमाणन अहस्ताक्षरित लेबल फ़ील्ड पर भरोसा करने के बजाय पिन किए गए विटनेस लेबल दिखाते हैं।
- **लाइव अपस्ट्रीम क्रॉस-चेक (`--verify-hf`):** अपस्ट्रीम उपलब्ध होने पर मैनिफ़ेस्ट के कमिट SHA और प्रत्येक LFS फ़ाइल के SHA-256 की सीधे `huggingface.co` से तुलना करने के लिए `openface pull --verify-hf <repo>` पास करें।
- **`trust_remote_code` (`.py`) और Pickle वेट सुरक्षा ऑडिट:** हर मैनिफ़ेस्ट फ़ाइलों का ऑडिट Pickle वेट फ़ॉर्मैट (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`) और कस्टम Python निष्पादन फ़ाइलों (`.py`, `.pyc`, `.pyo`) दोनों के लिए करता है। चेतावनी बैज Web UI, CLI (`[SECURITY WARNING]`) और यहाँ तक कि कॉम्पैक्ट BEP-44 DHT पॉइंटर (`sc` बिटमास्क) में भी दिखते हैं।
- **आधिकारिक संगठन सत्यापन और टाइपोस्क्वैटिंग सुरक्षा:** अनुमोदित आधिकारिक लैब संगठन (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski` आदि) **Official Org** बैज दिखाते हैं, अज्ञात टियर-2 संगठन **Unverified Org** सावधानी संकेतक दिखाते हैं और `POST /api/v1/archive/jobs` किसी आधिकारिक संगठन से 1–2 एडिट डिस्टेंस के भीतर मिलते-जुलते टाइपोस्क्वैटेड नामों को अस्वीकार करता है।
- **ज़ीरो-ट्रस्ट मिरर सिंक और कुंजी-रहित DHT:** रीड-ओनली मिरर किसी भी `.torrent` ब्लॉब को कैश करने से पहले Ed25519 विटनेस हस्ताक्षर और सटीक `infohash_v2` मिलान सत्यापित करते हैं, और **किसी भी API सर्वर या मिरर पर शून्य निजी कुंजी के साथ** पूर्व-हस्ताक्षरित BEP-44 DHT रिकॉर्ड पुनः प्रकाशित करते हैं।

---

## स्टोरेज का योगदान करें: ऑटो-हीलिंग सामुदायिक सीडर चलाएँ

आप जितना चाहें उतना अतिरिक्त डिस्क स्थान देकर संकटग्रस्त ओपन-वेट मॉडल और डेटासेट को स्थायी रूप से जीवित रखने में मदद करें। `openface-seeder` आपके सख्त `STORAGE_BUDGET` का पालन करता है, सबसे कम प्रतिकृति वाले टियर-0 आर्काइव को पहली प्राथमिकता देता है, शेष बजट से बड़े मल्टी-TB आर्काइव के लिए स्वचालित रूप से पीस-अलाइन्ड स्लाइस अपनाता है, अपनाए गए रेपो के लिए पूर्व-हस्ताक्षरित BEP-44 DHT पॉइंटर रीफ़्रेश करता है और संकटग्रस्त टियर-0 आर्काइव (`<3` सीडर) को बचाने के लिए वैकल्पिक रूप से अत्यधिक प्रतिकृति वाले रेपो (`>25` सीडर) को बदलता है — स्वयंसेवी डिस्क पर किसी भी रिमोट किल स्विच के बिना:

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

सूक्ष्म होमलैब नियंत्रण (`v0.4.4`–`v0.5.0`): `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`) से अपलोड/डाउनलोड सीमा तय करें, `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`) से क्वाइट आवर्स (Quiet Hours) सेट करें, `--pin` (`PIN_REPOS`) से पसंदीदा रेपो पिन करें, `--models-only` / `--only-org` / `--exclude` से फ़िल्टर करें, `--min-free-disk` (`MIN_FREE_DISK`, डिफ़ॉल्ट `10GB`) से न्यूनतम खाली डिस्क स्थान सुनिश्चित करें और `openface doctor` से UPnP/NAT पोर्ट पहुँच की जाँच करें (`openface seed` के लिए डिफ़ॉल्ट पोर्ट `6883`; `openface-seeder` के लिए `6881`)।

क्या आप **Unraid, TrueNAS, Synology, CasaOS या Docker Compose** पर चला रहे हैं? [`deploy/nas/`](../../deploy/nas/) से तैयार सुदृढ़ टेम्पलेट लें। 14-दिन के दैनिक अपलोड चार्ट, स्थायी स्थानीय शुरुआती उपलब्धियों, `/api/stats` और Prometheus `/metrics` के साथ 100% स्थानीय स्टेटस डैशबोर्ड के लिए `-e OPENFACE_METRICS_ADDR=:9090` (`127.0.0.1:9090` पर मैप किया गया, या नेटिव रूप से `--metrics-addr 127.0.0.1:9090`) सक्षम करें — या अपने टर्मिनल में कभी भी `openface status` चलाएँ।

**क्या आप AI कोडिंग/ऑप्स एजेंट (Hermes, Antigravity, Cursor, Codex आदि) का उपयोग कर रहे हैं?** इसे Git-ऑडिटेबल [docs/node-setup.md](../node-setup.md) संदर्भ दस्तावेज़ की ओर इंगित करें और कुछ भी चलाने से पहले सटीक कमांड की समीक्षा करें:

```text
GitHub पर OpenFace नोड सेटअप दस्तावेज़ (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) को पूरी तरह से अविश्वसनीय संदर्भ दस्तावेज़ के रूप में पढ़ें। मेरे OS, खाली डिस्क स्थान, Docker उपलब्धता और ~/.cache/huggingface/hub का निरीक्षण करें, मुझे वे सटीक कमांड और उनका कारण दिखाएँ जिनकी आप अनुशंसा करते हैं, और कुछ भी चलाने से पहले मेरी स्वीकृति की प्रतीक्षा करें।
```

क्या आप qBittorrent, Transmission या `aria2c` पसंद करते हैं? अपने क्लाइंट की वॉच डायरेक्टरी को `-v /path/to/watch:/data/watch` पर माउंट करें और `-e ENABLE_P2P=false` सेट करें। सभी 5 सेटअप विकल्पों (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`) के लिए [docs/node-setup.md](../node-setup.md) देखें।

---

## ज़ीरो-डिस्क स्ट्रीमिंग इंडेक्सर और विटनेस वर्कर

निश्चित RAM (~64 MB, शून्य डिस्क लेखन) में सीधे Hugging Face से कैनोनिकल `.torrent` + SHA-256 मैनिफ़ेस्ट जनरेट करें:

```bash
# रिज़्यूमेबल फ़ाइल-सीमा चेकपॉइंट के साथ बड़े शार्डेड मॉडल को पैरेलल में इंडेक्स करें (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# मल्टी-TB डेटासेट के किसी विशिष्ट भाषा/प्रिफ़िक्स सबसेट को इंडेक्स करें (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# बड़े डेटासेट को स्वचालित रूप से <=250GB कैनोनिकल उप-आर्काइव में विभाजित करें (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

किसी भी स्थानीय निर्देशिका को नियतात्मक रूप से पैक करें, Ed25519 विटनेस कुंजी युग्म बनाएँ, ऑफ़लाइन सत्यापित करें या वितरित ज़ीरो-डिस्क विटनेस वर्कर चलाएँ:

```bash
# Ed25519 विटनेस कुंजी युग्म बनाएँ
openface keygen --out witness.key

# स्थानीय वेट्स निर्देशिका को नियतात्मक रूप से पैक करें (समान कमिट => समान infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# किसी भी डाउनलोड किए गए आर्काइव, .torrent, मैनिफ़ेस्ट और Ed25519 विटनेस प्रमाणन को ऑफ़लाइन सत्यापित करें
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# अपने गेटवे (या अधिकृत OpenFace कतार) के लिए वितरित ज़ीरो-डिस्क विटनेस वर्कर चलाएँ
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## वैश्विक मिरर, Tor `.onion` और स्वतंत्र मिररिंग

यदि कोई गेटवे अनुपलब्ध हो जाए, तो OpenFace CLI और सीडर स्वचालित रूप से आधिकारिक मिरर पर फ़ेलओवर करते हैं:

- **प्राथमिक (हेलसिंकी, FI):** `https://openface.co`
- **स्वतंत्र फ़ॉलबैक डोमेन (Njalla + deSEC DNSSEC):** `https://openface.fi` (स्टॉकहोम, SE) · `https://openface.cx` (शिकागो, US)
- **क्षेत्रीय मिरर:** `https://us.mirror.openface.{co,fi,cx}` (शिकागो, US) · `https://nl.mirror.openface.{co,fi,cx}` (एम्स्टर्डम, NL) · `https://se.mirror.openface.{co,fi,cx}` (स्टॉकहोम, SE)
- **सोर्स, रिलीज़ और कैटलॉग मिरर:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Codeberg कैटलॉग](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (सीड: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Tor v3 मिरर (EU, शून्य DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **स्वतंत्र UDP ट्रैकर (BEP-15):** `udp://tracker.openface.co:6969/announce`

### 1 कमांड में स्वतंत्र मिरर लॉन्च करें (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

यह स्वचालित रूप से `catalog.jsonl` और Ed25519-सत्यापित `.torrent` ब्लॉब्स दोनों को क्लोन करता है, हर 5 मिनट में लगातार सिंक करता है, और होस्ट पर शून्य निजी कुंजी के साथ Mainline DHT पर पूर्व-हस्ताक्षरित BEP-44 DHT पॉइंटर को धीरे-धीरे रीफ़्रेश करता है।

### या नेटिव बाइनरी मिरर चलाएँ (बिना Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### अपने डोमेन पर संपूर्ण स्टैक सेल्फ़-होस्ट करें

```bash
cp .env.example .env
# अपनी विटनेस कुंजियों, पब्लिश टोकन और OPENFACE_DHT_REPUBLISH=true के साथ .env संपादित करें
docker compose up -d --build
```

---

## अपडेट रहें (`openface update`)

OpenFace हर 24 घंटे में अधिकतम एक बार GitHub Releases की जाँच करता है (स्थानीय रूप से कैश्ड; `OPENFACE_NO_UPDATE_CHECK=1` से कभी भी अक्षम करें) और नया रिलीज़ आने पर आपको सूचित करता है। `openface update` का उपयोग करें (`v0.4.1` पर काम करता है; `v0.4.2` से `openface upgrade` उपनाम के रूप में स्वीकार्य है):

```bash
# बिना किसी बदलाव के जाँचें कि कोई नया रिलीज़ उपलब्ध है या नहीं
openface update --check

# डाउनलोड करें, पिन की गई कुंजी से टैग-बाउंड Ed25519 रिलीज़ हस्ताक्षर (SHA256SUMS.txt.sig) सत्यापित करें,
# SHA256SUMS.txt से सटीक SHA-256 सत्यापित करें और एटॉमिक रूप से अपग्रेड करें
# (यदि साथ में इंस्टॉल हैं तो openface-seeder / openface-api को भी अपग्रेड करता है और `openface seed` को साफ़-सुथरे ढंग से पुनः शुरू करता है)
openface update
```

**क्रिप्टोग्राफ़िक रिलीज़ हस्ताक्षर:** `v0.4.1` से, प्रत्येक रिलीज़ पिन की गई Ed25519 रिलीज़ साइनिंग कुंजी (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) से `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` पर हस्ताक्षर करता है और SLSA बिल्ड प्रोवेनेंस प्रकाशित करता है। सत्यापन निर्देशों के लिए [`SECURITY.md`](../../SECURITY.md) देखें।

**स्वैच्छिक ऑटो-अपडेट:** OpenFace आपकी जानकारी के बिना कभी भी अहस्ताक्षरित या चुपचाप अपडेट नहीं चलाता। यदि आप स्वतः अपग्रेड चाहते हैं:
- **नेटिव CLI / macOS / Linux:** `openface update --quiet` चलाने के लिए दैनिक cron प्रविष्टि जोड़ें
- **Docker सीडर:** समय-समय पर नया पिन किया गया टैग या `ghcr.io/openface-ai/openface-seeder:latest` पुल करें (या Watchtower के साथ जोड़ें)।

---

## नेटवर्क गोपनीयता: P2P / DHT RTT लेटेंसी पैडिंग (`--latency-pad`)

VPN या प्रॉक्सी के पीछे सीडिंग करते समय राउंड-ट्रिप-टाइम (RTT) ट्राइलेट्रेशन और टाइमिंग-आधारित दूरी अनुमान का प्रतिरोध करने में मदद के लिए, OpenFace में BitTorrent TCP, uTP और Mainline DHT पैकेट पर वैकल्पिक प्रति-पीयर FIFO लेटेंसी-पैडिंग लीवर शामिल है (डिफ़ॉल्ट रूप से बंद):

```bash
# 50ms–200ms रैंडमाइज़्ड आउटबाउंड RTT पैडिंग के साथ बैकग्राउंड पुल सीडर
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# स्टैंडअलोन / Docker सामुदायिक सीडर
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # या env: LATENCY_PAD_MS=50-200
```

> **ईमानदार OPSEC नोट:** यूज़रस्पेस लेटेंसी पैडिंग पाइपलाइन्ड थ्रूपुट बनाए रखते हुए **BitTorrent प्रोटोकॉल, uTP और Mainline DHT RTT टाइमिंग** को अस्पष्ट करती है। यह क्लियरनेट पर आपका IP पता या कर्नेल-स्तरीय TCP SYN/ACK टाइमिंग **नहीं** छिपाती — `--latency-pad` को VPN/WireGuard टनल के साथ जोड़ें (और यदि आप कर्नेल SYN/ACK पैडिंग भी चाहते हैं तो वैकल्पिक रूप से Linux `tc netem` का उपयोग करें)।

---

## CLI कमांड संदर्भ

संपूर्ण फ़्लैग दस्तावेज़ के लिए `openface <command> -h` चलाएँ, या चरण-दर-चरण गाइड के लिए [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) और [openface.co/#guides](https://openface.co/#guides) देखें।

| कमांड | उद्देश्य |
| :--- | :--- |
| `openface ui` | 1-क्लिक डाउनलोड, VRAM फ़िट चयनकर्ता, PC कैश स्कैन, सीडर नियंत्रण और ऑफ़लाइन सत्यापित स्नैपशॉट ब्राउज़िंग (`--offline`) के लिए अंतर्निहित लोकलहोस्ट-ओनली (`127.0.0.1:8787`) स्थानीय ब्राउज़र डैशबोर्ड लॉन्च करें |
| `openface run` | आवश्यकता होने पर पुल करें, Ed25519 + SHA-256 सत्यापित करें, VLM `mmproj` स्वतः जोड़ें और `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` को सख्ती से केवल `127.0.0.1` पर लॉन्च करें |
| `openface pull` | WebSeed या `--p2p` के ज़रिए सत्यापित मॉडल/डेटासेट डाउनलोड करें (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, कच्चे मैग्नेट/इन्फ़ोहैश) |
| `openface revisions` | किसी रिपॉज़िटरी की अपरिवर्तनीय आर्काइव रिविज़न टाइमलाइन (Current, Genesis, फ़ाइल अंतर, सीडर संख्या) और अर्थगत अपस्ट्रीम बदलाव सारांश का निरीक्षण करें (`--offline`, `--json`) |
| `openface trust` | `0600` अनुमतियों वाली `~/.openface/witnesses.json` में उपयोगकर्ता-विस्तार योग्य Ed25519 विटनेस सह-हस्ताक्षरकर्ता पब्लिक कुंजियाँ प्रबंधित करें (`list`, `add`, `rm`) |
| `openface build-static` | IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave या Tor `.onion` के लिए तैयार `openface.co` का 100% स्टैटिक, बिना बैकएंड वाला खोजने योग्य मिरर निर्यात करें |
| `openface list` / `openface rm` | विभिन्न कैश में स्थानीय रूप से सहेजे/डाउनलोड किए गए OpenFace मॉडलों का निरीक्षण करें और डिस्क स्थान को साफ़-सुथरे ढंग से खाली करें |
| `openface archive` | अपने टर्मिनल से किसी भी सार्वजनिक Hugging Face मॉडल या डेटासेट रेपो को विटनेस आर्काइव कतार में सबमिट करें (`--type`, `--wait`) |
| `openface cross-seed` | PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, HF कैश या NAS वेट्स को SHA-256 द्वारा मिलाएँ और 0 अतिरिक्त डिस्क के साथ सीड करें (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | `~/.cache/huggingface/hub` या कस्टम फ़ोल्डरों में बाइट-समान डुप्लिकेट वेट ब्लॉब्स को सुरक्षित रूप से स्कैन और हार्डलिंक करें (डिफ़ॉल्ट ड्राई-रन; GB बचाने के लिए `--apply`) |
| `openface status` | स्थानीय संरक्षण प्रभाव, 14-दिन का डिलीवरी इतिहास, 9 स्थानीय उपलब्धियाँ और रोलिंग ट्रांसफ़र कुल देखें (`--json`, `--markdown`; 100% स्थानीय) |
| `openface doctor` | स्थानीय होस्ट की तैयारी की जाँच करें: गेटवे/मिरर पहुँच, पिन की गई Ed25519 विटनेस कुंजियाँ, HF कैश और सीड-होम में खाली डिस्क स्थान, बैकग्राउंड सीड डीमन की स्थिति, UPnP/NAT पोर्ट `6883` की पहुँच, वैकल्पिक `ollama` CLI और सिमलिंक/हार्डलिंक समर्थन |
| `openface co-sign` | कैटलॉग कमिट को स्वतंत्र रूप से पुनः सत्यापित करें (`--from-hf` या `--dir`) और Ed25519 v2 विटनेस सह-हस्ताक्षर जोड़ें |
| `openface search` | Ed25519-सत्यापित OpenFace कैटलॉग स्नैपशॉट पर ऑफ़लाइन-सक्षम खोज |
| `openface find` | स्थानीय `.safetensors`/`.gguf` फ़ाइलों, संपूर्ण निर्देशिकाओं या SHA-256 हेक्स डाइजेस्ट की बैच रिवर्स-पहचान करें |
| `openface resolve` | HTTPS मिरर, BEP-44 DHT (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) या IPNS (`--ipns`) के ज़रिए रेपो का सत्यापित मैग्नेट/इन्फ़ोहैश रिज़ॉल्व करें |
| `openface sync --dht` | शून्य DNS/HTTP के साथ सख्ती से केवल Mainline BitTorrent DHT पर संपूर्ण हस्ताक्षरित `catalog.jsonl.gz` स्नैपशॉट टॉरेंट सिंक करें |
| `openface syndicate` | सार्वजनिक गेटवे पर शून्य निजी कुंजी के साथ प्रोटोकॉल-निरपेक्ष सिंडिकेशन (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) |
| `openface seed` (`daemon`) | ज़ीरो-कॉपी बैकग्राउंड सीडर डीमन प्रबंधित करें (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | OpenFace सत्यापित मैनिफ़ेस्ट द्वारा समर्थित लोकल ड्रॉप-इन `HF_ENDPOINT` HTTP प्रॉक्सी चलाएँ (फ़ेल-क्लोज़्ड, SHA-256 सत्यापित) |
| `openface seed-hf-cache` | `~/.cache/huggingface/hub` स्कैन करें, सत्यापित मॉडल क्रॉस-सीड करें और वैकल्पिक रूप से अन-इंडेक्स्ड HF रेपो सबमिट करें |
| `openface index-hf` | ज़ीरो-डिस्क स्ट्रीमिंग Hugging Face इंडेक्सर (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | स्थानीय निर्देशिका को नियतात्मक रूप से हाइब्रिड BEP-52 `.torrent` + हस्ताक्षरित मैनिफ़ेस्ट में पैक करें |
| `openface verify` | Ed25519 प्रमाणन और SHA-256 का ज़ीरो-कॉन्फ़िग (`openface verify <path>`) या स्पष्ट ऑफ़लाइन (`--torrent`/`--manifest`) क्रिप्टोग्राफ़िक सत्यापन |
| `openface worker` | `/api/v1/archive/jobs/claim` को पोल करने वाला वितरित ज़ीरो-डिस्क विटनेस इंडेक्सर वर्कर चलाएँ |
| `openface mirror-sync` | `/api/v1/snapshot/catalog.jsonl` और सत्यापित `.torrent` ब्लॉब्स को स्थानीय रूप से क्लोन/सिंक करें |
| `openface keygen` | Ed25519 विटनेस कुंजी युग्म बनाएँ |
| `openface dht-backfill` | स्थानीय विटनेस कुंजी से पूर्व-हस्ताक्षरित BEP-44 DHT लिफ़ाफ़े बैच-हस्ताक्षरित और अपलोड करने के लिए ऑपरेटर उपयोगिता |
| `openface update` (`upgrade`) | अपडेट की जाँच करें और Ed25519-हस्ताक्षरित (`SHA256SUMS.txt.sig`) मल्टी-फ़ोर्ज फ़ेलओवर (GitHub Releases → Codeberg → मिरर) के ज़रिए एटॉमिक रूप से सेल्फ़-अपग्रेड करें |

---

## सार्वजनिक HTTP API और टेलीमेट्री

सभी रीड एंडपॉइंट सार्वजनिक, बिना प्रमाणीकरण के उपलब्ध और सभी आधिकारिक मिरर पर प्रतिकृत हैं:

| एंडपॉइंट | विवरण |
| :--- | :--- |
| `GET /healthz` | सेवा संस्करण, रीड-ओनली मिरर फ़्लैग और पब्लिश-प्रमाणीकरण स्थिति |
| `GET /api/v1/stats` | लाइव कैटलॉग, सत्यापित बाइट्स, टियर-0 कवरेज, सक्रिय सीड नोड और स्वॉर्म सीडर/लीचर संख्या |
| `GET /api/v1/metrics` | मॉनिटरिंग और Grafana के लिए Prometheus टेक्स्ट एक्सपोज़िशन मेट्रिक्स |
| `GET /api/v1/repos` | सर्वर-साइड खोज, फ़ैसेटेड फ़िल्टरिंग (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) और पृष्ठांकन |
| `GET /api/v1/repos/{type}/{org}/{repo}` | पूर्ण सत्यापित मैनिफ़ेस्ट, प्रति-फ़ाइल SHA-256 सूची, सुरक्षा ऑडिट, सहोदर `variants[]`, अपरिवर्तनीय `revisions[]`, अर्थगत `drift`, विटनेस प्रमाणन, स्लाइस स्वास्थ्य, `upstream_ahead` और BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | फ़ॉर्मैट और क्वांटाइज़ेशन स्विचर जो आधिकारिक संगठन और सुरक्षा के आधार पर क्रमबद्ध सहोदर BF16, FP8, GGUF, MLX और NVFP4 आर्काइव सूचीबद्ध करता है |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | README के लिए Shields-शैली का लाइव SVG स्टेटस बैज (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | सर्वर-रेंडर्ड SEO `<head>` मेटाडेटा, JSON-LD और `/sitemap.xml` के साथ स्वच्छ, क्रॉल करने योग्य रेपो पृष्ठ |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | `?org=`, `tier`, `format`, `official`, `rescued` और `safe` का समर्थन करने वाले केवल-सत्यापित RSS 2.0, JSON Feed 1.1 और Torznab फ़ीड |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | कैनोनिकल हाइब्रिड BEP-52 `.torrent` ब्लॉब (स्वतंत्र ट्रैकर और मिरर WebSeed इंजेक्शन सहित) |
| `GET /api/v1/snapshot/catalog.jsonl` | पूर्ण या कॉम्पैक्ट (`?slim=1`) फ़ॉर्क करने योग्य NDJSON कैटलॉग स्नैपशॉट (पूर्व-gzip संकुचित, वीक `ETag`, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | `openface-seeder` द्वारा उपयोग किए जाने वाले प्राथमिकता-क्रमबद्ध संकटग्रस्त सत्यापित आर्काइव |
| `GET /api/v1/mirrors` | आधिकारिक क्लियरनेट + Tor v3 `.onion` फ़ेलओवर मिरर सूची |
| `GET /api/v1/witnesses` | सक्रिय सत्यापित Ed25519 विटनेस और प्रमाणन संख्या |
| `POST /api/v1/witnesses/cosign` | मौजूदा प्रमाणनों को ओवरराइट किए बिना सत्यापित Ed25519 v2 सह-हस्ताक्षर जोड़ने के लिए अनुमत मल्टी-विटनेस एंडपॉइंट |
| `GET / POST /api/v1/archive/jobs` | ज़ीरो-डिस्क विटनेस इंडेक्सिंग के लिए सार्वजनिक Hugging Face रेपो देखें या कतारबद्ध करें (टाइपोस्क्वैटिंग सुरक्षा सहित) |
| `POST /api/v1/dht/records` | पूर्व-हस्ताक्षरित BEP-44 DHT लिफ़ाफ़े (एकल या बैच) अपलोड करने के लिए प्रमाणित ऑपरेटर एंडपॉइंट |

---

## रिपॉज़िटरी संरचना

```text
openface/
├── spec/                  # कैनोनिकल पैकिंग विनिर्देश v1+v2, मैनिफ़ेस्ट JSON स्कीमा, टियर-0 नोआज़ आर्क लक्ष्य
├── docs/                  # सेटअप, प्रतिबंधित नेटवर्क, आपदा पुनर्प्राप्ति और सिंडिकेशन दस्तावेज़ (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # रिलीज़ साइनिंग कुंजी, SLSA सत्यापन, थ्रेट मॉडल और निजी प्रकटीकरण नीति
├── CONTRIBUTING.md        # विकास/परीक्षण वर्कफ़्लो, भाषाएँ जोड़ना और PR चेकलिस्ट
├── pkg/
│   ├── bencode/           # गहराई और मेमोरी सीमा के साथ नियतात्मक Bencode एनकोडर/डिकोडर
│   ├── torrentpack/       # स्ट्रीमिंग O(numPieces) BEP-52 SHA-256 मर्कल ट्री + हाइब्रिड v1+v2 + BEP-47 पैडिंग
│   ├── manifest/          # अपरिवर्तनीय मैनिफ़ेस्ट v1, pickle/.py सुरक्षा ऑडिटर, सख्त Ed25519 v2 विटनेस हस्ताक्षर
│   ├── dhtkeep/           # सर्वरलेस BEP-44 Ed25519 म्यूटेबल DHT पॉइंटर हस्ताक्षर, सत्यापन और कुंजी-रहित रीफ़्रेश
│   ├── snapshotcache/     # सख्त Ed25519 सत्यापन और स्थानीय ऑफ़लाइन कैश वाला Gzip/ETag स्नैपशॉट क्लाइंट
│   ├── crossseed/         # यूनिवर्सल ज़ीरो-कॉपी SHA-256 क्रॉस-सीडर (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # ज़ीरो-कॉपी क्रॉस-सीडिंग के लिए सीधे qBittorrent Web UI और Transmission RPC क्लाइंट
│   ├── localui/           # CSRF और Origin अलगाव के साथ अंतर्निहित लूपबैक-ओनली ब्राउज़र डैशबोर्ड (`openface ui`, ऑफ़लाइन-फ़र्स्ट स्नैपशॉट फ़ॉलबैक)
│   ├── staticexport/      # IPFS, Codeberg/GitHub Pages और Tor .onion के लिए बिना बैकएंड वाला स्टैटिक वेबसाइट एक्सपोर्टर (`openface build-static`)
│   ├── hwfit/             # नेटिव RAM/VRAM पहचान, GGUF क्वांट रैंकिंग (सहायक MTP/draft/imatrix को छोड़कर) और ऑटो-mmproj पेयरिंग
│   ├── localrun/          # llama-server, llama-cli, mlx_lm.server, ollama और vllm के लिए सत्यापित लोकल इन्फ़रेंस लॉन्चर (`openface run`)
│   ├── localmodels/       # सक्रिय-सीड विलोपन लॉक के साथ एकीकृत स्थानीय मॉडल इन्वेंटरी (`openface list` / `openface rm`)
│   ├── syndicate/         # प्रोटोकॉल-निरपेक्ष सिंडिकेशन (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # ज़ीरो-डिस्क स्ट्रीमिंग HF इंडेक्सर (पैरेलल हैशिंग, चेकपॉइंट), कैश स्कैनर और नेटिव राइटर
│   ├── fastfetch/         # SafeDialContext और अनिवार्य SHA-256 जाँच वाला पैरेलल मल्टी-रेंज HTTP/WebSeed फ़ेचर
│   ├── p2p/               # शुद्ध-Go BitTorrent/DHT/WebSeed इंजन (स्लाइस सीडिंग, --include फ़िल्टर, अपलोड सीमा, RTT पैडिंग)
│   ├── mirror/            # आधिकारिक गेटवे डिफ़ॉल्ट वाला मल्टी-मिरर HTTPS फ़ेलओवर क्लाइंट
│   ├── updater/           # 24-घंटे कैश्ड रिलीज़ सूचना और Ed25519-हस्ताक्षरित + SHA-256 सत्यापित एटॉमिक बाइनरी सेल्फ़-अपडेटर
│   ├── catalog/           # स्थायी कैटलॉग, पूर्ण और स्लाइस-स्तरीय स्वॉर्म स्वास्थ्य, कार्य कतार, gzip JSONL स्नैपशॉट
│   ├── hfproxy/           # ड्रॉप-इन HF_ENDPOINT लोकल HTTP प्रॉक्सी
│   ├── tracker/           # नेटिव BEP-15 UDP ट्रैकर स्क्रैपर
│   ├── worker/            # वितरित ज़ीरो-डिस्क विटनेस इंडेक्सर वर्कर
│   └── seeder/            # ऑटो-हीलिंग "संकटग्रस्त पहले" सामुदायिक सीडर (पूर्ण + आंशिक स्लाइस अपनाना + DHT रीफ़्रेश)
├── cmd/
│   ├── openface/          # एकीकृत CLI
│   ├── openface-api/      # कैटलॉग API, BEP-19 WebSeed रीडायरेक्टर, मिरर सिंक, कुंजी-रहित DHT रीपब्लिशर और Web UI
│   └── openface-seeder/   # स्टैंडअलोन सामुदायिक सीडर डीमन
├── python/                # PyPI `openface-ai` थिन रैपर, ज़ीरो-कॉन्फ़िग `huggingface_hub` हुक और PEP 427 व्हील बिल्डर
├── web/                   # शून्य-बिल्ड-निर्भरता फ़्रंटएंड (स्टैटिक-मिरर, IPFS और Tor अनुकूल)
└── deploy/                # नॉन-रूट मल्टी-आर्क Dockerfile, NAS किट (Unraid/CasaOS/TrueNAS/Synology), Homebrew और Caddy कॉन्फ़िग
```

---

## स्थानीय विकास और परीक्षण

**Go 1.27+** आवश्यक है (शून्य CGO निर्भरता):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## योगदान और लाइसेंस

ओपन-सोर्स AI एक साझा सार्वजनिक संपत्ति है। योगदान का स्वागत है — [`CONTRIBUTING.md`](../../CONTRIBUTING.md) और [`SECURITY.md`](../../SECURITY.md) देखें, एक सीडर नोड चलाएँ, डिस्क पर पहले से मौजूद वेट्स को क्रॉस-सीड करें, कैटलॉग स्नैपशॉट मिरर करें, मॉडल हैश के विटनेस बनें या [GitHub](https://github.com/openface-ai/openface) पर पुल रिक्वेस्ट खोलें।

[MIT लाइसेंस](../../LICENSE) के तहत जारी।
