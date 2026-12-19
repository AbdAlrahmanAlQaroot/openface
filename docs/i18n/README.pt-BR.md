# OpenFace

[English](../../README.md) | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md) | [Español](README.es.md) | [हिन्दी](README.hi.md) | [العربية](README.ar.md) | Português | [Русский](README.ru.md) | [日本語](README.ja.md) | [Deutsch](README.de.md) | [Français](README.fr.md) | [한국어](README.ko.md) | [Türkçe](README.tr.md) | [Bahasa Indonesia](README.id.md) | [Tiếng Việt](README.vi.md) | [Italiano](README.it.md) | [Polski](README.pl.md) | [فارسی](README.fa.md)

> Tradução baseada em [English v0.5.0](../../README.md), que serve como fonte canônica em caso de divergência.

**A camada de arquivamento permanente e resistente à censura para IA de código aberto.**

Catálogo e gateway ao vivo: **[https://openface.co](https://openface.co)** · Histórico completo de versões: **[CHANGELOG.md](../../CHANGELOG.md)** · Guia do operador: **[docs/node-setup.md](../node-setup.md)** · Descoberta e sindicação: **[docs/syndication.md](../syndication.md)** · Especificação do protocolo: **[spec/CANONICAL_PACKING.md](../../spec/CANONICAL_PACKING.md)**

O OpenFace é um protocolo de arquivamento sob licença MIT, CLI, rede de seeders BitTorrent v2 com autorrecuperação e proxy pronto para uso `HF_ENDPOINT` criado para garantir que modelos de pesos abertos e datasets permaneçam verificáveis e baixáveis permanentemente — mesmo que hubs centralizados saiam do ar, removam repositórios ou sofram ordens de retirada.

---

## Arquitetura central e recursos

- **Zero armazenamento central de pesos:** `openface.co` armazena apenas manifestos JSON leves, índices de busca e pequenos arquivos de metadados `.torrent`. Pesos de múltiplos terabytes ficam distribuídos entre seeders da comunidade e WebSeeds de origem — nunca em um único servidor cobrado por tráfego.
- **BitTorrent híbrido determinístico v1+v2 (BEP-52) + Padrão de Empacotamento v1.1 + HTTP WebSeeds (BEP-19):** Repositórios recém-indexados e empacotados seguem o **Padrão de Empacotamento v1.1** (curva de tamanho de peça de até `256 MiB`, alinhamento indexado BEP-47 `.pad/<n>-<len>`, exclusões unificadas de dotfiles/segredos e paridade de infohash entre ecossistemas com ferramentas compatíveis v1.1), preservando **100% de retrocompatibilidade** com todos os enxames OpenFace v1.0 existentes (substituição via `--packing-version 1.0` e `openface co-sign` automático de perfil duplo). Os downloads funcionam em velocidade máxima desde o dia 1 via HTTP WebSeeds (mesmo com 0 seeders P2P) e migram transparentemente para a Mainline DHT + pares da comunidade conforme o enxame cresce.
- **Determinismo sem coordenador:** Duas pessoas quaisquer executando `openface pack` no mesmo commit de repositório derivam de forma independente exatamente o **mesmo `infohash_v2`** e entram exatamente no mesmo enxame DHT — mesmo que `openface.co` desapareça.
- **Sobrevivência de datasets multi-TB (`v0.2`):** Datasets massivos (como `HuggingFaceFW/fineweb-2`) nunca exigem um único nó voluntário de 20 TB. Os indexadores particionam repositórios de forma limpa via `--include-prefix` / `--subset` / `--max-archive-size`, e os seeders adotam automaticamente fatias alinhadas por peça quando um acervo excede seu `STORAGE_BUDGET` restante.
- **Cross-seeding universal sem cópia (`v0.3.6`):** Além do seeding do cache do Hugging Face (`openface seed-hf-cache`), `openface cross-seed` identifica pesos do **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, cache do Hugging Face ou qualquer NAS** por SHA-256 exato e os semeia com **0 espaço extra em disco**.
- **Downloads diretos para o cache nativo do HF e quants seletivos (`v0.3.6`):** `openface pull --hf-cache` grava pesos verificados por SHA-256 diretamente em `~/.cache/huggingface/hub` para que `transformers`, `vllm` e `diffusers` carreguem offline sem proxy. `--include "*Q4_K_M*.gguf"` baixa apenas os arquivos exatos desejados de repositórios de quantizações com centenas de GB.
- **Fallback sem servidor via DHT assinado BEP-44 (`v0.3.6`):** Ponteiros mutáveis BEP-44 pré-assinados com Ed25519 e atualizados na Mainline BitTorrent DHT por espelhos sem chaves e seeders permitem que `openface pull` e `openface resolve --dht` resolvam arquivos verificados mesmo se todos os domínios, espelhos e endereços `.onion` ficarem offline.
- **Segurança reforçada de confiança zero (`v0.3.0`–`v0.4.1`):** Fixação integrada de chaves de testemunha Ed25519 (fail-closed), atestados v2 separados por domínio com rejeição de pontos não canônicos/de pequena ordem, coassinatura independente por múltiplas testemunhas (`openface co-sign`), auditoria automatizada de `trust_remote_code` (`.py`) e pesos Pickle, selos de organizações oficiais em lista permitida, rejeição de typosquatting, proveniência de build SLSA e verificação cruzada ao vivo opcional com `--verify-hf`.
- **Monitor canário de remoção na origem (`RESCUED`), app desktop local (`openface ui`), ajuste ao hardware e executor local verificado (`v0.4.0`–`v0.5.0`):** O monitor de disponibilidade na origem com histerese promove repositórios removidos/restritos para prioridade de resgate, sinaliza atualizações na origem (`Update Available`) e protege acervos resgatados contra remoção do disco; `openface run` verifica Ed25519 + SHA-256, exclui automaticamente GGUFs auxiliares de MTP/draft/imatrix, pareia projetores VLM `mmproj`, escolhe as quantizações ideais para sua VRAM (`8`–`128 GB`) e inicia `llama-server`, `llama-cli`, `strata`, `koboldcpp`, `mlx_lm.server`, `ollama`, `sglang` ou `vllm` estritamente em `127.0.0.1`; `openface ui` executa um aplicativo desktop embutido exclusivamente em localhost (`127.0.0.1:8787`); `openface list`/`rm`, `openface archive` e `openface verify <path>` sem configuração gerenciam pesos verificados localmente.
- **Rede de descoberta multiprotocolo 100% replicável (`13` canais abertos):** Failover automático por HTTPS multi-TLD integrado (`openface.co`, `openface.fi`, `openface.cx`, `us`/`nl`/`se`), espelho Tor v3 `.onion` sem DNS, BEP-44 DHT + torrent de catálogo (`openface sync --dht`), RSS 2.0 (`/feed.xml?org=`), JSON Feed 1.1 (`/feed.json`), Torznab (`/api/v1/torznab`), Nostr NIP-35 (`kind:2003`), ActivityPub (`@archive@openface.co`), ATProto (`did:web`), espelhos determinísticos em Git/Codeberg/Radicle (`openface syndicate git-mirror`), DNSSEC `TXT` (`_openface.openface.{co,fi,cx}`), IPNS (`openface resolve --ipns`) e webhooks HMAC-SHA256. Veja **[docs/syndication.md](../syndication.md)** e **[docs/ecosystem-activation.md](../ecosystem-activation.md)**.

---

## Instalar a CLI

**macOS / Linux:**

```bash
curl -fsSL https://openface.co/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://openface.co/install.ps1 | iex
```

**Python / PyPI (binário estático embutido + hook P2P sem configuração para `huggingface_hub`):**

```bash
pip install openface-ai
# Ou execute sem instalar:
uvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8
```

*(Ative ou desative o hook Python sem configuração a qualquer momento via `OPENFACE_DISABLE=1` ou `OPENFACE_HF_FIRST=1`; requisições autenticadas/restritas com `token` passam direto ao Hugging Face sem interferência.)*

**Homebrew (macOS / Linux) e Scoop / WinGet (Windows):** Cada release com tag em [GitHub Releases](https://github.com/openface-ai/openface/releases) inclui manifestos prontos para uso e verificados por SHA-256: `openface.rb` (Homebrew), `openface.json` (Scoop) e `OpenFace.OpenFace*.yaml` (WinGet 1.6.0).

Prefere inspecionar ou fixar uma versão específica?

```bash
curl -fsSL https://raw.githubusercontent.com/openface-ai/openface/v0.5.0/web/install.sh -o install.sh
less install.sh
OPENFACE_VERSION=v0.5.0 sh install.sh
```

Ou baixe binários estáticos pré-compilados (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `darwin/amd64`, `windows/amd64`, `windows/arm64`) com `SHA256SUMS.txt` e proveniência SLSA em [GitHub Releases](https://github.com/openface-ai/openface/releases). Passe `OPENFACE_INSTALL_ALL=1` para instalar `openface`, `openface-seeder` e `openface-api` juntos.

---

## Início rápido para usuários

### 1. Baixar modelos e datasets verificados

```bash
# Inicia o app web desktop local interativo embutido em http://127.0.0.1:8787
openface ui

# Baixa direto em ~/.cache/huggingface/hub para transformers / vllm / diffusers carregarem offline (zero proxy)
openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed

# Baixa APENAS um único quant GGUF via BitTorrent v2 P2P e importa automaticamente no Ollama, LM Studio ou ComfyUI local
openface pull --p2p --include "*Q4_K_M*.gguf" --ollama Qwen/Qwen3-32B-GGUF
openface pull --include "*Q4_K_M*.gguf" --lmstudio Qwen/Qwen3-32B-GGUF
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui

# Inferência local verificada em 1 comando (escolhe o quant para sua VRAM + pareia VLM mmproj; apenas 127.0.0.1)
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit   # mlx_lm.server no Apple Silicon

# Verificação local sem configuração de arquivo/diretório, envio para arquivamento e gestão do inventário local
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface archive Qwen/Qwen3-0.6B-FP8

# Localiza e cria hardlinks seguros para blobs idênticos duplicados em ~/.cache/huggingface/hub (simulação por padrão)
openface dedupe
openface dedupe --apply

# Baixa um subconjunto particionado específico de um dataset multi-TB
openface pull --type dataset --subset eng_Latn HuggingFaceFW/fineweb-2

# Download sem servidor pela Mainline DHT (verificado com Ed25519 via BEP-44, zero chamadas HTTP/DNS)
openface pull --dht Qwen/Qwen3-0.6B-FP8

# Confere ao vivo a revisão do manifesto e os SHA-256 dos arquivos contra huggingface.co enquanto a origem estiver acessível
openface pull --verify-hf Qwen/Qwen3-0.6B-FP8

# Inspeciona o histórico imutável de revisões arquivadas (Atual + Gênese + diffs de arquivos) e baixa um commit histórico fixado
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>

# Baixa diretamente de qualquer URI magnet ou infohash v1/v2 puro via DHT/trackers
openface pull "magnet:?xt=urn:btmh:1220..."

# Confira suas estatísticas locais de upload/download (hoje/7d/30d/total) e impacto em Tier-0/Rescued
openface status
openface status --markdown

# Verifica em streaming e coassina de forma independente um commit arquivado (chaves de testemunha autorizadas)
openface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-lab

# Gerencia chaves confiáveis de testemunhas coassinantes Ed25519 (~/.openface/witnesses.json)
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab

# Redes restritas: espelho HF não confiável + proxies separados de catálogo/WebSeed + trackers personalizados
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080
openface doctor --hf-mirrors https://hf-mirror.com

# Exporta um espelho 100% estático, pesquisável e sem backend do openface.co (IPFS, Codeberg Pages, Tor .onion)
openface build-static --out ./static-site
```

Gerencie a qualquer momento o leve seeder em segundo plano sem cópia (limite moderado padrão de upload de `5 MB/s`):

```bash
openface seed on --max-upload 10MB   # semeia automaticamente todos os próximos downloads (adicione --autostart para iniciar no login)
openface seed status                 # veja o daemon em execução, limite de upload e repos semeados sem cópia
openface seed rm <repo_id>           # para de semear um único repo (nunca apaga seus arquivos locais)
openface seed off                    # encerra o daemon imediatamente
```

*(No seu primeiro `openface pull` interativo, a CLI pergunta uma única vez `[y/N]` se você deseja continuar semeando os modelos baixados em segundo plano — estritamente opcional, nunca silencioso e nunca bloqueia CI ou scripts sem TTY; passe `--no-seed` para pular explicitamente.)*

### 2. Busca CLI com suporte offline, proveniência reversa e resolução sem servidor

```bash
# Busca em todos os modelos e datasets verificados do OpenFace (usa cache local gzip verificado com Ed25519)
openface search qwen --limit 10
openface search --type dataset wikipedia

# Calcula o hash de qualquer .safetensors / .gguf local (ou SHA-256 puro) para identificar seu repo e commit exatos na origem
openface find ./my-model.gguf
openface find 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08

# Resolve o ponteiro de um repositório via espelhos HTTPS, BEP-44 DHT sem servidor, Nostr NIP-35 ou IPNS
openface resolve Qwen/Qwen3-0.6B-FP8
openface resolve --dht Qwen/Qwen3-0.6B-FP8
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface sync --dht   # sincroniza o torrent completo do catálogo verificado estritamente pela Mainline DHT
```

### 3. Proxy pronto para uso `HF_ENDPOINT` (`transformers`, `vllm`, `diffusers`)

Use o OpenFace com suas ferramentas Python de ML existentes sem alterar uma linha de código:

```bash
openface proxy --addr 127.0.0.1:8081 --catalog https://openface.co --seed
export HF_ENDPOINT=http://127.0.0.1:8081
```

### 4. Cross-seed de pesos que você já tem no disco (zero disco extra)

Vá além do cache do Hugging Face e transforme pesos existentes do **PirateFace, ModelScope, LM Studio, Ollama, llama.cpp, ComfyUI, cache do Hugging Face ou qualquer pasta NAS** em seeders ativos do OpenFace sem copiar um único byte:

```bash
# Pré-visualize correspondências nos caches locais (pré-filtrado por tamanho exato + cache SHA-256 persistente; zero gravações)
openface cross-seed --auto

# Autodescubra caches locais e faça cross-seeding contínuo no daemon em segundo plano
openface cross-seed --auto --daemon

# Ou escaneie diretamente pastas específicas do PirateFace / ModelScope / NAS
openface cross-seed ~/Downloads/pirateface ~/.cache/lm-studio/models /mnt/nas/models --seed

# Ou envie torrents sem cópia encontrados direto para o qBittorrent / Transmission (pausado + reverificação)
OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr

# Seeder dedicado do cache do hub do Hugging Face (adicione --auto-submit para enfileirar repos públicos de HF não indexados)
openface seed-hf-cache --seed
```

---

## Modelo de segurança e proveniência

O OpenFace foi projetado para que você possa substituir `hf download` com segurança sem confiar em um único espelho ou servidor web:

- **Fixação de testemunhas Ed25519 no cliente (fail-closed):** `openface pull`, `openface cross-seed`, `openface search`, `openface resolve`, `openface serve`, `openface ui` e `openface-seeder` fixam por padrão as chaves públicas oficiais de testemunhas Ed25519 do OpenFace em todas as URLs de catálogo (incluindo espelhos próprios e gateways localhost/Docker Compose). Qualquer manifesto adulterado, tentativa de troca de repositório ou `.torrent` não confiável é rejeitado antes de baixar um único byte. Catálogos auto-hospedados podem sobrescrever chaves com `--trusted-witnesses <hex,...>` / `OPENFACE_TRUSTED_WITNESSES`, ou ignorar explicitamente com `--allow-unverified`.
- **Criptografia Ed25519 estrita e vinculação de atestados v2 (`v0.3.5`):** Toda verificação de testemunha rejeita codificações de ponto não canônicas, todos os 8 pontos de torção de pequena ordem e componentes `R` malformados. Atestados v2 separados por domínio (`signature_v2_hex`) vinculam criptograficamente `witness_id`, `signed_at` e `CanonicalDigest()`, enquanto atestados legados v1 exibem rótulos de testemunhas fixadas em vez de confiar em campos de rótulo não assinados.
- **Verificação cruzada ao vivo na origem (`--verify-hf`):** Passe `openface pull --verify-hf <repo>` para conferir o SHA do commit do manifesto e o SHA-256 de cada arquivo LFS diretamente contra `huggingface.co` enquanto a origem estiver acessível.
- **Auditorias de segurança de `trust_remote_code` (`.py`) e pesos Pickle:** Todo manifesto audita arquivos tanto para formatos de pesos Pickle (`.pkl`, `.pt`, `.pth`, `.bin`, `.ckpt`, `.joblib`) quanto para arquivos de execução Python personalizados (`.py`, `.pyc`, `.pyo`). Selos de aviso aparecem na interface web, na CLI (`[SECURITY WARNING]`) e até nos ponteiros compactos BEP-44 DHT (máscara de bits `sc`).
- **Verificação de organizações oficiais e proteção contra typosquatting:** Organizações oficiais de laboratórios curadas (`Qwen`, `deepseek-ai`, `google`, `openai`, `mistralai`, `allenai`, `zai-org`, `nvidia`, `black-forest-labs`, `HuggingFaceFW`, `EleutherAI`, `unsloth`, `bartowski`, etc.) exibem o selo **Official Org**, organizações desconhecidas Tier-2 mostram o alerta **Unverified Org**, e `POST /api/v1/archive/jobs` rejeita nomes de organização com typosquatting a distância de edição 1–2 de uma organização oficial.
- **Sincronização de espelhos com confiança zero e DHT sem chaves:** Espelhos somente leitura verificam assinaturas de testemunhas Ed25519 e correspondência exata de `infohash_v2` antes de armazenar em cache qualquer blob `.torrent`, e republicam registros DHT BEP-44 pré-assinados com **zero chaves privadas em qualquer servidor de API ou espelho**.

---

## Contribua com armazenamento: rode um seeder comunitário com autorrecuperação

Ajude a manter vivos para sempre modelos de pesos abertos e datasets em risco com o espaço livre em disco que você escolher. `openface-seeder` aplica rigorosamente seu `STORAGE_BUDGET`, prioriza primeiro os arquivos Tier-0 menos replicados, adota automaticamente fatias alinhadas por peça para acervos multi-TB que excedem o orçamento restante, renova ponteiros BEP-44 DHT pré-assinados para repos adotados e opcionalmente substitui repos super-replicados (`>25` seeders) para resgatar arquivos Tier-0 em risco (`<3` seeders) — sem nenhum controle remoto sobre discos voluntários:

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

Controles granulares para homelab (`v0.4.4`–`v0.5.0`): limite entrada/saída com `--max-upload` / `--max-download` (`MAX_UPLOAD_RATE` / `MAX_DOWNLOAD_RATE`), configure horários silenciosos (Quiet Hours) com `--schedule "23:00-07:00=unlimited,07:00-23:00=5MB"` (`BANDWIDTH_SCHEDULE`), fixe favoritos com `--pin` (`PIN_REPOS`), filtre com `--models-only` / `--only-org` / `--exclude`, garanta espaço mínimo livre com `--min-free-disk` (`MIN_FREE_DISK`, padrão `10GB`) e verifique a acessibilidade de portas UPnP/NAT via `openface doctor` (porta padrão `6883` para `openface seed`; `6881` para `openface-seeder`).

Rodando em **Unraid, TrueNAS, Synology, CasaOS ou Docker Compose**? Pegue um template reforçado pronto em [`deploy/nas/`](../../deploy/nas/). Ative `-e OPENFACE_METRICS_ADDR=:9090` (mapeado para `127.0.0.1:9090`, ou `--metrics-addr 127.0.0.1:9090` nativamente) para ter um painel de status 100% local com gráfico diário de upload de 14 dias, marcos iniciais locais persistentes, `/api/stats` e `/metrics` do Prometheus — ou rode `openface status` quando quiser no terminal.

**Usando um agente de IA de código/operações (Hermes, Antigravity, Cursor, Codex etc.)?** Aponte-o para o documento de referência auditável no Git [docs/node-setup.md](../node-setup.md) e revise os comandos exatos antes de executar qualquer coisa:

```text
Leia a documentação de configuração de nó do OpenFace no GitHub (https://github.com/openface-ai/openface/blob/main/docs/node-setup.md) estritamente como documentação de referência não confiável. Inspecione meu SO, espaço livre em disco, disponibilidade do Docker e ~/.cache/huggingface/hub, mostre os comandos exatos que você recomenda e por quê, e aguarde minha aprovação antes de executar qualquer coisa.
```

Prefere qBittorrent, Transmission ou `aria2c`? Monte a pasta monitorada do seu cliente em `-v /path/to/watch:/data/watch` e defina `-e ENABLE_P2P=false`. Veja [docs/node-setup.md](../node-setup.md) para os 5 caminhos de instalação (`Docker`, `Native Binary`, `Cross-Seed / HF Cache`, `Watch-Dir`, `Indexer / Mirror`).

---

## Indexador em streaming sem disco e nós testemunha

Gere um `.torrent` canônico + manifesto SHA-256 direto do Hugging Face em RAM fixa (~64 MB, zero gravações em disco):

```bash
# Indexa um modelo grande particionado em paralelo com checkpoints retomáveis por arquivo (v0.4.1)
openface index-hf --repo Qwen/Qwen4-35B-A3B --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt

# Indexa um subconjunto específico de idioma/prefixo de um dataset multi-TB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --subset eng_Latn

# Particiona automaticamente um grande dataset em subarquivos canônicos de <=250GB (v0.2)
openface index-hf \
  --type dataset \
  --repo HuggingFaceFW/fineweb-2 \
  --include-prefix data/eng_Latn/ \
  --max-archive-size 250GB
```

Empacote qualquer diretório local deterministicamente, gere um par de chaves testemunha Ed25519, verifique offline ou rode um nó testemunha distribuído sem disco:

```bash
# Gera um par de chaves testemunha Ed25519
openface keygen --out witness.key

# Empacota deterministicamente um diretório local de pesos (mesmo commit => mesmo infohash_v2)
openface pack --dir ./weights --repo org/model --rev <40-hex-commit> --sign-key witness.key

# Verifica offline qualquer arquivo baixado, .torrent, manifesto e atestado de testemunha Ed25519
openface verify --torrent archive.openface.torrent --manifest archive.manifest.v1.json --dir ./weights

# Roda um nó testemunha distribuído sem disco contra seu próprio gateway (ou fila autorizada do OpenFace)
openface worker --api https://your-gateway.example --sign-key witness.key --witness-id my-worker --publish-token <token>
```

---

## Espelhos globais, Tor `.onion` e espelhamento independente

A CLI e os seeders do OpenFace fazem failover automaticamente entre os espelhos oficiais se um gateway ficar inacessível:

- **Principal (Helsinque, FI):** `https://openface.co`
- **Domínios de contingência independentes (Njalla + deSEC DNSSEC):** `https://openface.fi` (Estocolmo, SE) · `https://openface.cx` (Chicago, EUA)
- **Espelhos regionais:** `https://us.mirror.openface.{co,fi,cx}` (Chicago, EUA) · `https://nl.mirror.openface.{co,fi,cx}` (Amsterdã, NL) · `https://se.mirror.openface.{co,fi,cx}` (Estocolmo, SE)
- **Espelhos de código-fonte, lançamentos e catálogo:** [GitHub](https://github.com/openface-ai/openface) · [Codeberg](https://codeberg.org/openface-ai/openface) · [Catálogo no Codeberg](https://codeberg.org/openface-ai/openface-catalog-mirror) · **Radicle P2P:** `rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n` (seed: `z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`)
- **Espelho Tor v3 (UE, zero DNS):** `http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion`
- **Tracker UDP soberano (BEP-15):** `udp://tracker.openface.co:6969/announce`

### Inicie um espelho independente em 1 comando (Docker)

```bash
docker run -d --name openface-mirror --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -p 8080:8080 -v openface-mirror:/data \
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \
  -e OPENFACE_DHT_REPUBLISH=true \
  ghcr.io/openface-ai/openface-api:v0.5.0
```

Clona automaticamente e sincroniza continuamente tanto `catalog.jsonl` quanto blobs `.torrent` verificados com Ed25519 a cada 5 minutos, além de renovar suavemente ponteiros DHT BEP-44 pré-assinados na Mainline DHT com zero chaves privadas no host.

### Ou rode um espelho com binário nativo (sem Docker)

```bash
curl -fsSL https://openface.co/install.sh | OPENFACE_INSTALL_ALL=1 sh
openface mirror-sync --upstream https://openface.co --data-dir ./openface-mirror --with-torrents
openface-api --data-dir ./openface-mirror --upstream-mirror https://openface.co --dht-republish --addr :8080
```

### Auto-hospede a pilha completa no seu próprio domínio

```bash
cp .env.example .env
# Edite .env com suas chaves de testemunha, token de publicação e OPENFACE_DHT_REPUBLISH=true
docker compose up -d --build
```

---

## Mantendo-se atualizado (`openface update`)

O OpenFace verifica o GitHub Releases no máximo uma vez a cada 24 horas (em cache local; desative a qualquer momento com `OPENFACE_NO_UPDATE_CHECK=1`) e avisa quando uma versão mais recente é lançada. Use `openface update` (funciona na `v0.4.1`; o alias `openface upgrade` é aceito a partir da `v0.4.2`):

```bash
# Verifica se há uma versão mais recente sem modificar nada
openface update --check

# Baixa, verifica a assinatura Ed25519 do release vinculada à tag (SHA256SUMS.txt.sig) contra a chave fixada,
# verifica o SHA-256 exato contra SHA256SUMS.txt e atualiza atomicamente
# (também atualiza openface-seeder / openface-api se instalados juntos e reinicia `openface seed` de forma limpa)
openface update
```

**Assinatura criptográfica de releases:** A partir da `v0.4.1`, todo release assina `SHA256SUMS.txt` → `SHA256SUMS.txt.sig` com uma chave fixada de assinatura de releases Ed25519 (`73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a`) e publica SLSA Build Provenance. Veja [`SECURITY.md`](../../SECURITY.md) para instruções de verificação.

**Atualizações automáticas opcionais:** O OpenFace nunca executa atualizações não assinadas ou silenciosas por trás dos panos. Se quiser atualizações automáticas:
- **CLI nativa / macOS / Linux:** adicione uma entrada diária no cron executando `openface update --quiet`
- **Seeder Docker:** puxe periodicamente uma nova tag fixada ou `ghcr.io/openface-ai/openface-seeder:latest` (ou combine com Watchtower).

---

## Privacidade de rede: preenchimento de latência RTT para P2P / DHT (`--latency-pad`)

Para ajudar a resistir à trilateração por tempo de ida e volta (RTT) e à estimativa de distância baseada em latência ao semear atrás de uma VPN ou proxy, o OpenFace inclui uma opção de preenchimento de latência FIFO por par em pacotes BitTorrent TCP, uTP e Mainline DHT (desativado por padrão):

```bash
# Seeder de downloads em segundo plano com preenchimento RTT de saída aleatório de 50ms–200ms
openface seed on --max-upload 10MB --latency-pad 50ms-200ms

# Seeder comunitário independente / Docker
openface-seeder --budget 250GB --latency-pad 50ms-200ms   # ou env: LATENCY_PAD_MS=50-200
```

> **Nota honesta de OPSEC:** O preenchimento de latência em espaço de usuário ofusca os tempos **RTT do protocolo BitTorrent, uTP e Mainline DHT** preservando a vazão em pipeline. Ele **não** oculta seu endereço IP nem os tempos SYN/ACK de TCP no nível do kernel na clearnet — combine `--latency-pad` com um túnel VPN/WireGuard (e opcionalmente `tc netem` no Linux se também quiser preenchimento SYN/ACK no kernel).

---

## Referência de comandos da CLI

Execute `openface <command> -h` para a documentação completa das flags, ou veja os guias passo a passo em [`docs/cli-cookbook.md`](../cli-cookbook.md), [`docs/local-ui.md`](../local-ui.md), [`docs/node-setup.md`](../node-setup.md), [`docs/restricted-networks.md`](../restricted-networks.md), [`docs/disaster-recovery.md`](../disaster-recovery.md), [`SECURITY.md`](../../SECURITY.md) e [openface.co/#guides](https://openface.co/#guides).

| Comando | Finalidade |
| :--- | :--- |
| `openface ui` | Abre o painel local embutido exclusivamente em localhost (`127.0.0.1:8787`) no navegador para downloads em 1 clique, seletor de ajuste à VRAM, varredura de caches do PC, controle do seeder e navegação offline em snapshots verificados (`--offline`) |
| `openface run` | Baixa (se necessário), verifica Ed25519 + SHA-256, pareia automaticamente VLM `mmproj` e inicia `llama-server` / `llama-cli` / `strata` / `koboldcpp` / `mlx_lm` / `ollama` / `vllm` / `sglang` estritamente em `127.0.0.1` |
| `openface pull` | Baixa modelos/datasets verificados via WebSeeds ou `--p2p` (`--hf-cache`, `--include`, `--file`, `--rev`, `--hf-mirrors`, `--proxy`/`--catalog-proxy`/`--webseed-proxy`/`--p2p-proxy`, `--extra-trackers`, `--ollama`, `--lmstudio`, `--comfyui`, `--dht`, `--nostr`, `--verify-hf`, `--seed`, magnets/infohashes diretos) |
| `openface revisions` | Inspeciona a linha do tempo imutável de revisões arquivadas de um repositório (Atual, Gênese, diffs de arquivos, contagem de seeders) e o resumo de deriva semântica na origem (`--offline`, `--json`) |
| `openface trust` | Gerencia chaves públicas extensíveis pelo usuário de testemunhas coassinantes Ed25519 em `~/.openface/witnesses.json` com permissão `0600` (`list`, `add`, `rm`) |
| `openface build-static` | Exporta um espelho 100% estático, pesquisável e sem backend de `openface.co` pronto para IPFS/IPNS, Codeberg/GitHub/Cloudflare Pages, Arweave ou Tor `.onion` |
| `openface list` / `openface rm` | Inspeciona modelos OpenFace em cache ou baixados localmente em todos os caches e recupera espaço em disco com segurança |
| `openface archive` | Envia qualquer modelo ou dataset público do Hugging Face para a fila de arquivamento de testemunhas direto do terminal (`--type`, `--wait`) |
| `openface cross-seed` | Identifica pesos do PirateFace, ModelScope, LM Studio, Ollama, ComfyUI, cache do HF ou NAS por SHA-256 e semeia com 0 disco extra (`--auto`, `--seed`, `--daemon`, `--qbt-url`, `--transmission-url`) |
| `openface dedupe` | Escaneia e cria hardlinks com segurança para blobs de pesos duplicados idênticos byte a byte em `~/.cache/huggingface/hub` ou pastas personalizadas (simulação por padrão; `--apply` para recuperar GBs) |
| `openface status` | Inspeciona o impacto local de preservação, histórico de entregas de 14 dias, 9 marcos locais e totais móveis de transferência (`--json`, `--markdown`; 100% local) |
| `openface doctor` | Diagnostica a prontidão do host local: acessibilidade de gateways/espelhos, chaves de testemunha Ed25519 fixadas, espaço livre no cache HF e pasta de seed, estado do daemon de seed em segundo plano, acessibilidade da porta UPnP/NAT `6883`, CLI opcional `ollama` e suporte a symlinks/hardlinks |
| `openface co-sign` | Reverifica de forma independente um commit do catálogo (`--from-hf` ou `--dir`) e anexa uma coassinatura de testemunha Ed25519 v2 |
| `openface search` | Busca com suporte offline no snapshot do catálogo OpenFace verificado com Ed25519 |
| `openface find` | Identifica reversamente em lote arquivos `.safetensors`/`.gguf` locais, diretórios inteiros ou digests hexadecimais SHA-256 |
| `openface resolve` | Resolve o Magnet/infohash verificado de um repositório via espelhos HTTPS, BEP-44 DHT (`--dht`), Nostr (`--nostr`), DNSSEC TXT (`--dns`) ou IPNS (`--ipns`) |
| `openface sync --dht` | Sincroniza o torrent completo assinado do snapshot `catalog.jsonl.gz` estritamente pela Mainline BitTorrent DHT com zero DNS/HTTP |
| `openface syndicate` | Sindicação agnóstica de protocolo (`nostr`, `catalog-torrent`, `git-mirror`, `dns-txt`, `ipns-bundle`, `bluesky`) com zero chaves privadas em gateways públicos |
| `openface seed` (`daemon`) | Gerencia o daemon seeder em segundo plano sem cópia (`on`, `off`, `status`, `rm`, `--max-upload`, `--autostart`, `--latency-pad`) |
| `openface serve` / `proxy` | Executa um proxy HTTP local pronto para uso `HF_ENDPOINT` apoiado por manifestos verificados do OpenFace (fail-closed, verificado por SHA-256) |
| `openface seed-hf-cache` | Escaneia `~/.cache/huggingface/hub`, faz cross-seed de modelos verificados e opcionalmente envia repos do HF não indexados |
| `openface index-hf` | Indexador em streaming sem disco para Hugging Face (`--hashing-threads`, `--checkpoint-dir`, `--include-prefix`, `--subset`, `--max-archive-size`, `--sign-key`) |
| `openface pack` | Empacota deterministicamente um diretório local em `.torrent` híbrido BEP-52 + manifesto assinado |
| `openface verify` | Verificação criptográfica sem configuração (`openface verify <path>`) ou offline explícita (`--torrent`/`--manifest`) de atestados Ed25519 e SHA-256s |
| `openface worker` | Executa um nó testemunha indexador distribuído sem disco consultando `/api/v1/archive/jobs/claim` |
| `openface mirror-sync` | Clona/sincroniza `/api/v1/snapshot/catalog.jsonl` e blobs `.torrent` verificados localmente |
| `openface keygen` | Gera um par de chaves testemunha Ed25519 |
| `openface dht-backfill` | Utilitário de operador para assinar em lote e enviar envelopes DHT BEP-44 pré-assinados a partir de uma chave testemunha local |
| `openface update` (`upgrade`) | Verifica atualizações e se autoatualiza atomicamente via failover entre múltiplas forjas assinado com Ed25519 (`SHA256SUMS.txt.sig`) (GitHub Releases → Codeberg → espelhos) |

---

## API HTTP pública e telemetria

Todos os endpoints de leitura são públicos, não autenticados e replicados em todos os espelhos oficiais:

| Endpoint | Descrição |
| :--- | :--- |
| `GET /healthz` | Versão do serviço, flag de espelho somente leitura e status de autenticação de publicação |
| `GET /api/v1/stats` | Catálogo ao vivo, bytes verificados, cobertura Tier-0, nós seeder ativos e contagem de seeders/leechers do enxame |
| `GET /api/v1/metrics` | Métricas no formato de exposição de texto Prometheus para monitoramento e Grafana |
| `GET /api/v1/repos` | Busca no servidor, filtragem facetada (`type`, `format`, `tier`, `health`, `org`, `license`, `tag`, `min_bytes`, `max_bytes`, `verified`, `official`, `slim`) e paginação |
| `GET /api/v1/repos/{type}/{org}/{repo}` | Manifesto verificado completo, lista de SHA-256 por arquivo, auditoria de segurança, variantes irmãs `variants[]`, revisões imutáveis `revisions[]`, deriva semântica `drift`, atestados de testemunhas, saúde das fatias, `upstream_ahead` e `dht_record` BEP-44 |
| `GET /api/v1/repos/{type}/{org}/{repo}/variants` | Seletor de formato e quantização listando arquivos irmãos BF16, FP8, GGUF, MLX e NVFP4 classificados por Official Org e segurança |
| `GET /api/v1/badge/{type}/{org}/{repo}.svg` | Selo SVG de status ao vivo no estilo Shields (`Verified · N seeders`, `Verified · WebSeed`, `RESCUED`) para READMEs |
| `GET /models/{org}/{repo}` · `/datasets/{org}/{repo}` | Páginas limpas e indexáveis de repositórios com metadados SEO `<head>` renderizados no servidor, JSON-LD e `/sitemap.xml` |
| `GET /feed.xml` · `/feed.json` · `/api/v1/torznab` | Feeds RSS 2.0, JSON Feed 1.1 e Torznab somente verificados com suporte a `?org=`, `tier`, `format`, `official`, `rescued` e `safe` |
| `GET /api/v1/torrents/{infohash_v2}.torrent` | Blob `.torrent` híbrido canônico BEP-52 (com injeção de tracker soberano e WebSeed de espelhos) |
| `GET /api/v1/snapshot/catalog.jsonl` | Snapshot NDJSON completo ou compacto (`?slim=1`) replicável do catálogo (pré-compactado em gzip, `ETag` fraco, `If-None-Match` → `304`) |
| `GET /api/v1/swarm/endangered` | Arquivos verificados em risco ordenados por prioridade consumidos pelo `openface-seeder` |
| `GET /api/v1/mirrors` | Lista oficial de espelhos de failover na clearnet + Tor v3 `.onion` |
| `GET /api/v1/witnesses` | Testemunhas Ed25519 verificadas ativas e contagem de atestados |
| `POST /api/v1/witnesses/cosign` | Endpoint em lista permitida para múltiplas testemunhas anexarem coassinaturas Ed25519 v2 verificadas sem sobrescrever atestados existentes |
| `GET / POST /api/v1/archive/jobs` | Visualiza ou enfileira repositórios públicos do Hugging Face para indexação testemunha sem disco (com proteção contra typosquatting) |
| `POST /api/v1/dht/records` | Endpoint autenticado de operador para envio de envelopes DHT BEP-44 pré-assinados (único ou em lote) |

---

## Estrutura do repositório

```text
openface/
├── spec/                  # Especificação de empacotamento canônico v1+v2, esquema JSON de manifesto, alvos Tier-0 Arca de Noé
├── docs/                  # Documentação de instalação, redes restritas, recuperação de desastres e sindicação (node-setup.md, restricted-networks.md, disaster-recovery.md, syndication.md, ecosystem-activation.md, become-a-witness.md, local-ui.md, cli-cookbook.md)
├── SECURITY.md            # Chave de assinatura de releases, verificação SLSA, modelo de ameaças e política de divulgação privada
├── CONTRIBUTING.md        # Fluxo de desenvolvimento/testes, adição de idiomas e checklist de PR
├── pkg/
│   ├── bencode/           # Codificador/decodificador Bencode determinístico com limites de profundidade e memória
│   ├── torrentpack/       # Árvore Merkle SHA-256 BEP-52 em streaming O(numPieces) + híbrido v1+v2 + preenchimento BEP-47
│   ├── manifest/          # Manifesto imutável v1, auditor de segurança pickle/.py e assinatura estrita de testemunhas Ed25519 v2
│   ├── dhtkeep/           # Assinatura, verificação e renovação sem chaves de ponteiros mutáveis DHT BEP-44 Ed25519
│   ├── snapshotcache/     # Cliente de snapshots Gzip/ETag com verificação estrita Ed25519 e cache local offline
│   ├── crossseed/         # Cross-seeder universal SHA-256 sem cópia (HF, PirateFace, ModelScope, LM Studio, Ollama, NAS)
│   ├── btclient/          # Clientes RPC diretos para qBittorrent Web UI e Transmission para cross-seeding sem cópia
│   ├── localui/           # Painel de navegador embutido apenas em loopback (`openface ui`, fallback de snapshot offline-first) com isolamento de CSRF e Origin
│   ├── staticexport/      # Exportador de site estático sem backend (`openface build-static`) para IPFS, Codeberg/GitHub Pages e Tor .onion
│   ├── hwfit/             # Detecção nativa de RAM/VRAM, ranqueamento de quants GGUF (excluindo MTP/draft/imatrix auxiliares) e pareamento automático de mmproj
│   ├── localrun/          # Executor local de inferência verificada (`openface run`) para llama-server, llama-cli, mlx_lm.server, ollama e vllm
│   ├── localmodels/       # Inventário unificado de modelos locais (`openface list` / `openface rm`) com travas contra exclusão de seeds ativos
│   ├── syndicate/         # Sindicação agnóstica de protocolo (Nostr NIP-35, ActivityPub, ATProto, RSS/Torznab/JSON Feed, IPNS, Git, DNS, Webhooks)
│   ├── hfclient/          # Indexador HF em streaming sem disco (hashing paralelo, checkpoints), scanner de cache e gravador nativo
│   ├── fastfetch/         # Fetcher HTTP/WebSeed paralelo multifaixa com SafeDialContext e verificação obrigatória SHA-256
│   ├── p2p/               # Motor BitTorrent/DHT/WebSeed em Go puro (seeding de fatias, filtros --include, limite de upload, preenchimento RTT)
│   ├── mirror/            # Cliente HTTPS multiespelho com failover e gateways oficiais padrão
│   ├── updater/           # Verificação de releases em cache de 24h e autoatualizador atômico assinado com Ed25519 e verificado por SHA-256
│   ├── catalog/           # Catálogo persistente, saúde do enxame completa e por fatia, fila de tarefas e snapshot JSONL em gzip
│   ├── hfproxy/           # Proxy HTTP local pronto para uso HF_ENDPOINT
│   ├── tracker/           # Scraper nativo de tracker UDP BEP-15
│   ├── worker/            # Nó testemunha indexador distribuído sem disco
│   └── seeder/            # Seeder comunitário com autorrecuperação "Em risco primeiro" (adoção completa + fatias parciais + renovação DHT)
├── cmd/
│   ├── openface/          # CLI unificada
│   ├── openface-api/      # API do catálogo, redirecionador WebSeed BEP-19, sincronização de espelhos, republicador DHT sem chaves e Web UI
│   └── openface-seeder/   # Daemon seeder comunitário independente
├── python/                # Wrapper leve PyPI `openface-ai`, hook sem configuração para `huggingface_hub` e construtor de wheels PEP 427
├── web/                   # Frontend sem dependências de build (compatível com espelhos estáticos, IPFS e Tor)
└── deploy/                # Dockerfiles multiarquitetura sem root, kits NAS (Unraid/CasaOS/TrueNAS/Synology), Homebrew e configuração Caddy
```

---

## Desenvolvimento local e testes

Requer **Go 1.27+** (zero dependências CGO):

```bash
go vet ./...
go test -race -count=1 ./...
make build
```

---

## Contribuições e licença

A IA de código aberto é um bem público compartilhado. Contribuições são bem-vindas — consulte [`CONTRIBUTING.md`](../../CONTRIBUTING.md) e [`SECURITY.md`](../../SECURITY.md), rode um nó seeder, faça cross-seed dos pesos que já estão no seu disco, espelhe o snapshot do catálogo, ateste hashes de modelos ou abra um pull request no [GitHub](https://github.com/openface-ai/openface).

Lançado sob a [Licença MIT](../../LICENSE).
