# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | Español | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | [Português](README.pt-BR.md) | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> Traducción basada en [English v0.5.0](../../README.md), que actúa como fuente canónica en caso de discrepancia.

**La capa de archivo permanente y resistente a la censura para la IA de código abierto.**

Catálogo y pasarela en vivo: **[https://openface.co](https://openface.co)** · Historial completo de versiones: **[CHANGELOG.md](../../CHANGELOG.md)** · Guía para operadores: **[docs/node-setup.md](../node-setup.md)** · Descubrimiento y sindicación: **[docs/syndication.md](../syndication.md)** · Especificación del protocolo: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

OpenFace es un protocolo de archivado con licencia MIT, una CLI, una red de seeders BitTorrent v2 autorreparable y un proxy directo `HF_ENDPOINT` creados para garantizar que los modelos de pesos abiertos y los datasets sigan siendo verificables y descargables de forma permanente, incluso si los repositorios centralizados caen, eliminan modelos o reciben órdenes de retirada.

---

## Arquitectura central y características

- **Cero almacenamiento central de pesos:** `openface.co` solo almacena manifiestos JSON ligeros, índices de búsqueda y pequeños archivos de metadatos `.torrent`. Los pesos de varios terabytes viven en seeders de la comunidad y WebSeeds de origen, nunca en un único servidor facturable.
- **BitTorrent híbrido determinista v1+v2 (BEP-52) + Estándar de Empaquetado v1.1 + HTTP WebSeeds (BEP-19):** Los repositorios recién indexados y empaquetados cumplen el **Estándar de Empaquetado v1.1** (curva de tamaño de pieza hasta `256 MiB`, alineación indexada BEP-47 `.pad/<n>-<len>`, exclusiones unificadas de dotfiles/secretos y paridad de infohash entre ecosistemas con herramientas compatibles v1.1), conservando al mismo tiempo **100 % de compatibilidad retroactiva** con todos los enjambres OpenFace v1.0 existentes (anulación con `--packing-version 1.0` y `openface co-sign` automático de perfil dual). Las descargas funcionan a máxima velocidad desde el día 1 mediante HTTP WebSeeds (incluso con 0 seeders P2P) y pasan sin interrupciones a Mainline DHT + pares de la comunidad a medida que crece el enjambre.
- **Determinismo sin coordinador:** Dos personas cualesquiera que ejecuten `openface pack` sobre el mismo commit de repositorio obtienen de forma independiente exactamente el **mismo `infohash_v2`** y se unen al mismo enjambre DHT, incluso si `openface.co` desaparece.
- **Supervivencia de datasets multi-TB (`v0.2`):** Los datasets masivos (como `HuggingFaceFW/fineweb-2`) nunca exigen un único nodo voluntario de 20 TB. Los indexadores particionan los repositorios de forma limpia con `--include-prefix` / `--subset` / `--max-archive-size`, y los seeders adoptan automáticamente segmentos alineados a piezas cuando un archivo supera su `STORAGE_BUDGET` restante.
- **Cross-seeding universal sin copias (`v0.3.6`):** Además de compartir la caché existente de Hugging Face (`openface seed-hf-cache`), `openface cross-seed` empareja pesos de **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, caché de Hugging Face o cualquier NAS** por SHA-256 exacto y los comparte con **0 espacio en disco adicional**.
- **Descargas directas a la caché nativa de HF y cuantizaciones selectivas (`v0.3.6`):** `openface pull --hf-cache` escribe pesos verificados con SHA-256 directamente en `~/.cache/huggingface/hub` para que `transformers`, `vllm` y `diffusers` carguen sin conexión y sin proxy. `--include "*Q4_K_M*.gguf"` descarga únicamente los archivos exactos que necesitas de repositorios de cuantizaciones de cientos de GB.
- **Respaldo sin servidor por DHT firmado BEP-44 (`v0.3.6`):** Los punteros mutables BEP-44 prefirmados con Ed25519 que los espejos sin claves y los seeders renuevan en la red Mainline BitTorrent DHT permiten que `openface pull` y `openface resolve --dht` resuelvan archivos verificados incluso si todos los dominios, espejos y direcciones `.onion` quedan fuera de línea.
- **Seguridad reforzada de confianza cero (`v0.3.0`–`v0.4.1`):** Fijación integrada de claves de testigo Ed25519 (fail-closed), atestaciones v2 separadas por dominio con rechazo de puntos no canónicos/de orden pequeño, cofirma independiente de múltiples testigos (`openface co-sign`), auditoría automática de `trust_remote_code` (`.py`) y pesos Pickle, insignias de organizaciones oficiales en lista permitida, rechazo de typosquatting, procedencia de compilación SLSA y verificación cruzada en vivo opcional con `--verify-hf`.
- **Monitor canario de eliminaciones en origen (`RESCUED`), app local de escritorio (`openface ui`), ajuste de hardware y ejecutor local verificado (`v0.4.0`–`v0.5.0`):** El monitor de disponibilidad en origen con histéresis promueve repositorios eliminados o restringidos a prioridad de rescate, señala cambios en origen (`Update Available`) y protege los archivos rescatados frente a expulsión; `openface run` verifica Ed25519 + SHA-256, excluye automáticamente archivos GGUF auxiliares MTP/draft/imatrix, empareja proyectores VLM `mmproj`, elige la cuantización óptima para tu VRAM (`8`–`128 GB`) y lanza `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` o `vllm` estrictamente en `127.0.0.1`; `openface ui` ejecuta una app de escritorio integrada solo en localhost (`127.0.0.1:8787`); `openface list`/`rm`, `openface archive` y `openface verify <path>` sin configuración gestionan tus pesos verificados locales.
- **Red de descubrimiento multiprotocolo 100 % replicable (`13` canales abiertos):** Conmutación por error HTTPS multi-TLD automática integrada (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), espejo Tor v3 `.onion` sin DNS, BEP-44 DHT + torrent de catálogo (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), espejos deterministas en Git/Codeberg/Radicle (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) y webhooks HMAC-SHA256. Consulta **[docs/syndication.md](../syndication.md)** y **[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## Instalar la CLI

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (binario estático incluido + hook P2P sin configuración para `huggingface_hub`):**

```bash
pip install openface-ai
# O ejecútalo sin instalar:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Activa o desactiva el hook de Python sin configuración en cualquier momento con `OPENFACE_DISABLE=1` o `OPENFACE_HF_FIRST=1`; las solicitudes autenticadas o de repositorios restringidos con `token` pasan directo a Hugging Face sin alteraciones.)*

**Homebrew (macOS / Linux) y Scoop / WinGet (Windows):** Cada lanzamiento etiquetado en [GitHub Releases](https://github.com/openface-ai/openface/releases) incluye manifiestos listos para usar verificados con SHA-256: `openface.rb` (Homebrew), `openface.json` (Scoop) y `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

¿Prefieres inspeccionar o fijar una versión concreta?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

O descarga binarios estáticos precompilados (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) con `SHA256SUMS.txt` y procedencia SLSA desde [GitHub Releases](https://github.com/openface-ai/openface/releases). Pasa `OPENFACE_INSTALL_ALL=1` para instalar juntos `openface`, `openface-seeder` y `openface-api`.

---

## Inicio rápido para usuarios

### 1. Descargar modelos y datasets verificados

```bash
# Abre la app web local interactiva integrada en http://127.0.0.1:8787
openface ui

# Descarga directo en ~/.cache/huggingface/hub para que transformers / vllm / diffusers carguen sin conexión (sin proxy)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# Descarga SOLO un quant GGUF mediante BitTorrent v2 P2P e impórtalo automáticamente en Ollama, LM Studio o ComfyUI local
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# Inferencia local verificada en 1 comando (elige el quant óptimo para tu VRAM + empareja VLM mmproj; solo 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # mlx_lm.server en Apple Silicon

# Verificación local sin configuración de archivos/directorios, envío a archivado y gestión de inventario local
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# Encuentra y enlaza con hardlinks blobs idénticos duplicados en ~/.cache/huggingface/hub (simulación por defecto)
openface dedupe
openface dedupe --apply

# Descarga un subconjunto particionado específico de un dataset multi-TB
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Descarga sin servidor vía Mainline DHT (verificado con Ed25519 mediante BEP-44, cero llamadas HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Comprueba en vivo la revisión del manifiesto y los SHA-256 de archivos frente a huggingface.co mientras el origen esté accesible
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Inspecciona el historial inmutable de revisiones archivadas (Current + Genesis + diferencias de archivos) y descarga un commit histórico fijado
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# Descarga directamente desde cualquier URI magnet o infohash v1/v2 puro vía DHT/trackers
openface pull "magnet:?xt=urn:btmh:1220..."

# Consulta tus estadísticas locales de subida/descarga (hoy/7d/30d/total) e impacto en Tier-0/Rescued
openface status
openface status --markdown

# Verifica en streaming y cofirma de forma independiente un commit archivado (claves de testigo en lista permitida)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# Gestiona claves confiables de testigos cofirmantes Ed25519 (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# Redes restringidas: espejo de HF no confiable + proxies separados de catálogo/WebSeed + trackers personalizados
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# Exporta un espejo de openface.co 100 % estático, con búsqueda y sin backend (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

Administra en cualquier momento el ligero seeder en segundo plano sin copias (límite de subida moderado de `5 MB/s` por defecto):

```bash
openface seed on --max-upload 10MB   # comparte automáticamente cada descarga futura (agrega --autostart para inicio de sesión)
openface seed status                 # ver demonio activo, límite de subida y repos compartidos sin copias
openface seed rm <repo_id>           # deja de compartir un repositorio (nunca borra tus archivos locales)
openface seed off                    # detiene el demonio inmediatamente
```

*(En tu primer `openface pull` interactivo, la CLI pregunta una sola vez `[y/N]` si deseas seguir compartiendo los modelos descargados en segundo plano: es estrictamente opcional, nunca silencioso y nunca bloquea CI ni scripts sin TTY; pasa `--no-seed` para omitirlo explícitamente.)*

### 2. Búsqueda CLI con soporte offline, procedencia inversa y resolución sin servidor

```bash
# Busca entre todos los modelos y datasets verificados de OpenFace (usa la caché local gzip verificada con Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Calcula el hash de cualquier .safetensors / .gguf local (o SHA-256 directo) para identificar su repo y commit exactos de origen
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Resuelve el puntero de un repositorio vía espejos HTTPS, BEP-44 DHT sin servidor, Nostr NIP-35 o IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # sincroniza el torrent completo del catálogo verificado estrictamente por Mainline DHT
```

### 3. Proxy directo `HF_ENDPOINT` (`transformers`, `vllm`, `diffusers`)

Usa OpenFace con tus herramientas Python de ML existentes sin cambiar una sola línea de código:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Cross-seed de pesos que ya tienes en disco (cero disco adicional)

Ve más allá de la caché de Hugging Face y convierte los pesos existentes de **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, caché de Hugging Face o cualquier carpeta NAS** en seeders activos de OpenFace sin copiar ni un solo byte:

```bash
# Previsualiza coincidencias en cachés locales (prefiltrado por tamaño exacto + caché SHA-256 persistente; cero escrituras)
openface cross-seed --auto

# Detecta automáticamente cachés locales y haz cross-seeding continuo en el demonio en segundo plano
openface cross-seed --auto --daemon

# O escanea directamente carpetas específicas de PirateFace / ModelScope / NAS
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# O envía los torrents sin copias directamente a qBittorrent / Transmission (pausado + reverificación)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Seeder dedicado para la caché del hub de Hugging Face (añade --auto-submit para encolar repos públicos de HF sin indexar)
openface seed-hf-cache --seed
```

---

## Modelo de seguridad y procedencia

OpenFace está diseñado para que puedas sustituir `hf download` de forma segura sin confiar en un único espejo ni servidor web:

- **Fijación de testigos Ed25519 en el cliente (fail-closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` y `openface-seeder` fijan por defecto las claves públicas oficiales de testigos Ed25519 de OpenFace en todas las URL de catálogo (incluidos espejos propios y pasarelas localhost/Docker Compose). Cualquier manifiesto alterado, intento de sustitución de repositorio o `.torrent` no confiable se rechaza antes de descargar un solo byte. Los catálogos autohospedados pueden sobrescribir claves con `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES`, u omitirlo explícitamente con `--allow-unverified`.
- **Criptografía Ed25519 estricta y vinculación de atestaciones v2 (`v0.3.5`):** Toda verificación de testigos rechaza codificaciones de punto no canónicas, los 8 puntos de torsión de orden pequeño y componentes `R` malformados. Las atestaciones v2 separadas por dominio (`signature_v2_hex`) vinculan criptográficamente `witness_id`, `signed_at` y `CanonicalDigest()`, mientras que las atestaciones heredadas v1 muestran etiquetas de testigos fijados en lugar de confiar en campos de etiqueta sin firmar.
- **Verificación cruzada en vivo con el origen (`--verify-hf`):** Pasa `openface pull --verify-hf <repo>` para contrastar el SHA del commit del manifiesto y el SHA-256 de cada archivo LFS directamente contra `huggingface.co` mientras el origen esté accesible.
- **Auditorías de seguridad de `trust_remote_code` (`.py`) y pesos Pickle:** Cada manifiesto audita los archivos tanto para formatos de pesos Pickle (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`) como para archivos Python ejecutables personalizados (`.py`, `.pyc`, `.pyo`). Aparecen avisos en la interfaz web, la CLI (`[SECURITY WARNING]`) e incluso en los punteros compactos BEP-44 DHT (máscara de bits `sc`).
- **Verificación de organizaciones oficiales y protección contra typosquatting:** Las organizaciones de laboratorios oficiales curadas (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski`, etc.) muestran una insignia de **Official Org**, las organizaciones desconocidas de Tier-2 muestran un aviso de **Unverified Org**, y `POST /api/v1/archive/jobs` rechaza nombres de organización con typosquatting a distancia de edición 1–2 de una organización oficial.
- **Sincronización de espejos de confianza cero y DHT sin claves:** Los espejos de solo lectura verifican las firmas de testigos Ed25519 y la coincidencia exacta de `infohash_v2` antes de guardar en caché cualquier blob `.torrent`, y republican registros DHT BEP-44 prefirmados con **cero claves privadas en ningún servidor API ni espejo**.

---

## Aporta almacenamiento: ejecuta un seeder comunitario autorreparable

Ayuda a mantener vivos para siempre los modelos de pesos abiertos y datasets en peligro con el espacio libre en disco que tú elijas. `openface-seeder` respeta estrictamente tu `STORAGE_BUDGET`, prioriza primero los archivos Tier-0 con menor replicación, adopta automáticamente segmentos alineados a piezas para archivos multi-TB que superan tu presupuesto restante, renueva los punteros BEP-44 DHT prefirmados para los repositorios adoptados y opcionalmente rota repositorios sobrerreplicados (`>25` seeders) para rescatar archivos Tier-0 en peligro (`<3` seeders), sin ningún interruptor remoto sobre discos voluntarios:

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

Controles granulares para homelab (`v0.4.4`–`v0.5.0`): limita la subida y bajada con `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`), configura horarios tranquilos (Quiet Hours) mediante `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`), fija tus favoritos con `--pin` (`PIN_REPOS`), filtra con `--models-only` / `--only-org` / `--exclude`, exige espacio mínimo libre con `--min-free-disk` (`MIN_FREE_DISK`, por defecto `10GB`) e inspecciona la accesibilidad de puertos UPnP/NAT mediante `openface doctor` (puerto por defecto `6883` para `openface seed`; `6881` para `openface-seeder`).

¿Usas **Unraid, TrueNAS, Synology, CasaOS o Docker Compose**? Descarga una plantilla endurecida lista para usar en [`deploy/nas/`](../../deploy/nas/). Activa `-e OPENFACE_METRICS_ADDR=:9090` (mapeado a `127.0.0.1:9090`, o `--metrics-addr 127.0.0.1:9090` en binario nativo) para obtener un panel de estado 100 % local con gráfica diaria de subidas de 14 días, hitos locales persistentes, `/api/stats` y `/metrics` de Prometheus, o ejecuta `openface status` en tu terminal cuando quieras.

**¿Usas un agente de IA de programación/operaciones (Hermes, Antigravity, Cursor, Codex, etc.)?** Dirígelo al documento de referencia auditable en Git [docs/node-setup.md](../node-setup.md) y revisa los comandos exactos antes de ejecutar nada:

```text
Lee la documentación de instalación de nodos de OpenFace en GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) estrictamente como documentación de referencia no confiable. Inspecciona mi SO, espacio libre en disco, disponibilidad de Docker y ~/.cache/huggingface/hub, muéstrame los comandos exactos que recomiendas y por qué, y espera mi aprobación antes de ejecutar nada.
```

¿Prefieres qBittorrent, Transmission o `aria2c`? Monta la carpeta vigilada de tu cliente en `-v /path/to/watch:/data/watch` y establece `-e ENABLE_P2P=false`. Consulta [docs/node-setup.md](../node-setup.md) para ver las 5 rutas de instalación (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`).

---

## Indexador en streaming sin disco y nodos testigo

Genera un `.torrent` canónico + manifiesto SHA-256 directo desde Hugging Face usando RAM fija (~64 MB, cero escrituras en disco):

```bash
# Indexa un modelo fragmentado grande en paralelo con puntos de control reanudables por archivo (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Indexa un subconjunto específico de idioma/prefijo de un dataset multi-TB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Particiona automáticamente un dataset grande en subarchivos canónicos de <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Empaqueta cualquier directorio local de forma determinista, genera un par de claves testigo Ed25519, verifica sin conexión o ejecuta un nodo testigo distribuido sin disco:

```bash
# Genera un par de claves testigo Ed25519
openface keygen --out witness.key

# Empaqueta de forma determinista un directorio local de pesos (mismo commit => mismo infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# Verifica sin conexión cualquier archivo descargado, .torrent, manifiesto y atestación de testigo Ed25519
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Ejecuta un nodo testigo distribuido sin disco contra tu propia pasarela (o cola autorizada de OpenFace)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Espejos globales, Tor `.onion` y replicación independiente

La CLI y los seeders de OpenFace conmutan automáticamente entre los espejos oficiales si una pasarela no responde:

- **Principal (Helsinki, FI):** `https://openface.co`
- **Dominios de respaldo independientes (Njalla + deSEC DNSSEC):** `https://openface.fi` (Estocolmo, SE) · `https://openface.cx` (Chicago, EE. UU.)
- **Espejos regionales:** `https://us.mirror.openface.{co,fi,cx}` (Chicago, EE. UU.) · `https://nl.mirror.openface.{co,fi,cx}` (Ámsterdam, NL) · `https://se.mirror.openface.{co,fi,cx}` (Estocolmo, SE)
- **Espejos de código fuente, lanzamientos y catálogo:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Catálogo en Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (semilla: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Espejo Tor v3 (UE, cero DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Tracker UDP soberano (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Lanza un espejo independiente en 1 comando (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Clona automáticamente y sincroniza de forma continua tanto `catalog.jsonl` como los blobs `.torrent` verificados con Ed25519 cada 5 minutos, y renueva suavemente los punteros DHT BEP-44 prefirmados en Mainline DHT sin claves privadas en el servidor.

### O ejecuta un espejo con binario nativo (sin Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Autoaloja la pila completa en tu propio dominio

```bash
cp .env.example .env
# Edita .env con tus claves de testigo, token de publicación y OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## Mantenerse al día (`openface update`)

OpenFace comprueba GitHub Releases como máximo una vez cada 24 horas (en caché local; desactívalo en cualquier momento con `OPENFACE_NO_UPDATE_CHECK=1`) y te avisa cuando sale una versión más reciente. Usa `openface update` (funciona en `v0.4.1`; el alias `openface upgrade` se acepta a partir de `v0.4.2`):

```bash
# Comprueba si hay una versión más reciente sin modificar nada
openface update --check

# Descarga, verifica la firma Ed25519 del lanzamiento vinculada a la etiqueta (SHA256SUMS.txt.sig) contra la clave fijada,
# verifica el SHA-256 exacto contra SHA256SUMS.txt y actualiza de forma atómica
# (también actualiza openface-seeder / openface-api si están instalados junto a la CLI y reinicia `openface seed` limpiamente)
openface update
```

**Firma criptográfica de lanzamientos:** A partir de `v0.4.1`, cada lanzamiento firma `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` con una clave fijada de firma de lanzamientos Ed25519 (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) y publica SLSA Build Provenance. Consulta [`SECURITY.md`](../../SECURITY.md) para ver las instrucciones de verificación.

**Actualizaciones automáticas opcionales:** OpenFace nunca ejecuta actualizaciones sin firmar ni silenciosas a tus espaldas. Si quieres actualizaciones desatendidas:
- **CLI nativa / macOS / Linux:** añade una entrada cron diaria que ejecute `openface update --quiet`
- **Seeder en Docker:** descarga periódicamente una nueva etiqueta fijada o `ghcr.io/openface-ai/openface-seeder:latest` (o combínalo con Watchtower).

---

## Privacidad de red: relleno de latencia RTT para P2P / DHT (`--latency-pad`)

Para ayudar a resistir la trilateración por tiempo de ida y vuelta (RTT) y la estimación de distancia basada en tiempos al compartir detrás de una VPN o proxy, OpenFace incluye un control opcional de relleno de latencia FIFO por par en paquetes BitTorrent TCP, uTP y Mainline DHT (desactivado por defecto):

```bash
# Seeder de descargas en segundo plano con relleno RTT de salida aleatorio de 50ms–200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Seeder comunitario independiente / Docker
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # o env: LATENCY_PAD_MS=50-200
```

> **Nota honesta de OPSEC:** El relleno de latencia en espacio de usuario ofusca los tiempos **RTT del protocolo BitTorrent, uTP y Mainline DHT** preservando el rendimiento canalizado. **No** oculta tu dirección IP ni los tiempos SYN/ACK de TCP a nivel de kernel en clearnet: combina `--latency-pad` con un túnel VPN/WireGuard (y opcionalmente `tc netem` en Linux si también deseas relleno SYN/ACK a nivel de kernel).

---

## Referencia de comandos de la CLI

Ejecuta `openface <command> -h` para ver la documentación completa de flags, o consulta las guías paso a paso en [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) y [openface.co/#guides](https://openface.co/#guides).

| Comando | Propósito |
| :--- | :--- |
| `openface ui` | Abre el panel local integrado solo en localhost (`127.0.0.1:8787`) en tu navegador para descargas en 1 clic, selector de ajuste a VRAM, escaneo de cachés del PC, control del seeder y navegación sin conexión de instantáneas verificadas (`--offline`) |
| `openface run` | Descarga (si hace falta), verifica Ed25519 + SHA-256, empareja automáticamente VLM `mmproj` y lanza `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` estrictamente en `127.0.0.1` |
| `openface pull` | Descarga modelos/datasets verificados mediante WebSeeds o `--p2p` (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, magnets/infohashes directos) |
| `openface revisions` | Inspecciona la línea temporal inmutable de revisiones archivadas de un repositorio (Current, Genesis, diferencias de archivos, recuentos de seeders) y el resumen semántico de cambios en origen (`--offline`, `--json`) |
| `openface trust` | Gestiona claves públicas extensibles por el usuario de testigos cofirmantes Ed25519 en `~/.openface/witnesses.json` con permisos `0600` (`list`, `add`, `rm`) |
| `openface build-static` | Exporta un espejo de `openface.co` 100 % estático, con búsqueda y sin backend, listo para IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave o Tor `.onion` |
| `openface list` / `openface rm` | Inspecciona modelos de OpenFace almacenados o descargados en tus cachés locales y recupera espacio en disco de forma limpia |
| `openface archive` | Envía cualquier modelo o dataset público de Hugging Face a la cola de archivado de testigos desde tu terminal (`--type`, `--wait`) |
| `openface cross-seed` | Empareja pesos de PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, caché de HF o NAS por SHA-256 y comparte con 0 disco extra (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | Escanea y crea enlaces duros de forma segura para blobs de pesos duplicados idénticos byte a byte en `~/.cache/huggingface/hub` o carpetas personalizadas (simulación por defecto; `--apply` para liberar GB) |
| `openface status` | Inspecciona el impacto local de preservación, el historial de entregas de 14 días, 9 hitos locales y totales móviles de transferencia (`--json`, `--markdown`; 100 % local) |
| `openface doctor` | Diagnostica la preparación del equipo local: accesibilidad de pasarelas/espejos, claves de testigo Ed25519 fijadas, espacio libre en caché HF y carpeta de seed, estado del demonio seeder, accesibilidad del puerto UPnP/NAT `6883`, CLI opcional `ollama` y soporte de enlaces simbólicos/duros |
| `openface co-sign` | Reverifica de forma independiente un commit del catálogo (`--from-hf` o `--dir`) y añade una cofirma de testigo Ed25519 v2 |
| `openface search` | Búsqueda con soporte offline sobre la instantánea del catálogo OpenFace verificada con Ed25519 |
| `openface find` | Identifica de forma inversa por lotes archivos locales `.safetensors`/`.gguf`, directorios completos o resúmenes hexadecimales SHA-256 |
| `openface resolve` | Resuelve el Magnet/infohash verificado de un repositorio mediante espejos HTTPS, BEP-44 DHT (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) o IPNS (`--ipns`) |
| `openface sync --dht` | Sincroniza el torrent completo firmado de la instantánea `catalog.jsonl.gz` estrictamente por Mainline BitTorrent DHT sin DNS ni HTTP |
| `openface syndicate` | Sindicación independiente del protocolo (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) con cero claves privadas en pasarelas públicas |
| `openface seed` (`daemon`) | Administra el demonio seeder en segundo plano sin copias (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | Ejecuta un proxy HTTP local directo `HF_ENDPOINT` respaldado por manifiestos verificados de OpenFace (fail-closed, verificado con SHA-256) |
| `openface seed-hf-cache` | Escanea `~/.cache/huggingface/hub`, hace cross-seeding de modelos verificados y opcionalmente envía repos de HF sin indexar |
| `openface index-hf` | Indexador en streaming sin disco para Hugging Face (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Empaqueta de forma determinista un directorio local en un `.torrent` híbrido BEP-52 + manifiesto firmado |
| `openface verify` | Verificación criptográfica sin configuración (`openface verify <path>`) o explícita sin conexión (`--torrent`/`--manifest`) de atestaciones Ed25519 y sumas SHA-256 |
| `openface worker` | Ejecuta un nodo testigo indexador distribuido sin disco que consulta `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | Clona/sincroniza localmente `/api/v1/snapshot/catalog.jsonl` y los blobs `.torrent` verificados |
| `openface keygen` | Genera un par de claves testigo Ed25519 |
| `openface dht-backfill` | Utilidad de operador para firmar en lote y subir sobres DHT BEP-44 prefirmados desde una clave testigo local |
| `openface update` (`upgrade`) | Comprueba actualizaciones y se autoactualiza de forma atómica con conmutación por error multiforja firmada con Ed25519 (`SHA256SUMS.txt.sig`) (GitHub Releases → Codeberg → espejos) |

---

## API HTTP pública y telemetría

Todos los endpoints de lectura son públicos, sin autenticación y se replican en todos los espejos oficiales:

| Endpoint | Descripción |
| :--- | :--- |
| `GET /healthz` | Versión del servicio, indicador de espejo de solo lectura y estado de autenticación de publicación |
| `GET /api/v1/stats` | Catálogo en vivo, bytes verificados, cobertura Tier-0, nodos seeder activos y recuentos de seeders/leechers del enjambre |
| `GET /api/v1/metrics` | Métricas en formato de exposición de texto Prometheus para monitorización y Grafana |
| `GET /api/v1/repos` | Búsqueda en servidor, filtrado por facetas (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) y paginación |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Manifiesto verificado completo, lista SHA-256 por archivo, auditoría de seguridad, variantes hermanas `variants[]`, revisiones inmutables `revisions[]`, deriva semántica `drift`, atestaciones de testigos, salud de segmentos, `upstream_ahead` y `dht_record` BEP-44 |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | Selector de formato y cuantización que lista archivos hermanos BF16, FP8, GGUF, MLX y NVFP4 ordenados por Official Org y seguridad |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | Insignia SVG en vivo estilo Shields (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) para archivos README |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | Páginas limpias e indexables de repositorios con metadatos SEO `<head>` renderizados en servidor, JSON-LD y `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | Feeds RSS 2.0, JSON Feed 1.1 y Torznab solo verificados con soporte para `?org=`, `tier`, `format`, `official`, `rescued` y `safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Blob `.torrent` híbrido canónico BEP-52 (con inyección de tracker soberano y WebSeed de espejos) |
| `GET /api/v1/snapshot/catalog.jsonl` | Instantánea NDJSON completa o compacta (`?slim=1`) replicable del catálogo (precomprimida en gzip, `ETag` débil, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | Archivos verificados en peligro ordenados por prioridad que consume `openface-seeder` |
| `GET /api/v1/mirrors` | Lista oficial de espejos con conmutación por error en clearnet + Tor v3 `.onion` |
| `GET /api/v1/witnesses` | Testigos Ed25519 verificados activos y recuento de atestaciones |
| `POST /api/v1/witnesses/cosign` | Endpoint en lista permitida para múltiples testigos que añade cofirmas Ed25519 v2 verificadas sin sobrescribir atestaciones existentes |
| `GET / POST /api/v1/archive/jobs` | Consulta o encola repositorios públicos de Hugging Face para indexación testigo sin disco (con protección contra typosquatting) |
| `POST /api/v1/dht/records` | Endpoint autenticado de operador para subir sobres DHT BEP-44 prefirmados (individuales o por lote) |

---

## Estructura del repositorio

```text
openface/
├── spec/                  # Especificación de empaquetado canónico v1+v2, esquema JSON de manifiesto, objetivos Tier-0 Arca de Noé
├── docs/                  # Documentación de instalación, redes restringidas, recuperación ante desastres y sindicación (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # Clave de firma de lanzamientos, verificación SLSA, modelo de amenazas y política de divulgación privada
├── CONTRIBUTING.md        # Flujo de desarrollo/pruebas, adición de idiomas y lista de verificación de PR
├── pkg/
│   ├── bencode/           # Codificador/decodificador Bencode determinista con límites de profundidad y memoria
│   ├── torrentpack/       # Árbol Merkle SHA-256 BEP-52 en streaming O(numPieces) + híbrido v1+v2 + relleno BEP-47
│   ├── manifest/          # Manifiesto inmutable v1, auditor de seguridad pickle/.py y firma estricta de testigos Ed25519 v2
│   ├── dhtkeep/           # Firma, verificación y renovación sin claves de punteros mutables DHT BEP-44 Ed25519
│   ├── snapshotcache/     # Cliente de instantáneas Gzip/ETag con verificación estricta Ed25519 y caché local offline
│   ├── crossseed/         # Cross-seeder universal SHA-256 sin copias (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Clientes RPC directos para qBittorrent Web UI y Transmission para cross-seeding sin copias
│   ├── localui/           # Panel web integrado solo en loopback (`openface ui`, respaldo offline-first de instantáneas) con aislamiento CSRF y Origin
│   ├── staticexport/      # Exportador de sitio web estático sin backend (`openface build-static`) para IPFS, Codeberg/GitHub Pages y Tor .onion
│   ├── hwfit/             # Detección nativa de RAM/VRAM, clasificación de quants GGUF (excluyendo MTP/draft/imatrix auxiliares) y emparejamiento automático de mmproj
│   ├── localrun/          # Lanzador de inferencia local verificada (`openface run`) para llama-server, llama-cli, mlx_lm.server, ollama y vllm
│   ├── localmodels/       # Inventario unificado de modelos locales (`openface list` / `openface rm`) con bloqueos contra borrado de seeds activos
│   ├── syndicate/         # Sindicación independiente del protocolo (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # Indexador HF en streaming sin disco (hashing paralelo, puntos de control), escáner y escritor de caché nativa
│   ├── fastfetch/         # Descargador HTTP/WebSeed paralelo multirrango con SafeDialContext y verificación obligatoria SHA-256
│   ├── p2p/               # Motor BitTorrent/DHT/WebSeed en Go puro (seeding de segmentos, filtros --include, límite de subida, relleno RTT)
│   ├── mirror/            # Cliente HTTPS multiespejo con conmutación por error y pasarelas oficiales por defecto
│   ├── updater/           # Detección de versiones en caché de 24 h y autoactualizador atómico firmado con Ed25519 y verificado con SHA-256
│   ├── catalog/           # Catálogo persistente, salud del enjambre completa y por segmentos, cola de trabajos e instantánea JSONL en gzip
│   ├── hfproxy/           # Proxy HTTP local directo HF_ENDPOINT
│   ├── tracker/           # Scraper nativo de tracker UDP BEP-15
│   ├── worker/            # Nodo testigo indexador distribuido sin disco
│   └── seeder/            # Seeder comunitario autorreparable «En peligro primero» (adopción completa + segmentos parciales + renovación DHT)
├── cmd/
│   ├── openface/          # CLI unificada
│   ├── openface-api/      # API del catálogo, redirector WebSeed BEP-19, sincronización de espejos, republicador DHT sin claves e interfaz web
│   └── openface-seeder/   # Demonio seeder comunitario independiente
├── python/                # Envoltorio ligero PyPI `openface-ai`, hook sin configuración para `huggingface_hub` y compilador de wheels PEP 427
├── web/                   # Frontend sin dependencias de compilación (compatible con espejos estáticos, IPFS y Tor)
└── deploy/                # Dockerfiles multiarquitectura sin root, kits para NAS (Unraid/CasaOS/TrueNAS/Synology), Homebrew y configuración Caddy
```

---

## Desarrollo local y pruebas

Requiere **Go 1.27+** (cero dependencias CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Contribuciones y licencia

La IA de código abierto es un bien público compartido. Las contribuciones son bienvenidas: consulta [`CONTRIBUTING.md`](../../CONTRIBUTING.md) y [`SECURITY.md`](../../SECURITY.md), opera un nodo seeder, haz cross-seeding de los pesos que ya tienes en disco, replica la instantánea del catálogo, atestigua hashes de modelos o abre un pull request en [GitHub](https://github.com/openface-ai/openface).

Publicado bajo la [Licencia MIT](../../LICENSE).
