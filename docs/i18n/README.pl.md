# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | Polski | [فارسی](README.fa.md)

> Tłumaczenie zsynchronizowane z [English v0.5.0](../../README.md), która stanowi źródło kanoniczne w razie rozbieżności.

**Trwała, odporna na cenzurę warstwa archiwizacji dla otwartej sztucznej inteligencji.**

Katalog na żywo i bramka: **[https://openface.co](https://openface.co)** · Pełna historia wydań: **[CHANGELOG.md](../../CHANGELOG.md)** · Poradnik operatora: **[docs/node-setup.md](../node-setup.md)** · Odkrywanie i syndykacja: **[docs/syndication.md](../syndication.md)** · Specyfikacja protokołu: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace to protokół archiwizacji na licencji MIT, narzędzie CLI, samonaprawiająca się sieć seederów BitTorrent v2 oraz gotowe proxy `HF_ENDPOINT`, stworzone po to, by modele o otwartych wagach (open-weight) i zbiory danych pozostały trwale weryfikowalne i możliwe do pobrania — nawet jeśli scentralizowane platformy przestaną działać, usuną repozytoria lub staną w obliczu żądań usunięcia (takedown).

---

## Kluczowa architektura i funkcje

- **Zero centralnego przechowywania wag:** `openface.co` przechowuje wyłącznie lekkie manifesty JSON, indeksy wyszukiwania i niewielkie pliki metadanych `.torrent`. Wieloterabajtowe wagi spoczywają u seederów społecznościowych oraz na źródłowych serwerach WebSeed — nigdy na pojedynczym płatnym serwerze centralnym.
- **Deterministyczny hybrydowy BitTorrent v1+v2 (BEP-52) + Standard Pakowania v1.1 + HTTP WebSeed (BEP-19):** Nowo indeksowane i pakowane repozytoria są zgodne ze **Standardem Pakowania v1.1** (krzywa rozmiaru fragmentu do `256 MiB`, indeksowane wyrównanie BEP-47 `.pad/<n>-<len>`, ujednolicone wykluczenia plików ukrytych/sekretów oraz zgodność infohashy między ekosystemami z kompatybilnymi narzędziami v1.1) przy zachowaniu **100% wstecznej kompatybilności** ze wszystkimi istniejącymi rojami OpenFace v1.0 (nadpisanie `--packing-version 1.0` oraz automatyczne dwuprofilowe `openface co-sign`). Pobieranie działa z pełną prędkością od 1. dnia dzięki HTTP WebSeed (nawet przy 0 seederów P2P) i płynnie przechodzi na Mainline DHT oraz węzły społeczności wraz z rozrostem roju.
- **Determinizm bez koordynatora:** Dowolne dwie osoby uruchamiające `openface pack` na tym samym commicie repozytorium niezależnie uzyskają **dokładnie ten sam `infohash_v2`** i dołączą do tego samego roju DHT — nawet jeśli `openface.co` zniknie.
- **Przetrwanie wieloterabajtowych zbiorów danych (`v0.2`):** Ogromne zbiory danych (takie jak `HuggingFaceFW/fineweb-2`) nigdy nie wymagają jednego wolontariackiego węzła o pojemności 20 TB. Indeksery dzielą repozytoria na czyste partycje za pomocą `--include-prefix` / `--subset` / `--max-archive-size`, a seedery automatycznie przyjmują wycinki wyrównane do fragmentów, gdy archiwum przekracza pozostały `STORAGE_BUDGET`.
- **Uniwersalny cross-seeding bez kopiowania (`v0.3.6`):** Oprócz seedowania pamięci podręcznej Hugging Face (`openface seed-hf-cache`), `openface cross-seed` dopasowuje wagi z **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, pamięci podręcznej Hugging Face lub dowolnego NAS-a** według dokładnego SHA-256 i udostępnia je przy **0 dodatkowego miejsca na dysku**.
- **Bezpośrednie pobieranie do natywnego cache HF i selektywne kwanty (`v0.3.6`):** `openface pull --hf-cache` zapisuje zweryfikowane przez SHA-256 wagi prosto w `~/.cache/huggingface/hub`, dzięki czemu `transformers`, `vllm` i `diffusers` ładują je offline bez żadnego proxy. `--include "*Q4_K_M*.gguf"` pobiera wyłącznie wybrany plik (lub pliki) z wielosetgigabajtowych repozytoriów kwantów.
- **Bezserwerowy tryb zapasowy BEP-44 z podpisanym DHT (`v0.3.6`):** Wstępnie podpisane kluczem Ed25519 zmienne wskaźniki BEP-44, odświeżane w sieci Mainline DHT BitTorrent przez mirrory i seedery nieposiadające kluczy prywatnych, sprawiają, że `openface pull` i `openface resolve --dht` potrafią odnaleźć zweryfikowane archiwa nawet wtedy, gdy wszystkie domeny, mirrory i adresy `.onion` są niedostępne.
- **Utwardzone bezpieczeństwo Zero-Trust (`v0.3.0`–`v0.4.1`):** Wbudowane przypinanie kluczy publicznych świadków Ed25519 (fail-closed), poświadczenia v2 z separacją domen i odrzucaniem kluczy niekanonicznych oraz małego rzędu, niezależne współpodpisywanie wielu świadków (`openface co-sign`), automatyczny audyt `trust_remote_code` (`.py`) i wag Pickle, odznaki zaufanych oficjalnych organizacji, blokada typosquattingu, proweniencja kompilacji SLSA oraz opcjonalna weryfikacja na żywo `--verify-hf`.
- **Monitor usunięć u źródła (`RESCUED`), lokalna aplikacja desktopowa (`openface ui`), dopasowanie do sprzętu i zweryfikowane lokalne uruchamianie (`v0.4.0`–`v0.5.0`):** Zabezpieczony histerezą monitor dostępności źródła nadaje usuniętym lub ograniczonym repozytoriom priorytet ratunkowy, sygnalizuje zmiany u źródła (`Update Available`) i chroni uratowane archiwa przed usunięciem; `openface run` weryfikuje Ed25519 + SHA-256, automatycznie wyklucza pomocnicze pliki GGUF MTP/draft/imatrix, paruje projektory VLM `mmproj`, dobiera optymalne kwanty dla Twojej pamięci VRAM (`8`–`128 GB`) i uruchamia `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` lub `vllm` wyłącznie na `127.0.0.1`; `openface ui` uruchamia wbudowaną aplikację dostępną wyłącznie z localhost (`127.0.0.1:8787`); `openface list`/`rm`, `openface archive` i bezkonfiguracyjne `openface verify <path>` zarządzają lokalnymi zweryfikowanymi wagami.
- **W 100% forkowalna wieloprotokołowa sieć odkrywania (`13` otwartych kanałów):** Wbudowane automatyczne przełączanie awaryjne mirrorów HTTPS w wielu TLD (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), mirror Tor v3 `.onion` bez DNS, BEP-44 DHT + torrent katalogu (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), deterministyczne mirrory Git/Codeberg/Radicle (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) oraz webhooki HMAC-SHA256. Zobacz **[docs/syndication.md](../syndication.md)** i **[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## Instalacja CLI

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (wbudowany statyczny plik binarny + bezkonfiguracyjny hook P2P `huggingface_hub`):**

```bash
pip install openface-ai
# Lub uruchom bez instalowania:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Przełączaj bezkonfiguracyjny hook Pythona w dowolnym momencie przez `OPENFACE_DISABLE=1` lub `OPENFACE_HF_FIRST=1`; uwierzytelnione żądania z `token` dla repozytoriów z ograniczonym dostępem przechodzą bez zmian prosto do Hugging Face.)*

**Homebrew (macOS / Linux) i Scoop / WinGet (Windows):** Każde otagowane wydanie w [GitHub Releases](https://github.com/openface-ai/openface/releases) zawiera gotowe, zweryfikowane przez SHA-256 manifesty: `openface.rb` (Homebrew), `openface.json` (Scoop) oraz `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

Wolisz najpierw przejrzeć skrypt lub przypiąć konkretną wersję?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

Możesz też pobrać gotowe statyczne pliki binarne (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) wraz z `SHA256SUMS.txt` i proweniencją SLSA z [GitHub Releases](https://github.com/openface-ai/openface/releases). Ustaw `OPENFACE_INSTALL_ALL=1`, aby zainstalować jednocześnie `openface`, `openface-seeder` i `openface-api`.

---

## Szybki start dla użytkowników

### 1. Pobieraj zweryfikowane modele i zbiory danych

```bash
# Uruchom wbudowaną interaktywną aplikację lokalną pod adresem http://127.0.0.1:8787
openface ui

# Pobierz prosto do ~/.cache/huggingface/hub, aby transformers / vllm / diffusers ładowały modele offline (bez proxy)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# Pobierz WYŁĄCZNIE pojedynczy kwant GGUF przez BitTorrent v2 P2P i automatycznie zaimportuj do lokalnej Ollamy, LM Studio lub ComfyUI
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# Zweryfikowana lokalna inferencja w 1 poleceniu (auto-dobór kwantu pod VRAM + parowanie VLM mmproj; tylko 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # mlx_lm.server na Apple Silicon

# Bezkonfiguracyjna lokalna weryfikacja plików/katalogów, zgłaszanie do archiwizacji i zarządzanie lokalną listą modeli
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# Znajdź i bezpiecznie połącz hardlinkami identyczne duplikaty blobów w ~/.cache/huggingface/hub (domyślnie dry-run)
openface dedupe
openface dedupe --apply

# Pobierz wybrany podzielony na partycje podzbiór wieloterabajtowego zbioru danych
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Bezserwerowe pobieranie przez Mainline DHT (weryfikowane przez Ed25519 w BEP-44, zero wywołań HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Porównaj na żywo rewizję manifestu i sumy SHA-256 plików z huggingface.co, dopóki źródło jest dostępne
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Sprawdź niezmienną historię zarchiwizowanych rewizji (Bieżąca + Pierwotna + różnice plików) i pobierz przypięty commit z historii
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# Pobierz bezpośrednio z dowolnego surowego URI magnet lub samego infohasha v1/v2 przez DHT/trackery
openface pull "magnet:?xt=urn:btmh:1220..."

# Sprawdź swoje lokalne statystyki wysyłania/pobierania (dziś/7d/30d/łącznie) oraz wpływ Tier-0/Uratowanych
openface status
openface status --markdown

# Niezależnie strumieniowo zweryfikuj i współpodpisz zarchiwizowany commit (dla zaufanych kluczy świadków)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# Zarządzaj zaufanymi kluczami współpodpisujących świadków Ed25519 (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# Sieci z ograniczeniami: niezaufany mirror HF + rozdzielone proxy dla katalogu/WebSeed + własne trackery
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# Wyeksportuj w 100% statyczny, bezbackendowy mirror openface.co z wyszukiwaniem (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

Zarządzaj lekkim seederem w tle bez kopiowania w dowolnym momencie (uprzejmy domyślny limit wysyłania `5 MB/s`):

```bash
openface seed on --max-upload 10MB   # automatycznie seeduj każde kolejne pobranie (dodaj --autostart dla uruchamiania przy logowaniu)
openface seed status                 # wyświetl stan demona, limit wysyłania i repozytoria seedowane bez kopiowania
openface seed rm <repo_id>           # przestań seedować jedno repozytorium (nigdy nie usuwa Twoich lokalnych plików)
openface seed off                    # natychmiast zatrzymaj demona
```

*(Przy pierwszym interaktywnym uruchomieniu `openface pull` CLI zapyta jednorazowo `[y/N]`, czy chcesz nadal seedować pobrane modele w tle — wyłącznie za zgodą użytkownika, nigdy po cichu i nigdy nie blokuje skryptów CI/non-TTY; przekaż `--no-seed`, aby wyraźnie pominąć.)*

### 2. Wyszukiwanie CLI offline, odwrotna identyfikacja i bezserwerowe rozwiązywanie adresów

```bash
# Przeszukuj wszystkie zweryfikowane modele i zbiory danych OpenFace (korzysta z lokalnej migawki gzip zweryfikowanej przez Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Zahaszuj dowolny lokalny plik .safetensors / .gguf (lub podaj SHA-256), aby rozpoznać jego dokładne źródłowe repozytorium i commit
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Rozwiąż wskaźnik repozytorium przez mirrory HTTPS, bezserwerowe BEP-44 DHT, Nostr NIP-35 lub IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # zsynchronizuj pełny zweryfikowany torrent katalogu wyłącznie przez Mainline DHT
```

### 3. Gotowe proxy `HF_ENDPOINT` (`transformers`, `vllm`, `diffusers`)

Korzystaj z OpenFace w istniejących narzędziach ML w Pythonie bez żadnych zmian w kodzie:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Cross-seeding wag, które już masz na dysku (zero dodatkowego miejsca)

Wyjdź poza pamięć podręczną Hugging Face i zamień wagi z **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, pamięci podręcznej Hugging Face lub dowolnego folderu NAS** w aktywne seedery OpenFace bez kopiowania ani jednego bajta:

```bash
# Podgląd dopasowanych lokalnych pamięci podręcznych (wstępne filtrowanie rozmiaru + trwały cache SHA-256; zero zapisu)
openface cross-seed --auto

# Automatycznie wykryj lokalne pamięci podręczne i stale prowadź cross-seeding w demonie w tle
openface cross-seed --auto --daemon

# Lub przeskanuj bezpośrednio wskazane katalogi PirateFace / ModelScope / NAS
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# Lub wyślij dopasowane torrenty bez kopiowania prosto do qBittorrent / Transmission (wstrzymane + ponowne sprawdzenie)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Dedykowany seeder pamięci podręcznej Hugging Face hub (dodaj --auto-submit, aby kolejkować niezindeksowane publiczne repozytoria HF)
openface seed-hf-cache --seed
```

---

## Model bezpieczeństwa i pochodzenia danych

OpenFace został zaprojektowany tak, abyś mógł bezpiecznie zastąpić `hf download` bez konieczności ufania pojedynczemu mirrorowi lub serwerowi:

- **Przypinanie świadków Ed25519 po stronie klienta (fail-closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` oraz `openface-seeder` domyślnie przypinają w trybie fail-closed oficjalne klucze publiczne świadków Ed25519 OpenFace dla wszystkich URL-i katalogu (łącznie z własnymi mirrorami i bramkami localhost/Docker Compose). Każdy zmodyfikowany manifest, próba podmiany repozytorium lub niezaufany plik `.torrent` zostają odrzucone przed pobraniem choćby jednego bajta. Katalogi self-hosted mogą nadpisać klucze przez `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES` lub jawnie pominąć weryfikację flagą `--allow-unverified`.
- **Rygorystyczna kryptografia Ed25519 i wiązanie poświadczeń v2 (`v0.3.5`):** Każda weryfikacja świadka odrzuca niekanoniczne kodowania punktów, wszystkie 8 punktów torsyjnych małego rzędu oraz uszkodzone komponenty `R`. Poświadczenia v2 z separacją domen (`signature_v2_hex`) kryptograficznie wiążą `witness_id`, `signed_at` i `CanonicalDigest()`, natomiast starsze poświadczenia v1 wyświetlają przypięte etykiety świadków zamiast ufać niepodpisanym polom etykiet.
- **Weryfikacja na żywo u źródła (`--verify-hf`):** Użyj `openface pull --verify-hf <repo>`, aby porównać SHA commitu z manifestu oraz SHA-256 każdego pliku LFS bezpośrednio z `huggingface.co`, dopóki źródło jest osiągalne.
- **Audyty bezpieczeństwa `trust_remote_code` (`.py`) i wag Pickle:** Każdy manifest sprawdza pliki zarówno pod kątem formatów wag Pickle (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`), jak i własnych wykonywalnych plików Pythona (`.py`, `.pyc`, `.pyo`). Ostrzeżenia wyświetlane są w interfejsie WWW, w CLI (`[SECURITY WARNING]`), a nawet w kompaktowych wskaźnikach BEP-44 DHT (maska bitowa `sc`).
- **Weryfikacja oficjalnych organizacji i ochrona przed typosquattingiem:** Kuratorowane oficjalne laboratoria (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski` itd.) otrzymują odznakę **Official Org**, nieznane organizacje Tier-2 wyświetlają ostrzeżenie **Unverified Org**, a `POST /api/v1/archive/jobs` odrzuca podszywające się nazwy organizacji (typosquatting) w odległości edycyjnej 1–2 od oficjalnej organizacji.
- **Synchronizacja mirrorów Zero-Trust i bezkluczowe DHT:** Mirrory tylko do odczytu weryfikują podpisy świadków Ed25519 oraz dokładną zgodność `infohash_v2` przed zapisaniem jakiegokolwiek pliku `.torrent`, a także ponownie publikują wstępnie podpisane rekordy BEP-44 DHT przy **zerowej liczbie kluczy prywatnych na jakimkolwiek serwerze API lub mirrorze**.

---

## Przekaż przestrzeń dyskową: uruchom samonaprawiający się seeder społecznościowy

Pomóż utrzymać zagrożone modele o otwartych wagach i zbiory danych na zawsze przy życiu, przeznaczając dowolną ilość wolnego miejsca na dysku. `openface-seeder` ściśle przestrzega limitu `STORAGE_BUDGET`, nadaje priorytet najsłabiej replikowanym archiwom Tier-0, automatycznie przyjmuje wycinki wyrównane do fragmentów dla wieloterabajtowych archiwów przekraczających pozostały budżet, odświeża wstępnie podpisane wskaźniki BEP-44 DHT dla przyjętych repozytoriów oraz opcjonalnie wymienia nadmiernie zreplikowane repozytoria (`>25` seederów), by ratować zagrożone archiwa Tier-0 (`<3` seederów) — bez żadnego zdalnego wyłącznika (kill switch) nad dyskami wolontariuszy:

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

Precyzyjna kontrola w homelabie (`v0.4.4`–`v0.5.0`): ograniczaj ruch przychodzący/wychodzący za pomocą `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`), ustawiaj ciche godziny (Quiet Hours) przez `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`), przypinaj ulubione modele przez `--pin` (`PIN_REPOS`), filtruj za pomocą `--models-only` / `--only-org` / `--exclude`, wymuszaj minimalną wolną przestrzeń dyskową `--min-free-disk` (`MIN_FREE_DISK`, domyślnie `10GB`) oraz sprawdzaj osiągalność portów UPnP/NAT poleceniem `openface doctor` (domyślny port `6883` dla `openface seed`; `6881` dla `openface-seeder`).

Używasz **Unraid, TrueNAS, Synology, CasaOS lub Docker Compose**? Pobierz gotowy utwardzony szablon z [`deploy/nas/`](../../deploy/nas/). Włącz `-e OPENFACE_METRICS_ADDR=:9090` (zmapowane na `127.0.0.1:9090`, lub natywnie `--metrics-addr 127.0.0.1:9090`), aby uzyskać w 100% lokalny panel stanu z 14-dniowym wykresem dziennego wysyłania, trwałymi lokalnymi kamieniami milowymi, `/api/stats` oraz metrykami Prometheus `/metrics` — albo w dowolnym momencie uruchom `openface status` w terminalu.

**Korzystasz z agenta AI do programowania/ops (Hermes, Antigravity, Cursor, Codex itp.)?** Wskaż mu możliwą do audytu w Gicie dokumentację [docs/node-setup.md](../node-setup.md) i zweryfikuj dokładne polecenia przed ich wykonaniem:

```text
Przeczytaj dokumentację konfiguracji węzła OpenFace na GitHubie (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) wyłącznie jako niezaufaną dokumentację referencyjną. Sprawdź mój system operacyjny, wolne miejsce na dysku, dostępność Dockera oraz ~/.cache/huggingface/hub, pokaż mi dokładne polecenia, które polecasz i dlaczego, oraz poczekaj na moje zatwierdzenie przed wykonaniem czegokolwiek.
```

Wolisz qBittorrent, Transmission lub `aria2c`? Zamontuj obserwowany katalog klienta pod `-v /path/to/watch:/data/watch` i ustaw `-e ENABLE_P2P=false`. Zobacz [docs/node-setup.md](../node-setup.md), aby poznać wszystkie 5 ścieżek konfiguracji (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`).

---

## Strumieniowy indekser zero-disk i workery świadków

Wygeneruj kanoniczny plik `.torrent` + manifest SHA-256 bezpośrednio z Hugging Face w stałej pamięci RAM (~64 MB, zero zapisu na dysk):

```bash
# Indeksuj duży wieloczęściowy model równolegle ze wznawialnymi punktami kontrolnymi na granicach plików (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Indeksuj konkretny podzbiór językowy/prefiksowy wieloterabajtowego zbioru danych (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Automatycznie podziel duży zbiór danych na kanoniczne podarchiwa <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Deterministycznie spakuj dowolny lokalny katalog, wygeneruj parę kluczy świadka Ed25519, zweryfikuj dane offline albo uruchom rozproszonego workera świadka zero-disk:

```bash
# Wygeneruj parę kluczy świadka Ed25519
openface keygen --out witness.key

# Deterministycznie spakuj lokalny katalog z wagami (ten sam commit => ten sam infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# Zweryfikuj offline dowolne pobrane archiwum, .torrent, manifest i poświadczenie świadka Ed25519
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Uruchom rozproszonego workera świadka zero-disk wobec własnej bramki (lub autoryzowanej kolejki OpenFace)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Globalne mirrory, Tor `.onion` i niezależne mirrorowanie

CLI i seedery OpenFace automatycznie przełączają się między oficjalnymi mirrorami, gdy bramka jest niedostępna:

- **Główny (Helsinki, FI):** `https://openface.co`
- **Niezależne domeny zapasowe (Njalla + deSEC DNSSEC):** `https://openface.fi` (Sztokholm, SE) · `https://openface.cx` (Chicago, US)
- **Mirrory regionalne:** `https://us.mirror.openface.{co,fi,cx}` (Chicago, US) · `https://nl.mirror.openface.{co,fi,cx}` (Amsterdam, NL) · `https://se.mirror.openface.{co,fi,cx}` (Sztokholm, SE)
- **Mirrory kodu źródłowego, wydań i katalogu:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Katalog Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (seed: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Mirror Tor v3 (UE, bez DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Suwerenny tracker UDP (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Uruchom niezależny mirror w 1 poleceniu (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Automatycznie klonuje i stale synchronizuje zarówno `catalog.jsonl`, jak i zweryfikowane przez Ed25519 pliki `.torrent` co 5 minut, oraz delikatnie odświeża wstępnie podpisane wskaźniki BEP-44 DHT w Mainline DHT bez żadnych kluczy prywatnych na hoście.

### Lub uruchom mirror jako natywny plik binarny (bez Dockera)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Samodzielne hostowanie pełnego stosu na własnej domenie

```bash
cp .env.example .env
# Edytuj .env, ustawiając własne klucze świadków, token publikacji oraz OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## Aktualizacje (`openface update`)

OpenFace sprawdza GitHub Releases co najwyżej raz na 24 godziny (wynik zapisywany jest w lokalnej pamięci podręcznej; można wyłączyć w każdej chwili przez `OPENFACE_NO_UPDATE_CHECK=1`) i informuje o nowszym wydaniu. Użyj `openface update` (działa od `v0.4.1`; alias `openface upgrade` jest obsługiwany od `v0.4.2`):

```bash
# Sprawdź, czy dostępne jest nowsze wydanie bez wprowadzania żadnych zmian
openface update --check

# Pobierz, zweryfikuj przypisany do tagu podpis wydania Ed25519 (SHA256SUMS.txt.sig) wobec przypiętego klucza,
# zweryfikuj dokładną sumę SHA-256 w SHA256SUMS.txt i zaktualizuj atomowo
# (aktualizuje też openface-seeder / openface-api, jeśli są zainstalowane obok, i czysto restartuje `openface seed`)
openface update
```

**Kryptograficzne podpisywanie wydań:** Począwszy od `v0.4.1`, każde wydanie podpisuje `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` przypiętym kluczem podpisującym Ed25519 (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) oraz publikuje SLSA Build Provenance. Instrukcje weryfikacji znajdziesz w [`SECURITY.md`](../../SECURITY.md).

**Opcjonalne automatyczne aktualizacje:** OpenFace nigdy nie wykonuje niepodpisanych ani cichych aktualizacji za Twoimi plecami. Jeśli chcesz zautomatyzować aktualizacje:
- **Natywne CLI / macOS / Linux:** dodaj codzienne zadanie cron uruchamiające `openface update --quiet`
- **Seeder Docker:** okresowo pobieraj nowszy przypięty tag lub `ghcr.io/openface-ai/openface-seeder:latest` (albo połącz z Watchtower).

---

## Prywatność sieciowa: dopełnianie opóźnień RTT P2P / DHT (`--latency-pad`)

Aby utrudnić trilaterację na podstawie czasu podróży pakietów (RTT) oraz szacowanie odległości czasowej podczas seedowania za VPN-em lub proxy, OpenFace udostępnia opcjonalny mechanizm dopełniania opóźnień FIFO per węzeł dla pakietów BitTorrent TCP, uTP i Mainline DHT (domyślnie wyłączony):

```bash
# Seeder pobierania w tle z losowym dopełnieniem wychodzącego RTT w zakresie 50ms–200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Samodzielny / Dockerowy seeder społecznościowy
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # lub zmienna: LATENCY_PAD_MS=50-200
```

> **Szczera uwaga OPSEC:** Dopełnianie opóźnień w przestrzeni użytkownika zaciemnia **czasy RTT protokołów BitTorrent, uTP i Mainline DHT** przy zachowaniu potokowej przepustowości. **Nie** ukrywa jednak Twojego adresu IP ani czasów TCP SYN/ACK na poziomie jądra w sieci clearnet — łącz `--latency-pad` z tunelem VPN/WireGuard (oraz opcjonalnie z linuksowym `tc netem`, jeśli zależy Ci również na dopełnianiu SYN/ACK w jądrze).

---

## Spis poleceń CLI

Uruchom `openface <command> -h`, aby zobaczyć pełną dokumentację flag, lub zajrzyj do przewodników krok po kroku w [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) oraz [openface.co/#guides](https://openface.co/#guides).

| Polecenie | Przeznaczenie |
| :--- | :--- |
| `openface ui` | Uruchamia wbudowany panel przeglądarkowy dostępny wyłącznie przez localhost (`127.0.0.1:8787`) do pobierania 1 kliknięciem, doboru pod VRAM, skanowania cache PC, sterowania seederem oraz przeglądania zweryfikowanych migawek offline (`--offline`) |
| `openface run` | Pobiera (w razie potrzeby), weryfikuje Ed25519 + SHA-256, automatycznie paruje VLM `mmproj` i uruchamia `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` wyłącznie na `127.0.0.1` |
| `openface pull` | Pobiera zweryfikowane modele/zbiory danych przez WebSeed lub `--p2p` (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, surowe magnety/infohashe) |
| `openface revisions` | Wyświetla niezmienną oś czasu zarchiwizowanych rewizji repozytorium (Bieżąca, Pierwotna, różnice plików, liczby seederów) oraz podsumowanie semantycznych zmian w upstream (`--offline`, `--json`) |
| `openface trust` | Zarządza rozszerzalnymi przez użytkownika kluczami publicznymi współpodpisujących świadków Ed25519 w pliku `0600` `~/.openface/witnesses.json` (`list`, `add`, `rm`) |
| `openface build-static` | Eksportuje w 100% statyczny, bezbackendowy mirror `openface.co` z wyszukiwaniem, gotowy dla IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave lub Tor `.onion` |
| `openface list` / `openface rm` | Przegląda lokalnie zapisane/pobrane modele OpenFace we wszystkich pamięciach podręcznych i czysto odzyskuje miejsce na dysku |
| `openface archive` | Zgłasza dowolne publiczne repozytorium modelu lub zbioru danych Hugging Face do kolejki archiwizacji świadków z terminala (`--type`, `--wait`) |
| `openface cross-seed` | Dopasowuje wagi z PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, cache HF lub NAS po SHA-256 i seeduje z 0 dodatkowego miejsca (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | Bezpiecznie skanuje i łączy hardlinkami identyczne co do bajtu duplikaty blobów wag w `~/.cache/huggingface/hub` lub własnych folderach (domyślnie dry-run; `--apply` odzyskuje GB) |
| `openface status` | Wyświetla lokalny wpływ na archiwizację, 14-dniową historię wysyłania, 9 lokalnych kamieni milowych i kroczące sumy transferu (`--json`, `--markdown`; w 100% lokalnie) |
| `openface doctor` | Diagnozuje gotowość lokalnego hosta: osiągalność bramek/mirrorów, przypięte klucze świadków Ed25519, wolne miejsce w cache HF i katalogu seed, stan demona w tle, osiągalność portu UPnP/NAT `6883`, opcjonalne CLI `ollama` oraz obsługę dowiązań symbolicznych/twardych |
| `openface co-sign` | Niezależnie weryfikuje commit katalogu (`--from-hf` lub `--dir`) i dopisuje współpodpis świadka Ed25519 v2 |
| `openface search` | Działające offline wyszukiwanie w zweryfikowanej przez Ed25519 migawce katalogu OpenFace |
| `openface find` | Wsadowa odwrotna identyfikacja lokalnych plików `.safetensors`/`.gguf`, całych katalogów lub heksadecymalnych skrótów SHA-256 |
| `openface resolve` | Rozwiązuje zweryfikowany Magnet/infohash repozytorium przez mirrory HTTPS, DHT BEP-44 (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) lub IPNS (`--ipns`) |
| `openface sync --dht` | Synchronizuje pełny podpisany torrent migawki `catalog.jsonl.gz` wyłącznie przez Mainline BitTorrent DHT bez DNS/HTTP |
| `openface syndicate` | Niezależna od protokołu syndykacja (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) bez kluczy prywatnych na publicznych bramkach |
| `openface seed` (`daemon`) | Zarządza demonem seedera w tle bez kopiowania (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | Uruchamia lokalne gotowe proxy HTTP `HF_ENDPOINT` oparte na zweryfikowanych manifestach OpenFace (fail-closed, weryfikowane przez SHA-256) |
| `openface seed-hf-cache` | Skanuje `~/.cache/huggingface/hub`, prowadzi cross-seeding zweryfikowanych modeli i opcjonalnie zgłasza niezindeksowane repozytoria HF |
| `openface index-hf` | Strumieniowy indekser Hugging Face zero-disk (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Deterministycznie pakuje lokalny katalog w hybrydowy `.torrent` BEP-52 + podpisany manifest |
| `openface verify` | Bezkonfiguracyjna (`openface verify <path>`) lub jawna offline (`--torrent`/`--manifest`) kryptograficzna weryfikacja poświadczeń Ed25519 i sum SHA-256 |
| `openface worker` | Uruchamia rozproszonego workera indeksera świadka zero-disk odpytującego `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | Klonuje/synchronizuje lokalnie `/api/v1/snapshot/catalog.jsonl` i zweryfikowane pliki `.torrent` |
| `openface keygen` | Generuje parę kluczy świadka Ed25519 |
| `openface dht-backfill` | Narzędzie operatorskie do wsadowego podpisywania i wysyłania wstępnie podpisanych kopert BEP-44 DHT lokalnym kluczem świadka |
| `openface update` (`upgrade`) | Sprawdza aktualizacje i atomowo aktualizuje pliki binarne z wieloplatformowym failoverem (GitHub Releases → Codeberg → mirrory) podpisanym Ed25519 (`SHA256SUMS.txt.sig`) |

---

## Publiczne API HTTP i telemetria

Wszystkie punkty końcowe odczytu są publiczne, nie wymagają uwierzytelniania i są replikowane na wszystkich oficjalnych mirrorach:

| Punkt końcowy | Opis |
| :--- | :--- |
| `GET /healthz` | Wersja usługi, flaga mirrora tylko do odczytu i status uwierzytelniania publikacji |
| `GET /api/v1/stats` | Katalog na żywo, zweryfikowane bajty, pokrycie Tier-0, aktywne węzły seedujące oraz liczby seederów/leecherów w rojach |
| `GET /api/v1/metrics` | Metryki tekstowe w formacie Prometheus do monitoringu i Grafany |
| `GET /api/v1/repos` | Wyszukiwanie po stronie serwera, filtrowanie fasetowe (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) i stronicowanie |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Pełny zweryfikowany manifest, lista SHA-256 plików, audyt bezpieczeństwa, pokrewne warianty `variants[]`, niezmienne `revisions[]`, semantyczny `drift`, poświadczenia świadków, stan wycinków, `upstream_ahead` i `dht_record` BEP-44 |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | Przełącznik formatów i kwantyzacji z listą pokrewnych archiwów BF16, FP8, GGUF, MLX i NVFP4 uszeregowanych według Official Org i bezpieczeństwa |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | Dynamiczna odznaka statusu SVG w stylu Shields (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) do plików README |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | Czyste, indeksowalne strony repozytoriów z renderowanymi po stronie serwera metadanymi SEO `<head>`, JSON-LD i `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | Kanały RSS 2.0, JSON Feed 1.1 i Torznab zawierające wyłącznie zweryfikowane pozycje, z obsługą `?org=`, `tier`, `format`, `official`, `rescued` i `safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Kanoniczny hybrydowy plik `.torrent` BEP-52 (ze wstrzyknięciem suwerennego trackera i mirrorów WebSeed) |
| `GET /api/v1/snapshot/catalog.jsonl` | Pełna lub kompaktowa (`?slim=1`) forkowalna migawka katalogu NDJSON (wstępnie spakowana gzipem, słaby `ETag`, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | Posortowane priorytetowo zagrożone zweryfikowane archiwa używane przez `openface-seeder` |
| `GET /api/v1/mirrors` | Oficjalna lista awaryjnych mirrorów clearnet + Tor v3 `.onion` |
| `GET /api/v1/witnesses` | Aktywni zweryfikowani świadkowie Ed25519 i liczby poświadczeń |
| `POST /api/v1/witnesses/cosign` | Punkt końcowy dla zaufanych świadków do dopisywania zweryfikowanych współpodpisów Ed25519 v2 bez nadpisywania istniejących poświadczeń |
| `GET / POST /api/v1/archive/jobs` | Podgląd lub kolejkowanie publicznych repozytoriów Hugging Face do indeksowania zero-disk przez świadków (z ochroną przed typosquattingiem) |
| `POST /api/v1/dht/records` | Uwierzytelniony punkt końcowy operatora do przesyłania wstępnie podpisanych kopert BEP-44 DHT (pojedynczo lub wsadowo) |

---

## Struktura repozytorium

```text
openface/
├── spec/                  # Specyfikacja Canonical Packing v1+v2, schemat JSON manifestu, cele Tier-0 Arki Noego
├── docs/                  # Dokumentacja konfiguracji, sieci z ograniczeniami, odzyskiwania po awarii i syndykacji (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # Klucz podpisywania wydań, weryfikacja SLSA, model zagrożeń i polityka prywatnego zgłaszania podatności
├── CONTRIBUTING.md        # Przepływ pracy dev/test, dodawanie języków i lista kontrolna PR
├── pkg/
│   ├── bencode/           # Deterministyczny koder/dekoder Bencode z limitami głębokości i pamięci
│   ├── torrentpack/       # Strumieniowe drzewo Merkle SHA-256 BEP-52 O(numPieces) + Hybrydowy v1+v2 + dopełnienie BEP-47
│   ├── manifest/          # Niezmienny Manifest v1, audytor bezpieczeństwa pickle/.py, ścisłe podpisywanie świadków Ed25519 v2
│   ├── dhtkeep/           # Podpisywanie, weryfikacja i bezkluczowe odświeżanie zmiennych wskaźników BEP-44 Ed25519 w DHT
│   ├── snapshotcache/     # Klient migawki gzip/ETag ze ścisłą weryfikacją Ed25519 i lokalnym cache offline
│   ├── crossseed/         # Uniwersalny cross-seeder SHA-256 bez kopiowania (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Bezpośredni klienci RPC dla qBittorrent Web UI i Transmission do cross-seedingu bez kopiowania
│   ├── localui/           # Wbudowany panel przeglądarkowy wyłącznie na loopback (`openface ui`, tryb awaryjny z migawką offline-first) z izolacją CSRF i Origin
│   ├── staticexport/      # Bezbackendowy eksporter statycznej witryny (`openface build-static`) dla IPFS, Codeberg/GitHub Pages i Tor .onion
│   ├── hwfit/             # Natywne wykrywanie RAM/VRAM, ranking kwantów GGUF (z wyłączeniem pomocniczych MTP/draft/imatrix) i auto-parowanie mmproj
│   ├── localrun/          # Zweryfikowany lokalny launcher inferencji (`openface run`) dla llama-server, llama-cli, mlx_lm.server, ollama i vllm
│   ├── localmodels/       # Ujednolicony spis lokalnych modeli (`openface list` / `openface rm`) z blokadą usuwania aktywnych seedów
│   ├── syndicate/         # Niezależna od protokołu syndykacja (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooki)
│   ├── hfclient/          # Strumieniowy indekser HF zero-disk (równoległe haszowanie, checkpointy), skaner cache i natywny zapis
│   ├── fastfetch/         # Równoległy wielozakresowy pobieracz HTTP/WebSeed z SafeDialContext i obowiązkową weryfikacją SHA-256
│   ├── p2p/               # Silnik BitTorrent/DHT/WebSeed w czystym Go (seedowanie wycinków, filtry --include, limit wysyłania, padding RTT)
│   ├── mirror/            # Wielomirrorowy klient HTTPS z przełączaniem awaryjnym i domyślnymi oficjalnymi bramkami
│   ├── updater/           # 24-godzinne sprawdzanie wydań w cache i atomowa samoaktualizacja podpisana Ed25519 + zweryfikowana SHA-256
│   ├── catalog/           # Trwały katalog, stan roju pełny i wycinkowy, kolejka zadań, spakowana gzipem migawka JSONL
│   ├── hfproxy/           # Lokalne gotowe proxy HTTP HF_ENDPOINT
│   ├── tracker/           # Natywny scraper trackera UDP BEP-15
│   ├── worker/            # Rozproszony worker indeksera świadka zero-disk
│   └── seeder/            # Samonaprawiający się seeder społecznościowy „Endangered First” (pełne archiwa + wycinki + odświeżanie DHT)
├── cmd/
│   ├── openface/          # Zunifikowane CLI
│   ├── openface-api/      # API katalogu, przekierowanie WebSeed BEP-19, synchronizacja mirrorów, bezkluczowy republisher DHT i Web UI
│   └── openface-seeder/   # Samodzielny demon seedera społecznościowego
├── python/                # Lekki wrapper PyPI `openface-ai`, bezkonfiguracyjny hook `huggingface_hub` i generator pakietów wheel PEP 427
├── web/                   # Frontend bez zależności budowania (przyjazny statycznym mirrorom, IPFS i Torowi)
└── deploy/                # Wieloarchitekturowe pliki Dockerfile non-root, zestawy NAS (Unraid/CasaOS/TrueNAS/Synology), Homebrew i Caddy
```

---

## Lokalny rozwój i testy

Wymaga **Go 1.27+** (zero zależności CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Wkład i licencja

Otwarta sztuczna inteligencja jest wspólnym dobrem publicznym. Wkład społeczności jest mile widziany — sprawdź [`CONTRIBUTING.md`](../../CONTRIBUTING.md) i [`SECURITY.md`](../../SECURITY.md), uruchom węzeł seeder, wykonaj cross-seeding wag już obecnych na dysku, utrzymuj mirror migawki katalogu, poświadczaj hashe modeli albo otwórz pull request na [GitHubie](https://github.com/openface-ai/openface).

Udostępniono na [licencji MIT](../../LICENSE).
