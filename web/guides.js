/* OpenFace Visual How-To Guides (#guides & #guides/<slug>)
 * Pure static JS, zero dependencies, CSP-safe (no inline handlers), theme-aware SVGs + real screenshots.
 */
(function () {
  "use strict";

  const GUIDE_CATEGORIES = [
    { id: "all", label: "All Guides" },
    { id: "download", label: "Download" },
    { id: "python", label: "Python & Runners" },
    { id: "seeding", label: "Seeding & NAS" },
    { id: "trust", label: "Trust & Safety" },
  ];

  // Theme-aware inline SVG diagrams (adapt automatically to light & dark CSS variables).
  const DIAGRAMS = {
    quickstart: `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 220" role="img" aria-label="Three ways to pull verified models with OpenFace: full repository, single GGUF quant, or raw magnet link">
          <rect x="1" y="1" width="818" height="218" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />
          <!-- Left source box -->
          <rect x="24" y="64" width="166" height="92" rx="10" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="107" y="96" text-anchor="middle" fill="var(--text)" font-size="14" font-weight="700">OpenFace CLI</text>
          <text x="107" y="118" text-anchor="middle" fill="var(--accent)" font-family="var(--mono)" font-size="11.5">openface pull</text>
          <text x="107" y="139" text-anchor="middle" fill="var(--text-secondary)" font-size="10.5">P2P + WebSeed · SHA-256</text>

          <!-- Connector curves -->
          <path d="M190 92 C230 92, 232 48, 276 48" fill="none" stroke="var(--border-strong)" stroke-width="1.8" />
          <path d="M190 110 L276 110" fill="none" stroke="var(--safe)" stroke-width="2" />
          <path d="M190 128 C230 128, 232 172, 276 172" fill="none" stroke="var(--border-strong)" stroke-width="1.8" />
          <circle cx="276" cy="48" r="3.5" fill="var(--accent)" />
          <circle cx="276" cy="110" r="4" fill="var(--safe)" />
          <circle cx="276" cy="172" r="3.5" fill="var(--accent)" />

          <!-- Lane 1: Full Repo -->
          <rect x="284" y="20" width="512" height="54" rx="9" fill="var(--surface)" stroke="var(--border)" />
          <text x="300" y="41" fill="var(--text)" font-size="12.5" font-weight="600">1. Full Repo (into Hugging Face cache)</text>
          <rect x="694" y="27" width="88" height="20" rx="10" fill="var(--accent-bg)" />
          <text x="738" y="40.5" text-anchor="middle" fill="var(--accent)" font-size="10" font-weight="600">Offline ready</text>
          <text x="300" y="62" fill="var(--text-secondary)" font-family="var(--mono)" font-size="10.5">openface pull Qwen/Qwen4-35B-A3B --p2p --hf-cache</text>

          <!-- Lane 2: Single Quant -->
          <rect x="284" y="83" width="512" height="54" rx="9" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.4" />
          <text x="300" y="104" fill="var(--text)" font-size="12.5" font-weight="600">2. Single GGUF Quant (skip 90%+ unused quants)</text>
          <rect x="698" y="90" width="84" height="20" rx="10" fill="var(--safe-bg)" />
          <text x="740" y="103.5" text-anchor="middle" fill="var(--safe-text)" font-size="10" font-weight="600">Most popular</text>
          <text x="300" y="125" fill="var(--safe-text)" font-family="var(--mono)" font-size="10.5">openface pull unsloth/Qwen4-35B-A3B-GGUF --include "*Q4_K_M*"</text>

          <!-- Lane 3: Raw Magnet -->
          <rect x="284" y="146" width="512" height="54" rx="9" fill="var(--surface)" stroke="var(--border)" />
          <text x="300" y="167" fill="var(--text)" font-size="12.5" font-weight="600">3. Direct Magnet URI or InfoHash (zero catalog lookup)</text>
          <rect x="702" y="153" width="80" height="20" rx="10" fill="var(--surface-2)" />
          <text x="742" y="166.5" text-anchor="middle" fill="var(--text-secondary)" font-size="10" font-weight="600">Serverless</text>
          <text x="300" y="188" fill="var(--text-secondary)" font-family="var(--mono)" font-size="10.5">openface pull "magnet:?xt=urn:btmh:1220..."</text>
        </svg>
        <figcaption>One static binary handles full Hugging Face snapshots, single GGUF quant picks, and direct BitTorrent v2 magnets.</figcaption>
      </figure>`,

    python: `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 200" role="img" aria-label="How pip install openface-ai intercepts huggingface_hub downloads over P2P with automatic fallback">
          <rect x="1" y="1" width="818" height="198" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <!-- Step 1 -->
          <rect x="20" y="42" width="156" height="114" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <text x="98" y="68" text-anchor="middle" fill="var(--text-secondary)" font-size="10" font-weight="600">YOUR PYTHON CODE</text>
          <text x="98" y="94" text-anchor="middle" fill="var(--text)" font-size="13" font-weight="700">Zero Changes</text>
          <text x="98" y="116" text-anchor="middle" fill="var(--accent)" font-family="var(--mono)" font-size="10.5">transformers · vLLM</text>
          <text x="98" y="134" text-anchor="middle" fill="var(--accent)" font-family="var(--mono)" font-size="10.5">diffusers · hf cli</text>

          <line x1="176" y1="99" x2="206" y2="99" stroke="var(--accent)" stroke-width="2" />
          <polygon points="206,94 216,99 206,104" fill="var(--accent)" />

          <!-- Step 2 -->
          <rect x="218" y="42" width="166" height="114" rx="10" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="301" y="68" text-anchor="middle" fill="var(--accent)" font-size="10" font-weight="600">AUTO IMPORT HOOK</text>
          <text x="301" y="94" text-anchor="middle" fill="var(--text)" font-size="13" font-weight="700">openface-ai</text>
          <text x="301" y="116" text-anchor="middle" fill="var(--text-secondary)" font-size="10.8">Intercepts file fetch</text>
          <text x="301" y="135" text-anchor="middle" fill="var(--text-secondary)" font-size="10.8">Passes gated auth as-is</text>

          <line x1="384" y1="80" x2="414" y2="66" stroke="var(--safe)" stroke-width="2" />
          <polygon points="412,61 422,63 415,71" fill="var(--safe)" />
          <line x1="384" y1="118" x2="414" y2="132" stroke="var(--border-strong)" stroke-width="1.8" stroke-dasharray="4 3" />
          <polygon points="415,127 422,135 412,137" fill="var(--text-secondary)" />

          <!-- Step 3A: P2P Hit -->
          <rect x="424" y="22" width="374" height="72" rx="10" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.5" />
          <text x="442" y="45" fill="var(--safe-text)" font-size="10.5" font-weight="700">INDEXED ON OPENFACE (DEFAULT PATH)</text>
          <text x="442" y="66" fill="var(--text)" font-size="12" font-weight="600">P2P + WebSeed · Ed25519 &amp; SHA-256 Verified</text>
          <text x="442" y="83" fill="var(--text-secondary)" font-size="10.5">Writes straight to ~/.cache/huggingface/hub · zero proxy</text>

          <!-- Step 3B: Fallback -->
          <rect x="424" y="108" width="374" height="68" rx="10" fill="var(--surface)" stroke="var(--border)" />
          <text x="442" y="131" fill="var(--text-secondary)" font-size="10.5" font-weight="600">UNINDEXED, PRIVATE, OR GATED REPO</text>
          <text x="442" y="150" fill="var(--text)" font-size="12">Seamless pass-through to Hugging Face Hub</text>
          <text x="442" y="166" fill="var(--text-secondary)" font-size="10.5">Toggle anytime: OPENFACE_DISABLE=1 or OPENFACE_HF_FIRST=1</text>
        </svg>
        <figcaption>Install once with <code>pip install openface-ai</code> — every library using <code>huggingface_hub</code> automatically pulls verified P2P weights first.</figcaption>
      </figure>`,

    "cross-seed": `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 220" role="img" aria-label="Cross-seeding existing weights from HF cache, LM Studio, Ollama, ComfyUI, ModelScope, PirateFace, or NAS with zero extra disk">
          <rect x="1" y="1" width="818" height="218" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <!-- Left source pills -->
          <g font-size="11.5" font-weight="600">
            <rect x="22" y="22" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="41" text-anchor="middle" fill="var(--text)">Hugging Face Cache</text>

            <rect x="22" y="60" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="79" text-anchor="middle" fill="var(--text)">LM Studio / Ollama</text>

            <rect x="22" y="98" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="117" text-anchor="middle" fill="var(--text)">ComfyUI / llama.cpp</text>

            <rect x="22" y="136" width="164" height="30" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="155" text-anchor="middle" fill="var(--text)">PirateFace / ModelScope</text>

            <rect x="22" y="174" width="164" height="28" rx="7" fill="var(--surface)" stroke="var(--border-strong)" />
            <text x="104" y="192" text-anchor="middle" fill="var(--text)">Any Local NAS Folder</text>
          </g>

          <!-- Converging lines -->
          <path d="M186 37 C225 37, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />
          <path d="M186 75 C225 75, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />
          <path d="M186 113 L266 110" fill="none" stroke="var(--safe)" stroke-width="2" />
          <path d="M186 151 C225 151, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />
          <path d="M186 188 C225 188, 225 110, 266 110" fill="none" stroke="var(--border-strong)" stroke-width="1.5" />

          <!-- Center Matcher -->
          <rect x="268" y="48" width="268" height="124" rx="11" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.6" />
          <text x="402" y="76" text-anchor="middle" fill="var(--safe-text)" font-family="var(--mono)" font-size="12" font-weight="700">openface cross-seed</text>
          <text x="402" y="100" text-anchor="middle" fill="var(--text)" font-size="12.5" font-weight="600">1. Fast exact-size pre-filter</text>
          <text x="402" y="121" text-anchor="middle" fill="var(--text)" font-size="12.5" font-weight="600">2. SHA-256 verify vs Ed25519 catalog</text>
          <rect x="296" y="136" width="212" height="24" rx="12" fill="var(--safe-bg)" />
          <text x="402" y="152" text-anchor="middle" fill="var(--safe-text)" font-size="11" font-weight="700">0 bytes copied · Symlinks / Hardlinks</text>

          <!-- Output arrow -->
          <line x1="536" y1="110" x2="574" y2="110" stroke="var(--safe)" stroke-width="2.2" />
          <polygon points="574,104 585,110 574,116" fill="var(--safe)" />

          <!-- Right Swarm Box -->
          <rect x="588" y="56" width="208" height="108" rx="11" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5" />
          <text x="692" y="88" text-anchor="middle" fill="var(--text)" font-size="14" font-weight="700">OpenFace P2P Swarm</text>
          <text x="692" y="111" text-anchor="middle" fill="var(--text-secondary)" font-size="11.5">Seeds full repos or individual</text>
          <text x="692" y="128" text-anchor="middle" fill="var(--text-secondary)" font-size="11.5">piece-aligned slices live</text>
          <text x="692" y="149" text-anchor="middle" fill="var(--accent)" font-size="11" font-weight="600">Your original files stay untouched</text>
        </svg>
        <figcaption>Files are matched purely by exact byte size + SHA-256, then seeded via read-only symlinks (or automatic hardlinks on Windows) with 0 extra storage used.</figcaption>
      </figure>`,

    nas: `
      <figure class="guide-visual guide-visual-photo">
        <div class="guide-browser-bar">
          <span class="gb-dots"><i></i><i></i><i></i></span>
          <span class="gb-url">http://127.0.0.1:9090 · openface.local (100% local · zero tracking)</span>
        </div>
        <img src="/assets/guide-local-dashboard.png" alt="OpenFace private local seeder dashboard showing 14-day upload chart, local milestones, and adopted models" loading="lazy" />
        <figcaption>Real capture of the embedded <code>openface.local</code> dashboard (<code>--metrics-addr 127.0.0.1:9090</code>) — lives inside the single binary, tracks your 14-day upload delivery and milestones strictly on your machine.</figcaption>
      </figure>`,

    ollama: `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 185" role="img" aria-label="Three steps to run a verified GGUF model from OpenFace inside Ollama or llama.cpp">
          <rect x="1" y="1" width="818" height="183" rx="12" fill="var(--code-bg)" stroke="var(--border-strong)" />

          <!-- Step 1 -->
          <rect x="22" y="28" width="236" height="128" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <rect x="38" y="42" width="54" height="20" rx="10" fill="var(--accent-bg)" />
          <text x="65" y="56" text-anchor="middle" fill="var(--accent)" font-size="10.5" font-weight="700">STEP 1</text>
          <text x="38" y="84" fill="var(--text)" font-size="13.5" font-weight="700">Pick 1 GGUF Quant</text>
          <text x="38" y="106" fill="var(--text-secondary)" font-size="11.5">Skip 100+ GB of unused quants.</text>
          <text x="38" y="126" fill="var(--accent)" font-family="var(--mono)" font-size="11">--include "*Q4_K_M*.gguf"</text>
          <text x="38" y="143" fill="var(--text-secondary)" font-size="10.5">Checks SHA-256 automatically</text>

          <line x1="258" y1="92" x2="282" y2="92" stroke="var(--accent)" stroke-width="2" />
          <polygon points="282,87 291,92 282,97" fill="var(--accent)" />

          <!-- Step 2 -->
          <rect x="292" y="28" width="236" height="128" rx="10" fill="var(--surface)" stroke="var(--safe)" stroke-width="1.4" />
          <rect x="308" y="42" width="54" height="20" rx="10" fill="var(--safe-bg)" />
          <text x="335" y="56" text-anchor="middle" fill="var(--safe-text)" font-size="10.5" font-weight="700">STEP 2</text>
          <text x="308" y="84" fill="var(--text)" font-size="13.5" font-weight="700">Download Verified File</text>
          <text x="308" y="106" fill="var(--text-secondary)" font-size="11.5">Streams from P2P + WebSeed.</text>
          <text x="308" y="126" fill="var(--safe-text)" font-family="var(--mono)" font-size="11">Ed25519 + SHA-256 ✓</text>
          <text x="308" y="143" fill="var(--text-secondary)" font-size="10.5">Optional zero-copy seeding</text>

          <line x1="528" y1="92" x2="552" y2="92" stroke="var(--safe)" stroke-width="2" />
          <polygon points="552,87 561,92 552,97" fill="var(--safe)" />

          <!-- Step 3 -->
          <rect x="562" y="28" width="236" height="128" rx="10" fill="var(--surface)" stroke="var(--border-strong)" />
          <rect x="578" y="42" width="54" height="20" rx="10" fill="var(--accent-bg)" />
          <text x="605" y="56" text-anchor="middle" fill="var(--accent)" font-size="10.5" font-weight="700">STEP 3</text>
          <text x="578" y="84" fill="var(--text)" font-size="13.5" font-weight="700">Run Locally Offline</text>
          <text x="578" y="106" fill="var(--text-secondary)" font-size="11.5">Import straight into Ollama</text>
          <text x="578" y="126" fill="var(--text)" font-family="var(--mono)" font-size="11">ollama create + run</text>
          <text x="578" y="143" fill="var(--text-secondary)" font-family="var(--mono)" font-size="10.5">or llama-cli -m *.gguf</text>
        </svg>
        <figcaption>Download only the exact GGUF quant you want over P2P, verify its cryptographic hash, and load it into Ollama or <code>llama.cpp</code>.</figcaption>
      </figure>`,

    verify: `
      <figure class="guide-visual">
        <svg viewBox="0 0 820 205" role="img" aria-label="Four-layer OpenFace trust and censorship-resistance stack">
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
          <text x="630" y="134" fill="var(--text-secondary)" font-size="11">3 Mirrors + Tor .onion</text>
          <text x="630" y="160" fill="var(--safe-text)" font-size="10.5">Works even if DNS dies</text>
        </svg>
        <figcaption>Even if a gateway, mirror, or upstream host is compromised or deleted, pinned witness keys + per-file SHA-256 + signed DHT keep downloads verifiable.</figcaption>
      </figure>`,
  };

  const GUIDES = [
    {
      slug: "quickstart",
      category: "download",
      tag: "Getting Started",
      time: "2 min",
      title: "Download Any Model in 60 Seconds",
      summary: "Install the single static CLI on macOS, Linux, or Windows and pull full repos, single GGUF quants, or raw magnets over P2P.",
      highlights: ["macOS · Linux · Windows", "Single GGUF quant filter", "Direct --hf-cache write"],
      cta: { label: "Browse Models →", nav: "models" },
      renderBody() {
        return `
          ${DIAGRAMS.quickstart}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>Install the OpenFace CLI</h3></div>
            <p class="muted">Pick your OS below — one static binary with zero runtime dependencies. Every installer verifies the release binary against <code>SHA256SUMS.txt</code>.</p>
            ${renderTabGroup("qs-install", [
              {
                id: "unix",
                label: "macOS / Linux",
                html: renderCmdBlock(
                  "curl -fsSL https://openface.co/install.sh | sh",
                  "# Installs to ~/.local/bin/openface and verifies SHA-256"
                ),
              },
              {
                id: "win",
                label: "Windows PowerShell",
                html: renderCmdBlock(
                  "irm https://openface.co/install.ps1 | iex",
                  "# Native Windows AMD64 & ARM64 — adds openface.exe to user PATH"
                ),
              },
              {
                id: "brew",
                label: "Homebrew / Python",
                html: renderCmdBlock(
                  "pip install openface-ai   # or: uvx openface-ai version",
                  "# Also available via Homebrew formula (openface.rb) on GitHub Releases"
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>Pull a Full Model (or Just 1 File)</h3></div>
            <p class="muted">Add <code>--p2p</code> to download from the BitTorrent v2 swarm + WebSeeds, and <code>--hf-cache</code> to drop verified weights straight into <code>~/.cache/huggingface/hub</code> so Python libraries load them offline.</p>
            ${renderCmdBlock(
              "openface pull Qwen/Qwen4-35B-A3B --p2p --hf-cache",
              "✓ Ed25519 witness verified (openface-epyc-10g)\n✓ Verified all files by SHA-256 · written to ~/.cache/huggingface/hub"
            )}
            <p class="muted" style="margin-top:12px;">Want only a single GGUF quant instead of a 200 GB repo? Filter with <code>--include</code>:</p>
            ${renderCmdBlock(
              'openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf"',
              "# Pulls only the Q4_K_M quant and verifies its exact SHA-256 + BEP-52 root"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>Pull Any Raw Magnet or InfoHash</h3></div>
            <p class="muted">You can also download any unlisted or cross-ecosystem BitTorrent magnet URI or bare 40/64-hex infohash directly over Mainline DHT with zero catalog lookup:</p>
            ${renderCmdBlock('openface pull "magnet:?xt=urn:btmh:1220..."')}
          </div>
        `;
      },
    },
    {
      slug: "python",
      category: "python",
      tag: "Python & ML",
      time: "2 min",
      title: "Automatic P2P in Python (transformers, vLLM, diffusers)",
      summary: "Install one PyPI wheel so every huggingface_hub download pulls from verified OpenFace P2P swarms first — zero code changes, zero proxy.",
      highlights: ["pip install openface-ai", "Works with vLLM & transformers", "Automatic HF fallback"],
      cta: { label: "Explore Verified Models →", nav: "models" },
      renderBody() {
        return `
          ${DIAGRAMS.python}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>Install <code>openface-ai</code> from PyPI</h3></div>
            <p class="muted">Prebuilt wheels ship with the static Go binary inside — no C++ compiler, no <code>libtorrent</code>, works on Linux, macOS, and Windows (<code>amd64</code> &amp; <code>arm64</code>).</p>
            ${renderCmdBlock(
              "pip install openface-ai",
              "# Or run one-off commands with uvx:\nuvx openface-ai pull Qwen/Qwen3-0.6B-FP8 --p2p --hf-cache"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>Run Your Existing Python Code Untouched</h3></div>
            <p class="muted">Installing <code>openface-ai</code> adds a lightweight <code>.pth</code> hook for <code>huggingface_hub</code>. Keep calling <code>from_pretrained()</code>, <code>vllm serve</code>, or <code>hf download</code> exactly as before:</p>
            ${renderCmdBlock(
`from transformers import AutoModelForCausalLM, AutoTokenizer

# Automatically resolves via OpenFace P2P + Ed25519/SHA-256 verification first,
# falling back transparently to Hugging Face if unindexed or gated.
model = AutoModelForCausalLM.from_pretrained("Qwen/Qwen3-0.6B-FP8")`
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>Full Control &amp; Instant Escape Hatches</h3></div>
            <p class="muted">Gated repo <code>401/403</code> auth flows pass straight through to Hugging Face untouched. Toggle or disable the hook anytime with environment variables:</p>
            <div class="guide-env-grid">
              <div class="guide-env-card"><code>OPENFACE_DISABLE=1</code><span>Bypass the hook completely (vanilla Hugging Face)</span></div>
              <div class="guide-env-card"><code>OPENFACE_HF_FIRST=1</code><span>Try Hugging Face first, fall back to OpenFace P2P on outage/404</span></div>
              <div class="guide-env-card"><code>OPENFACE_DEBUG=1</code><span>Print P2P hit/miss and verification logs to stderr</span></div>
            </div>
            <p class="muted" style="margin-top:14px;">Prefer a standalone local HTTP mirror instead of a Python hook (for containers, Rust/C++, or air-gapped networks)? Run the local <code>HF_ENDPOINT</code> proxy:</p>
            ${renderCmdBlock(
              "openface proxy --addr 127.0.0.1:8081 --p2p\nexport HF_ENDPOINT=http://127.0.0.1:8081"
            )}
          </div>
        `;
      },
    },
    {
      slug: "cross-seed",
      category: "seeding",
      tag: "0 Extra Disk",
      time: "2 min",
      title: "Seed Weights You Already Have (0 Extra Disk)",
      summary: "Turn your existing Hugging Face cache, LM Studio, Ollama, ComfyUI, ModelScope, PirateFace, or NAS folders into a live OpenFace seeder without duplicating a single byte.",
      highlights: ["0 bytes copied", "LM Studio · Ollama · HF · NAS", "Reverse-identify any local file"],
      cta: { label: "Check Swarm Health →", nav: "swarm" },
      renderBody() {
        return `
          ${DIAGRAMS["cross-seed"]}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>Dry-Run Scan Your Machine (Auto-Discover)</h3></div>
            <p class="muted"><code>openface cross-seed</code> pre-filters files by exact byte size before hashing, so scanning multi-TB drives takes seconds. Start with a read-only scan to see what matches:</p>
            ${renderCmdBlock(
              "openface cross-seed --auto",
              "Scanning HF Hub, LM Studio, Ollama, ComfyUI, ModelScope...\n✓ Matched 4 verified OpenFace archives (142.8 GB) — 0 bytes copied"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>Start Cross-Seeding (0 Extra Storage)</h3></div>
            <p class="muted">Choose foreground seeding or register matches into the persistent background daemon. On Windows without Developer Mode, OpenFace automatically falls back to same-volume hardlinks — still 0 extra disk!</p>
            ${renderTabGroup("cs-mode", [
              {
                id: "daemon",
                label: "Background Daemon (Recommended)",
                html: renderCmdBlock(
                  "openface cross-seed --auto --daemon\nopenface seed on --autostart --max-upload 5MB",
                  "# Registers matches into ~/.openface/seed with a polite 5 MB/s upload cap"
                ),
              },
              {
                id: "custom",
                label: "Custom NAS / PirateFace / ModelScope Folder",
                html: renderCmdBlock(
                  "openface cross-seed --dir /mnt/nas/models --dir ~/pirateface-downloads --seed",
                  "# Pass --dir multiple times; original folders stay completely read-only"
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>Bonus: Identify Any Mystery Weight File on Disk</h3></div>
            <p class="muted">Found a stray <code>.safetensors</code> or <code>.gguf</code> file and forgot which repo or commit it came from? Hash it against OpenFace's verified catalog:</p>
            ${renderCmdBlock(
              "openface find ./model-00001-of-00004.safetensors",
              "✓ Matched: Qwen/Qwen4-35B-A3B @ rev (Ed25519 verified)"
            )}
          </div>
        `;
      },
    },
    {
      slug: "nas",
      category: "seeding",
      tag: "24/7 Seeder",
      time: "3 min",
      title: "Run a 24/7 Seeder on PC, Mac, Windows, or Homelab NAS",
      summary: "Dedicate spare disk space (even 50 GB saves slices of 1 TB frontier models!) and monitor your live uploads on your private openface.local dashboard.",
      highlights: ["Private 127.0.0.1:9090 UI", "14-day chart & milestones", "Unraid · CasaOS · TrueNAS · Docker"],
      cta: { label: "Simulate Your Storage Impact →", nav: "swarm" },
      renderBody() {
        return `
          ${DIAGRAMS.nas}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>Start an Autonomous Seeder with Your Storage Budget</h3></div>
            <p class="muted"><code>openface-seeder</code> automatically adopts the most endangered Tier-0 models (or piece-aligned slices of multi-TB archives) up to your exact byte budget, and never evicts <code>RESCUED</code> archives.</p>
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
  -e OPENFACE_METRICS_ADDR=0.0.0.0:9090 \\
  ghcr.io/openface-ai/openface-seeder:latest`,
                  "# Dashboard immediately available at http://127.0.0.1:9090 (local only!)"
                ),
              },
              {
                id: "desktop",
                label: "macOS / Linux / Windows PC",
                html: renderCmdBlock(
`# 1. Seed models you pull or cross-seed in the background on login:
openface seed on --autostart --max-upload 5MB

# 2. Or run the full autonomous budget seeder with local dashboard:
openface-seeder --budget 200GB --data-dir ~/openface-seeder --metrics-addr 127.0.0.1:9090`,
                  "# Windows supports --autostart natively via your Startup folder"
                ),
              },
              {
                id: "nas-kits",
                label: "Unraid · CasaOS · TrueNAS",
                html: renderCmdBlock(
`# Ready-to-import templates live in deploy/nas/ on GitHub:
# - Unraid:   deploy/nas/unraid-openface-seeder.xml
# - CasaOS:   deploy/nas/casaos-docker-compose.yml
# - TrueNAS:  deploy/nas/docker-compose.nas.yml

git clone https://github.com/openface-ai/openface.git
cd openface/deploy/nas && docker compose -f docker-compose.nas.yml up -d`
                ),
              },
            ])}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>Inspect Your Impact Anytime (Browser or Terminal)</h3></div>
            <p class="muted">Zero accounts, zero central telemetry. Your upload history, 14-day bar chart, and 9 local milestones stay 100% on your disk — check them in your browser at <code>http://127.0.0.1:9090</code> or in the terminal:</p>
            ${renderCmdBlock(
              "openface status\nopenface status --markdown   # copyable impact card for Reddit/X/GitHub",
              "OpenFace Local Seeder · 482.1 GB / 500 GB · 1.42 TB uploaded · 6/9 milestones unlocked"
            )}
          </div>
        `;
      },
    },
    {
      slug: "ollama",
      category: "python",
      tag: "Local Runners",
      time: "2 min",
      title: "Run OpenFace Models with Ollama & llama.cpp",
      summary: "Pull just the single GGUF quant that fits your GPU or Mac RAM over P2P, verify its SHA-256, and load it into Ollama or llama.cpp offline.",
      highlights: ["Pick 1 quant (e.g. Q4_K_M)", "Zero wasted bandwidth", "Works 100% offline"],
      cta: { label: "Browse GGUF Quants →", nav: "models", format: "gguf" },
      renderBody() {
        return `
          ${DIAGRAMS.ollama}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>Download Only Your Target GGUF File</h3></div>
            <p class="muted">GGUF repos often bundle 15–30 quants totaling 100–900 GB. Use <code>--include</code> to pull only the quant you want (for example, <code>Q4_K_M</code>):</p>
            ${renderCmdBlock(
              'openface pull unsloth/Qwen4-35B-A3B-GGUF --p2p --include "*Q4_K_M*.gguf" --out ./qwen4-q4',
              "# Verifies Ed25519 manifest + exact file SHA-256 before finishing"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>Load Into Ollama or Run Directly in <code>llama.cpp</code></h3></div>
            ${renderTabGroup("runner-choice", [
              {
                id: "ollama",
                label: "Ollama",
                html: renderCmdBlock(
`# Point a 1-line Modelfile at your verified .gguf file:
printf 'FROM ./qwen4-q4/Qwen4-35B-A3B-Q4_K_M.gguf\\n' > Modelfile
ollama create qwen4-openface -f Modelfile
ollama run qwen4-openface`
                ),
              },
              {
                id: "llamacpp",
                label: "llama.cpp",
                html: renderCmdBlock(
`llama-cli -m ./qwen4-q4/Qwen4-35B-A3B-Q4_K_M.gguf -cnv -ngl 99
# Or start an OpenAI-compatible local server:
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
      tag: "Security & Trust",
      time: "3 min",
      title: "Verify Signatures, Audit Weights & Pull Without DNS",
      summary: "How OpenFace protects you against tampered weights, malicious .py/Pickle repos, gateway compromises, and upstream deletions.",
      highlights: ["Pinned Ed25519 v2 keys", "Multi-witness co-signing", "Serverless BEP-44 DHT"],
      cta: { label: "Inspect Official Models →", nav: "models", official: "1" },
      renderBody() {
        return `
          ${DIAGRAMS.verify}

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">1</span><h3>Read the Trust Signals Before You Download</h3></div>
            <div class="guide-env-grid">
              <div class="guide-env-card"><code>Official Org ✓</code><span>Publisher matches our curated upstream lab allowlist (ranked first in search)</span></div>
              <div class="guide-env-card"><code>SafeTensors / GGUF</code><span>Pure tensor weights — no executable Pickle bytecode</span></div>
              <div class="guide-env-card"><code>.py / Pickle Warning</code><span>Explicitly flagged whenever custom Python code or <code>.bin/.pkl/.pt</code> files exist</span></div>
            </div>
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">2</span><h3>Pull Strictly Over Mainline DHT (Even If Every Domain Goes Dark)</h3></div>
            <p class="muted">Every indexed archive publishes an Ed25519-signed BEP-44 mutable pointer into Mainline BitTorrent DHT. If clearnet gateways ever go unreachable, <code>openface pull</code> falls back automatically — or force pure serverless mode with <code>--dht</code>:</p>
            ${renderCmdBlock(
              "openface pull Qwen/Qwen3-0.6B-FP8 --dht --p2p",
              "✓ Resolved signed BEP-44 DHT record (pinned Ed25519 witness) · zero HTTP/DNS calls"
            )}
          </div>

          <div class="guide-step">
            <div class="guide-step-head"><span class="guide-step-num">3</span><h3>Independently Verify or Co-Sign Any Archive</h3></div>
            <p class="muted">Anyone can verify a local download against its signed manifest, or run an independent witness to re-hash directly from Hugging Face and append a second Ed25519 v2 co-signature:</p>
            ${renderCmdBlock(
`# Verify an existing downloaded directory against its signed manifest:
openface verify --manifest ./openface.manifest.v1.json --dir ./Qwen--Qwen3-0.6B-FP8

# Independently re-hash upstream bytes zero-disk and co-sign (for witnesses):
openface co-sign --repo Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key ./witness.key --witness-id my-lab`
            )}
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
          <button type="button" class="copy-btn" data-copy="${esc(cmd)}">Copy</button>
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
    return g ? g.title : "";
  }

  function renderHub(root) {
    const pills = GUIDE_CATEGORIES.map((cat) => `
      <button type="button" class="quick-pill${activeCategory === cat.id ? " active" : ""}" data-guide-cat="${esc(cat.id)}">${esc(cat.label)}</button>
    `).join("");

    const filtered = activeCategory === "all"
      ? GUIDES
      : GUIDES.filter((g) => g.category === activeCategory);

    const cards = filtered.map((g, idx) => `
      <article class="guide-card" tabindex="0" role="button" data-open-guide="${esc(g.slug)}">
        <div class="guide-card-top">
          <span class="guide-badge">${esc(g.tag)}</span>
          <span class="guide-time">${esc(g.time)} read</span>
        </div>
        <h3>${esc(g.title)}</h3>
        <p class="muted">${esc(g.summary)}</p>
        <div class="guide-chips">
          ${g.highlights.map((h) => `<span class="guide-chip">${esc(h)}</span>`).join("")}
        </div>
        <div class="guide-card-foot">
          <span class="guide-open-link">Read guide →</span>
        </div>
      </article>
    `).join("");

    root.innerHTML = `
      <div class="page-head">
        <div>
          <span class="section-kicker">Guides &amp; Walkthroughs</span>
          <h1>Practical OpenFace Guides</h1>
          <p class="muted">Short, copy-ready visual guides for downloading models, plugging into Python &amp; Ollama, cross-seeding existing disks, and running 24/7 nodes.</p>
        </div>
      </div>

      <div class="guide-filter-row" role="tablist" aria-label="Filter guides by topic">
        ${pills}
      </div>

      <div class="guide-grid">
        ${cards}
      </div>

      <div class="panel guide-help-banner">
        <div>
          <strong>Need the full CLI reference or self-hosting manual?</strong>
          <p class="muted" style="margin:4px 0 0;">Every OpenFace component is MIT-licensed with complete docs in English and 简体中文 on GitHub.</p>
        </div>
        <div class="guide-help-actions">
          <a class="btn-outline" href="https://github.com/openface-ai/openface/blob/main/docs/NODE_OPERATOR_GUIDE.md" target="_blank" rel="noopener">Node Operator Docs ↗</a>
          <a class="btn-outline" href="https://github.com/openface-ai/openface/blob/main/spec/CANONICAL_PACKING.md" target="_blank" rel="noopener">Packing Spec ↗</a>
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
      ctaBtn = `<button type="button" class="btn-primary" data-guide-cta-nav="${esc(guide.cta.nav)}" ${extraAttrs}>${esc(guide.cta.label)}</button>`;
    }

    root.innerHTML = `
      <div class="guide-detail-wrap">
        <div class="guide-breadcrumb">
          <button type="button" class="btn-outline btn-sm" data-open-guide="">← All Guides</button>
          <button type="button" class="copy-inline" data-copy="${esc(shareURL)}">Copy guide link</button>
        </div>

        <header class="guide-detail-head">
          <div class="guide-card-top">
            <span class="guide-badge">${esc(guide.tag)}</span>
            <span class="guide-time">${esc(guide.time)} read</span>
          </div>
          <h1>${esc(guide.title)}</h1>
          <p class="guide-detail-lead">${esc(guide.summary)}</p>
        </header>

        <div class="guide-detail-body">
          ${guide.renderBody()}
        </div>

        <div class="guide-detail-cta">
          <div class="guide-pager">
            ${prev ? `<button type="button" class="btn-outline" data-open-guide="${esc(prev.slug)}">← ${esc(prev.title)}</button>` : `<span></span>`}
            ${next ? `<button type="button" class="btn-outline" data-open-guide="${esc(next.slug)}">${esc(next.title)} →</button>` : `<span></span>`}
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
