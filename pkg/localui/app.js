(function () {
  "use strict";

  const CSRF = document.querySelector('meta[name="openface-csrf"]')?.content || "";
  const $ = (sel) => document.querySelector(sel);
  const $$ = (sel) => Array.from(document.querySelectorAll(sel));

  const PAGE_LIMIT = 18;
  const GIB = 1024 * 1024 * 1024;
  const MIB = 1024 * 1024;

  const state = {
    q: "",
    repoType: "", // "", "model", "dataset"
    official: true,
    gguf: false,
    tier0: false,
    rescued: false,
    fitsOnly: false,
    offset: 0,
    total: 0,
    items: [],
    selectedRepo: null,
    modalSeq: 0,
    lastModalFocus: null,
    jobs: [],
    scanning: false,
    scanPollTimer: null,
    autostartTouched: false,
    seedControlsTouched: false,
    seedBudget: "500GB",
    seedPaused: false,
    seedConfig: {},
    localStatus: {},
    daemonRunning: false,
    catalogAPI: "https://openface.co",
    offlineMode: false,
    offlineCache: false,
    cacheFetchedAt: "",
    appVersion: "",
    latestUpdateVer: "",

    // Hardware fit state
    vramMode: "auto", // "auto" or "8"|"16"|"24"|"32"|"64"|"128"
    systemMemGB: 0,
    recommendedBucketGB: 16,
    installedRunners: [],

    // My Models & Run Locally state
    localModels: [],
    modelSourceFilter: "all",
    runProcesses: [],
    runTargetModel: null,
    rmTargetModel: null,

    // NAT & Impact Card state
    natStatus: null,
    natRetryTimer: null,
    logoDataURL: "",
  };

  // --- Safe DOM Builders (zero innerHTML XSS) ---

  function clearEl(node) {
    if (!node) return;
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function el(tag, attrs, ...children) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (v === undefined || v === null || v === false) continue;
        if (k === "class") {
          node.className = String(v);
        } else if (k === "text") {
          node.textContent = String(v);
        } else if (k === "style" && typeof v === "object") {
          Object.assign(node.style, v);
        } else if (k === "dataset" && typeof v === "object") {
          for (const [dk, dv] of Object.entries(v)) {
            if (dv !== undefined && dv !== null) node.dataset[dk] = String(dv);
          }
        } else if (k.startsWith("on") && typeof v === "function") {
          node.addEventListener(k.slice(2).toLowerCase(), v);
        } else if (v === true) {
          node.setAttribute(k, "");
        } else {
          node.setAttribute(k, String(v));
        }
      }
    }
    for (const child of children) {
      appendChildSafe(node, child);
    }
    return node;
  }

  function appendChildSafe(parent, child) {
    if (child === null || child === undefined || child === false) return;
    if (Array.isArray(child)) {
      for (const item of child) appendChildSafe(parent, item);
      return;
    }
    if (child instanceof Node) {
      parent.appendChild(child);
      return;
    }
    parent.appendChild(document.createTextNode(String(child)));
  }

  function xmlEsc(s) {
    return String(s ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&apos;");
  }

  function fmtBytes(n) {
    const v = Number(n) || 0;
    if (v <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(Math.floor(Math.log(v) / Math.log(1000)), units.length - 1);
    return `${(v / Math.pow(1000, i)).toFixed(i >= 3 ? 2 : i >= 1 ? 1 : 0)} ${units[i]}`;
  }

  function fmtGiB(n) {
    const v = Number(n) || 0;
    if (v <= 0) return "0 GB";
    const gb = v / GIB;
    return gb >= 10 ? `${gb.toFixed(1)} GB` : `${gb.toFixed(2)} GB`;
  }

  function fmtRate(bps) {
    const v = Number(bps) || 0;
    if (v <= 0) return "0 B/s";
    return `${fmtBytes(v)}/s`;
  }

  function toast(msg) {
    const t = $("#toast");
    if (!t) return;
    t.textContent = String(msg ?? "");
    t.classList.add("show");
    clearTimeout(window.__uiToast);
    window.__uiToast = setTimeout(() => t.classList.remove("show"), 2800);
  }

  async function copyText(text, label = "Copied to clipboard") {
    const val = String(text ?? "");
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === "function" && window.isSecureContext) {
        await navigator.clipboard.writeText(val);
        toast(label);
        return;
      }
    } catch {}
    try {
      const ta = document.createElement("textarea");
      ta.value = val;
      ta.setAttribute("readonly", "");
      ta.style.position = "fixed";
      ta.style.top = "-9999px";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.focus();
      ta.select();
      const ok = document.execCommand && document.execCommand("copy");
      document.body.removeChild(ta);
      if (ok) {
        toast(label);
        return;
      }
    } catch {}
    toast("Copy failed — select manually");
  }

  async function apiGet(path) {
    const res = await fetch(path, { credentials: "same-origin" });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const err = new Error(data.error || `HTTP ${res.status}`);
      err.status = res.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  async function apiPost(path, body) {
    const res = await fetch(path, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        "X-OpenFace-Token": CSRF,
      },
      body: JSON.stringify(body || {}),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const err = new Error(data.error || `HTTP ${res.status}`);
      err.status = res.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  // --- Hardware Fit Calculations (matches pkg/hwfit exact formulas) ---

  function activeVRAMGB() {
    if (state.vramMode === "auto") {
      return state.recommendedBucketGB || 16;
    }
    const n = parseInt(state.vramMode, 10);
    return Number.isFinite(n) && n > 0 ? n : (state.recommendedBucketGB || 16);
  }

  function estimateMemoryBytes(weightBytes) {
    const w = Number(weightBytes) || 0;
    if (w <= 0) return 0;
    const overhead = Math.max(Math.floor((w * 18) / 100), 512 * MIB);
    return w + overhead;
  }

  function classifyFit(weightBytes, vramGB) {
    if (!vramGB || vramGB <= 0) return { level: "wont_fit", label: "Too large", badgeClass: "badge-danger" };
    const est = estimateMemoryBytes(weightBytes);
    if (est <= 0) return { level: "comfortable", label: "Fits comfortably", badgeClass: "badge-safe" };
    const vramBytes = vramGB * GIB;
    if (est <= vramBytes * 0.82) return { level: "comfortable", label: "Fits comfortably", badgeClass: "badge-safe", estBytes: est };
    if (est <= vramBytes * 0.98) return { level: "tight", label: "Tight fit", badgeClass: "badge-warn", estBytes: est };
    return { level: "wont_fit", label: "Too large", badgeClass: "badge-danger", estBytes: est };
  }

  function cardFitWeightBytes(entry, vramGB = activeVRAMGB()) {
    const minQuant = Number(entry?.min_quant_bytes) || 0;
    if (minQuant > 0) return minQuant;
    const m = entry?.manifest || {};
    const files = Array.isArray(m.files) ? m.files : [];
    if (files.length > 0) {
      const ggufs = files.filter((f) => {
        const p = String(f.path || "").toLowerCase();
        return p.endsWith(".gguf") && !isMMProjPath(p) && !isAuxiliaryGGUFPath(p);
      });
      if (ggufs.length > 0) {
        const mmprojs = findMMProjFiles(files);
        const splitTotals = new Map();
        let minGGUF = Infinity;
        let minDir = null;
        for (const f of ggufs) {
          const p = String(f.path || "");
          const norm = p.replace(/\\/g, "/");
          const dir = norm.includes("/") ? norm.slice(0, norm.lastIndexOf("/")) : "";
          const match = p.match(/^(.+)-(\d{4,5})-of-(\d{4,5})\.gguf$/i);
          if (match) {
            const key = match[1].toLowerCase();
            if (!splitTotals.has(key)) splitTotals.set(key, { total: 0, dir });
            splitTotals.get(key).total += Number(f.size_bytes) || 0;
          } else {
            const sz = Number(f.size_bytes) || 0;
            if (sz > 0 && sz < minGGUF) {
              minGGUF = sz;
              minDir = dir;
            }
          }
        }
        for (const g of splitTotals.values()) {
          if (g.total > 0 && g.total < minGGUF) {
            minGGUF = g.total;
            minDir = g.dir;
          }
        }
        if (Number.isFinite(minGGUF) && minGGUF > 0) {
          const mmproj = selectBestMMProj(mmprojs, minDir, minGGUF, vramGB);
          const mmSize = mmproj ? mmproj.size_bytes : 0;
          return minGGUF + mmSize;
        }
      }
    }
    return Number(m.total_size_bytes) || Number(entry?.total_size_bytes) || 0;
  }

  function isMMProjPath(p) {
    const s = String(p || "").replace(/\\/g, "/").toLowerCase();
    if (!s.endsWith(".gguf")) return false;
    const base = s.split("/").pop() || "";
    return base.includes("mmproj");
  }

  function isAuxiliaryGGUFPath(p) {
    const s = String(p || "").replace(/\\/g, "/").replace(/^\/+/, "").toLowerCase();
    if (!s.endsWith(".gguf")) return false;
    const parts = s.split("/");
    for (let i = 0; i < parts.length - 1; i++) {
      const seg = parts[i];
      if (seg === "mtp" || seg === "draft" || seg === "imatrix" || seg === "control_vector" || seg === "control-vector" || seg === "control_vectors" || seg === "control-vectors") {
        return true;
      }
    }
    const base = parts[parts.length - 1] || "";
    if (
      base.startsWith("imatrix") ||
      base.startsWith("mtp-") ||
      base.startsWith("mtp_") ||
      base.startsWith("dflash-") ||
      base.startsWith("dflash_") ||
      base.startsWith("draft-") ||
      base.startsWith("draft_") ||
      base.startsWith("control-vector") ||
      base.startsWith("control_vector") ||
      base.startsWith("vocab-") ||
      base.startsWith("vocab_")
    ) {
      return true;
    }
    const stem = base.slice(0, -5);
    if (
      stem.includes("-control-vector") ||
      stem.includes("_control_vector") ||
      stem.includes("-control_vector") ||
      stem.includes("_control-vector") ||
      stem.includes("vocab-only") ||
      stem.includes("vocab_only") ||
      stem.endsWith("-vocab") ||
      stem.endsWith("_vocab")
    ) {
      return true;
    }
    if (stem.endsWith("-imatrix") || stem.endsWith("_imatrix") || stem.endsWith(".imatrix")) {
      const upper = stem.toUpperCase();
      const hasQuant = /(?:^|[-_./ ()])(IQ[1-4]_[A-Z0-9]+|Q[2-8]_[A-Z0-9_]+|TQ[1-2]_[A-Z0-9]+|UD-[A-Z0-9_]+|MXFP4(?:_MOE)?|NVFP4)(?:$|[-_./ ()])/.test(upper);
      if (!hasQuant) return true;
    }
    return false;
  }

  function isTokenDelim(ch) {
    return ch === "-" || ch === "_" || ch === "." || ch === "/" || ch === " " || ch === "(" || ch === ")";
  }

  function hasBoundaryToken(upper, token) {
    if (!upper || !token) return false;
    let start = 0;
    while (true) {
      const idx = upper.indexOf(token, start);
      if (idx < 0) return false;
      const end = idx + token.length;
      const leftOK = idx === 0 || isTokenDelim(upper[idx - 1]);
      const rightOK = end === upper.length || isTokenDelim(upper[end]);
      if (leftOK && rightOK) return true;
      start = idx + 1;
    }
  }

  function mmprojQualityRank(p) {
    const norm = String(p || "").replace(/\\/g, "/");
    const baseName = norm.split("/").pop() || "";
    const dotIdx = baseName.lastIndexOf(".");
    const stem = (dotIdx > 0 ? baseName.slice(0, dotIdx) : baseName).toUpperCase();
    if (hasBoundaryToken(stem, "F16") || hasBoundaryToken(stem, "FP16")) return 100;
    if (hasBoundaryToken(stem, "BF16")) return 95;
    if (hasBoundaryToken(stem, "Q8_0")) return 85;
    if (hasBoundaryToken(stem, "F32") || hasBoundaryToken(stem, "FP32")) return 70;
    if (hasBoundaryToken(stem, "Q6_K")) return 60;
    if (hasBoundaryToken(stem, "Q5_K_M") || hasBoundaryToken(stem, "Q5_K")) return 50;
    if (hasBoundaryToken(stem, "Q4_K_M") || hasBoundaryToken(stem, "Q4_K") || hasBoundaryToken(stem, "Q4_0")) return 40;
    return 75;
  }

  function findMMProjFiles(files) {
    const seen = new Set();
    const out = [];
    for (const f of Array.isArray(files) ? files : []) {
      const p = String(f?.path || "");
      if (!isMMProjPath(p)) continue;
      const key = p.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      const norm = p.replace(/\\/g, "/");
      const dir = norm.includes("/") ? norm.slice(0, norm.lastIndexOf("/")) : "";
      out.push({
        path: p,
        base: norm.split("/").pop() || p,
        dir,
        size_bytes: Math.max(0, Number(f.size_bytes) || 0),
        rank: mmprojQualityRank(p),
      });
    }
    out.sort((a, b) => (b.rank - a.rank) || (a.size_bytes - b.size_bytes) || a.path.localeCompare(b.path));
    return out;
  }

  function selectBestMMProj(mmprojs, preferredDir, quantBytes, vramGB) {
    if (!Array.isArray(mmprojs) || !mmprojs.length) return null;
    const hasPreferredDir = preferredDir !== null && preferredDir !== undefined;
    const sameDir = hasPreferredDir ? mmprojs.filter((c) => c.dir === preferredDir) : [];
    const pool = sameDir.length ? sameDir : mmprojs;
    if (vramGB > 0) {
      for (const c of pool) {
        const fit = classifyFit((Number(quantBytes) || 0) + c.size_bytes, vramGB).level;
        if (fit === "comfortable") return c;
      }
      for (const c of pool) {
        const fit = classifyFit((Number(quantBytes) || 0) + c.size_bytes, vramGB).level;
        if (fit === "tight") return c;
      }
      // When every mmproj exceeds the VRAM budget (wont_fit), fall back to the smallest
      // projector to minimize memory pressure (parity with web/app.js and pkg/hwfit).
      let smallest = pool[0];
      for (let i = 1; i < pool.length; i++) {
        const c = pool[i];
        if (
          c.size_bytes < smallest.size_bytes ||
          (c.size_bytes === smallest.size_bytes && c.rank > smallest.rank) ||
          (c.size_bytes === smallest.size_bytes && c.rank === smallest.rank && c.path.localeCompare(smallest.path) < 0)
        ) {
          smallest = c;
        }
      }
      return smallest;
    }
    return pool[0];
  }

  function quantQualityRank(name) {
    const up = String(name || "").toUpperCase();
    const table = [
      ["BF16", 105], ["F16", 100], ["FP16", 100],
      ["UD-Q8_K_XL", 92], ["Q8_K_XL", 92], ["Q8_0", 90],
      ["UD-Q6_K_XL", 82], ["Q6_K_XL", 82], ["Q6_K_L", 82], ["Q6_K", 80],
      ["UD-Q5_K_XL", 74], ["Q5_K_XL", 74], ["Q5_K_L", 74], ["Q5_K_M", 70], ["Q5_K", 68], ["Q5_K_S", 66],
      ["UD-Q4_K_XL", 56], ["Q4_K_XL", 56], ["Q4_K_L", 56], ["Q4_K_M", 52], ["Q4_K", 50], ["Q4_K_S", 49],
      ["IQ4_NL", 47], ["IQ4_XS", 45], ["MXFP4", 44], ["Q4_0", 40],
      ["Q3_K_XL", 36], ["Q3_K_L", 36], ["Q3_K_M", 34], ["Q3_K_S", 31],
      ["Q2_K", 20],
    ];
    for (const [tok, rk] of table) {
      if (up.includes(tok)) return rk;
    }
    return 35;
  }

  function syncVRAMPickerUI() {
    const autoLabel = state.systemMemGB > 0
      ? `Auto (${state.recommendedBucketGB} GB)`
      : `Auto (${state.recommendedBucketGB} GB)`;
    $$('[data-vram="auto"]').forEach((b) => { b.textContent = autoLabel; });
    $$("[data-vram]").forEach((b) => {
      b.classList.toggle("active", b.dataset.vram === state.vramMode);
    });
    const sum = $("#hwfit-summary");
    if (sum) {
      const budget = activeVRAMGB();
      const sysTxt = state.systemMemGB > 0 ? `Detected ${state.systemMemGB} GB RAM · ` : "";
      sum.textContent = `${sysTxt}Target: ${budget} GB VRAM`;
    }
    $("#pill-fits-only")?.classList.toggle("active", state.fitsOnly);
  }

  async function loadHWFit() {
    try {
      const saved = localStorage.getItem("openface-local-vram") || "";
      if (saved && (saved === "auto" || ["8", "16", "24", "32", "64", "128"].includes(saved))) {
        state.vramMode = saved;
      }
    } catch {}
    try {
      const data = await apiGet("/api/hwfit");
      state.systemMemGB = Number(data.system_memory_gb) || 0;
      state.recommendedBucketGB = Number(data.recommended_bucket_gb) || 16;
      state.installedRunners = Array.isArray(data.installed_runners) ? data.installed_runners : [];
      syncVRAMPickerUI();
      renderRunnersSummary();
      renderCatalogGrid();
      if (state.selectedRepo) rebuildPullQuantOptions();
    } catch {
      syncVRAMPickerUI();
    }
  }

  // --- Theme & Navigation ---

  function applyPreferredTheme() {
    let saved = "";
    try { saved = localStorage.getItem("openface-local-theme") || ""; } catch {}
    if (saved === "light" || saved === "dark") {
      document.documentElement.setAttribute("data-theme", saved);
      return;
    }
    const prefersLight = window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches;
    document.documentElement.setAttribute("data-theme", prefersLight ? "light" : "dark");
  }

  function switchTab(tab) {
    $$(".tab-btn").forEach((b) => {
      const on = b.dataset.tab === tab;
      b.classList.toggle("active", on);
      b.setAttribute("aria-selected", String(on));
    });
    $$(".pane").forEach((p) => p.classList.toggle("active", p.id === `pane-${tab}`));
    if (tab === "seeder" || tab === "scan") {
      loadLocalStatus();
      if (tab === "seeder") loadNATStatus(false);
    }
    if (tab === "models") {
      loadLocalModels();
      loadRunStatus();
    }
  }

  // --- Offline Catalog Mode Banner (safe DOM only, zero innerHTML) ---

  function formatCacheTimestamp(raw) {
    const s = String(raw || "").trim();
    if (!s) return "";
    const d = new Date(s);
    if (Number.isNaN(d.getTime())) return s;
    return d.toISOString().replace("T", " ").replace(/:\d{2}\.\d+Z$/, " UTC");
  }

  function renderOfflineBanner() {
    const show = Boolean(state.offlineMode || state.offlineCache);
    let banner = $("#offline-catalog-banner");
    if (!show) {
      banner?.classList.add("hidden");
      return;
    }
    const shell = document.querySelector("main.shell");
    if (!shell) return;
    if (!banner) {
      banner = el("div", {
        class: "update-banner",
        id: "offline-catalog-banner",
        role: "status",
      });
      const updateBanner = $("#update-banner");
      if (updateBanner && updateBanner.parentNode === shell) {
        shell.insertBefore(banner, updateBanner.nextSibling);
      } else {
        shell.insertBefore(banner, shell.firstChild);
      }
    }
    clearEl(banner);
    banner.classList.remove("hidden");
    const ts = formatCacheTimestamp(state.cacheFetchedAt);
    const msg = ts
      ? `Offline Catalog Mode — browsing verified local snapshot (${ts}); search, verify, run, and seed still work offline.`
      : "Offline Catalog Mode — browsing verified local snapshot; search, verify, run, and seed still work offline.";
    banner.appendChild(
      el("div", { class: "update-banner-left" },
        el("span", { class: "badge badge-safe", text: "Offline Snapshot" }),
        el("span", { id: "offline-banner-text", text: msg })
      )
    );
  }

  // --- Discover & Catalog Grid ---

  function syncDiscoverPills() {
    $("#pill-models")?.classList.toggle("active", state.repoType === "model");
    $("#pill-datasets")?.classList.toggle("active", state.repoType === "dataset");
    $("#pill-official")?.classList.toggle("active", state.official);
    $("#pill-gguf")?.classList.toggle("active", state.gguf);
    $("#pill-tier0")?.classList.toggle("active", state.tier0);
    $("#pill-rescued")?.classList.toggle("active", state.rescued);
    $("#pill-fits-only")?.classList.toggle("active", state.fitsOnly);
  }

  function renderCatalogGrid() {
    const grid = $("#catalog-grid");
    const pager = $("#catalog-pager");
    if (!grid) return;
    clearEl(grid);

    const vramGB = activeVRAMGB();
    const visible = state.items
      .map((entry, idx) => ({ entry, idx }))
      .filter(({ entry }) => {
        if (!state.fitsOnly) return true;
        const m = entry.manifest || {};
        if (m.repo_type === "dataset") return false;
        const fitBytes = cardFitWeightBytes(entry);
        if (fitBytes <= 0) return false;
        const fit = classifyFit(fitBytes, vramGB);
        return fit.level !== "wont_fit";
      });

    if (!visible.length) {
      const emptyWrap = el("div", { class: "empty-state muted" },
        el("div", {
          text: state.fitsOnly
            ? `No models on this page fit within ${vramGB} GB VRAM. Try selecting a larger VRAM tier or disabling "Fits My Hardware".`
            : `No matching archives${state.official ? " under Official Orgs Only" : ""}. Try clearing a filter or searching another model.`,
        })
      );
      if (state.official && !state.fitsOnly) {
        emptyWrap.appendChild(el("button", { type: "button", class: "btn btn-primary btn-sm", id: "btn-search-all-pubs", text: "Search all publishers" }));
      }
      grid.appendChild(emptyWrap);
      if (!state.items.length) pager?.classList.add("hidden");
      return;
    }

    for (const { entry, idx } of visible) {
      const m = entry.manifest || {};
      const seeders = Number(entry.seeder_count) || 0;
      const badges = el("div", { style: { display: "flex", gap: "6px", flexWrap: "wrap" } });
      badges.appendChild(entry.verified_org
        ? el("span", { class: "badge badge-safe", text: "Official ✓" })
        : el("span", { class: "badge", text: "Community" }));
      if (m.repo_type === "dataset") {
        badges.appendChild(el("span", { class: "badge", text: "Dataset" }));
      }
      if (m.tier === 0) {
        badges.appendChild(el("span", { class: "badge badge-accent", text: "Tier 0" }));
      }
      if (entry.upstream_status === "deleted" || entry.upstream_status === "gated") {
        badges.appendChild(el("span", { class: "badge badge-safe", text: "Rescued" }));
      }
      const fitBytes = cardFitWeightBytes(entry);
      if (m.repo_type !== "dataset" && fitBytes > 0) {
        const fit = classifyFit(fitBytes, vramGB);
        const isQuantFit = Number(entry.min_quant_bytes) > 0 || fitBytes < (Number(m.total_size_bytes) || 0);
        badges.appendChild(el("span", {
          class: `badge ${fit.badgeClass}`,
          title: isQuantFit
            ? `Smallest GGUF quant (~${fmtGiB(fit.estBytes)} est. runtime) against ${vramGB} GB target`
            : `Estimated runtime footprint ~${fmtGiB(fit.estBytes)} against ${vramGB} GB target`,
          text: fit.label,
        }));
      }

      const peerTxt = seeders > 0 ? `${seeders} P2P ${seeders === 1 ? "seeder" : "seeders"}` : "WebSeed active";
      const card = el("article", { class: "card" },
        badges,
        el("div", { class: "card-title", text: m.repo_id || "" }),
        el("div", { class: "card-meta" },
          el("span", { text: fmtBytes(m.total_size_bytes) }),
          el("span", { text: "·" }),
          el("span", { text: peerTxt })
        ),
        el("div", { style: { marginTop: "auto", paddingTop: "8px", display: "flex", justifyContent: "flex-end" } },
          el("button", {
            type: "button",
            class: "btn btn-primary btn-sm",
            dataset: { openPull: String(idx) },
            text: "Download…",
          })
        )
      );
      grid.appendChild(card);
    }
  }

  async function searchCatalog() {
    const status = $("#catalog-status");
    const pager = $("#catalog-pager");
    if (status) status.textContent = "Searching verified OpenFace catalog…";
    const params = new URLSearchParams();
    params.set("status", "verified");
    params.set("limit", String(PAGE_LIMIT));
    if (state.offset > 0) params.set("offset", String(state.offset));
    if (state.q) params.set("q", state.q);
    if (state.repoType) params.set("type", state.repoType);
    if (state.official) params.set("official", "1");
    if (state.gguf) params.set("format", "gguf");
    if (state.tier0) params.set("tier", "0");
    if (state.rescued) params.set("health", "rescued");
    try {
      const data = await apiGet("/api/catalog/search?" + params.toString());
      state.offlineCache = Boolean(data.offline_cache);
      if (data.cache_fetched_at) state.cacheFetchedAt = String(data.cache_fetched_at);
      renderOfflineBanner();
      state.items = data.items || [];
      state.total = Number(data.total ?? state.items.length) || 0;
      const start = state.total > 0 ? state.offset + 1 : 0;
      const end = state.offset + state.items.length;
      if (status) {
        const suffix = state.offlineCache ? " (verified local snapshot)" : "";
        status.textContent = state.total > 0
          ? `Showing ${start}–${end} of ${state.total.toLocaleString()} hash-indexed archives${suffix}`
          : `0 matching hash-indexed archives${suffix}`;
      }
      renderCatalogGrid();
      if (pager) {
        const hasPrev = state.offset > 0;
        const hasNext = state.offset + state.items.length < state.total;
        pager.classList.toggle("hidden", !hasPrev && !hasNext);
        const curPage = Math.floor(state.offset / PAGE_LIMIT) + 1;
        const totalPages = Math.max(1, Math.ceil(state.total / PAGE_LIMIT));
        $("#catalog-page-info").textContent = `Page ${curPage} of ${totalPages}`;
        $("#btn-page-prev").disabled = !hasPrev;
        $("#btn-page-next").disabled = !hasNext;
      }
    } catch (err) {
      if (status) status.textContent = `Could not reach catalog: ${err.message}`;
      clearEl($("#catalog-grid"));
      pager?.classList.add("hidden");
    }
  }

  // --- Pull Modal: Hardware Fit, Auto-mmproj, Format Switcher & Exports ---

  function rebuildPullQuantOptions(preserveSelection = true) {
    const repo = state.selectedRepo;
    const sel = $("#pull-quant-select");
    if (!repo || !sel) return;

    const prevVal = preserveSelection ? sel.value : "";
    const files = repo.files || [];
    const vramGB = activeVRAMGB();
    const mmprojs = findMMProjFiles(files);
    const fallbackMMProj = selectBestMMProj(mmprojs, null, 0, vramGB);
    repo.mmprojs = mmprojs;
    repo.bestMMProj = fallbackMMProj;
    const includeMMProj = Boolean(mmprojs.length > 0 && $("#pull-mmproj")?.checked);

    const ggufs = files.filter((f) => {
      const p = String(f.path || "").toLowerCase();
      return p.endsWith(".gguf") && !isMMProjPath(p) && !isAuxiliaryGGUFPath(p);
    });

    clearEl(sel);
    const optionsList = [];
    const totalSize = Number(repo.total_size_bytes) || 0;
    const fullFit = classifyFit(totalSize, vramGB);
    const fullOpt = {
      value: "",
      sizeBytes: totalSize,
      rank: 100,
      fit: fullFit,
      mmproj: fallbackMMProj,
      label: files.length
        ? `Full repository (${files.length} files, ${fmtBytes(totalSize)}) · ${fullFit.label}`
        : `Full repository (${fmtBytes(totalSize)}) · ${fullFit.label}`,
      isGGUF: false,
    };
    optionsList.push(fullOpt);

    if (ggufs.length > 0) {
      const splitGroups = new Map();
      const singles = [];
      for (const f of ggufs) {
        const p = String(f.path || "");
        const match = p.match(/^(.+)-(\d{4,5})-of-(\d{4,5})\.gguf$/i);
        if (match) {
          const prefix = match[1];
          const key = prefix.toLowerCase();
          if (!splitGroups.has(key)) splitGroups.set(key, { prefix, count: 0, totalSize: 0 });
          const g = splitGroups.get(key);
          g.count += 1;
          g.totalSize += Number(f.size_bytes) || 0;
        } else {
          singles.push(f);
        }
      }
      repo.ggufOptionCount = singles.length + splitGroups.size;

      const ggufOpts = [];
      for (const f of singles) {
        const p = String(f.path || "");
        const norm = p.replace(/\\/g, "/");
        const base = norm.split("/").pop() || p;
        const dir = norm.includes("/") ? norm.slice(0, norm.lastIndexOf("/")) : "";
        const quantBytes = Math.max(0, Number(f.size_bytes) || 0);
        const mmproj = selectBestMMProj(mmprojs, dir, quantBytes, vramGB);
        const sz = quantBytes + (includeMMProj && mmproj ? mmproj.size_bytes : 0);
        const fit = classifyFit(sz, vramGB);
        ggufOpts.push({
          value: "exact:" + p,
          sizeBytes: sz,
          rank: quantQualityRank(base),
          fit,
          mmproj,
          baseLabel: `GGUF: ${base} (${fmtBytes(sz)})`,
          isGGUF: true,
        });
      }
      for (const g of splitGroups.values()) {
        const normPrefix = String(g.prefix || "").replace(/\\/g, "/");
        const base = normPrefix.split("/").pop() || g.prefix;
        const dir = normPrefix.includes("/") ? normPrefix.slice(0, normPrefix.lastIndexOf("/")) : "";
        const glob = g.prefix + "-*-of-*.gguf";
        const quantBytes = g.totalSize;
        const mmproj = selectBestMMProj(mmprojs, dir, quantBytes, vramGB);
        const sz = quantBytes + (includeMMProj && mmproj ? mmproj.size_bytes : 0);
        const fit = classifyFit(sz, vramGB);
        ggufOpts.push({
          value: "glob:" + glob,
          sizeBytes: sz,
          rank: quantQualityRank(base),
          fit,
          mmproj,
          baseLabel: `Split GGUF (${g.count} shards): ${base} (${fmtBytes(sz)})`,
          isGGUF: true,
        });
      }

      // Highest quality first, matching pkg/hwfit.RecommendForManifest.
      ggufOpts.sort((a, b) => b.rank - a.rank || b.sizeBytes - a.sizeBytes);
      let recOpt = ggufOpts.find((o) => o.fit.level === "comfortable") || ggufOpts.find((o) => o.fit.level === "tight") || null;
      repo.recommendedVal = recOpt ? recOpt.value : "";

      for (const o of ggufOpts) {
        const star = recOpt && o.value === recOpt.value ? "★ Recommended · " : "";
        o.label = `${star}${o.baseLabel} · ${o.fit.label}`;
        optionsList.push(o);
      }
    } else {
      repo.ggufOptionCount = 0;
      repo.recommendedVal = "";
    }

    repo.quantMetaByVal = new Map();
    for (const o of optionsList) {
      repo.quantMetaByVal.set(o.value, o);
      sel.appendChild(el("option", { value: o.value, text: o.label }));
    }

    if (preserveSelection && prevVal && repo.quantMetaByVal.has(prevVal)) {
      sel.value = prevVal;
    } else if (repo.recommendedVal) {
      sel.value = repo.recommendedVal;
    } else {
      sel.value = "";
    }

    const recNote = $("#pull-rec-note");
    if (recNote) {
      if (repo.recommendedVal) {
        const ro = repo.quantMetaByVal.get(repo.recommendedVal);
        recNote.textContent = `★ Recommended for ${vramGB} GB VRAM: ${ro ? ro.baseLabel : ""} (~${fmtGiB(ro?.fit?.estBytes || 0)} est.)`;
        recNote.classList.remove("hidden");
      } else {
        recNote.classList.add("hidden");
      }
    }

    syncPullModalOptions();
  }

  function renderPullVariants(currentRepoID, currentFormat, variants) {
    const bar = $("#pull-variants-bar");
    const list = $("#pull-variants-list");
    if (!bar || !list) return;
    clearEl(list);
    const items = Array.isArray(variants) ? variants : [];
    if (!items.length) {
      bar.classList.add("hidden");
      return;
    }

    // Show current repo pill first, followed by sibling formats.
    list.appendChild(el("button", {
      type: "button",
      class: "pill active",
      disabled: true,
      title: currentRepoID,
      text: `${currentFormat || "Current"} (current)`,
    }));

    for (const v of items.slice(0, 8)) {
      const label = `${v.format || "Variant"} · ${fmtBytes(v.total_size_bytes)}`;
      list.appendChild(el("button", {
        type: "button",
        class: "pill",
        title: `${v.repo_id} (${v.seeder_count || 0} seeders)`,
        dataset: {
          switchVariantRepo: v.repo_id,
          switchVariantType: v.repo_type || "model",
          switchVariantSubset: v.subset || "",
        },
        text: label,
      }));
    }
    bar.classList.remove("hidden");
  }

  function syncPullModalOptions() {
    const repo = state.selectedRepo;
    const hfChecked = Boolean($("#pull-hf-cache")?.checked);
    $("#pull-outdir-wrap")?.classList.toggle("hidden", hfChecked);

    const selVal = $("#pull-quant-select")?.value || "";
    const selectedMeta = repo && repo.quantMetaByVal ? repo.quantMetaByVal.get(selVal) : null;
    const fitBadge = $("#pull-fit-badge");
    if (fitBadge && repo && repo.quantMetaByVal) {
      if (selectedMeta && selectedMeta.fit && repo.repo_type !== "dataset") {
        fitBadge.className = `badge ${selectedMeta.fit.badgeClass}`;
        fitBadge.textContent = `${selectedMeta.fit.label} (~${fmtGiB(selectedMeta.fit.estBytes)} / ${activeVRAMGB()} GB)`;
        fitBadge.classList.remove("hidden");
      } else {
        fitBadge.classList.add("hidden");
      }
    }

    const activeMMProj = (selectedMeta && selectedMeta.mmproj) || (repo ? repo.bestMMProj : null);
    const mmWrap = $("#pull-mmproj-wrap");
    if (mmWrap) {
      mmWrap.classList.toggle("hidden", !activeMMProj);
      if (activeMMProj) {
        const mmBase = activeMMProj.base || String(activeMMProj.path || "").split("/").pop();
        const mmLabel = $("#pull-mmproj-label");
        if (mmLabel) {
          mmLabel.textContent = `Auto-include VLM vision projector: ${mmBase} (${fmtBytes(activeMMProj.size_bytes)})`;
        }
      }
    }

    const hasGGUF = Boolean(repo && repo.ggufOptionCount > 0);
    const multiGGUF = Boolean(repo && repo.ggufOptionCount > 1);
    const ollamaRow = $("#pull-ollama-row");
    const ollamaCb = $("#pull-ollama");
    const ollamaHint = $("#pull-ollama-hint");
    const ollamaNameWrap = $("#pull-ollama-name-wrap");
    const ollamaCacheNote = $("#pull-ollama-cache-note");

    ollamaRow?.classList.toggle("hidden", !hasGGUF);
    if (!hasGGUF) {
      if (ollamaCb) { ollamaCb.checked = false; ollamaCb.disabled = false; }
      ollamaRow?.classList.remove("disabled");
      ollamaHint?.classList.add("hidden");
      ollamaNameWrap?.classList.add("hidden");
      ollamaCacheNote?.classList.add("hidden");
      return;
    }

    const disableOllama = multiGGUF && selVal === "";
    if (ollamaCb) ollamaCb.disabled = disableOllama;
    ollamaRow?.classList.toggle("disabled", disableOllama);
    if (disableOllama) {
      if (ollamaCb) ollamaCb.checked = false;
      ollamaHint?.classList.remove("hidden");
    } else {
      ollamaHint?.classList.add("hidden");
    }

    const showOllamaExtras = Boolean(ollamaCb?.checked) && !disableOllama;
    ollamaNameWrap?.classList.toggle("hidden", !showOllamaExtras);
    ollamaCacheNote?.classList.toggle("hidden", !(showOllamaExtras && hfChecked));
  }

  async function openPullModalForRepo(repoType, repoID, subset, summaryEntry, triggerEl) {
    const seq = ++state.modalSeq;
    if (triggerEl) state.lastModalFocus = triggerEl;
    const totalBytes = Number(summaryEntry?.manifest?.total_size_bytes) || 0;
    const license = summaryEntry?.manifest?.license || "open weights";
    state.selectedRepo = {
      repo_id: repoID,
      repo_type: repoType || "model",
      subset: subset || "",
      total_size_bytes: totalBytes,
      files: [],
      ggufOptionCount: 0,
      bestMMProj: null,
      recommendedVal: "",
      quantMetaByVal: new Map(),
    };

    $("#pull-modal-title").textContent = repoID;
    $("#pull-modal-sub").textContent = totalBytes > 0
      ? `${fmtBytes(totalBytes)} · ${license} · loading file list…`
      : "Loading verified manifest…";
    $("#pull-out-dir").value = "";
    $("#pull-ollama-name").value = "";
    $("#pull-ollama").checked = false;
    $("#pull-lmstudio").checked = false;
    $("#pull-comfyui").checked = false;
    $("#pull-mmproj").checked = true;
    $("#pull-variants-bar")?.classList.add("hidden");
    $("#pull-mmproj-wrap")?.classList.add("hidden");

    rebuildPullQuantOptions(false);
    $("#pull-modal-backdrop").classList.add("open");
    $("#pull-quant-select")?.focus();

    try {
      let urlPath = `/api/catalog/repo?type=${encodeURIComponent(repoType || "model")}&repo=${encodeURIComponent(repoID)}`;
      if (subset) urlPath += `&subset=${encodeURIComponent(subset)}`;
      const full = await apiGet(urlPath);
      if (seq !== state.modalSeq) return;
      if (full.offline_cache) {
        state.offlineCache = true;
        if (full.cache_fetched_at) state.cacheFetchedAt = String(full.cache_fetched_at);
        renderOfflineBanner();
      }
      const m = full.manifest || {};
      const files = Array.isArray(m.files) ? m.files : [];
      state.selectedRepo.files = files;
      state.selectedRepo.total_size_bytes = Number(m.total_size_bytes) || totalBytes;
      if (m.subset && !state.selectedRepo.subset) {
        state.selectedRepo.subset = m.subset;
      }
      $("#pull-modal-sub").textContent = `${fmtBytes(state.selectedRepo.total_size_bytes)} · ${files.length} files · Ed25519 verified`;

      const curFmt = inferFormatLabel(m);
      renderPullVariants(m.repo_id || repoID, curFmt, full.variants || []);
      rebuildPullQuantOptions(false);
    } catch {
      if (seq !== state.modalSeq) return;
      $("#pull-modal-sub").textContent = `${fmtBytes(totalBytes)} · Ed25519 verified`;
      syncPullModalOptions();
    }
  }

  function inferFormatLabel(m) {
    const id = String(m?.repo_id || "").toUpperCase();
    const files = Array.isArray(m?.files) ? m.files : [];
    if (files.some((f) => String(f.path || "").toLowerCase().endsWith(".gguf")) || id.includes("GGUF")) return "GGUF";
    if (id.startsWith("MLX-COMMUNITY/") || id.includes("MLX")) return "MLX";
    if (id.includes("NVFP4")) return "NVFP4";
    if (id.includes("FP8")) return "FP8";
    if (id.includes("BF16")) return "BF16";
    return m?.repo_type === "dataset" ? "Dataset" : "Safetensors";
  }

  function openPullModal(idx, triggerEl) {
    const entry = state.items[idx];
    if (!entry || !entry.manifest) return;
    const m = entry.manifest;
    openPullModalForRepo(m.repo_type || "model", m.repo_id, m.subset || "", entry, triggerEl || document.activeElement);
  }

  function closePullModal() {
    const backdrop = $("#pull-modal-backdrop");
    const wasOpen = backdrop && backdrop.classList.contains("open");
    state.modalSeq++;
    backdrop?.classList.remove("open");
    if (wasOpen && state.lastModalFocus && typeof state.lastModalFocus.focus === "function") {
      try { state.lastModalFocus.focus(); } catch {}
      state.lastModalFocus = null;
    }
  }

  async function startPull() {
    if (!state.selectedRepo) return;
    const rawSel = $("#pull-quant-select").value || "";
    let exactFile = "";
    let include = "";
    if (rawSel.startsWith("exact:")) exactFile = rawSel.slice(6);
    else if (rawSel.startsWith("glob:")) include = rawSel.slice(5);
    else if (rawSel) exactFile = rawSel;

    const hfCache = $("#pull-hf-cache").checked;
    const outDir = hfCache ? "" : ($("#pull-out-dir").value || "").trim();
    const ollama = $("#pull-ollama").checked && !$("#pull-ollama").disabled;
    const ollamaName = ollama ? ($("#pull-ollama-name").value || "").trim() : "";
    const selectedMeta = state.selectedRepo.quantMetaByVal ? state.selectedRepo.quantMetaByVal.get(rawSel) : null;
    const activeMMProj = (selectedMeta && selectedMeta.mmproj) || state.selectedRepo.bestMMProj || null;
    const includeMMProj = Boolean($("#pull-mmproj")?.checked);
    const mmprojFile = includeMMProj && activeMMProj ? activeMMProj.path : "";

    try {
      await apiPost("/api/jobs/pull", {
        repo_id: state.selectedRepo.repo_id,
        repo_type: state.selectedRepo.repo_type,
        subset: state.selectedRepo.subset || "",
        exact_file: exactFile,
        include,
        mmproj_file: mmprojFile,
        include_mmproj: includeMMProj,
        out_dir: outDir,
        p2p: $("#pull-p2p").checked,
        hf_cache: hfCache,
        seed: $("#pull-seed").checked,
        ollama,
        ollama_name: ollamaName,
        lmstudio: Boolean($("#pull-lmstudio")?.checked),
        comfyui: Boolean($("#pull-comfyui")?.checked),
      });
      closePullModal();
      toast(`Started download: ${state.selectedRepo.repo_id}`);
      loadJobs();
    } catch (err) {
      toast(`Download failed: ${err.message}`);
    }
  }

  // --- Active Jobs & Live P2P vs WebSeed Speed Split ---

  function parseJobProgress(job) {
    if (job.status === "completed") return { pct: 100, label: "Completed", detail: "100%", fillClass: "done" };
    if (job.status === "failed") return { pct: 100, label: "Failed", detail: job.error ? "Error" : "Failed", fillClass: "err" };
    if (job.status === "canceled") return { pct: 100, label: "Canceled", detail: "Canceled", fillClass: "warn" };
    const logs = job.logs || [];
    for (let i = logs.length - 1; i >= 0; i--) {
      const line = String(logs[i] || "");
      const p2p = line.match(/(\d+(?:\.\d+)?)%\s*\(([^)]+)\)(?:\s*\|\s*([^|]+))?(?:\s*\|\s*(.+))?/i);
      if (p2p) {
        const pct = Math.max(0, Math.min(100, parseFloat(p2p[1])));
        const rate = (p2p[3] || "").trim();
        const peers = (p2p[4] || "").trim();
        const parts = [p2p[2].trim(), rate, peers].filter(Boolean);
        return { pct, label: parts.join(" · "), detail: `${pct.toFixed(1)}%`, fillClass: "" };
      }
      const pctMatch = line.match(/(\d+(?:\.\d+)?)%/);
      const spdMatch = line.match(/(\d+(?:\.\d+)?\s*(?:[KMGT]i?B|B)\/s)/i);
      if (pctMatch) {
        const pct = Math.max(0, Math.min(100, parseFloat(pctMatch[1])));
        return { pct, label: spdMatch ? spdMatch[1] : "Downloading…", detail: `${pct.toFixed(1)}%`, fillClass: "" };
      }
      const fileFrac = line.match(/\[(\d+)\/(\d+)\]/);
      if (fileFrac) {
        const cur = Number(fileFrac[1]) || 0;
        const tot = Math.max(1, Number(fileFrac[2]) || 1);
        const pct = Math.max(0, Math.min(100, (cur / tot) * 100));
        return { pct, label: `File ${cur}/${tot}${spdMatch ? " · " + spdMatch[1] : ""}`, detail: `${Math.round(pct)}%`, fillClass: "" };
      }
    }
    return { pct: null, label: "Running…", detail: "working", fillClass: "indet" };
  }

  function formatJobSpeedSplit(j) {
    const p2p = Number(j.p2p_bps) || 0;
    const ws = Number(j.webseed_bps) || 0;
    const peers = Number(j.connected_peers) || 0;
    const resumed = Number(j.resumed_bytes) || 0;
    if (p2p <= 0 && ws <= 0 && peers <= 0 && resumed <= 0) return "";
    const parts = [];
    if (p2p > 0 || peers > 0) {
      parts.push(`P2P: ${fmtRate(p2p)} (${peers} ${peers === 1 ? "peer" : "peers"})`);
    }
    if (ws > 0 || p2p > 0) {
      parts.push(`WebSeed: ${fmtRate(ws)}`);
    }
    if (resumed > 0) {
      parts.push(`Resumed: ${fmtBytes(resumed)}`);
    }
    return parts.join(" · ");
  }

  function renderJobsInto(container, filterKinds = null) {
    if (!container) return;
    const jobs = filterKinds ? state.jobs.filter((j) => filterKinds.includes(j.kind)) : state.jobs;
    if (!jobs.length) {
      if (!container.dataset.empty) {
        clearEl(container);
        container.appendChild(el("p", {
          class: "muted",
          style: { margin: "10px 0 0", fontSize: "0.84rem" },
          text: "No local tasks started in this session yet.",
        }));
        container.dataset.empty = "1";
      }
      return;
    }
    if (container.dataset.empty) {
      clearEl(container);
      delete container.dataset.empty;
    }

    const wanted = new Set(jobs.map((j) => j.id));
    Array.from(container.children).forEach((child) => {
      if (!wanted.has(child.dataset.jobId)) child.remove();
    });

    jobs.forEach((j, idx) => {
      const badgeCls = j.status === "completed" ? "badge-safe" : j.status === "failed" ? "badge-danger" : j.status === "canceled" ? "badge-warn" : "badge-accent";
      const prog = parseJobProgress(j);
      const splitTxt = formatJobSpeedSplit(j);
      const logTail = (j.logs || []).slice(-24).join("\n") + (j.error ? `\nERROR: ${j.error}` : "");

      let node = container.querySelector(`.job-item[data-job-id="${CSS.escape(j.id)}"]`);
      if (!node) {
        node = el("div", { class: "job-item", dataset: { jobId: j.id } },
          el("div", { class: "job-head" },
            el("div", null,
              el("strong", { class: "job-title" }),
              " ",
              el("span", { class: "badge job-badge" })
            ),
            el("button", { type: "button", class: "btn btn-sm btn-danger job-cancel hidden" })
          ),
          el("div", { class: "job-progress" },
            el("div", { class: "job-progress-meta" },
              el("span", { class: "job-prog-lbl" }),
              el("span", { class: "job-prog-val" })
            ),
            el("div", { class: "job-split-bar hidden" }),
            el("div", { class: "job-progress-track" },
              el("div", { class: "job-progress-fill" })
            )
          ),
          el("pre", { class: "job-log" })
        );
        container.appendChild(node);
      }

      const expectedAt = container.children[idx];
      if (expectedAt !== node) container.insertBefore(node, expectedAt || null);

      const titleEl = node.querySelector(".job-title");
      if (titleEl.textContent !== j.title) titleEl.textContent = j.title;

      const badgeEl = node.querySelector(".job-badge");
      badgeEl.className = `badge job-badge ${badgeCls}`;
      if (badgeEl.textContent !== j.status) badgeEl.textContent = j.status;

      const cancelEl = node.querySelector(".job-cancel");
      if (j.status === "running") {
        cancelEl.classList.remove("hidden");
        cancelEl.dataset.cancelJob = j.id;
        cancelEl.textContent = "Cancel";
      } else {
        cancelEl.classList.add("hidden");
      }

      const progLbl = node.querySelector(".job-prog-lbl");
      const progVal = node.querySelector(".job-prog-val");
      const splitEl = node.querySelector(".job-split-bar");
      const progFill = node.querySelector(".job-progress-fill");
      if (progLbl.textContent !== prog.label) progLbl.textContent = prog.label;
      if (progVal.textContent !== prog.detail) progVal.textContent = prog.detail;
      if (splitTxt) {
        splitEl.classList.remove("hidden");
        if (splitEl.textContent !== splitTxt) splitEl.textContent = splitTxt;
      } else {
        splitEl.classList.add("hidden");
      }
      progFill.className = "job-progress-fill" + (prog.fillClass ? " " + prog.fillClass : "");
      progFill.style.width = prog.pct === null ? "38%" : `${prog.pct}%`;

      const pre = node.querySelector(".job-log");
      if (pre.textContent !== logTail) {
        const atBottom = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 28;
        const prevTop = pre.scrollTop;
        pre.textContent = logTail;
        if (atBottom) pre.scrollTop = pre.scrollHeight;
        else pre.scrollTop = prevTop;
      }
    });
  }

  async function loadJobs() {
    try {
      const data = await apiGet("/api/jobs");
      state.jobs = data.jobs || [];
      const running = state.jobs.filter((j) => j.status === "running").length;
      const summary = $("#jobs-summary");
      if (summary) {
        summary.textContent = state.jobs.length ? `${running} running · ${state.jobs.length} total` : "No jobs yet";
      }
      renderJobsInto($("#jobs-list-discover"));
      renderJobsInto($("#jobs-list-scan"), ["dedupe", "cross-seed"]);
      renderJobsInto($("#jobs-list-seeder"));
    } catch {}
  }

  // --- My Models Tab & Run Locally ---

  function renderRunnersSummary() {
    const runners = state.installedRunners || [];
    const cnt = $("#mm-runners-count");
    const list = $("#mm-runners-list");
    if (cnt) cnt.textContent = String(runners.length);
    if (list) {
      list.textContent = runners.length
        ? runners.map((r) => r.binary || r.kind).join(", ")
        : "Install llama.cpp, strata, koboldcpp, mlx-lm, ollama, vllm, or sglang";
    }
  }

  function sourceBadgeLabel(src) {
    switch (src) {
      case "openface": return { label: "OpenFace", cls: "badge-accent" };
      case "hf-cache": return { label: "HF Cache", cls: "badge" };
      case "ollama": return { label: "Ollama", cls: "badge" };
      case "lmstudio": return { label: "LM Studio", cls: "badge" };
      default: return { label: src || "Local", cls: "badge" };
    }
  }

  function renderLocalModelsList() {
    const box = $("#local-models-list");
    if (!box) return;
    clearEl(box);

    const filter = state.modelSourceFilter || "all";
    const rows = (state.localModels || []).filter((m) => {
      if (filter === "all") return true;
      if (filter === "seeding") return Boolean(m.seeding);
      return m.source === filter;
    });

    if (!rows.length) {
      box.appendChild(el("p", {
        class: "muted",
        style: { margin: "4px 0 0", fontSize: "0.84rem" },
        text: "No matching local models found. Download a model from Discover or click Refresh Models.",
      }));
      return;
    }

    for (const m of rows) {
      const srcInfo = sourceBadgeLabel(m.source);
      const head = el("div", { class: "archive-head" },
        el("strong", { class: "mono", style: { fontSize: "0.86rem", wordBreak: "break-word" }, text: m.repo_id || m.id }),
        el("span", { class: `badge ${srcInfo.cls}`, text: srcInfo.label })
      );
      if (m.verified) {
        head.appendChild(el("span", { class: "badge badge-safe", text: "Verified ✓" }));
      }
      if (m.seeding) {
        head.appendChild(el("span", {
          class: "badge badge-warn",
          title: (m.seed_registry_paths || []).join("\n") || "Actively backing an OpenFace seed",
          text: "SEEDING 🔒",
        }));
      }

      const ollamaCmd = `ollama run ${m.repo_id || m.id}`;
      const runControl = m.source === "ollama"
        ? el("button", {
            type: "button",
            class: "pill mono",
            dataset: { copyText: ollamaCmd },
            title: "Ollama manages this manifest directly — click to copy CLI command",
            text: ollamaCmd,
          })
        : el("button", {
            type: "button",
            class: "btn btn-sm btn-safe",
            dataset: { runModelId: m.id },
            text: "Run Locally",
          });

      const row = el("div", { class: "archive-row" },
        el("div", { class: "archive-main" },
          head,
          el("div", { class: "archive-path", title: m.path || "", text: `${m.path || ""} · ${m.file_count || 0} file(s)` })
        ),
        el("div", { class: "archive-right" },
          el("span", { class: "muted mono", style: { fontSize: "0.78rem" }, text: fmtBytes(m.size_bytes) }),
          runControl,
          el("button", {
            type: "button",
            class: "btn btn-sm btn-danger",
            dataset: { removeModelId: m.id },
            text: "Safe Remove",
          })
        )
      );
      box.appendChild(row);
    }
  }

  async function loadLocalModels() {
    try {
      const data = await apiGet("/api/models");
      state.localModels = Array.isArray(data.models) ? data.models : [];
      if (Array.isArray(data.installed_runners)) {
        state.installedRunners = data.installed_runners;
      }
      $("#mm-count").textContent = String(data.count || state.localModels.length);
      $("#mm-bytes").textContent = fmtBytes(data.total_bytes || 0);
      $("#mm-seeding").textContent = String(data.seeding_count || 0);
      renderRunnersSummary();
      renderLocalModelsList();
    } catch (err) {
      const box = $("#local-models-list");
      if (box) {
        clearEl(box);
        box.appendChild(el("p", { class: "muted", text: `Failed to scan local models: ${err.message}` }));
      }
    }
  }

  function renderRunProcesses() {
    const box = $("#run-processes-list");
    const sum = $("#run-status-summary");
    const stopAll = $("#btn-stop-all-runs");
    if (!box) return;
    clearEl(box);

    const procs = state.runProcesses || [];
    const active = procs.filter((p) => p.state === "running" || p.state === "starting").length;
    if (sum) sum.textContent = `${active} running · ${procs.length} tracked`;
    stopAll?.classList.toggle("hidden", active === 0);

    if (!procs.length) {
      box.appendChild(el("p", {
        class: "muted",
        style: { margin: "4px 0 0", fontSize: "0.84rem" },
        text: "No local inference servers running. Click Run Locally on any verified model below to launch on 127.0.0.1.",
      }));
      return;
    }

    for (const p of procs) {
      const stateCls = p.state === "running" ? "badge-safe" : p.state === "failed" ? "badge-danger" : "badge-warn";
      const headerLeft = el("div", { style: { display: "flex", alignItems: "center", gap: "8px", flexWrap: "wrap" } },
        el("strong", { class: "mono", text: p.repo_id || p.id }),
        el("span", { class: `badge ${stateCls}`, text: p.state || "unknown" }),
        el("span", { class: "badge badge-accent", text: p.runner || "auto" }),
        p.pid ? el("span", { class: "badge", text: `PID ${p.pid}` }) : null
      );

      const headerRight = el("div", { style: { display: "flex", gap: "6px", flexWrap: "wrap" } });
      if (p.endpoint_url && (p.endpoint_url.startsWith("http://127.0.0.1:") || p.endpoint_url.startsWith("http://[::1]:"))) {
        headerRight.appendChild(el("button", {
          type: "button",
          class: "btn btn-sm",
          dataset: { copyText: p.endpoint_url },
          text: p.endpoint_url,
        }));
      }
      if (p.state === "running" || p.state === "starting") {
        headerRight.appendChild(el("button", {
          type: "button",
          class: "btn btn-sm btn-danger",
          dataset: { stopRunId: p.id },
          text: "Stop",
        }));
      }

      const logsText = (Array.isArray(p.logs) ? p.logs.slice(-100) : []).join("\n") + (p.error ? `\nERROR: ${p.error}` : "");
      const card = el("div", { class: "job-item" },
        el("div", { class: "job-head" }, headerLeft, headerRight),
        p.mmproj_path ? el("div", { class: "muted mono", style: { fontSize: "0.73rem", marginTop: "4px" }, text: `mmproj: ${p.mmproj_path}` }) : null,
        el("pre", { class: "job-log", text: logsText || "(waiting for server output…)" })
      );
      box.appendChild(card);
    }
  }

  async function loadRunStatus() {
    try {
      const data = await apiGet("/api/run/status");
      state.runProcesses = Array.isArray(data.processes) ? data.processes : [];
      if (Array.isArray(data.installed_runners)) {
        state.installedRunners = data.installed_runners;
        renderRunnersSummary();
      }
      renderRunProcesses();
    } catch {}
  }

  function isWholeDirRunner(runner) {
    return runner === "vllm" || runner === "mlx_lm" || runner === "sglang";
  }

  function syncRunModalFields() {
    const quantField = $("#run-quant-field");
    if (!quantField) return;
    const runner = $("#run-runner-select")?.value || "auto";
    const quants = Array.isArray(state.runTargetModel?.local_quants) ? state.runTargetModel.local_quants : [];
    quantField.classList.toggle("hidden", quants.length === 0 || isWholeDirRunner(runner));
  }

  function openRunModal(model) {
    if (model?.source === "ollama") {
      const cmd = `ollama run ${model.repo_id || model.id}`;
      copyText(cmd, `Copied: ${cmd}`);
      return;
    }
    state.runTargetModel = model;
    $("#run-modal-title").textContent = `Run ${model.repo_id || model.id}`;
    $("#run-modal-sub").textContent = model.path || "";
    $("#run-runner-select").value = "auto";
    const quantField = $("#run-quant-field");
    const quantSelect = $("#run-quant-select");
    if (quantField && quantSelect) {
      clearEl(quantSelect);
      const quants = Array.isArray(model.local_quants) ? model.local_quants : [];
      if (quants.length > 0) {
        quantSelect.appendChild(el("option", { value: "", text: quants.length === 1 ? `Auto (${quants[0].label} · ${fmtBytes(quants[0].size_bytes)})` : "Auto (best fit on disk)" }));
        for (const q of quants) {
          const paths = Array.isArray(q.paths) && q.paths.length ? q.paths : (q.path ? [q.path] : []);
          if (!paths.length) continue;
          const label = `${q.label || q.path} (${fmtBytes(q.size_bytes || 0)}) · ${q.path || paths[0]}`;
          quantSelect.appendChild(el("option", { value: JSON.stringify(paths), text: label }));
        }
        quantSelect.value = quants.length === 1 && quantSelect.options.length > 1 ? quantSelect.options[1].value : "";
      }
    }
    syncRunModalFields();
    $("#run-port-input").value = "0";
    $("#run-ctx-input").value = "";
    $("#run-include-mmproj").checked = true;
    $("#run-allow-unsafe").checked = false;
    $("#run-unsafe-warning").classList.add("hidden");
    $("#run-modal-error").classList.add("hidden");
    $("#run-modal-backdrop").classList.add("open");
    $("#run-runner-select")?.focus();
  }

  function closeRunModal() {
    $("#run-modal-backdrop")?.classList.remove("open");
    state.runTargetModel = null;
  }

  async function launchRunLocally() {
    const model = state.runTargetModel;
    if (!model) return;
    const btn = $("#run-modal-go");
    const errBox = $("#run-modal-error");
    const unsafeBox = $("#run-unsafe-warning");
    errBox.classList.add("hidden");
    btn.disabled = true;
    try {
      const port = parseInt($("#run-port-input").value || "0", 10) || 0;
      const ctxSize = parseInt($("#run-ctx-input").value || "0", 10) || 0;
      const payload = {
        repo_id: model.repo_id,
        repo_type: "model",
        local_dir: model.path,
        runner: $("#run-runner-select").value || "auto",
        bind_host: "127.0.0.1",
        port,
        context_size: ctxSize,
        include_mmproj: Boolean($("#run-include-mmproj").checked),
        allow_unsafe_code: Boolean($("#run-allow-unsafe").checked),
      };
      const quantVal = ($("#run-quant-select")?.value || "").trim();
      if (quantVal && !isWholeDirRunner(payload.runner)) {
        try {
          const parsedPaths = JSON.parse(quantVal);
          if (Array.isArray(parsedPaths) && parsedPaths.length > 0) {
            payload.selected_paths = parsedPaths;
          }
        } catch {}
      }
      const proc = await apiPost("/api/run/start", payload);
      closeRunModal();
      toast(`Started ${proc.runner} at ${proc.endpoint_url || "127.0.0.1"}`);
      loadRunStatus();
    } catch (err) {
      if (err.data && err.data.requires_unsafe_opt_in) {
        $("#run-unsafe-reason").textContent = err.message;
        unsafeBox.classList.remove("hidden");
      } else {
        errBox.textContent = err.message;
        errBox.classList.remove("hidden");
      }
    } finally {
      btn.disabled = false;
    }
  }

  async function requestSafeRemoveModel(model, force = false) {
    if (!model) return;
    try {
      await apiPost("/api/models/remove", { id: model.id, path: model.path, force });
      $("#rm-modal-backdrop")?.classList.remove("open");
      state.rmTargetModel = null;
      toast(force ? `Force-removed ${model.repo_id}` : `Removed ${model.repo_id}`);
      loadLocalModels();
    } catch (err) {
      if (err.status === 409 && err.data && err.data.active_seed) {
        state.rmTargetModel = model;
        $("#rm-modal-sub").textContent = `${model.repo_id} · ${model.path}`;
        $("#rm-modal-msg").textContent = err.message;
        $("#rm-modal-backdrop").classList.add("open");
        return;
      }
      toast(`Remove failed: ${err.message}`);
    }
  }

  // --- Scan My PC, Verify File, Dedupe ---

  function syncScanControls(scanning, scanStatus, scanError) {
    state.scanning = Boolean(scanning);
    const btn = $("#btn-scan-pc");
    const cancelBtn = $("#btn-scan-cancel");
    const progWrap = $("#scan-progress-wrap");
    if (btn) btn.disabled = state.scanning;
    cancelBtn?.classList.toggle("hidden", !state.scanning);
    progWrap?.classList.toggle("hidden", !state.scanning);
    if (state.scanning) {
      $("#scan-status").textContent = scanStatus || "Scanning local model caches by size + SHA-256 (read-only, 0 bytes copied)…";
      if (!state.scanPollTimer) state.scanPollTimer = setInterval(loadLocalStatus, 1200);
    } else {
      if (state.scanPollTimer) {
        clearInterval(state.scanPollTimer);
        state.scanPollTimer = null;
      }
      if (scanError) $("#scan-status").textContent = `Scan failed: ${scanError}`;
      else if (scanStatus === "Scan canceled") $("#scan-status").textContent = "Local scan canceled. Click Scan My PC anytime to run again.";
    }
  }

  function renderScanSummary(sum) {
    const box = $("#scan-results");
    const seedBtn = $("#btn-seed-matched");
    if (!box) return;
    clearEl(box);
    if (!sum || !sum.result) {
      seedBtn?.classList.add("hidden");
      return;
    }
    const res = sum.result;
    const matches = res.matches || [];
    const discovered = sum.discovered_sources || [];
    if (!state.scanning) {
      $("#scan-status").textContent = `Scanned ${res.stats?.files_visited || 0} files across ${(sum.dirs_scanned || []).length} folder(s) → matched ${matches.length} verified archive(s) (${fmtBytes(res.stats?.matched_bytes || 0)}, 0 extra disk).`;
    }
    seedBtn?.classList.toggle("hidden", matches.length === 0);

    if (discovered.length) {
      const meta = el("div", { class: "card-meta" });
      for (const d of discovered) {
        meta.appendChild(el("span", { class: "badge badge-accent", text: `${d.label}: ${d.path}` }));
      }
      box.appendChild(el("div", { class: "panel" }, el("h2", { text: "Auto-Discovered Model Caches" }), meta));
    }

    if (matches.length) {
      const grid = el("div", { class: "grid-2" });
      for (const m of matches) {
        grid.appendChild(el("div", { class: "card" },
          el("div", { class: "card-title", text: `${m.repo_id || ""}${m.subset ? ` [${m.subset}]` : ""}` }),
          el("div", { class: "card-meta" },
            el("span", {
              class: "badge badge-safe",
              text: m.full_match ? "Full archive" : `${(m.covered_slice_ids || []).length} slice(s)`,
            }),
            el("span", { text: `${fmtBytes(m.matched_bytes)} · 0 bytes copied` })
          )
        ));
      }
      box.appendChild(el("div", { class: "panel" }, el("h2", { text: `Matched Verified OpenFace Archives (${matches.length})` }), grid));
    } else {
      box.appendChild(el("div", { class: "panel" },
        el("p", {
          class: "muted",
          style: { margin: "0" },
          text: "No local files matched OpenFace's verified catalog yet. Download a model from the Discover tab or point at another local folder above.",
        })
      ));
    }
  }

  async function scanMyPC() {
    const extra = $("#scan-extra-dir").value.trim();
    syncScanControls(true, "Starting background scan (read-only, 0 bytes copied)…", "");
    try {
      const resp = await apiPost("/api/cross-seed/scan", { auto: true, dirs: extra ? [extra] : [] });
      syncScanControls(Boolean(resp.scanning), resp.scan_status, "");
      toast("Background PC scan started");
    } catch (err) {
      syncScanControls(false, "", err.message);
      toast(`Scan failed: ${err.message}`);
    }
  }

  async function cancelScan() {
    try {
      await apiPost("/api/cross-seed/scan/cancel", {});
      syncScanControls(false, "Scan canceled", "");
      toast("Local scan canceled");
    } catch (err) {
      toast(err.message);
    }
  }

  async function runDedupe(apply) {
    const dir = ($("#dedupe-dir")?.value || "").trim();
    try {
      await apiPost("/api/dedupe", { apply: Boolean(apply), dry_run: !apply, dirs: dir ? [dir] : [] });
      toast(apply ? "Applying safe deduplication hardlinks…" : "Running deduplication dry-run scan…");
      loadJobs();
    } catch (err) {
      toast(`Dedupe failed: ${err.message}`);
    }
  }

  async function verifyLocalFile(e) {
    if (e) e.preventDefault();
    const input = $("#find-file-path");
    const box = $("#find-result-box");
    const btn = $("#btn-find-file");
    const filePath = (input?.value || "").trim();
    if (!filePath) {
      toast("Enter a local file path to verify");
      input?.focus();
      return;
    }
    if (btn) btn.disabled = true;
    clearEl(box);
    box.appendChild(el("div", { class: "find-result" },
      el("span", { class: "muted", style: { fontSize: "0.84rem" }, text: "Hashing local file by SHA-256 and checking Ed25519-verified catalog…" })
    ));

    try {
      const data = await apiPost("/api/find", { path: filePath, refresh: Boolean($("#find-refresh")?.checked) });
      const matches = Array.isArray(data.matches) ? data.matches : [];
      const sha = String(data.sha256 || "");
      clearEl(box);

      const resWrap = el("div", { class: "find-result" },
        el("div", { class: "find-hash-row" },
          el("span", null,
            el("strong", { text: data.file_name || filePath }),
            " · SHA-256: ",
            el("code", { text: sha })
          ),
          el("button", { type: "button", class: "btn btn-sm", dataset: { copyText: sha }, text: "Copy SHA-256" })
        ),
        el("div", { class: "card-meta" },
          el("span", { class: "badge", text: fmtBytes(data.size_bytes) }),
          el("span", { class: "badge", text: `${Number(data.verified_catalog) || 0} verified archives (${data.from_cache ? "cached" : "live"})` })
        )
      );

      if (!matches.length) {
        resWrap.appendChild(el("div", { class: "badge badge-warn", style: { alignSelf: "flex-start" }, text: "No match in verified OpenFace catalog" }));
        resWrap.appendChild(el("p", {
          class: "muted",
          style: { margin: "0", fontSize: "0.82rem" },
          text: "This file's SHA-256 did not match any currently indexed archive in the verified catalog snapshot.",
        }));
      } else {
        resWrap.appendChild(el("div", {
          class: "badge badge-safe",
          style: { alignSelf: "flex-start" },
          text: `✓ Cryptographic SHA-256 Match (${matches.length})`,
        }));
        const grid = el("div", { class: "grid-2" });
        for (const m of matches) {
          const badges = el("div", { style: { display: "flex", gap: "6px", flexWrap: "wrap" } },
            m.official_org ? el("span", { class: "badge badge-safe", text: "Official Org ✓" }) : el("span", { class: "badge", text: "Community Org" }),
            (m.has_pickle_files || m.has_python_code)
              ? el("span", { class: "badge badge-warn", text: [m.has_pickle_files ? "Pickle" : "", m.has_python_code ? "Custom .py" : ""].filter(Boolean).join(" + ") })
              : el("span", { class: "badge badge-safe", text: "SafeTensors / Clean" }),
            el("span", { class: "badge badge-accent", text: m.repo_type || "model" })
          );
          const card = el("div", { class: "card" },
            badges,
            el("div", { class: "card-title", text: `${m.repo_id || ""}${m.subset ? ` [${m.subset}]` : ""}` }),
            el("div", { class: "card-meta mono" },
              el("span", { text: m.file_path || "" }),
              el("span", { text: "·" }),
              el("span", { text: `commit ${String(m.revision || "").slice(0, 12)}` })
            )
          );
          if (Array.isArray(m.witnesses) && m.witnesses.length) {
            card.appendChild(el("div", { class: "muted mono", style: { fontSize: "0.74rem" }, text: `Witnesses: ${m.witnesses.join(", ")}` }));
          }
          grid.appendChild(card);
        }
        resWrap.appendChild(grid);
      }
      box.appendChild(resWrap);
    } catch (err) {
      clearEl(box);
      box.appendChild(el("div", { class: "find-result" },
        el("div", { class: "badge badge-danger", style: { alignSelf: "flex-start" }, text: "Verification Error" }),
        el("p", { class: "muted", style: { margin: "0", fontSize: "0.83rem" }, text: err.message })
      ));
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  // --- NAT Status Pill ---

  function renderNATPill(payload) {
    const pill = $("#nat-status-pill");
    const txt = $("#nat-status-text");
    if (!pill || !txt) return;
    const nat = payload?.nat || {};
    const port = nat.listen_port || 6883;
    pill.classList.remove("open", "firewalled");

    let label = `Port ${port}: Checking NAT…`;
    if (!payload?.probing) {
      if (nat.external_reachable === "open") {
        pill.classList.add("open");
        label = nat.upnp_mapped ? `Port ${port}: Open (UPnP)` : `Port ${port}: Open`;
      } else if (nat.external_reachable === "firewalled") {
        pill.classList.add("firewalled");
        label = `Port ${port}: Firewalled / NAT`;
      } else {
        label = `Port ${port}: NAT Unverified`;
      }
    }
    txt.textContent = label;
    const tipParts = [
      nat.detail || "Local UPnP / NAT probe",
      nat.external_ip ? `External IP: ${nat.external_ip}` : "",
      `IPv6: ${nat.ipv6_available ? "available" : "unavailable"}`,
      "Click to re-check",
    ].filter(Boolean);
    pill.title = tipParts.join(" · ");
  }

  async function loadNATStatus(refresh = false) {
    try {
      const data = await apiGet(`/api/nat${refresh ? "?refresh=1" : ""}`);
      state.natStatus = data;
      renderNATPill(data);
      if (data.probing && !state.natRetryTimer) {
        state.natRetryTimer = setTimeout(() => {
          state.natRetryTimer = null;
          loadNATStatus(false);
        }, 2100);
      }
    } catch {}
  }

  // --- Preservation Impact Card (100% Local SVG + PNG Export) ---

  function preloadLocalLogoDataURL() {
    fetch("/logo.png", { credentials: "same-origin" })
      .then((r) => (r.ok ? r.blob() : null))
      .then((blob) => {
        if (!blob) return;
        const fr = new FileReader();
        fr.onload = () => {
          if (typeof fr.result === "string" && fr.result.startsWith("data:image/png;base64,")) {
            state.logoDataURL = fr.result;
            renderImpactCardPreview();
          }
        };
        fr.readAsDataURL(blob);
      })
      .catch(() => {});
  }

  function buildPreservationImpactSVG() {
    const st = state.localStatus || {};
    const lifetime = fmtBytes(st.lifetime_uploaded_bytes || 0);
    const up30d = fmtBytes(st.uploaded_30d_bytes || 0);
    const seededCount = Number(st.seeded_archive_count) || 0;
    const seededBytes = fmtBytes(st.total_seeded_bytes || 0);
    const tier0 = Number(st.tier0_count) || 0;
    const rescued = Number(st.rescued_count) || 0;
    const activeDays = Number(st.active_days) || 0;
    const milestones = Array.isArray(st.milestones) ? st.milestones : [];
    const earned = milestones.filter((m) => m.earned);
    const todayStr = new Date().toISOString().slice(0, 10) + " UTC";
    const ver = state.appVersion ? `v${state.appVersion}` : "local";

    const logoBlock = state.logoDataURL
      ? `<image href="${xmlEsc(state.logoDataURL)}" x="52" y="44" width="52" height="52" clip-path="url(#logoClip)" />`
      : `<circle cx="78" cy="70" r="24" fill="#22c55e" fill-opacity="0.2" stroke="#22c55e" stroke-width="2"/><text x="78" y="77" text-anchor="middle" fill="#86efac" font-size="20" font-weight="700" font-family="system-ui, sans-serif">OF</text>`;

    let pillX = 52;
    const pillRowY = 505;
    const maxPills = earned.slice(0, 5);
    let pillsSVG = "";
    if (maxPills.length === 0) {
      pillsSVG = `<text x="52" y="530" fill="#71717a" font-size="18" font-family="system-ui, -apple-system, sans-serif">Start seeding verified weights to unlock local preservation milestones</text>`;
    } else {
      for (const m of maxPills) {
        const label = "✓ " + String(m.title || "").slice(0, 26);
        const w = Math.min(260, Math.max(120, label.length * 10 + 34));
        if (pillX + w > 1148) break;
        pillsSVG += `<rect x="${pillX}" y="${pillRowY}" width="${w}" height="38" rx="19" fill="#22c55e" fill-opacity="0.14" stroke="#22c55e" stroke-opacity="0.45" stroke-width="1.2"/>`;
        pillsSVG += `<text x="${pillX + 18}" y="${pillRowY + 25}" fill="#86efac" font-size="16" font-weight="600" font-family="system-ui, -apple-system, sans-serif">${xmlEsc(label)}</text>`;
        pillX += w + 12;
      }
    }

    return [
      `<svg xmlns="http://www.w3.org/2000/svg" width="1200" height="630" viewBox="0 0 1200 630">`,
      `<defs>`,
      `<linearGradient id="bg" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="#09090b"/><stop offset="100%" stop-color="#111118"/></linearGradient>`,
      `<radialGradient id="glow1" cx="15%" cy="10%" r="55%"><stop offset="0%" stop-color="#38bdf8" stop-opacity="0.16"/><stop offset="100%" stop-color="#38bdf8" stop-opacity="0"/></radialGradient>`,
      `<radialGradient id="glow2" cx="88%" cy="90%" r="55%"><stop offset="0%" stop-color="#22c55e" stop-opacity="0.14"/><stop offset="100%" stop-color="#22c55e" stop-opacity="0"/></radialGradient>`,
      `<clipPath id="logoClip"><circle cx="78" cy="70" r="26"/></clipPath>`,
      `</defs>`,
      `<rect width="1200" height="630" rx="24" fill="url(#bg)"/>`,
      `<rect width="1200" height="630" rx="24" fill="url(#glow1)"/>`,
      `<rect width="1200" height="630" rx="24" fill="url(#glow2)"/>`,
      `<rect x="16" y="16" width="1168" height="598" rx="20" fill="none" stroke="#ffffff" stroke-opacity="0.1" stroke-width="1.5"/>`,
      logoBlock,
      `<text x="122" y="68" fill="#f4f4f5" font-size="30" font-weight="800" font-family="system-ui, -apple-system, sans-serif">OpenFace Preservation Impact</text>`,
      `<text x="122" y="96" fill="#a1a1aa" font-size="17" font-family="ui-monospace, SFMono-Regular, Menlo, monospace">openface.co · 100% Local Telemetry · Zero Accounts · ${xmlEsc(ver)}</text>`,
      `<rect x="975" y="48" width="173" height="36" rx="18" fill="#22c55e" fill-opacity="0.15" stroke="#22c55e" stroke-opacity="0.4"/>`,
      `<text x="1061" y="72" text-anchor="middle" fill="#86efac" font-size="15" font-weight="700" font-family="ui-monospace, Menlo, monospace">${xmlEsc(todayStr)}</text>`,
      // 4 Stat Tiles
      `<rect x="52" y="142" width="536" height="148" rx="16" fill="#18181f" fill-opacity="0.92" stroke="#ffffff" stroke-opacity="0.09"/>`,
      `<text x="80" y="182" fill="#a1a1aa" font-size="18" font-weight="600" font-family="system-ui, -apple-system, sans-serif">LIFETIME UPLOADED TO SWARM</text>`,
      `<text x="80" y="240" fill="#86efac" font-size="48" font-weight="800" font-family="ui-monospace, Menlo, monospace">${xmlEsc(lifetime)}</text>`,
      `<text x="80" y="272" fill="#94a3b8" font-size="17" font-family="ui-monospace, Menlo, monospace">Last 30 days: ${xmlEsc(up30d)}</text>`,

      `<rect x="612" y="142" width="536" height="148" rx="16" fill="#18181f" fill-opacity="0.92" stroke="#ffffff" stroke-opacity="0.09"/>`,
      `<text x="640" y="182" fill="#a1a1aa" font-size="18" font-weight="600" font-family="system-ui, -apple-system, sans-serif">VERIFIED ARCHIVES KEPT ALIVE</text>`,
      `<text x="640" y="240" fill="#38bdf8" font-size="48" font-weight="800" font-family="ui-monospace, Menlo, monospace">${xmlEsc(String(seededCount))}</text>`,
      `<text x="640" y="272" fill="#94a3b8" font-size="17" font-family="ui-monospace, Menlo, monospace">${xmlEsc(`${tier0} Tier-0 · ${rescued} Rescued · ${seededBytes} seeded`)}</text>`,

      `<rect x="52" y="314" width="536" height="132" rx="16" fill="#18181f" fill-opacity="0.92" stroke="#ffffff" stroke-opacity="0.09"/>`,
      `<text x="80" y="352" fill="#a1a1aa" font-size="18" font-weight="600" font-family="system-ui, -apple-system, sans-serif">ACTIVE PRESERVATION STREAK</text>`,
      `<text x="80" y="408" fill="#f4f4f5" font-size="42" font-weight="800" font-family="ui-monospace, Menlo, monospace">${xmlEsc(`${activeDays} ${activeDays === 1 ? "day" : "days"}`)}</text>`,

      `<rect x="612" y="314" width="536" height="132" rx="16" fill="#18181f" fill-opacity="0.92" stroke="#ffffff" stroke-opacity="0.09"/>`,
      `<text x="640" y="352" fill="#a1a1aa" font-size="18" font-weight="600" font-family="system-ui, -apple-system, sans-serif">LOCAL MILESTONES EARNED</text>`,
      `<text x="640" y="408" fill="#fcd34d" font-size="42" font-weight="800" font-family="ui-monospace, Menlo, monospace">${xmlEsc(`${earned.length} / ${milestones.length}`)}</text>`,

      `<text x="52" y="488" fill="#a1a1aa" font-size="15" font-weight="700" font-family="system-ui, -apple-system, sans-serif">EARNED MILESTONES</text>`,
      pillsSVG,
      `<text x="52" y="590" fill="#71717a" font-size="15" font-family="ui-monospace, Menlo, monospace">Cryptographically verified open-source AI weights on BitTorrent v2 · Ed25519 witnessed</text>`,
      `</svg>`,
    ].join("");
  }

  function renderImpactCardPreview() {
    const img = $("#impact-card-img");
    if (!img) return;
    const svg = buildPreservationImpactSVG();
    img.src = "data:image/svg+xml;charset=utf-8," + encodeURIComponent(svg);
  }

  function downloadBlob(blob, filename) {
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  function exportImpactSVG() {
    const svg = buildPreservationImpactSVG();
    downloadBlob(new Blob([svg], { type: "image/svg+xml;charset=utf-8" }), "openface-impact-card.svg");
    toast("Downloaded openface-impact-card.svg");
  }

  function exportImpactPNG() {
    const svg = buildPreservationImpactSVG();
    const img = new Image();
    img.onload = () => {
      try {
        const canvas = document.createElement("canvas");
        canvas.width = 1200;
        canvas.height = 630;
        const ctx = canvas.getContext("2d");
        ctx.drawImage(img, 0, 0, 1200, 630);
        if (canvas.toBlob) {
          canvas.toBlob((blob) => {
            if (!blob) {
              toast("PNG export unavailable in this browser");
              return;
            }
            downloadBlob(blob, "openface-impact-card.png");
            toast("Downloaded openface-impact-card.png");
          }, "image/png");
        } else {
          const dataURL = canvas.toDataURL("image/png");
          const a = document.createElement("a");
          a.href = dataURL;
          a.download = "openface-impact-card.png";
          a.click();
          toast("Downloaded openface-impact-card.png");
        }
      } catch (err) {
        toast(`PNG export failed: ${err.message}`);
      }
    };
    img.onerror = () => toast("Could not render impact card SVG to PNG");
    img.src = "data:image/svg+xml;charset=utf-8," + encodeURIComponent(svg);
  }

  // --- Seeder Status & Upgraded Controls ---

  function syncSeedControlsUI() {
    const toggleBtn = $("#btn-seed-toggle");
    if (toggleBtn) {
      if (state.daemonRunning) {
        toggleBtn.textContent = "Pause Seeding";
        toggleBtn.classList.remove("btn-safe");
        toggleBtn.classList.add("btn-danger");
      } else {
        toggleBtn.textContent = "Resume Seeding";
        toggleBtn.classList.remove("btn-danger");
        toggleBtn.classList.add("btn-safe");
      }
    }
    $$("[data-budget]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.budget === state.seedBudget);
    });
    const note = $("#seed-budget-note");
    if (note) {
      note.textContent = `Budget: ${state.seedBudget}${state.seedPaused && !state.daemonRunning ? " · Paused" : ""}`;
    }
    if (!state.seedControlsTouched && state.seedConfig) {
      const c = state.seedConfig;
      if ($("#seed-max-download")) $("#seed-max-download").value = c.max_download || "";
      if ($("#seed-min-free-disk")) $("#seed-min-free-disk").value = c.min_free_disk || "";
      if ($("#seed-schedule")) $("#seed-schedule").value = c.schedule || "";
      if ($("#seed-only-org")) $("#seed-only-org").value = c.only_org || "";
      if ($("#seed-pin")) $("#seed-pin").value = Array.isArray(c.pin) ? c.pin.join(",") : "";
      if ($("#seed-models-only")) $("#seed-models-only").checked = Boolean(c.models_only);
      if ($("#seed-upnp")) $("#seed-upnp").checked = c.upnp === undefined || c.upnp === null ? true : Boolean(c.upnp);
    }
  }

  function readSeedControlsForm() {
    const pinRaw = ($("#seed-pin")?.value || "").trim();
    const pins = pinRaw ? pinRaw.split(",").map((s) => s.trim()).filter(Boolean) : [];
    return {
      max_download: ($("#seed-max-download")?.value || "").trim(),
      min_free_disk: ($("#seed-min-free-disk")?.value || "").trim(),
      schedule: ($("#seed-schedule")?.value || "").trim(),
      only_org: ($("#seed-only-org")?.value || "").trim(),
      pin: pins,
      models_only: Boolean($("#seed-models-only")?.checked),
      upnp: Boolean($("#seed-upnp")?.checked),
    };
  }

  async function saveSeedControls(applyDaemon) {
    try {
      const form = readSeedControlsForm();
      const saved = await apiPost("/api/seed/config", {
        ...form,
        apply_daemon: Boolean(applyDaemon),
        autostart: Boolean($("#seed-autostart")?.checked),
      });
      state.seedConfig = saved;
      state.seedControlsTouched = false;
      syncSeedControlsUI();
      toast(applyDaemon ? "Saved and applied seeder controls to daemon" : "Saved seeder controls");
      if (applyDaemon) {
        loadJobs();
        setTimeout(loadLocalStatus, 1200);
      }
      loadNATStatus(true);
    } catch (err) {
      toast(`Invalid seeder setting: ${err.message}`);
    }
  }

  function renderSeededArchives(archives) {
    const list = $("#seeded-archives-list");
    const countEl = $("#seeded-archives-count");
    if (!list) return;
    clearEl(list);
    const rows = Array.isArray(archives) ? archives : [];
    if (countEl) countEl.textContent = `${rows.length} ${rows.length === 1 ? "archive" : "archives"}`;

    if (!rows.length) {
      list.appendChild(el("p", {
        class: "muted",
        style: { margin: "4px 0 0", fontSize: "0.84rem" },
        text: "No seeded archives registered yet. Pull a model with --seed or use Scan My PC.",
      }));
      return;
    }

    for (const a of rows) {
      const label = a.subset ? `${a.repo_id} [${a.subset}]` : (a.repo_id || a.infohash_v2);
      const target = (a.subset && a.infohash_v2) ? a.infohash_v2 : (a.repo_id || a.infohash_v2);
      const head = el("div", { class: "archive-head" },
        el("strong", { class: "mono", style: { fontSize: "0.84rem", wordBreak: "break-word" }, text: label })
      );
      if (a.tier === 0) head.appendChild(el("span", { class: "badge badge-accent", text: "Tier-0" }));
      if (a.endangered) head.appendChild(el("span", { class: "badge badge-danger", text: "Endangered" }));
      if (a.rescued) head.appendChild(el("span", { class: "badge badge-safe", text: "Rescued" }));
      if (a.source === "openface-seeder") head.appendChild(el("span", { class: "badge", text: "openface-seeder" }));

      const right = el("div", { class: "archive-right" },
        el("span", { class: "muted mono", style: { fontSize: "0.78rem" }, text: fmtBytes(a.size_bytes) })
      );
      if (a.source !== "openface-seeder" && target) {
        right.appendChild(el("button", {
          type: "button",
          class: "btn btn-sm btn-danger",
          dataset: { seedRm: target, seedLabel: label },
          text: "Remove",
        }));
      }

      list.appendChild(el("div", { class: "archive-row" },
        el("div", { class: "archive-main" },
          head,
          a.path ? el("div", { class: "archive-path", title: a.path, text: a.path }) : null
        ),
        right
      ));
    }
  }

  async function seedMatched() {
    const extra = $("#scan-extra-dir").value.trim();
    try {
      await apiPost("/api/cross-seed/seed", { auto: true, dirs: extra ? [extra] : [] });
      toast("Registering matched weights into zero-copy background seeder…");
      switchTab("seeder");
      loadJobs();
    } catch (err) {
      toast(`Failed: ${err.message}`);
    }
  }

  async function loadLocalStatus() {
    try {
      const wasScanning = state.scanning;
      const payload = await apiGet("/api/local/status");
      syncScanControls(Boolean(payload.scanning), payload.scan_status, payload.scan_error);
      if (payload.last_scan) renderScanSummary(payload.last_scan);
      if (wasScanning && !payload.scanning && !payload.scan_error && payload.scan_status !== "Scan canceled") {
        toast("Local scan complete");
      }

      const st = payload.status || {};
      state.localStatus = st;
      if (payload.catalog_api) state.catalogAPI = payload.catalog_api;
      if (payload.version) state.appVersion = payload.version;
      if (payload.offline) {
        state.offlineMode = true;
        renderOfflineBanner();
      }
      state.daemonRunning = Boolean(st.daemon_running);
      if (payload.seed_config) {
        state.seedConfig = payload.seed_config;
        if (payload.seed_config.storage_budget) state.seedBudget = payload.seed_config.storage_budget;
        state.seedPaused = Boolean(payload.seed_config.paused);
      }
      syncSeedControlsUI();

      $("#st-today").textContent = fmtBytes(st.uploaded_today_bytes || 0);
      $("#st-7d").textContent = `7d: ${fmtBytes(st.uploaded_7d_bytes || 0)} · 30d: ${fmtBytes(st.uploaded_30d_bytes || 0)}`;
      $("#st-up").textContent = fmtBytes(st.lifetime_uploaded_bytes || 0);
      $("#st-days").textContent = `${st.active_days || 0} active day(s)`;
      $("#st-repos").textContent = String(st.seeded_archive_count || 0);
      const seededSz = Number(st.total_seeded_bytes) > 0 ? `${fmtBytes(st.total_seeded_bytes)} · ` : "";
      $("#st-tier").textContent = `${seededSz}${st.tier0_count || 0} Tier-0 · ${st.rescued_count || 0} Rescued`;
      $("#st-daemon").textContent = st.daemon_running ? "Running" : "Stopped";
      $("#st-daemon").className = "stat-val" + (st.daemon_running ? " green" : "");
      $("#st-cap").textContent = st.upload_cap_bytes > 0 ? `Cap: ${fmtBytes(st.upload_cap_bytes)}/s` : "Cap: Unlimited";

      if (!state.autostartTouched && $("#seed-autostart")) {
        $("#seed-autostart").checked = Boolean(st.autostart);
      }

      const capBytes = Number(st.upload_cap_bytes) || 0;
      const capMap = { "2MB": 2_000_000, "5MB": 5_000_000, "25MB": 25_000_000, "0": 0 };
      $$("[data-cap]").forEach((btn) => {
        const expected = capMap[btn.dataset.cap];
        btn.classList.toggle("active", expected !== undefined && expected === capBytes);
      });

      renderSeededArchives(st.archives || []);

      const days = st.last_14_days || [];
      const maxVal = Math.max(1, ...days.map((d) => Number(d.uploaded_bytes) || 0));
      const rangeEl = $("#chart-14d-range");
      if (rangeEl) rangeEl.textContent = days.length >= 2 ? `${days[0].date} → ${days[days.length - 1].date}` : "";
      const chart = $("#chart-14d");
      if (chart) {
        clearEl(chart);
        for (const d of days) {
          const pct = Math.max(2, Math.round(((Number(d.uploaded_bytes) || 0) / maxVal) * 100));
          const lbl = String(d.date || "").slice(8);
          chart.appendChild(el("div", { class: "bar-col", title: `${d.date}: ${fmtBytes(d.uploaded_bytes)}` },
            el("div", { class: "bar-track" }, el("div", { class: "bar-fill", style: { height: `${pct}%` } })),
            el("span", { class: "bar-lbl", text: lbl })
          ));
        }
      }

      const msList = $("#milestones-list");
      if (msList) {
        clearEl(msList);
        const ms = st.milestones || [];
        if (!ms.length) {
          msList.appendChild(el("span", { class: "muted", style: { fontSize: "0.84rem" }, text: "Start seeding to unlock local milestones." }));
        } else {
          for (const m of ms) {
            msList.appendChild(el("span", {
              class: `ms-pill${m.earned ? " earned" : ""}`,
              title: m.description || "",
              text: `${m.earned ? "✓ " : ""}${m.title}`,
            }));
          }
        }
      }

      renderImpactCardPreview();
    } catch {}
  }

  async function checkForUpdates() {
    const banner = $("#update-banner");
    if (!banner) return;
    try {
      const data = await apiGet("/api/update-check");
      if (!data || !data.update_available || !data.latest_version) return;
      let dismissed = "";
      try { dismissed = localStorage.getItem("openface-local-dismissed-update") || ""; } catch {}
      if (dismissed === data.latest_version) return;
      state.latestUpdateVer = data.latest_version;
      $("#update-banner-text").textContent = `OpenFace v${data.latest_version} is available (currently running v${data.current_version}).`;
      const link = $("#update-banner-link");
      if (link && typeof data.release_url === "string" && data.release_url.startsWith("https://github.com/openface-ai/openface/releases/") && !data.release_url.includes("..")) {
        link.href = data.release_url;
      }
      banner.classList.remove("hidden");
    } catch {}
  }

  // --- Event Wiring ---

  function wire() {
    $$(".tab-btn").forEach((b) => b.addEventListener("click", () => switchTab(b.dataset.tab)));

    applyPreferredTheme();
    $("#theme-btn")?.addEventListener("click", () => {
      const next = document.documentElement.getAttribute("data-theme") === "light" ? "dark" : "light";
      document.documentElement.setAttribute("data-theme", next);
      try { localStorage.setItem("openface-local-theme", next); } catch {}
    });
    if (window.matchMedia) {
      window.matchMedia("(prefers-color-scheme: light)").addEventListener?.("change", () => applyPreferredTheme());
    }

    $("#search-form")?.addEventListener("submit", (e) => {
      e.preventDefault();
      state.q = $("#search-input").value.trim();
      state.offset = 0;
      searchCatalog();
    });

    $("#pill-models")?.addEventListener("click", () => { state.repoType = state.repoType === "model" ? "" : "model"; state.offset = 0; syncDiscoverPills(); searchCatalog(); });
    $("#pill-datasets")?.addEventListener("click", () => { state.repoType = state.repoType === "dataset" ? "" : "dataset"; state.offset = 0; syncDiscoverPills(); searchCatalog(); });
    $("#pill-official")?.addEventListener("click", () => { state.official = !state.official; state.offset = 0; syncDiscoverPills(); searchCatalog(); });
    $("#pill-gguf")?.addEventListener("click", () => { state.gguf = !state.gguf; state.offset = 0; syncDiscoverPills(); searchCatalog(); });
    $("#pill-tier0")?.addEventListener("click", () => { state.tier0 = !state.tier0; state.offset = 0; syncDiscoverPills(); searchCatalog(); });
    $("#pill-rescued")?.addEventListener("click", () => { state.rescued = !state.rescued; state.offset = 0; syncDiscoverPills(); searchCatalog(); });
    $("#pill-fits-only")?.addEventListener("click", () => { state.fitsOnly = !state.fitsOnly; syncDiscoverPills(); renderCatalogGrid(); });

    $("#btn-page-prev")?.addEventListener("click", () => { if (state.offset <= 0) return; state.offset = Math.max(0, state.offset - PAGE_LIMIT); searchCatalog(); });
    $("#btn-page-next")?.addEventListener("click", () => { if (state.offset + state.items.length >= state.total) return; state.offset += PAGE_LIMIT; searchCatalog(); });

    $("#pull-quant-select")?.addEventListener("change", syncPullModalOptions);
    $("#pull-hf-cache")?.addEventListener("change", syncPullModalOptions);
    $("#pull-ollama")?.addEventListener("change", syncPullModalOptions);
    $("#pull-mmproj")?.addEventListener("change", () => rebuildPullQuantOptions(true));

    // Mark advanced seeder controls dirty when user types so polling doesn't clobber edits.
    ["#seed-max-download", "#seed-min-free-disk", "#seed-schedule", "#seed-only-org", "#seed-pin", "#seed-models-only", "#seed-upnp"].forEach((sel) => {
      $(sel)?.addEventListener("input", () => { state.seedControlsTouched = true; });
      $(sel)?.addEventListener("change", () => { state.seedControlsTouched = true; });
    });

    $("#btn-save-seed-controls")?.addEventListener("click", () => saveSeedControls(false));
    $("#btn-apply-seed-controls")?.addEventListener("click", () => saveSeedControls(true));
    $("#nat-status-pill")?.addEventListener("click", () => { toast("Re-probing local UPnP / NAT…"); loadNATStatus(true); });
    $("#btn-export-impact-png")?.addEventListener("click", exportImpactPNG);
    $("#btn-export-impact-svg")?.addEventListener("click", exportImpactSVG);

    $("#btn-refresh-models")?.addEventListener("click", () => { loadLocalModels(); loadRunStatus(); toast("Refreshing local models…"); });
    $("#btn-stop-all-runs")?.addEventListener("click", async () => {
      try {
        await apiPost("/api/run/stop", { all: true });
        toast("Stopped all local inference servers");
        loadRunStatus();
      } catch (err) {
        toast(err.message);
      }
    });

    $("#run-runner-select")?.addEventListener("change", syncRunModalFields);
    $("#run-modal-close")?.addEventListener("click", closeRunModal);
    $("#run-modal-cancel")?.addEventListener("click", closeRunModal);
    $("#run-modal-backdrop")?.addEventListener("click", (e) => { if (e.target === $("#run-modal-backdrop")) closeRunModal(); });
    $("#run-modal-go")?.addEventListener("click", launchRunLocally);

    $("#rm-modal-close")?.addEventListener("click", () => $("#rm-modal-backdrop")?.classList.remove("open"));
    $("#rm-modal-cancel")?.addEventListener("click", () => $("#rm-modal-backdrop")?.classList.remove("open"));
    $("#rm-modal-backdrop")?.addEventListener("click", (e) => { if (e.target === $("#rm-modal-backdrop")) $("#rm-modal-backdrop").classList.remove("open"); });
    $("#rm-modal-force")?.addEventListener("click", () => { if (state.rmTargetModel) requestSafeRemoveModel(state.rmTargetModel, true); });

    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        if ($("#rm-modal-backdrop")?.classList.contains("open")) { $("#rm-modal-backdrop").classList.remove("open"); return; }
        if ($("#run-modal-backdrop")?.classList.contains("open")) { closeRunModal(); return; }
        if ($("#pull-modal-backdrop")?.classList.contains("open")) { closePullModal(); return; }
      }
    });

    document.addEventListener("click", async (e) => {
      const vramBtn = e.target.closest("[data-vram]");
      if (vramBtn) {
        state.vramMode = vramBtn.dataset.vram || "auto";
        try { localStorage.setItem("openface-local-vram", state.vramMode); } catch {}
        syncVRAMPickerUI();
        renderCatalogGrid();
        if (state.selectedRepo) rebuildPullQuantOptions(true);
        return;
      }

      const variantBtn = e.target.closest("[data-switch-variant-repo]");
      if (variantBtn) {
        const repoID = variantBtn.dataset.switchVariantRepo;
        const repoType = variantBtn.dataset.switchVariantType || "model";
        const subset = variantBtn.dataset.switchVariantSubset || "";
        if (repoID) openPullModalForRepo(repoType, repoID, subset, null, null);
        return;
      }

      const srcFilterBtn = e.target.closest("[data-model-src]");
      if (srcFilterBtn) {
        state.modelSourceFilter = srcFilterBtn.dataset.modelSrc || "all";
        $$("[data-model-src]").forEach((b) => b.classList.toggle("active", b.dataset.modelSrc === state.modelSourceFilter));
        renderLocalModelsList();
        return;
      }

      const runBtn = e.target.closest("[data-run-model-id]");
      if (runBtn) {
        const model = state.localModels.find((m) => m.id === runBtn.dataset.runModelId);
        if (model) openRunModal(model);
        return;
      }

      const removeBtn = e.target.closest("[data-remove-model-id]");
      if (removeBtn) {
        const model = state.localModels.find((m) => m.id === removeBtn.dataset.removeModelId);
        if (model) requestSafeRemoveModel(model, false);
        return;
      }

      const stopRunBtn = e.target.closest("[data-stop-run-id]");
      if (stopRunBtn) {
        try {
          await apiPost("/api/run/stop", { id: stopRunBtn.dataset.stopRunId });
          toast("Stopped local inference server");
          loadRunStatus();
        } catch (err) {
          toast(err.message);
        }
        return;
      }

      const copyBtn = e.target.closest("[data-copy-text]");
      if (copyBtn) {
        copyText(copyBtn.dataset.copyText || "");
        return;
      }

      if (e.target.id === "btn-search-all-pubs") {
        state.official = false;
        state.offset = 0;
        syncDiscoverPills();
        searchCatalog();
        return;
      }

      const pullBtn = e.target.closest("[data-open-pull]");
      if (pullBtn) {
        openPullModal(Number(pullBtn.dataset.openPull), pullBtn);
        return;
      }

      const cancelBtn = e.target.closest("[data-cancel-job]");
      if (cancelBtn) {
        try {
          await apiPost("/api/jobs/cancel", { id: cancelBtn.dataset.cancelJob });
          toast("Job canceled");
          loadJobs();
        } catch (err) {
          toast(err.message);
        }
        return;
      }

      const rmBtn = e.target.closest("[data-seed-rm]");
      if (rmBtn) {
        const repo = rmBtn.dataset.seedRm;
        const label = rmBtn.dataset.seedLabel || repo;
        try {
          await apiPost("/api/seed/rm", { repo });
          toast(`Removing ${label} from background seeder (files kept on disk)…`);
          loadJobs();
          setTimeout(loadLocalStatus, 1200);
        } catch (err) {
          toast(err.message);
        }
        return;
      }

      const capBtn = e.target.closest("[data-cap]");
      if (capBtn) {
        try {
          await apiPost("/api/seed/control", { action: "cap", max_upload: capBtn.dataset.cap });
          state.seedPaused = false;
          syncSeedControlsUI();
          toast(`Upload cap set to ${capBtn.dataset.cap === "0" ? "Unlimited" : capBtn.dataset.cap + "/s"}`);
          loadJobs();
          setTimeout(loadLocalStatus, 1200);
        } catch (err) {
          toast(err.message);
        }
        return;
      }

      const budgetBtn = e.target.closest("[data-budget]");
      if (budgetBtn) {
        const nextBudget = budgetBtn.dataset.budget || "500GB";
        try {
          const saved = await apiPost("/api/seed/config", { storage_budget: nextBudget });
          state.seedBudget = saved.storage_budget || nextBudget;
          syncSeedControlsUI();
          toast(`Saved spare disk budget: ${state.seedBudget}`);
        } catch (err) {
          toast(err.message);
        }
      }
    });

    $("#pull-modal-close")?.addEventListener("click", closePullModal);
    $("#pull-modal-cancel")?.addEventListener("click", closePullModal);
    $("#pull-modal-backdrop")?.addEventListener("click", (e) => { if (e.target === $("#pull-modal-backdrop")) closePullModal(); });
    $("#pull-modal-go")?.addEventListener("click", startPull);
    $("#btn-scan-pc")?.addEventListener("click", scanMyPC);
    $("#btn-scan-cancel")?.addEventListener("click", cancelScan);
    $("#btn-seed-matched")?.addEventListener("click", seedMatched);
    $("#find-file-form")?.addEventListener("submit", verifyLocalFile);
    $("#btn-dedupe-dry")?.addEventListener("click", () => runDedupe(false));
    $("#btn-dedupe-apply")?.addEventListener("click", () => runDedupe(true));
    $("#btn-copy-update")?.addEventListener("click", () => copyText("openface update", "Copied: openface update"));
    $("#btn-dismiss-update")?.addEventListener("click", () => {
      $("#update-banner")?.classList.add("hidden");
      if (state.latestUpdateVer) {
        try { localStorage.setItem("openface-local-dismissed-update", state.latestUpdateVer); } catch {}
      }
    });
    $("#btn-copy-seeder-cmd")?.addEventListener("click", () => {
      const form = readSeedControlsForm();
      const parts = [
        `openface-seeder --api ${state.catalogAPI} --budget ${state.seedBudget} --data-dir ~/.openface-seeder --metrics-addr 127.0.0.1:9090`,
      ];
      if (form.max_download) parts.push(`--max-download ${form.max_download}`);
      if (form.schedule) parts.push(`--schedule "${form.schedule}"`);
      if (form.pin.length) parts.push(`--pin "${form.pin.join(",")}"`);
      if (form.models_only) parts.push(`--models-only`);
      if (form.only_org) parts.push(`--only-org "${form.only_org}"`);
      if (form.min_free_disk) parts.push(`--min-free-disk ${form.min_free_disk}`);
      if (!form.upnp) parts.push(`--upnp=false`);
      copyText(parts.join(" "), `Copied ${state.seedBudget} seeder command`);
    });

    $("#seed-autostart")?.addEventListener("change", async (e) => {
      state.autostartTouched = true;
      if (e.target.checked) {
        try {
          await apiPost("/api/seed/control", { action: "on", autostart: true });
          toast("Enabling login autostart & background seeder…");
          loadJobs();
          setTimeout(() => { state.autostartTouched = false; loadLocalStatus(); }, 1500);
          setTimeout(() => { state.autostartTouched = false; loadLocalStatus(); }, 3000);
        } catch (err) {
          state.autostartTouched = false;
          e.target.checked = false;
          toast(err.message);
        }
      } else {
        toast("Login autostart unchecked (click Stop to remove an installed login service).");
      }
    });

    $("#btn-seed-toggle")?.addEventListener("click", async () => {
      try {
        const nextPaused = Boolean(state.daemonRunning);
        const wantAutostart = !nextPaused && Boolean($("#seed-autostart")?.checked);
        const saved = await apiPost("/api/seed/config", {
          paused: nextPaused,
          apply_daemon: true,
          autostart: wantAutostart,
        });
        state.seedPaused = Boolean(saved.paused);
        state.autostartTouched = false;
        toast(nextPaused ? "Pausing background seeder (keeping login autostart)…" : (wantAutostart ? "Resuming background seeder with login autostart…" : "Resuming background seeder…"));
        loadJobs();
        setTimeout(() => { state.autostartTouched = false; loadLocalStatus(); }, 1200);
        setTimeout(() => { state.autostartTouched = false; loadLocalStatus(); }, 3000);
      } catch (err) { toast(err.message); }
    });

    $("#btn-seed-off")?.addEventListener("click", async () => {
      try {
        await apiPost("/api/seed/control", { action: "off" });
        state.autostartTouched = false;
        state.seedPaused = true;
        if ($("#seed-autostart")) $("#seed-autostart").checked = false;
        toast("Stopping background seeder & disabling login autostart…");
        loadJobs();
        setTimeout(() => { state.autostartTouched = false; loadLocalStatus(); }, 1200);
        setTimeout(() => { state.autostartTouched = false; loadLocalStatus(); }, 3000);
      } catch (err) { toast(err.message); }
    });
  }

  document.addEventListener("DOMContentLoaded", () => {
    wire();
    preloadLocalLogoDataURL();
    syncDiscoverPills();
    syncSeedControlsUI();
    loadHWFit();
    searchCatalog();
    loadLocalStatus();
    loadJobs();
    loadRunStatus();
    checkForUpdates();
    setInterval(() => {
      loadJobs();
      if ($("#pane-models")?.classList.contains("active") || state.runProcesses.some((p) => p.state === "running")) {
        loadRunStatus();
      }
    }, 3000);
  });
})();
