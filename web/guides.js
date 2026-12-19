/* OpenFace Visual How-To Guides (#guides & #guides/<slug>)
 * Pure static JS, zero dependencies, CSP-safe (no inline handlers), theme-aware SVGs + real screenshots,
 * and fully localized via web/i18n.js (t / ht / richText).
 */
(function () {
  "use strict";

  const _t = (key, vars) => (typeof t === "function" ? t(key, vars) : key);
  const _ht = (key, vars) => (typeof ht === "function" ? ht(key, vars) : esc(_t(key, vars)));
  const _rt = (key, vars) => (typeof richText === "function" ? richText(key, vars) : _ht(key, vars));

  const GUIDE_CATEGORIES = [
    { id: "all", key: "guides.cat.all" },
    { id: "download", key: "guides.cat.download" },
    { id: "python", key: "guides.cat.python" },
    { id: "seeding", key: "guides.cat.seeding" },
    { id: "trust", key: "guides.cat.trust" },
  ];

  // Theme-aware inline SVG diagrams (adapt automatically to light & dark CSS variables; captions are localized).
  const DIAGRAMS = {
    quickstart: () => `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 220" role="img" aria-label="${_ht("guides.qs.figAria")}">
          <rect x="1" y="1" width="818" height="218" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />
          <rect x="24" y="64" width="166" height="92" rx="10" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="107" y="96" text-anchor="middle" fill="var(--text)" font-size="14" font-weight="700">OpenFace CLI</text>
          <text x="107" y="118" text-anchor="middle" fill="var(--accent)" font-family="var(--mono)" font-size="11.5">openface pull</text>
          <text x="107" y="139" text-anchor="middle" fill="var(--text-secondary)" font-size="10.5">P2P + WebSeed · SHA-256</text>

          <path d="M190 92 C230 92, 232 48, 276 48" fill="none" stroke="var(--border-strong)" stroke-width="1.8" />
          <path d="M190 110 L276 110" fill="none" stroke="var(--safe)" stroke-width="2" />
          <path d="M190 128 C230 128, 232 172, 276 172" fill="none" stroke="var(--border-strong)" stroke-width="1.8" />
          <circle cx="276" cy="48" r="3.5" fill="var(--accent)" />
          <circle cx="276" cy="110" r="4" fill="var(--safe)" />
          <circle cx="276" cy="172" r="3.5" fill="var(--accent)" />

          <rect x="284" y="20" width="512" height="54" rx="9" fill="var(--surface)" stroke="var(--border)" />
          <text x="300" y="41" fill="var(--text)" font-size="12.5" font-weight="600">1. Full Repo (into Hugging Face cache)</text>
          <rect x="694" y="27" width="88" height="20" rx="10" fill="var(--accent-bg)" />
          <text x="738" y="40.5" text-anchor="middle" fill="var(--accent)" font-size="10" font-weight="600">Offline ready</text>
          <text x="300" y="62" fill="var(--text-secondary)" font-family="var(--mono)" font-size="10.5">openface pull Qwen/Qwen4-35B-A3B --p2p --hf-cache</text>

          <rect x="284" y="83" width="512" height="54" rx="9" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.4" />
          <text x="300" y="104" fill="var(--text)" font-size="12.5" font-weight="600">2. Single GGUF Quant (skip 90%+ unused quants)</text>
          <rect x="698" y="90" width="84" height="20" rx="10" fill="var(--safe-bg)" />
          <text x="740" y="103.5" text-anchor="middle" fill="var(--safe-text)" font-size="10" font-weight="600">Most popular</text>
          <text x="300" y="125" fill="var(--safe-text)" font-family="var(--mono)" font-size="10.5">openface pull unsloth/Qwen4-35B-A3B-GGUF --include "*Q4_K_M*"</text>

          <rect x="284" y="146" width="512" height="54" rx="9" fill="var(--surface)" stroke="var(--border)" />
          <text x="300" y="167" fill="var(--text)" font-size="12.5" font-weight="600">3. Direct Magnet URI or InfoHash (zero catalog lookup)</text>
          <rect x="702" y="153" width="80" height="20" rx="10" fill="var(--surface-2)" />
          <text x="742" y="166.5" text-anchor="middle" fill="var(--text-secondary)" font-size="10" font-weight="600">Serverless</text>
          <text x="300" y="188" fill="var(--text-secondary)" font-family="var(--mono)" font-size="10.5">openface pull "magnet:?xt=urn:btmh:1220..."</text>
        </svg>
        <figcaption>${_rt("guides.qs.figCap")}</figcaption>
      </figure>`,

    python: () => `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 200" role="img" aria-label="${_ht("guides.py.figAria")}">
          <rect x="1" y="1" width="818" height="198" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <rect x="20" y="42" width="156" height="114" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <text x="98" y="68" text-anchor="middle" fill="var(--text-secondary)" font-size="10" font-weight="600">YOUR PYTHON CODE</text>
          <text x="98" y="94" text-anchor="middle" fill="var(--text)" font-size="13" font-weight="700">Zero Changes</text>
          <text x="98" y="116" text-anchor="middle" fill="var(--accent)" font-family="var(--mono)" font-size="10.5">transformers · vLLM</text>
          <text x="98" y="134" text-anchor="middle" fill="var(--accent)" font-family="var(--mono)" font-size="10.5">diffusers · hf cli</text>

          <line x1="176" y1="99" x2="206" y2="99" stroke="var(--accent)" stroke-width="2" />
          <polygon points="206,94 216,99 206,104" fill="var(--accent)" />

          <rect x="218" y="42" width="166" height="114" rx="10" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="301" y="68" text-anchor="middle" fill="var(--accent)" font-size="10" font-weight="600">AUTO IMPORT HOOK</text>
          <text x="301" y="94" text-anchor="middle" fill="var(--text)" font-size="13" font-weight="700">openface-ai</text>
          <text x="301" y="116" text-anchor="middle" fill="var(--text-secondary)" font-size="10.8">Intercepts file fetch</text>
          <text x="301" y="135" text-anchor="middle" fill="var(--text-secondary)" font-size="10.8">Passes gated auth as-is</text>

          <line x1="384" y1="80" x2="414" y2="66" stroke="var(--safe)" stroke-width="2" />
          <polygon points="412,61 422,63 415,71" fill="var(--safe)" />
          <line x1="384" y1="118" x2="414" y2="132" stroke="var(--border-strong)" stroke-width="1.8" stroke-dasharray="4 3" />
          <polygon points="415,127 422,135 412,137" fill="var(--text-secondary)" />

          <rect x="424" y="22" width="374" height="72" rx="10" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.5" />
          <text x="442" y="45" fill="var(--safe-text)" font-size="10.5" font-weight="700">INDEXED ON OPENFACE (DEFAULT PATH)</text>
          <text x="442" y="66" fill="var(--text)" font-size="12" font-weight="600">P2P + WebSeed · Ed25519 &amp; SHA-256 Verified</text>
          <text x="442" y="83" fill="var(--text-secondary)" font-size="10.5">Writes straight to ~/.cache/huggingface/hub · zero proxy</text>

          <rect x="424" y="108" width="374" height="68" rx="10" fill="var(--surface)" stroke="var(--border)" />
          <text x="442" y="131" fill="var(--text-secondary)" font-size="10.5" font-weight="600">UNINDEXED, PRIVATE, OR GATED REPO</text>
          <text x="442" y="150" fill="var(--text)" font-size="12">Seamless pass-through to Hugging Face Hub</text>
          <text x="442" y="166" fill="var(--text-secondary)" font-size="10.5">Toggle anytime: OPENFACE_DISABLE=1 or OPENFACE_HF_FIRST=1</text>
        </svg>
        <figcaption>${_rt("guides.py.figCap")}</figcaption>
      </figure>`,

    "cross-seed": () => `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 220" role="img" aria-label="${_ht("guides.cs.figAria")}">
          <rect x="1" y="1" width="818" height="218" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />
          <g font-size="11.5" font-weight="600">
            <rect x="22" y="22" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="41" text-anchor="middle" fill="var(--text)">Hugging Face Cache</text>
            <rect x="22" y="60" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="79" text-anchor="middle" fill="var(--text)">LM Studio / Ollama / Strata</text>
            <rect x="22" y="98" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="117" text-anchor="middle" fill="var(--text)">ComfyUI / llama.cpp</text>
            <rect x="22" y="136" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="155" text-anchor="middle" fill="var(--text)">PirateFace / ModelScope</text>
            <rect x="22" y="174" width="164" height="28" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="192" text-anchor="middle" fill="var(--text)">Any Local NAS Folder</text>
          </g>

          <path d="M186 37 C225 37, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />
          <path d="M186 75 C225 75, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />
          <path d="M186 113 L266 110" fill="none" stroke="var(--safe)" stroke-width="2" />
          <path d="M186 151 C225 151, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />
          <path d="M186 188 C225 188, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />

          <rect x="268" y="48" width="268" height="124" rx="11" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.6" />
          <text x="402" y="76" text-anchor="middle" fill="var(--safe-text)" font-family="var(--mono)" font-size="12" font-weight="700">openface cross-seed</text>
          <text x="402" y="100" text-anchor="middle" fill="var(--text)" font-size="12.5" font-weight="600">1. Fast exact-size pre-filter</text>
          <text x="402" y="121" text-anchor="middle" fill="var(--text)" font-size="12.5" font-weight="600">2. SHA-256 verify vs Ed25519 catalog</text>
          <rect x="296" y="136" width="212" height="24" rx="12" fill="var(--safe-bg)" />
          <text x="402" y="152" text-anchor="middle" fill="var(--safe-text)" font-size="11" font-weight="700">0 bytes copied · Symlinks / Hardlinks</text>

          <line x1="536" y1="110" x2="574" y2="110" stroke="var(--safe)" stroke-width="2.2" />
          <polygon points="574,104 585,110 574,116" fill="var(--safe)" />

          <rect x="588" y="56" width="208" height="108" rx="11" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="692" y="86" text-anchor="middle" fill="var(--text)" font-size="13.5" font-weight="700">Unified Swarm (Packing v1.1)</text>
          <text x="692" y="109" text-anchor="middle" fill="var(--text-secondary)" font-size="11.5">OpenFace · PirateFace · qBittorrent</text>
          <text x="692" y="126" text-anchor="middle" fill="var(--text-secondary)" font-size="11.5">Full repos or single GGUF quants</text>
          <text x="692" y="149" text-anchor="middle" fill="var(--accent)" font-size="11" font-weight="600">Seed once, seed everywhere</text>
        </svg>
        <figcaption>${_rt("guides.cs.figCap")}</figcaption>
      </figure>`,

    nas: () => `
      <figure class="guide-visual guide-visual-photo">
        <div class="guide-browser-bar">
          <span class="gb-dots"><i></i><i></i><i></i></span>
          <span class="gb-url">http://127.0.0.1:9090 · openface.local (100% local · zero tracking)</span>
        </div>
        <img src="/assets/guide-local-dashboard.png" alt="${_ht("guides.nas.figAria")}" loading="lazy" />
        <figcaption>${_rt("guides.nas.figCap")}</figcaption>
      </figure>`,

    ollama: () => `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 185" role="img" aria-label="${_ht("guides.ol.figAria")}">
          <rect x="1" y="1" width="818" height="183" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <rect x="22" y="28" width="236" height="128" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <rect x="38" y="42" width="54" height="20" rx="10" fill="var(--accent-bg)" />
          <text x="65" y="56" text-anchor="middle" fill="var(--accent)" font-size="10.5" font-weight="700">STEP 1</text>
          <text x="38" y="84" fill="var(--text)" font-size="13.5" font-weight="700">Pick 1 GGUF Quant</text>
          <text x="38" y="106" fill="var(--text-secondary)" font-size="11.5">Skip 100+ GB of unused quants.</text>
          <text x="38" y="126" fill="var(--accent)" font-family="var(--mono)" font-size="11">--include "*Q4_K_M*.gguf"</text>
          <text x="38" y="143" fill="var(--text-secondary)" font-size="10.5">Checks SHA-256 automatically</text>

          <line x1="258" y1="92" x2="282" y2="92" stroke="var(--accent)" stroke-width="2" />
          <polygon points="282,87 291,92 282,97" fill="var(--accent)" />

          <rect x="292" y="28" width="236" height="128" rx="10" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.4" />
          <rect x="308" y="42" width="54" height="20" rx="10" fill="var(--safe-bg)" />
          <text x="335" y="56" text-anchor="middle" fill="var(--safe-text)" font-size="10.5" font-weight="700">STEP 2</text>
          <text x="308" y="84" fill="var(--text)" font-size="13.5" font-weight="700">Download Verified File</text>
          <text x="308" y="106" fill="var(--text-secondary)" font-size="11.5">Streams from P2P + WebSeed.</text>
          <text x="308" y="126" fill="var(--safe-text)" font-family="var(--mono)" font-size="11">Ed25519 + SHA-256 ✓</text>
          <text x="308" y="143" fill="var(--text-secondary)" font-size="10.5">Optional zero-copy seeding</text>

          <line x1="528" y1="92" x2="552" y2="92" stroke="var(--safe)" stroke-width="2" />
          <polygon points="552,87 561,92 552,97" fill="var(--safe)" />

          <rect x="562" y="28" width="236" height="128" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <rect x="578" y="42" width="54" height="20" rx="10" fill="var(--accent-bg)" />
          <text x="605" y="56" text-anchor="middle" fill="var(--accent)" font-size="10.5" font-weight="700">STEP 3</text>
          <text x="578" y="84" fill="var(--text)" font-size="13.5" font-weight="700">Run Locally Offline</text>
          <text x="578" y="106" fill="var(--text-secondary)" font-size="11.5">Import straight into Ollama</text>
          <text x="578" y="126" fill="var(--text)" font-family="var(--mono)" font-size="11">openface pull --ollama</text>
          <text x="578" y="143" fill="var(--text-secondary)" font-family="var(--mono)" font-size="10.5">or llama-cli -m *.gguf</text>
        </svg>
        <figcaption>${_rt("guides.ol.figCap")}</figcaption>
      </figure>`,

    "local-ui": () => `
      <figure class="guide-visual guide-visual-photo">
        <div class="guide-browser-bar">
          <span class="gb-dots"><i></i><i></i><i></i></span>
          <span class="gb-url">http://127.0.0.1:8787 · openface.local · v0.5.0 (100% local · zero accounts)</span>
        </div>
        <img src="/assets/guide-openface-ui.png" alt="${_ht("guides.ui.figAria")}" loading="lazy" />
        <figcaption>${_rt("guides.ui.figCap")}</figcaption>
      </figure>`,

    "mirror-seedbox": () => `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 205" role="img" aria-label="${_ht("guides.ms.figAria")}">
          <rect x="1" y="1" width="818" height="203" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <rect x="20" y="24" width="244" height="156" rx="10" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.5" />
          <text x="36" y="49" fill="var(--safe-text)" font-size="10.5" font-weight="700">1 · SEEDBOX RPC</text>
          <text x="36" y="73" fill="var(--text)" font-size="13.5" font-weight="700">qBittorrent &amp; Transmission</text>
          <text x="36" y="97" fill="var(--text-secondary)" font-size="11">Direct Web UI / RPC push</text>
          <text x="36" y="116" fill="var(--accent)" font-family="var(--mono)" font-size="9.2">--qbt-url · --transmission-url</text>
          <text x="36" y="137" fill="var(--text-secondary)" font-size="11">Add paused + hash recheck</text>
          <text x="36" y="160" fill="var(--safe-text)" font-size="10.5">0 bytes copied · existing disks</text>

          <rect x="288" y="24" width="244" height="156" rx="10" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="304" y="49" fill="var(--accent)" font-size="10.5" font-weight="700">2 · ZERO-DISK WORKER</text>
          <text x="304" y="73" fill="var(--text)" font-size="13.5" font-weight="700">Parallel Streaming Indexer</text>
          <text x="304" y="97" fill="var(--text-secondary)" font-size="11">Hashes multi-shard repos in RAM</text>
          <text x="304" y="116" fill="var(--accent)" font-family="var(--mono)" font-size="9.2">--hashing-threads · --checkpoint-dir</text>
          <text x="304" y="137" fill="var(--text-secondary)" font-size="11">Signs Ed25519 v2 attestations</text>
          <text x="304" y="160" fill="var(--accent)" font-size="10.5">Resumes cleanly on disconnect</text>

          <rect x="556" y="24" width="244" height="156" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <text x="572" y="49" fill="var(--safe-text)" font-size="10.5" font-weight="700">3 · INDEPENDENT MIRROR</text>
          <text x="572" y="73" fill="var(--text)" font-size="13.5" font-weight="700">Read-Only API + Tor .onion</text>
          <text x="572" y="97" fill="var(--text-secondary)" font-size="11">Syncs catalog.jsonl + .torrents</text>
          <text x="572" y="116" fill="var(--accent)" font-family="var(--mono)" font-size="9.2">--read-only · --trusted-witnesses</text>
          <text x="572" y="137" fill="var(--text-secondary)" font-size="11">Keyless BEP-44 DHT republish</text>
          <text x="572" y="160" fill="var(--safe-text)" font-size="10.5">Zero private keys on mirror</text>
        </svg>
        <figcaption>${_rt("guides.ms.figCap")}</figcaption>
      </figure>`,

    verify: () => `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 205" role="img" aria-label="${_ht("guides.vr.figAria")}">
          <rect x="1" y="1" width="818" height="203" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <rect x="20" y="24" width="184" height="156" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <text x="36" y="50" fill="var(--warn-text)" font-size="10.5" font-weight="700">LAYER 1 · AUDIT</text>
          <text x="36" y="74" fill="var(--text)" font-size="13.5" font-weight="700">Safety Warnings</text>
          <text x="36" y="98" fill="var(--text-secondary)" font-size="11">Official Org allowlist</text>
          <text x="36" y="116" fill="var(--text-secondary)" font-size="11">Flags custom .py code</text>
          <text x="36" y="134" fill="var(--text-secondary)" font-size="11">Flags Pickle weights</text>
          <text x="36" y="160" fill="var(--warn-text)" font-size="10.5">Official orgs rank first</text>

          <rect x="218" y="24" width="184" height="156" rx="10" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.4" />
          <text x="234" y="50" fill="var(--safe-text)" font-size="10.5" font-weight="700">LAYER 2 · WITNESSES</text>
          <text x="234" y="74" fill="var(--text)" font-size="13.5" font-weight="700">Ed25519 v2 Keys</text>
          <text x="234" y="98" fill="var(--text-secondary)" font-size="11">Pinned inside the CLI</text>
          <text x="234" y="116" fill="var(--text-secondary)" font-size="11">Multi-witness co-sign</text>
          <text x="234" y="134" fill="var(--text-secondary)" font-size="11">Rejects forged keys</text>
          <text x="234" y="160" fill="var(--safe-text)" font-size="10.5">Fails closed by default</text>

          <rect x="416" y="24" width="184" height="156" rx="10" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.4" />
          <text x="432" y="50" fill="var(--accent)" font-size="10.5" font-weight="700">LAYER 3 · BYTES</text>
          <text x="432" y="74" fill="var(--text)" font-size="13.5" font-weight="700">Per-File Hashes</text>
          <text x="432" y="98" fill="var(--text-secondary)" font-size="11">SHA-256 every shard</text>
          <text x="432" y="116" fill="var(--text-secondary)" font-size="11">BEP-52 Merkle roots</text>
          <text x="432" y="134" fill="var(--text-secondary)" font-size="11">16 KiB block checks</text>
          <text x="432" y="160" fill="var(--accent)" font-size="10.5">Zero silent corruption</text>

          <rect x="614" y="24" width="186" height="156" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <text x="630" y="50" fill="var(--safe-text)" font-size="10.5" font-weight="700">LAYER 4 · SURVIVAL</text>
          <text x="630" y="74" fill="var(--text)" font-size="13.5" font-weight="700">Zero Single Point</text>
          <text x="630" y="98" fill="var(--text-secondary)" font-size="11">Canary flags RESCUED</text>
          <text x="630" y="116" fill="var(--text-secondary)" font-size="11">BEP-44 signed DHT</text>
          <text x="630" y="134" fill="var(--text-secondary)" font-size="11">3 TLDs + Codeberg + Tor</text>
          <text x="630" y="160" fill="var(--safe-text)" font-size="10.5">Works even if DNS dies</text>
        </svg>
        <figcaption>${_rt("guides.vr.figCap")}</figcaption>
      </figure>`,
  };

  const GUIDES = [
    {
      slug: "quickstart",
      category: "download",
      tagKey: "guides.qs.tag",
      timeKey: "guides.time2m",
      titleKey: "guides.qs.title",
      summaryKey: "guides.qs.summary",
      highlightKeys: ["guides.qs.h1", "guides.qs.h2", "guides.qs.h3"],
      cta: { labelKey: "guides.qs.cta", nav: "models" },
      renderBody() {
        return `
          ${DIAGRAMS.quickstart()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.qs.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.qs.s1Body")}</p>
            ${renderTabGroup("qs-install", [
              {
                id: "brew",
                label: _t("guides.qs.s1PkgTab"),
                html: renderCmdBlock(
                  "# macOS / Linux (Homebrew):\nbrew install openface-ai/tap/openface\n# Python / uvx (includes huggingface_hub P2P hook):\npip install openface-ai\nuvx openface-ai pull Qwen/Qwen3-0.6B-FP8 --hf-cache\n# Windows (Scoop):\nscoop bucket add openface https://github.com/openface-ai/scoop-bucket\nscoop install openface",
                  _t("guides.qs.s1BrewNote")
                ),
              },
              {
                id: "verify",
                label: _t("guides.qs.s1VerifyTab"),
                html: renderCmdBlock(
                  "VER=v0.5.0\n# Multi-forge fallback: GitHub → Codeberg (https://codeberg.org/openface-ai/openface/releases/latest) → openface.fi / openface.cx\nBASE=https://github.com/openface-ai/openface/releases/download/$VER\ncurl -fsSLO $BASE/openface-linux-amd64\ncurl -fsSLO $BASE/SHA256SUMS.txt && curl -fsSLO $BASE/SHA256SUMS.txt.sig\nsha256sum -c --ignore-missing SHA256SUMS.txt\n# Or audit the pinned installer before running:\ncurl -fsSL https://raw.githubusercontent.com/openface-ai/openface/$VER/web/install.sh -o install.sh\nless install.sh && OPENFACE_VERSION=$VER sh install.sh",
                  _t("guides.qs.s1VerifyNote")
                ),
              },
              {
                id: "unix",
                label: _t("guides.qs.s1ScriptTab"),
                html: renderCmdBlock(
                  "curl -fsSL https://openface.co/install.sh | sh\n# Independent DNSSEC fallbacks (Stockholm / Chicago) & Codeberg Releases:\n#   curl -fsSL https://openface.fi/install.sh | sh\n#   curl -fsSL https://openface.cx/install.sh | sh\n#   https://codeberg.org/openface-ai/openface/releases/latest",
                  _t("guides.qs.s1UnixNote")
                ),
              },
              {
                id: "win",
                label: "Windows PowerShell",
                html: renderCmdBlock(
                  "irm https://openface.co/install.ps1 | iex\n# Independent DNSSEC fallbacks (Stockholm / Chicago) & Codeberg Releases:\n#   irm https://openface.fi/install.ps1 | iex\n#   irm https://openface.cx/install.ps1 | iex\n#   https://codeberg.org/openface-ai/openface/releases/latest",
                  _t("guides.qs.s1WinNote")
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.qs.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.qs.s2Body")}</p>
            ${renderCmdBlock(
              "openface pull Qwen/Qwen4-35B-A3B --p2p --hf-cache",
              "✓ Ed25519 witness verified (openface-epyc-10g)\n✓ Verified all files by SHA-256 · written to ~/.cache/huggingface/hub"
            )}
            <p class="muted" style="margin-top:12px;">${_rt("guides.qs.s2Quant")}</p>
            ${renderCmdBlock(
              'openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf"',
              _t("guides.qs.s2QuantNote")
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>${_rt("guides.qs.s3Title")}</h3></div>
            <p class="muted">${_rt("guides.qs.s3Body")}</p>
            ${renderCmdBlock(
`# 1-command verified pull + local launch + zero-copy P2P sharing (--seed):
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit --seed   # Apple Silicon MLX
# Inspect immutable revision history & pull a pinned commit:
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>
# Restricted networks: untrusted HF mirror + split catalog/WebSeed proxies:
openface pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080 --webseed-proxy http://127.0.0.1:7890
# List & manage downloaded models or open the embedded localhost app (works offline too):
openface list
openface rm Qwen/Qwen3-32B-GGUF
openface ui                 # add --offline for zero-network verified snapshot browsing
# Or use ANY runner (Strata, vLLM, SGLang, llama.cpp -hf) and auto-share via local proxy:
openface proxy --addr 127.0.0.1:8081 --seed   # then: export HF_ENDPOINT=http://127.0.0.1:8081
# Queue any unindexed public Hugging Face repo for witness archival:
openface archive Qwen/Qwen3-0.6B-FP8`,
              _t("guides.qs.s3Note")
            )}
          </div>
        `;
      },
    },
    {
      slug: "local-ui",
      category: "download",
      tagKey: "guides.ui.tag",
      timeKey: "guides.time2m",
      titleKey: "guides.ui.title",
      summaryKey: "guides.ui.summary",
      highlightKeys: ["guides.ui.h1", "guides.ui.h2", "guides.ui.h3"],
      cta: { labelKey: "guides.ui.cta", nav: "models" },
      renderBody() {
        return `
          ${DIAGRAMS["local-ui"]()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.ui.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.ui.s1Body")}</p>
            ${renderCmdBlock(
              "openface ui\n# Air-gapped / zero-network mode (serves strictly from verified local snapshot cache):\nopenface ui --offline",
              _t("guides.ui.s1Note")
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.ui.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.ui.s2Body")}</p>
            <div class="guide-env-grid guide-env-grid-4">
              <div class="guide-env-card"><code>Discover &amp; Download</code><span>${_rt("guides.ui.tabDiscover")}</span></div>
              <div class="guide-env-card"><code>My Models</code><span>${_rt("guides.ui.tabModels")}</span></div>
              <div class="guide-env-card"><code>Scan My PC</code><span>${_rt("guides.ui.tabScan")}</span></div>
              <div class="guide-env-card"><code>My Seeder &amp; Impact</code><span>${_rt("guides.ui.tabImpact")}</span></div>
            </div>
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>${_ht("guides.ui.s3Title")}</h3></div>
            <p class="muted">${_rt("guides.ui.s3Body")}</p>
            ${renderCmdBlock(
              "openface ui --addr 127.0.0.1:8787 --no-open\nopenface ui --offline --no-open   # strictly offline verified snapshot mode",
              _t("guides.ui.s3Note")
            )}
          </div>
        `;
      },
    },
    {
      slug: "python",
      category: "python",
      tagKey: "guides.py.tag",
      timeKey: "guides.time2m",
      titleKey: "guides.py.title",
      summaryKey: "guides.py.summary",
      highlightKeys: ["guides.py.h1", "guides.py.h2", "guides.py.h3"],
      cta: { labelKey: "guides.py.cta", nav: "models" },
      renderBody() {
        return `
          ${DIAGRAMS.python()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_rt("guides.py.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.py.s1Body")}</p>
            ${renderCmdBlock(
              "pip install openface-ai",
              "uvx openface-ai pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-cache"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.py.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.py.s2Body")}</p>
            ${renderCmdBlock(
`from transformers import AutoModelForCausalLM, AutoTokenizer

model = AutoModelForCausalLM.from_pretrained("Qwen/Qwen3-0.6B-FP8")`
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>${_ht("guides.py.s3Title")}</h3></div>
            <p class="muted">${_rt("guides.py.s3Body")}</p>
            <div class="guide-env-grid">
              <div class="guide-env-card"><code>OPENFACE_DISABLE=1</code><span>${_ht("guides.py.envDisable")}</span></div>
              <div class="guide-env-card"><code>OPENFACE_HF_FIRST=1</code><span>${_ht("guides.py.envHFFirst")}</span></div>
              <div class="guide-env-card"><code>OPENFACE_DEBUG=1</code><span>${_ht("guides.py.envDebug")}</span></div>
            </div>
            <p class="muted" style="margin-top:14px;">${_rt("guides.py.s3Proxy")}</p>
            ${renderCmdBlock(
              "openface serve --addr 127.0.0.1:8081 --catalog https://openface.co\nexport HF_ENDPOINT=http://127.0.0.1:8081"
            )}
          </div>
        `;
      },
    },
    {
      slug: "cross-seed",
      category: "seeding",
      tagKey: "guides.cs.tag",
      timeKey: "guides.time2m",
      titleKey: "guides.cs.title",
      summaryKey: "guides.cs.summary",
      highlightKeys: ["guides.cs.h1", "guides.cs.h2", "guides.cs.h3"],
      cta: { labelKey: "guides.cs.cta", nav: "swarm" },
      renderBody() {
        return `
          ${DIAGRAMS["cross-seed"]()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.cs.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.cs.s1Body")}</p>
            ${renderCmdBlock(
              "openface cross-seed --auto",
              _t("guides.cs.s1Note")
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.cs.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.cs.s2Body")}</p>
            ${renderTabGroup("cs-mode", [
              {
                id: "daemon",
                label: _t("guides.cs.tabDaemon"),
                html: renderCmdBlock(
                  "openface cross-seed --auto --daemon\nopenface seed on --autostart --max-upload 5MB",
                  _t("guides.cs.tabDaemonNote")
                ),
              },
              {
                id: "custom",
                label: _t("guides.cs.tabCustom"),
                html: renderCmdBlock(
`openface cross-seed --dir /mnt/nas/models --dir ~/pirateface-seeds --seed

# Auto-seed every model you run or pull via any HF_ENDPOINT runner:
openface run bartowski/Qwen4-35B-A3B-GGUF --seed
openface proxy --seed

OPENFACE_QBT_PASS="secret" openface cross-seed --auto --qbt-url http://127.0.0.1:8080 --qbt-user admin
OPENFACE_TRANSMISSION_PASS="secret" openface cross-seed --auto --transmission-url http://127.0.0.1:9091 --transmission-user tr`,
                  _t("guides.cs.tabCustomNote")
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>${_ht("guides.cs.s3Title")}</h3></div>
            <p class="muted">${_rt("guides.cs.s3Body")}</p>
            ${renderCmdBlock(
              "openface find ./model-00001-of-00004.safetensors\nopenface dedupe && openface dedupe --apply",
              "✓ Matched: Qwen/Qwen4-35B-A3B @ rev (Ed25519 verified)"
            )}
          </div>
        `;
      },
    },
    {
      slug: "nas",
      category: "seeding",
      tagKey: "guides.nas.tag",
      timeKey: "guides.time3m",
      titleKey: "guides.nas.title",
      summaryKey: "guides.nas.summary",
      highlightKeys: ["guides.nas.h1", "guides.nas.h2", "guides.nas.h3"],
      cta: { labelKey: "guides.nas.cta", nav: "swarm" },
      renderBody() {
        return `
          ${DIAGRAMS.nas()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.nas.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.nas.s1Body")}</p>
            ${renderTabGroup("nas-platform", [
              {
                id: "docker",
                label: "Docker / Compose",
                html: renderCmdBlock(
`docker run -d --name openface-seeder --restart unless-stopped \\
  -p 6881:6881/tcp -p 6881:6881/udp \\
  -p 127.0.0.1:9090:9090 \\
  -v openface-data:/data \\
  -e STORAGE_BUDGET=500GB \\
  -e SEED_CATALOG=true \\
  -e MAX_UPLOAD_RATE=25MB -e MAX_DOWNLOAD_RATE=50MB \\
  -e BANDWIDTH_SCHEDULE="23:00-07:00=unlimited,07:00-23:00=5MB" \\
  -e PIN_REPOS="Qwen/Qwen3-0.6B-FP8" -e MIN_FREE_DISK=20GB \\
  -e OPENFACE_METRICS_ADDR=0.0.0.0:9090 \\
  ghcr.io/openface-ai/openface-seeder:latest`,
                  _t("guides.nas.dockerNote")
                ),
              },
              {
                id: "desktop",
                label: "macOS / Linux / Windows PC",
                html: renderCmdBlock(
`openface seed on --autostart --max-upload 5MB
openface-seeder --budget 200GB --data-dir ~/openface-seeder \\
  --max-download 25MB --schedule "23:00-07:00=unlimited,07:00-23:00=5MB" \\
  --pin Qwen/Qwen3-0.6B-FP8 --min-free-disk 20GB --metrics-addr 127.0.0.1:9090`,
                  _t("guides.nas.desktopNote")
                ),
              },
              {
                id: "nas-kits",
                label: "Unraid · CasaOS · TrueNAS",
                html: renderCmdBlock(
`git clone https://github.com/openface-ai/openface.git
# Or sovereign mirrors (Codeberg / Radicle P2P):
#   git clone https://codeberg.org/openface-ai/openface.git
#   rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776
cd openface/deploy/nas && docker compose -f docker-compose.seeder.yml up -d`
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.nas.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.nas.s2Body")}</p>
            ${renderCmdBlock(
              "openface status\nopenface status --markdown\nopenface doctor   # checks mirror failover, UPnP/NAT reachability (6883 for openface seed; 6881 for openface-seeder), trackers, DHT & witness keys\n# Restricted networks (probe HF mirrors, split proxies & custom trackers):\nopenface doctor --hf-mirrors https://hf-mirror.com --catalog-proxy socks5h://127.0.0.1:1080 --extra-trackers https://tracker.example.org/announce",
              "OpenFace Local Seeder · 482.1 GB / 500 GB · NAT: open (UPnP 6883) · 1.42 TB uploaded · 6/9 milestones unlocked"
            )}
          </div>
        `;
      },
    },
    {
      slug: "ollama",
      category: "python",
      tagKey: "guides.ol.tag",
      timeKey: "guides.time2m",
      titleKey: "guides.ol.title",
      summaryKey: "guides.ol.summary",
      highlightKeys: ["guides.ol.h1", "guides.ol.h2", "guides.ol.h3"],
      cta: { labelKey: "guides.ol.cta", nav: "models", format: "gguf" },
      renderBody() {
        return `
          ${DIAGRAMS.ollama()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.ol.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.ol.s1Body")}</p>
            ${renderCmdBlock(
              'openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --out ./qwen4-q4',
              _t("guides.ol.s1Note")
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_rt("guides.ol.s2Title")}</h3></div>
            ${renderTabGroup("runner-choice", [
              {
                id: "run",
                label: _t("guides.ol.tabRun"),
                html: renderCmdBlock(
`# Verifies SHA-256 + Ed25519, auto-includes VLM mmproj, shares on P2P (--seed), and launches 127.0.0.1 server
# Supports llama-server, strata, koboldcpp, mlx_lm.server, ollama, vllm, sglang, and llama-cli:
openface run Qwen/Qwen3-32B-GGUF --vram 24 --seed
openface run --family qwen4-35b-a3b --model GSQ-RCO-IQ3_XXS --context 256k --runner strata --seed
openface run mlx-community/Qwen2.5-0.5B-Instruct-4bit --seed   # Apple Silicon mlx_lm.server
openface list   # inspect local verified models (use 'openface rm <repo>' to clean up)`,
                  _t("guides.ol.tabRunNote")
                ),
              },
              {
                id: "ollama",
                label: _t("guides.ol.tabOllama"),
                html: renderCmdBlock(
`openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --ollama --ollama-name qwen4-openface
ollama run qwen4-openface`
                ),
              },
              {
                id: "lmstudio-comfy",
                label: _t("guides.ol.tabDesktopApps"),
                html: renderCmdBlock(
`# Link verified GGUF/MLX weights straight into LM Studio (~/.lmstudio/models):
openface pull Qwen/Qwen3-32B-GGUF --include "*Q4_K_M*.gguf" --lmstudio
# Link verified diffusion/safetensors weights straight into ComfyUI:
openface pull black-forest-labs/FLUX.2-klein-4B --comfyui`,
                  _t("guides.ol.tabDesktopNote")
                ),
              },
              {
                id: "llamacpp",
                label: "llama.cpp",
                html: renderCmdBlock(
`llama-cli -m ./qwen4-q4/Qwen4-35B-A3B-Q4_K_M.gguf -cnv -ngl 99
llama-server -m ./qwen4-q4/Qwen4-35B-A3B-Q4_K_M.gguf --port 8080 -ngl 99`
                ),
              },
            ])}
          </div>
        `;
      },
    },
    {
      slug: "verify",
      category: "trust",
      tagKey: "guides.vr.tag",
      timeKey: "guides.time3m",
      titleKey: "guides.vr.title",
      summaryKey: "guides.vr.summary",
      highlightKeys: ["guides.vr.h1", "guides.vr.h2", "guides.vr.h3"],
      cta: { labelKey: "guides.vr.cta", nav: "models", official: "1" },
      renderBody() {
        return `
          ${DIAGRAMS.verify()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.vr.s1Title")}</h3></div>
            <div class="guide-env-grid">
              <div class="guide-env-card"><code>Official Org ✓</code><span>${_ht("guides.vr.sigOfficial")}</span></div>
              <div class="guide-env-card"><code>SafeTensors / GGUF</code><span>${_ht("guides.vr.sigSafe")}</span></div>
              <div class="guide-env-card"><code>.py / Pickle</code><span>${_rt("guides.vr.sigWarn")}</span></div>
            </div>
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.vr.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.vr.s2Body")}</p>
            ${renderCmdBlock(
`# Sync full catalog over BEP-44 DHT + Catalog Torrent (zero HTTP/DNS):
openface sync --dht
openface pull Qwen/Qwen3-0.6B-FP8 --dht --p2p
# Or resolve via Nostr NIP-35 (pinned official pubkey), IPNS, or DNSSEC TXT (_openface.openface.{co,fi,cx}):
openface resolve --nostr Qwen/Qwen4-35B-A3B
openface resolve --ipns openface.co
openface resolve --dns openface.co --doh https://cloudflare-dns.com/dns-query --require-dnssec
openface resolve --dns openface.fi --doh https://cloudflare-dns.com/dns-query --require-dnssec
openface resolve --dns openface.cx --doh https://cloudflare-dns.com/dns-query --require-dnssec
# Sovereign source & catalog mirrors (Codeberg + Radicle P2P):
#   Codeberg Source:  https://codeberg.org/openface-ai/openface
#   Codeberg Catalog: https://codeberg.org/openface-ai/openface-catalog-mirror
rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`,
              "✓ Resolved signed BEP-44 DHT / IPNS / DNSSEC catalog (pinned Ed25519 witness) · zero central gateway required"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>${_ht("guides.vr.s3Title")}</h3></div>
            <p class="muted">${_rt("guides.vr.s3Body")}</p>
            ${renderCmdBlock(
`# Zero-config local file or directory verification (auto-matches signed catalog SHA-256):
openface verify ./Qwen3-32B-Q4_K_M.gguf
openface verify ./Qwen--Qwen3-0.6B-FP8
# Inspect immutable revision history & pull a pinned historical commit:
openface revisions Qwen/Qwen3-0.6B-FP8
openface pull Qwen/Qwen3-0.6B-FP8 --rev <commit-sha>
# Manage trusted Ed25519 witness co-signer keys (~/.openface/witnesses.json):
openface trust list
openface trust add <64-char-ed25519-pubkey-hex> --label my-lab
# Or explicit offline verification against a local manifest + co-sign as a witness:
openface verify --manifest ./openface.manifest.v1.json --dir ./Qwen--Qwen3-0.6B-FP8
openface co-sign --repo Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key ./witness.key --witness-id my-lab`
            )}
          </div>
        `;
      },
    },
    {
      slug: "mirror-seedbox",
      category: "seeding",
      tagKey: "guides.ms.tag",
      timeKey: "guides.time3m",
      titleKey: "guides.ms.title",
      summaryKey: "guides.ms.summary",
      highlightKeys: ["guides.ms.h1", "guides.ms.h2", "guides.ms.h3"],
      cta: { labelKey: "guides.ms.cta", nav: "node" },
      renderBody() {
        return `
          ${DIAGRAMS["mirror-seedbox"]()}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>${_ht("guides.ms.s1Title")}</h3></div>
            <p class="muted">${_rt("guides.ms.s1Body")}</p>
            ${renderTabGroup("ms-rpc", [
              {
                id: "qbt",
                label: "qBittorrent Web UI",
                html: renderCmdBlock(
`OPENFACE_QBT_PASS="your-password" openface cross-seed --auto \\
  --qbt-url http://127.0.0.1:8080 --qbt-user admin`,
                  _t("guides.ms.s1QbtNote")
                ),
              },
              {
                id: "tr",
                label: "Transmission RPC",
                html: renderCmdBlock(
`OPENFACE_TRANSMISSION_PASS="your-password" openface cross-seed --auto \\
  --transmission-url http://127.0.0.1:9091 --transmission-user transmission`,
                  _t("guides.ms.s1TrNote")
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>${_ht("guides.ms.s2Title")}</h3></div>
            <p class="muted">${_rt("guides.ms.s2Body")}</p>
            ${renderCmdBlock(
`openface index-hf --repo Qwen/Qwen4-35B-A3B \\
  --hashing-threads 4 --checkpoint-dir /tmp/openface-ckpt \\
  --sign-key ./witness.key --witness-id my-lab`,
              _t("guides.ms.s2Note")
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>${_ht("guides.ms.s3Title")}</h3></div>
            <p class="muted">${_rt("guides.ms.s3Body")}</p>
            ${renderCmdBlock(
`# Read-only Docker mirror (upstream failover: openface.co · openface.fi · openface.cx · {us,nl,se}.mirror.openface.{co,fi,cx}):
docker run -d --name openface-mirror --restart unless-stopped \\
  -p 8080:8080 -v openface-mirror-data:/data \\
  -e OPENFACE_READ_ONLY=true \\
  -e OPENFACE_UPSTREAM_MIRROR=https://openface.co \\
  -e OPENFACE_TRUSTED_WITNESSES="<pinned-ed25519-hex>" \\
  -e OPENFACE_DHT_REPUBLISH=true \\
  ghcr.io/openface-ai/openface-api:latest

# 1-command community HTTPS + Tor .onion mirror kit (deploy/community-mirror/):
git clone https://codeberg.org/openface-ai/openface.git && cd openface/deploy/community-mirror
cp .env.example .env && docker compose --profile tor up -d

# Export a 100% static, zero-backend searchable mirror (IPFS, Codeberg/GitHub Pages, Tor .onion):
openface build-static --out ./static-site

# Sovereign Git / Codeberg / Radicle catalog & source mirrors:
openface syndicate git-mirror --api https://openface.co --out ./openface-catalog-mirror
# Codeberg Catalog Mirror: https://codeberg.org/openface-ai/openface-catalog-mirror
# Codeberg Source Mirror:  https://codeberg.org/openface-ai/openface
rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`,
              _t("guides.ms.s3Note")
            )}
            <div class="guide-env-grid" style="margin-top:12px;">
              <div class="guide-env-card"><code>OPENFACE_QBT_PASS</code><span>${_ht("guides.ms.envQbt")}</span></div>
              <div class="guide-env-card"><code>OPENFACE_TRUSTED_PROXY_CIDRS</code><span>${_ht("guides.ms.envProxy")}</span></div>
              <div class="guide-env-card"><code>OPENFACE_ADMIN_TOKEN</code><span>${_ht("guides.ms.envAdmin")}</span></div>
            </div>
          </div>
        `;
      },
    },
  ];

  let activeCategory = "all";
  let currentSlug = "";

  function esc(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function renderCmdBlock(cmd, note) {
    const noteHtml = note ? `<div class="guide-cmd-note">${esc(note)}</div>` : "";
    return `
      <div class="guide-cmd">
        <div class="guide-cmd-bar">
          <pre><code>${esc(cmd)}</code></pre>
          <button type="button" class="copy-btn" data-copy="${esc(cmd)}">${_ht("start.copy")}</button>
        </div>
        ${noteHtml}
      </div>
    `;
  }

  function renderTabGroup(groupId, tabs) {
    const btns = tabs.map((tab, i) => `
      <button type="button" class="guide-tab-btn${i === 0 ? " active" : ""}" data-guide-tab-group="${esc(groupId)}" data-guide-tab="${esc(tab.id)}" aria-selected="${i === 0 ? "true" : "false"}">${esc(tab.label)}</button>
    `).join("");
    const panels = tabs.map((tab, i) => `
      <div class="guide-tab-panel${i === 0 ? " active" : ""}" data-guide-panel-group="${esc(groupId)}" data-guide-panel="${esc(tab.id)}">${tab.html}</div>
    `).join("");
    return `
      <div class="guide-tabs" data-guide-tabs="${esc(groupId)}">
        <div class="guide-tab-list" role="tablist">${btns}</div>
        ${panels}
      </div>
    `;
  }

  function findGuide(slug) {
    if (!slug) return null;
    const norm = String(slug).trim().toLowerCase();
    return GUIDES.find((g) => g.slug === norm) || null;
  }

  function titleFor(slug) {
    const g = findGuide(slug);
    return g ? _t(g.titleKey) : "";
  }

  function renderHub(root) {
    const pills = GUIDE_CATEGORIES.map((cat) => `
      <button type="button" class="quick-pill${activeCategory === cat.id ? " active" : ""}" data-guide-cat="${esc(cat.id)}">${_ht(cat.key)}</button>
    `).join("");

    const filtered = activeCategory === "all"
      ? GUIDES
      : GUIDES.filter((g) => g.category === activeCategory);

    const cards = filtered.map((g) => `
      <article class="guide-card" tabindex="0" role="button" data-open-guide="${esc(g.slug)}">
        <div class="guide-card-top">
          <span class="guide-badge">${_ht(g.tagKey)}</span>
          <span class="guide-time">${_ht(g.timeKey)}</span>
        </div>
        <h3>${_ht(g.titleKey)}</h3>
        <p class="muted">${_ht(g.summaryKey)}</p>
        <div class="guide-chips">
          ${g.highlightKeys.map((hk) => `<span class="guide-chip">${_ht(hk)}</span>`).join("")}
        </div>
        <div class="guide-card-foot">
          <span class="guide-open-link">${_ht("guides.readMore")}</span>
        </div>
      </article>
    `).join("");

    root.innerHTML = `
      <div class="page-head">
        <div>
          <span class="section-kicker">${_ht("guides.kicker")}</span>
          <h1>${_ht("guides.heading")}</h1>
          <p class="muted">${_ht("guides.lead")}</p>
        </div>
      </div>

      <div class="guide-filter-row" role="tablist" aria-label="${_ht("guides.filterAria")}">
        ${pills}
      </div>

      <div class="guide-grid">
        ${cards}
      </div>

      <div class="panel guide-help-banner">
        <div>
          <strong>${_ht("guides.bannerTitle")}</strong>
          <p class="muted" style="margin:4px 0 0;">${_ht("guides.bannerDesc")}</p>
        </div>
        <div class="guide-help-actions">
          <a class="btn-outline" href="https://github.com/openface-ai/openface/blob/main/docs/node-setup.md" target="_blank" rel="noopener">${_ht("guides.bannerDocs")}</a>
          <a class="btn-outline" href="https://github.com/openface-ai/openface/blob/main/spec/CANONICAL_PACKING.md" target="_blank" rel="noopener">${_ht("guides.bannerSpec")}</a>
        </div>
      </div>
    `;
  }

  function renderDetail(root, guide) {
    const idx = GUIDES.findIndex((g) => g.slug === guide.slug);
    const prev = idx > 0 ? GUIDES[idx - 1] : null;
    const next = idx >= 0 && idx < GUIDES.length - 1 ? GUIDES[idx + 1] : null;
    const shareURL = `${window.location.origin}/#guides/${guide.slug}`;

    let ctaBtn = "";
    if (guide.cta) {
      const extraAttrs = [
        guide.cta.format ? `data-guide-jump-format="${esc(guide.cta.format)}"` : "",
        guide.cta.official ? `data-guide-jump-official="${esc(guide.cta.official)}"` : "",
      ].filter(Boolean).join(" ");
      ctaBtn = `<button type="button" class="btn-primary" data-guide-cta-nav="${esc(guide.cta.nav)}" ${extraAttrs}>${_ht(guide.cta.labelKey)}</button>`;
    }

    root.innerHTML = `
      <div class="guide-detail-wrap">
        <div class="guide-breadcrumb">
          <button type="button" class="btn-outline btn-sm" data-open-guide="">${_ht("guides.backAll")}</button>
          <button type="button" class="copy-inline" data-copy="${esc(shareURL)}">${_ht("guides.copyLink")}</button>
        </div>

        <header class="guide-detail-head">
          <div class="guide-card-top">
            <span class="guide-badge">${_ht(guide.tagKey)}</span>
            <span class="guide-time">${_ht(guide.timeKey)}</span>
          </div>
          <h1>${_ht(guide.titleKey)}</h1>
          <p class="guide-detail-lead">${_ht(guide.summaryKey)}</p>
        </header>

        <div class="guide-detail-body">
          ${guide.renderBody()}
        </div>

        <div class="guide-detail-cta">
          <div class="guide-pager">
            ${prev ? `<button type="button" class="btn-outline" data-open-guide="${esc(prev.slug)}">← ${_ht(prev.titleKey)}</button>` : `<span></span>`}
            ${next ? `<button type="button" class="btn-outline" data-open-guide="${esc(next.slug)}">${_ht(next.titleKey)} →</button>` : `<span></span>`}
          </div>
          <div class="guide-cta-bar">
            ${ctaBtn}
          </div>
        </div>
      </div>
    `;
  }

  function render(slug) {
    const root = document.getElementById("guides-root");
    if (!root) return;
    const guide = findGuide(slug);
    currentSlug = guide ? guide.slug : "";
    if (guide) {
      renderDetail(root, guide);
    } else {
      renderHub(root);
    }
  }

  function wireGuideEvents() {
    const root = document.getElementById("guides-root");
    if (!root || root.dataset.guidesWired === "1") return;
    root.dataset.guidesWired = "1";

    root.addEventListener("click", (e) => {
      const catBtn = e.target.closest("[data-guide-cat]");
      if (catBtn) {
        activeCategory = catBtn.dataset.guideCat || "all";
        renderHub(root);
        return;
      }

      const tabBtn = e.target.closest("[data-guide-tab]");
      if (tabBtn) {
        const group = tabBtn.dataset.guideTabGroup;
        const tabId = tabBtn.dataset.guideTab;
        const container = tabBtn.closest(".guide-tabs");
        if (container && group) {
          container.querySelectorAll(`[data-guide-tab-group="${group}"]`).forEach((b) => {
            const on = b.dataset.guideTab === tabId;
            b.classList.toggle("active", on);
            b.setAttribute("aria-selected", String(on));
          });
          container.querySelectorAll(`[data-guide-panel-group="${group}"]`).forEach((p) => {
            p.classList.toggle("active", p.dataset.guidePanel === tabId);
          });
        }
        return;
      }

      const ctaEl = e.target.closest("[data-guide-cta-nav]");
      if (ctaEl && typeof window.navigate === "function") {
        const target = ctaEl.dataset.guideCtaNav;
        if (ctaEl.dataset.guideJumpFormat && window.__openfaceJumpFilter) {
          window.__openfaceJumpFilter({ format: ctaEl.dataset.guideJumpFormat });
          return;
        }
        if (ctaEl.dataset.guideJumpOfficial && window.__openfaceJumpFilter) {
          window.__openfaceJumpFilter({ official: ctaEl.dataset.guideJumpOfficial });
          return;
        }
        window.navigate(target);
        return;
      }

      const openEl = e.target.closest("[data-open-guide]");
      if (openEl) {
        if (e.target.closest("[data-copy]")) return;
        const slug = openEl.dataset.openGuide || "";
        if (typeof window.navigate === "function") {
          window.navigate("guides", { guide: slug });
        } else {
          render(slug);
        }
      }
    });

    root.addEventListener("keydown", (e) => {
      if (e.key !== "Enter" && e.key !== " ") return;
      const card = e.target.closest(".guide-card[data-open-guide]");
      if (!card) return;
      e.preventDefault();
      const slug = card.dataset.openGuide || "";
      if (typeof window.navigate === "function") {
        window.navigate("guides", { guide: slug });
      } else {
        render(slug);
      }
    });
  }

  document.addEventListener("DOMContentLoaded", wireGuideEvents);

  window.OpenFaceGuides = {
    render,
    titleFor,
    slugs: GUIDES.map((g) => g.slug),
  };
})();
