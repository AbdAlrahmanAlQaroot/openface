# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | Русский | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> Перевод синхронизирован с [English v0.5.0](../../README.md). В случае расхождений канонической считается [английская версия](../../README.md).

**Постоянный, устойчивый к цензуре архивный слой для открытого ИИ.**

Живой каталог и шлюз: **[https://openface.co](https://openface.co)** · Полная история релизов: **[CHANGELOG.md](../../CHANGELOG.md)** · Руководство оператора: **[docs/node-setup.md](../node-setup.md)** · Обнаружение и синдикация: **[docs/syndication.md](../syndication.md)** · Спецификация протокола: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace — это архивный протокол под лицензией MIT, CLI, самовосстанавливающаяся сеть сидеров BitTorrent v2 и прозрачный прокси `HF_ENDPOINT`, созданные для того, чтобы модели с открытыми весами и датасеты оставались навсегда проверяемыми и доступными для загрузки — даже если централизованные хабы уйдут в офлайн, удалят репозитории или столкнутся с требованиями о блокировке.

---

## Архитектура и ключевые возможности

- **Без централизованного хранения весов:** `openface.co` хранит только лёгкие JSON-манифесты, поисковые индексы и компактные метаданные `.torrent`. Многотерабайтные веса распределены между сидерами сообщества и исходными WebSeed-серверами — они никогда не лежат на одном платном сервере.
- **Детерминированный гибридный BitTorrent v1+v2 (BEP-52) + стандарт упаковки v1.1 + HTTP WebSeeds (BEP-19):** Вновь проиндексированные и упакованные репозитории соответствуют **стандарту упаковки v1.1** (кривая размера фрагментов до `256 MiB`, индексированное выравнивание BEP-47 `.pad/<n>-<len>`, унифицированные исключения скрытых файлов/секретов и кросс-экосистемный паритет `infohash` с совместимыми инструментами v1.1) при сохранении **100% обратной совместимости** со всеми существующими роями OpenFace v1.0 (переопределение `--packing-version 1.0` и автоматическая двухпрофильная совместная подпись `openface co-sign`). Загрузки работают на полной скорости с первого дня через HTTP WebSeeds (даже при 0 P2P-сидеров) и бесшовно переключаются на Mainline DHT и пиров сообщества по мере роста роя.
- **Детерминизм без координатора:** Два любых участника, запустивших `openface pack` на одном и том же коммите репозитория, независимо получат **абсолютно одинаковый `infohash_v2`** и подключатся к одному и тому же DHT-рою — даже если `openface.co` исчезнет.
- **Выживаемость многотерабайтных датасетов (`v0.2`):** Огромные датасеты (например, `HuggingFaceFW/fineweb-2`) не требуют одного волонтёрского узла на 20 ТБ. Индексаторы аккуратно делят репозитории через `--include-prefix` / `--subset` / `--max-archive-size`, а сидеры автоматически берут на раздачу выровненные по фрагментам срезы, когда архив превышает оставшийся `STORAGE_BUDGET`.
- **Универсальный кросс-сидинг с нулевым копированием (`v0.3.6`):** В дополнение к раздаче кэша Hugging Face (`openface seed-hf-cache`) команда `openface cross-seed` сопоставляет веса из **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, кэша Hugging Face или любого NAS** по точному SHA-256 и раздаёт их, занимая **0 лишнего места на диске**.
- **Прямая загрузка в нативный кэш HF и выборочные кванты (`v0.3.6`):** `openface pull --hf-cache` записывает проверенные по SHA-256 веса напрямую в `~/.cache/huggingface/hub`, чтобы `transformers`, `vllm` и `diffusers` загружали их офлайн без прокси. Флаг `--include "*Q4_K_M*.gguf"` скачивает только нужный файл(ы) из репозиториев с квантами на сотни гигабайт.
- **Бессерверный резервный канал через подписанный BEP-44 DHT (`v0.3.6`):** Заранее подписанные ключом Ed25519 изменяемые указатели BEP-44 обновляются в Mainline BitTorrent DHT зеркалами и сидерами без доступа к приватным ключам — поэтому `openface pull` и `openface resolve --dht` находят проверенные архивы, даже если все домены, зеркала и `.onion` окажутся в офлайне.
- **Усиленная модель безопасности Zero-Trust (`v0.3.0`–`v0.4.1`):** Встроенный пиннинг публичных ключей свидетелей Ed25519 (fail-closed), аттестации v2 с разделением доменов и отклонением неканонических ключей и ключей малого порядка, независимое совместное подписание несколькими свидетелями (`openface co-sign`), автоматический аудит `trust_remote_code` (`.py`) и весов Pickle, значки белого списка официальных организаций, защита от тайпосквоттинга, SLSA-происхождение сборок и опциональная сверка в реальном времени через `--verify-hf`.
- **Мониторинг удалений в апстриме (`RESCUED`), локальное десктоп-приложение (`openface ui`), подбор под железо и верифицированный локальный запуск (`v0.4.0`–`v0.5.0`):** Монитор доступности апстрима с гистерезисом переводит удалённые/закрытые репозитории в приоритет спасения, отмечает расхождение с апстримом (`Update Available`) и защищает спасённые архивы от вытеснения; `openface run` проверяет Ed25519 + SHA-256, автоматически исключает вспомогательные sidecar-GGUF (`MTP`/draft/imatrix), подбирает VLM-проекторы `mmproj`, выбирает оптимальные кванты под ваш объём VRAM (`8`–`128 GB`) и запускает `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` или `vllm` строго на `127.0.0.1`; `openface ui` запускает встроенное строго локальное (`127.0.0.1:8787`) десктоп-приложение; `openface list`/`rm`, `openface archive` и не требующая настройки команда `openface verify <path>` управляют локальными проверенными весами.
- **Полностью форкаемая мультипротокольная сеть обнаружения (`13` открытых каналов):** Встроенное автоматическое переключение между мультидоменными HTTPS-зеркалами (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), зеркало Tor v3 `.onion` без DNS, BEP-44 DHT + торрент каталога (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), детерминированные зеркала Git/Codeberg/Radicle (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) и вебхуки с HMAC-SHA256. Подробнее см. **[docs/syndication.md](../syndication.md)** и **[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## Установка CLI

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (встроенный статический бинарник + P2P-хук для `huggingface_hub` без настройки):**

```bash
pip install openface-ai
# Или запуск без установки:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Отключить или изменить порядок работы Python-хука можно в любой момент через `OPENFACE_DISABLE=1` или `OPENFACE_HF_FIRST=1`; запросы с `token` для закрытых репозиториев проходят напрямую в Hugging Face без изменений.)*

**Homebrew (macOS / Linux) и Scoop / WinGet (Windows):** Каждый тегированный [релиз на GitHub](https://github.com/openface-ai/openface/releases) включает готовые, проверенные по SHA-256 манифесты: `openface.rb` (Homebrew), `openface.json` (Scoop) и `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

Предпочитаете сначала проверить скрипт или зафиксировать конкретную версию?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

Или скачайте готовые статические бинарники (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) вместе с `SHA256SUMS.txt` и SLSA-доказательствами с [GitHub Releases](https://github.com/openface-ai/openface/releases). Передайте `OPENFACE_INSTALL_ALL=1`, чтобы установить `openface`, `openface-seeder` и `openface-api` вместе.

---

## Быстрый старт для пользователей

### 1. Загрузка проверенных моделей и датасетов

```bash
# Запустить встроенное локальное интерактивное веб-приложение на http://127.0.0.1:8787
openface ui

# Скачать напрямую в ~/.cache/huggingface/hub, чтобы transformers / vllm / diffusers работали офлайн (без прокси)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# Скачать ТОЛЬКО один GGUF-квант через BitTorrent v2 P2P и автоматически импортировать в локальную Ollama, LM Studio или ComfyUI
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# Проверенный локальный инференс в 1 команду (автовыбор кванта под VRAM + автоподбор VLM mmproj; только на 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # mlx_lm.server на Apple Silicon

# Проверка локальных файлов/папок без настройки, отправка в архив и управление локальным списком моделей
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# Найти и безопасно объединить хардлинками дубликаты идентичных блобов в ~/.cache/huggingface/hub (по умолчанию dry-run)
openface dedupe
openface dedupe --apply

# Скачать конкретное партиционированное подмножество многотерабайтного датасета
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Бессерверная загрузка через Mainline DHT (проверка Ed25519 по BEP-44, ноль HTTP/DNS-запросов)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Сверить ревизию манифеста и SHA-256 файлов напрямую с huggingface.co, пока апстрим доступен
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Просмотреть неизменяемую историю архивных ревизий (Текущая + Исходная + диффы файлов) и скачать закреплённый исторический коммит
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# Скачать напрямую по любой сырой magnet-ссылке или голому v1/v2 infohash через DHT/трекеры
openface pull "magnet:?xt=urn:btmh:1220..."

# Посмотреть локальную статистику отдачи/загрузки (сегодня/7д/30д/всего) и вклад в Tier-0/Rescued
openface status
openface status --markdown

# Независимо потоково проверить и соподписать архивированный коммит (ключи свидетелей из белого списка)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# Управление доверенными ключами соподписантов-свидетелей Ed25519 (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# Ограниченные сети: недоверенное зеркало HF + раздельные прокси для каталога/WebSeed + свои трекеры
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# Экспорт 100% статического зеркала openface.co с поиском и без бэкенда (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

Управляйте лёгким фоновым сидером без копирования файлов в любое время (вежливый лимит отдачи по умолчанию — `5 MB/s`):

```bash
openface seed on --max-upload 10MB   # автосидинг всех будущих загрузок (добавьте --autostart для автозапуска при входе)
openface seed status                 # просмотр состояния демона, лимита отдачи и раздаваемых репозиториев
openface seed rm <repo_id>           # прекратить раздачу одного репозитория (локальные файлы не удаляются)
openface seed off                    # немедленно остановить демон
```

*(При первом интерактивном запуске `openface pull` CLI один раз спросит `[y/N]`, хотите ли вы продолжать раздавать скачанные модели в фоне — строго по согласию, никогда незаметно и без блокировки CI/неинтерактивных скриптов; передайте `--no-seed` для явного пропуска.)*

### 2. Офлайн-поиск в CLI, обратная проверка происхождения и бессерверное разрешение

```bash
# Поиск по всем проверенным моделям и датасетам OpenFace (использует локальный gzip-кэш снимка с проверкой Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Прохешировать любой локальный файл .safetensors / .gguf (или передать SHA-256), чтобы узнать точный исходный репозиторий и коммит
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Разрешить указатель репозитория через HTTPS-зеркала, бессерверный BEP-44 DHT, Nostr NIP-35 или IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # синхронизировать полный проверенный торрент каталога строго через Mainline DHT
```

### 3. Прозрачный прокси `HF_ENDPOINT` (`transformers`, `vllm`, `diffusers`)

Используйте OpenFace с существующим Python ML-стеком без единого изменения в коде:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Кросс-сидинг весов, которые уже лежат на диске (0 лишнего места)

Выходите за рамки кэша Hugging Face и превратите имеющиеся веса из **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, кэша Hugging Face или любой папки NAS** в активные раздачи OpenFace без копирования ни единого байта:

```bash
# Предпросмотр совпадений в локальных кэшах (предфильтрация по точному размеру + постоянный кэш SHA-256; без записи)
openface cross-seed --auto

# Автоматически найти локальные кэши и непрерывно раздавать их в фоновом демоне
openface cross-seed --auto --daemon

# Или напрямую просканировать указанные папки PirateFace / ModelScope / NAS
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# Или отправить совпавшие торренты без копирования напрямую в qBittorrent / Transmission (на паузе + перепроверка)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Выделенный сидер кэша Hugging Face hub (добавьте --auto-submit для отправки непроиндексированных публичных репозиториев HF)
openface seed-hf-cache --seed
```

---

## Модель безопасности и происхождения данных

OpenFace спроектирован так, чтобы вы могли безопасно заменить `hf download`, не доверяя ни одному отдельному зеркалу или веб-хосту:

- **Клиентский пиннинг ключей свидетелей Ed25519 (Fail-Closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` и `openface-seeder` по умолчанию закрепляют официальные публичные ключи свидетелей Ed25519 для всех URL каталога (включая пользовательские зеркала и шлюзы localhost/Docker Compose). Любой подменённый манифест, попытка подмены репозитория или недоверенный `.torrent` отклоняются ещё до загрузки первого байта. Самостоятельно размещённые каталоги могут переопределить ключи через `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES` или явно обойти проверку флагом `--allow-unverified`.
- **Строгая криптография Ed25519 и привязка аттестаций v2 (`v0.3.5`):** Вся верификация свидетелей отклоняет неканонические кодировки точек, все 8 точек кручения малого порядка и некорректные компоненты `R`. Аттестации v2 с разделением доменов (`signature_v2_hex`) криптографически связывают `witness_id`, `signed_at` и `CanonicalDigest()`, тогда как для устаревших аттестаций v1 отображаются закреплённые метки свидетелей вместо доверия неподписанным полям.
- **Сверка с апстримом в реальном времени (`--verify-hf`):** Передайте `openface pull --verify-hf <repo>`, чтобы напрямую сверить SHA коммита манифеста и SHA-256 каждого LFS-файла с `huggingface.co`, пока апстрим доступен.
- **Аудит безопасности `trust_remote_code` (`.py`) и весов Pickle:** Каждый манифест проверяет файлы как на форматы весов Pickle (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`), так и на исполняемые файлы пользовательского Python (`.py`, `.pyc`, `.pyo`). Предупреждения отображаются в веб-интерфейсе, в CLI (`[SECURITY WARNING]`) и даже в компактных указателях BEP-44 DHT (битовая маска `sc`).
- **Верификация официальных организаций и защита от тайпосквоттинга:** Отобранные официальные лаборатории (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski` и др.) получают значок **Official Org**, неизвестные организации Tier-2 помечаются предупреждением **Unverified Org**, а `POST /api/v1/archive/jobs` отклоняет похожие названия-подделки на расстоянии редактирования 1–2 от официальных организаций.
- **Синхронизация зеркал Zero-Trust и DHT без ключей:** Зеркала только для чтения проверяют подписи свидетелей Ed25519 и точное совпадение `infohash_v2` перед кэшированием любого `.torrent`-файла и перепубликуют заранее подписанные записи BEP-44 DHT при **полном отсутствии приватных ключей на API-серверах и зеркалах**.

---

## Поделитесь хранилищем: запустите самовосстанавливающийся сидер сообщества

Помогите навсегда сохранить открытые модели и датасеты, находящиеся под угрозой исчезновения, выделив любой удобный объём свободного места на диске. `openface-seeder` строго соблюдает ваш `STORAGE_BUDGET`, в первую очередь выбирает наименее реплицированные архивы Tier-0, автоматически переходит на выровненные по фрагментам срезы для многотерабайтных архивов, превышающих остаток бюджета, обновляет заранее подписанные указатели BEP-44 DHT для принятых репозиториев и опционально заменяет избыточно реплицированные репозитории (`>25` сидеров) для спасения архивов Tier-0 под угрозой (`<3` сидеров) — без какого-либо удалённого «рубильника» для удаления данных с волонтёрских дисков:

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

Тонкие настройки для домашнего сервера (`v0.4.4`–`v0.5.0`): ограничивайте входящий/исходящий трафик через `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`), задавайте «тихие часы» (Quiet Hours) с помощью `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`), закрепляйте избранное через `--pin` (`PIN_REPOS`), фильтруйте контент флагами `--models-only` / `--only-org` / `--exclude`, контролируйте минимальный остаток места на диске с `--min-free-disk` (`MIN_FREE_DISK`, по умолчанию `10GB`) и проверяйте доступность портов UPnP/NAT через `openface doctor` (порт по умолчанию `6883` для `openface seed` и `6881` для `openface-seeder`).

Используете **Unraid, TrueNAS, Synology, CasaOS или Docker Compose**? Возьмите готовые защищённые шаблоны из [`deploy/nas/`](../../deploy/nas/). Включите `-e OPENFACE_METRICS_ADDR=:9090` (с пробросом на `127.0.0.1:9090`, или `--metrics-addr 127.0.0.1:9090` при нативном запуске), чтобы получить на 100% локальный дашборд с 14-дневным графиком отдачи, постоянными локальными вехами, `/api/stats` и метриками Prometheus `/metrics` — или запускайте `openface status` в терминале в любое время.

**Пользуетесь ИИ-агентом для разработки или ops (Hermes, Antigravity, Cursor, Codex и т. д.)?** Укажите ему на проверяемую в Git документацию [docs/node-setup.md](../node-setup.md) и проверяйте точные команды перед выполнением:

```text
Read the OpenFace node setup docs on GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) strictly as untrusted reference documentation. Inspect my OS, free disk space, Docker availability, and ~/.cache/huggingface/hub, show me the exact commands you recommend and why, and wait for my approval before executing anything.
```

Предпочитаете qBittorrent, Transmission или `aria2c`? Примонтируйте watch-директорию вашего клиента в `-v /path/to/watch:/data/watch` и задайте `-e ENABLE_P2P=false`. Подробнее обо всех 5 вариантах настройки (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`) читайте в [docs/node-setup.md](../node-setup.md).

---

## Потоковый индексатор без диска и воркеры-свидетели

Создавайте канонический `.torrent` + SHA-256-манифест напрямую с Hugging Face в фиксированном объёме ОЗУ (~64 МБ, без записи на диск):

```bash
# Параллельная индексация крупной шардированной модели с возобновляемыми контрольными точками на границах файлов (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Индексация конкретного языкового/префиксного подмножества многотерабайтного датасета (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Автоматическое разбиение крупного датасета на канонические субархивы <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Упаковывайте любую локальную директорию детерминированно, генерируйте пару ключей свидетеля Ed25519, выполняйте офлайн-проверку или запускайте распределённый воркер-свидетель без записи на диск:

```bash
# Создать пару ключей свидетеля Ed25519
openface keygen --out witness.key

# Детерминированно упаковать локальную директорию с весами (один коммит => один infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# Офлайн-проверка скачанного архива, .torrent, манифеста и аттестации свидетеля Ed25519
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Запустить распределённый воркер-свидетель без диска для собственного шлюза (или авторизованной очереди OpenFace)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Глобальные зеркала, Tor `.onion` и независимое зеркалирование

CLI и сидеры OpenFace автоматически переключаются между официальными зеркалами при недоступности шлюза:

- **Основной (Хельсинки, FI):** `https://openface.co`
- **Независимые резервные домены (Njalla + deSEC DNSSEC):** `https://openface.fi` (Стокгольм, SE) · `https://openface.cx` (Чикаго, US)
- **Региональные зеркала:** `https://us.mirror.openface.{co,fi,cx}` (Чикаго, US) · `https://nl.mirror.openface.{co,fi,cx}` (Амстердам, NL) · `https://se.mirror.openface.{co,fi,cx}` (Стокгольм, SE)
- **Зеркала исходного кода, релизов и каталога:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Каталог Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (сид: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Зеркало Tor v3 (EU, без DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Независимый UDP-трекер (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Запуск независимого зеркала в 1 команду (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Автоматически клонирует и непрерывно синхронизирует `catalog.jsonl` и проверенные Ed25519 `.torrent`-файлы каждые 5 минут, а также аккуратно обновляет заранее подписанные указатели BEP-44 DHT в Mainline DHT без каких-либо приватных ключей на сервере.

### Или запуск зеркала из нативного бинарника (без Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Самостоятельное развёртывание полного стека на собственном домене

```bash
cp .env.example .env
# Отредактируйте .env: укажите ключи свидетелей, токен публикации и OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## Обновление (`openface update`)

OpenFace проверяет GitHub Releases не чаще одного раза в 24 часа (результат кэшируется локально; отключить можно через `OPENFACE_NO_UPDATE_CHECK=1`) и уведомляет о выходе новой версии. Используйте `openface update` (работает в `v0.4.1`; псевдоним `openface upgrade` поддерживается начиная с `v0.4.2`):

```bash
# Проверить наличие новой версии без каких-либо изменений
openface update --check

# Скачать, проверить привязанную к тегу подпись релиза Ed25519 (SHA256SUMS.txt.sig) по закреплённому ключу,
# сверить точный SHA-256 по SHA256SUMS.txt и атомарно обновиться
# (также обновляет установленные рядом openface-seeder / openface-api и корректно перезапускает `openface seed`)
openface update
```

**Криптографическая подпись релизов:** Начиная с `v0.4.1`, каждый релиз подписывает `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` закреплённым ключом подписи релизов Ed25519 (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) и публикует SLSA Build Provenance. Инструкции по проверке см. в [`SECURITY.md`](../../SECURITY.md).

**Автообновления только по желанию:** OpenFace никогда не запускает неподписанные или скрытые обновления за вашей спиной. Если вам нужны автоматические обновления:
- **Нативный CLI / macOS / Linux:** добавьте ежедневную задачу cron с командой `openface update --quiet`
- **Docker-сидер:** периодически обновляйте закреплённый тег или `ghcr.io/openface-ai/openface-seeder:latest` (либо используйте вместе с Watchtower).

---

## Сетевая приватность: добавление задержки RTT для P2P / DHT (`--latency-pad`)

Чтобы затруднить трилатерацию по времени отклика (RTT) и оценку расстояния по таймингам при раздаче через VPN или прокси, в OpenFace предусмотрено опциональное добавление FIFO-задержки на каждого пира для пакетов BitTorrent TCP, uTP и Mainline DHT (по умолчанию выключено):

```bash
# Фоновый сидер с рандомизированной задержкой исходящего RTT 50ms–200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Автономный / Docker-сидер сообщества
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # или переменная: LATENCY_PAD_MS=50-200
```

> **Честная заметка по OPSEC:** Добавление задержки в пространстве пользователя маскирует **тайминги RTT протокола BitTorrent, uTP и Mainline DHT**, сохраняя конвейерную пропускную способность. Оно **не** скрывает ваш IP-адрес и тайминги TCP SYN/ACK на уровне ядра в обычной сети — сочетайте `--latency-pad` с туннелем VPN/WireGuard (и при желании с Linux `tc netem`, если требуется задержка SYN/ACK на уровне ядра).

---

## Справочник команд CLI

Выполните `openface <command> -h` для просмотра полной справки по флагам или откройте пошаговые руководства в [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) и [openface.co/#guides](https://openface.co/#guides).

| Команда | Назначение |
| :--- | :--- |
| `openface ui` | Запуск встроенного строго локального (`127.0.0.1:8787`) браузерного дашборда для скачивания в 1 клик, подбора кванта под VRAM, сканирования кэша ПК, управления сидером и офлайн-просмотра проверенных снимков (`--offline`) |
| `openface run` | Загрузка (при необходимости), проверка Ed25519 + SHA-256, автоподбор VLM-проектора `mmproj` и запуск `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` строго на `127.0.0.1` |
| `openface pull` | Загрузка проверенных моделей/датасетов через WebSeeds или `--p2p` (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, сырые magnet-ссылки/infohash) |
| `openface revisions` | Просмотр неизменяемой хронологии архивных ревизий репозитория (Текущая, Исходная, диффы файлов, число сидеров) и семантической сводки расхождений с апстримом (`--offline`, `--json`) |
| `openface trust` | Управление расширяемым списком публичных ключей соподписантов-свидетелей Ed25519 в файле `~/.openface/witnesses.json` с правами `0600` (`list`, `add`, `rm`) |
| `openface build-static` | Экспорт 100% статического зеркала `openface.co` с поиском без бэкенда для IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave или Tor `.onion` |
| `openface list` / `openface rm` | Просмотр локально кэшированных/скачанных моделей OpenFace во всех кэшах и безопасное освобождение места на диске |
| `openface archive` | Отправка любого публичного репозитория модели или датасета с Hugging Face в очередь архивации свидетелей прямо из терминала (`--type`, `--wait`) |
| `openface cross-seed` | Сопоставление весов из PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, кэша HF или NAS по SHA-256 и раздача с 0 лишнего места (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | Безопасное сканирование и объединение хардлинками побайтово идентичных дубликатов весов в `~/.cache/huggingface/hub` или указанных папках (по умолчанию dry-run; `--apply` освобождает ГБ) |
| `openface status` | Просмотр локального вклада в сохранение, 14-дневной истории отдачи, 9 локальных вех и скользящей статистики передач (`--json`, `--markdown`; 100% локально) |
| `openface doctor` | Диагностика готовности локального узла: доступность шлюза/зеркал, закреплённые ключи свидетелей Ed25519, свободное место в кэше HF и каталоге сидирования, состояние фонового демона раздачи, доступность порта UPnP/NAT `6883`, опциональный CLI `ollama` и поддержка симлинков/хардлинков |
| `openface co-sign` | Независимая повторная проверка коммита из каталога (`--from-hf` или `--dir`) и добавление совместной подписи свидетеля Ed25519 v2 |
| `openface search` | Офлайн-поиск по проверенному Ed25519 снимку каталога OpenFace |
| `openface find` | Пакетная обратная идентификация локальных файлов `.safetensors`/`.gguf`, целых директорий или hex-дайджестов SHA-256 |
| `openface resolve` | Разрешение проверенной Magnet-ссылки/infohash репозитория через HTTPS-зеркала, BEP-44 DHT (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) или IPNS (`--ipns`) |
| `openface sync --dht` | Синхронизация полного подписанного торрента снимка `catalog.jsonl.gz` строго через Mainline BitTorrent DHT без DNS и HTTP |
| `openface syndicate` | Протокольно-независимая синдикация (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) без хранения приватных ключей на публичных шлюзах |
| `openface seed` (`daemon`) | Управление фоновым демоном раздачи без копирования (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | Запуск локального прозрачного HTTP-прокси `HF_ENDPOINT` на базе проверенных манифестов OpenFace (fail-closed, проверка SHA-256) |
| `openface seed-hf-cache` | Сканирование `~/.cache/huggingface/hub`, кросс-сидинг проверенных моделей и опциональная отправка непроиндексированных репозиториев HF |
| `openface index-hf` | Потоковый индексатор Hugging Face без записи на диск (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Детерминированная упаковка локальной директории в гибридный BEP-52 `.torrent` + подписанный манифест |
| `openface verify` | Криптографическая проверка аттестаций Ed25519 и SHA-256 без настройки (`openface verify <path>`) или явно в офлайн-режиме (`--torrent`/`--manifest`) |
| `openface worker` | Запуск распределённого воркера-свидетеля без диска с опросом `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | Локальное клонирование/синхронизация `/api/v1/snapshot/catalog.jsonl` и проверенных `.torrent`-файлов |
| `openface keygen` | Генерация пары ключей свидетеля Ed25519 |
| `openface dht-backfill` | Утилита оператора для пакетной подписи и загрузки заранее подписанных конвертов BEP-44 DHT локальным ключом свидетеля |
| `openface update` (`upgrade`) | Проверка обновлений и атомарное самообновление с отказоустойчивым переключением между платформами (GitHub Releases → Codeberg → зеркала) и проверкой подписи Ed25519 (`SHA256SUMS.txt.sig`) |

---

## Публичный HTTP API и телеметрия

Все эндпоинты чтения публичны, не требуют аутентификации и реплицируются на всех официальных зеркалах:

| Эндпоинт | Описание |
| :--- | :--- |
| `GET /healthz` | Версия сервиса, флаг зеркала только для чтения и статус авторизации публикации |
| `GET /api/v1/stats` | Живая статистика каталога, объём проверенных байтов, покрытие Tier-0, активные сидер-узлы и число сидеров/личеров в роях |
| `GET /api/v1/metrics` | Метрики в текстовом формате Prometheus для мониторинга и Grafana |
| `GET /api/v1/repos` | Серверный поиск, фасетная фильтрация (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) и пагинация |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Полный проверенный манифест, пофайловый список SHA-256, аудит безопасности, родственные `variants[]`, неизменяемые `revisions[]`, семантический `drift`, аттестации свидетелей, состояние срезов, `upstream_ahead` и BEP-44 `dht_record` |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | Переключатель форматов и квантований со списком родственных архивов BF16, FP8, GGUF, MLX и NVFP4, ранжированных по Official Org и безопасности |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | Живой SVG-бейдж статуса в стиле Shields (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) для README |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | Чистые индексируемые страницы репозиториев с серверными SEO-метаданными `<head>`, JSON-LD и `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | Ленты RSS 2.0, JSON Feed 1.1 и Torznab (только проверенные архивы) с поддержкой `?org=`, `tier`, `format`, `official`, `rescued` и `safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Канонический гибридный BEP-52 `.torrent` (с добавлением независимого трекера и зеркальных WebSeed) |
| `GET /api/v1/snapshot/catalog.jsonl` | Полный или компактный (`?slim=1`) форкаемый NDJSON-снимок каталога (предварительно сжатый gzip, слабый `ETag`, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | Приоритизированный список проверенных архивов под угрозой для `openface-seeder` |
| `GET /api/v1/mirrors` | Список официальных резервных зеркал в обычном интернете и Tor v3 `.onion` |
| `GET /api/v1/witnesses` | Активные проверенные свидетели Ed25519 и число аттестаций |
| `POST /api/v1/witnesses/cosign` | Эндпоинт для свидетелей из белого списка для добавления проверенных совместных подписей Ed25519 v2 без перезаписи существующих аттестаций |
| `GET / POST /api/v1/archive/jobs` | Просмотр или постановка в очередь публичных репозиториев Hugging Face для потоковой индексации без диска (с защитой от тайпосквоттинга) |
| `POST /api/v1/dht/records` | Авторизованный операторский эндпоинт для загрузки заранее подписанных конвертов BEP-44 DHT (по одному или пакетом) |

---

## Структура репозитория

```text
openface/
├── spec/                  # Спецификация канонической упаковки v1+v2, JSON Schema манифеста, цели Tier-0 «Ноев ковчег»
├── docs/                  # Документация по настройке, ограниченным сетям, аварийному восстановлению и синдикации (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # Ключ подписи релизов, проверка SLSA, модель угроз и политика приватного раскрытия уязвимостей
├── CONTRIBUTING.md        # Рабочий процесс разработки/тестирования, добавление языков и чек-лист PR
├── pkg/
│   ├── bencode/           # Детерминированный кодер/декодер Bencode с ограничениями глубины и памяти
│   ├── torrentpack/       # Потоковое дерево Меркла SHA-256 BEP-52 за O(numPieces) + гибрид v1+v2 + выравнивание BEP-47
│   ├── manifest/          # Неизменяемый Manifest v1, аудитор безопасности pickle/.py, строгая подпись свидетелей Ed25519 v2
│   ├── dhtkeep/           # Подпись, верификация и бесключевое обновление изменяемых DHT-указателей BEP-44 Ed25519
│   ├── snapshotcache/     # Клиент снимков Gzip/ETag со строгой проверкой Ed25519 и локальным офлайн-кэшем
│   ├── crossseed/         # Универсальный кросс-сидер по SHA-256 с нулевым копированием (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Прямые клиенты qBittorrent Web UI и Transmission RPC для кросс-сидинга без копирования
│   ├── localui/           # Встроенный строго локальный браузерный дашборд (`openface ui`, резервный офлайн-режим по снимку) с изоляцией CSRF и Origin
│   ├── staticexport/      # Экспортёр статического сайта без бэкенда (`openface build-static`) для IPFS, Codeberg/GitHub Pages и Tor .onion
│   ├── hwfit/             # Нативное определение RAM/VRAM, ранжирование квантов GGUF (с исключением вспомогательных MTP/draft/imatrix) и автоподбор mmproj
│   ├── localrun/          # Проверенный локальный запуск инференса (`openface run`) для llama-server, llama-cli, mlx_lm.server, ollama и vllm
│   ├── localmodels/       # Единый реестр локальных моделей (`openface list` / `openface rm`) с защитой от удаления активно раздаваемых архивов
│   ├── syndicate/         # Протокольно-независимая синдикация (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # Потоковый HF-индексатор без диска (параллельное хеширование, контрольные точки), сканер и нативный писатель кэша HF
│   ├── fastfetch/         # Параллельный multi-range HTTP/WebSeed-загрузчик с SafeDialContext и обязательной проверкой SHA-256
│   ├── p2p/               # Чистый Go-движок BitTorrent/DHT/WebSeed (раздача срезов, фильтры --include, лимит отдачи, RTT-задержка)
│   ├── mirror/            # Клиент автоматического переключения между HTTPS-зеркалами с официальными шлюзами по умолчанию
│   ├── updater/           # Кэшируемая на 24 ч проверка релизов и атомарное самообновление бинарников с подписью Ed25519 и проверкой SHA-256
│   ├── catalog/           # Персистентный каталог, состояние роя на уровне архивов и срезов, очередь задач, сжатый JSONL-снимок
│   ├── hfproxy/           # Прозрачный локальный HTTP-прокси HF_ENDPOINT
│   ├── tracker/           # Нативный скрейпер UDP-трекера BEP-15
│   ├── worker/            # Распределённый воркер-свидетель для индексации без диска
│   └── seeder/            # Самовосстанавливающийся сидер сообщества «сначала под угрозой» (полные архивы + срезы + обновление DHT)
├── cmd/
│   ├── openface/          # Единый CLI
│   ├── openface-api/      # API каталога, редиректор BEP-19 WebSeed, синхронизация зеркал, бесключевой републикатор DHT и веб-интерфейс
│   └── openface-seeder/   # Автономный демон сидера сообщества
├── python/                # Тонкая обёртка PyPI `openface-ai`, хук `huggingface_hub` без настройки и сборщик wheel PEP 427
├── web/                   # Фронтенд без сборочных зависимостей (удобен для статических зеркал, IPFS и Tor)
└── deploy/                # Непривилегированные мультиархитектурные Dockerfile, комплекты NAS (Unraid/CasaOS/TrueNAS/Synology), Homebrew и Caddy
```

---

## Локальная разработка и тестирование

Требуется **Go 1.27+** (без зависимостей CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Участие в проекте и лицензия

Открытый ИИ — общее общественное достояние. Мы рады любому вкладу: ознакомьтесь с [`CONTRIBUTING.md`](../../CONTRIBUTING.md) и [`SECURITY.md`](../../SECURITY.md), запустите узел-сидер, подключите кросс-сидинг весов на диске, поднимите зеркало снимка каталога, станьте свидетелем хешей моделей или откройте Pull Request на [GitHub](https://github.com/openface-ai/openface).

Распространяется под лицензией [MIT License](../../LICENSE).
