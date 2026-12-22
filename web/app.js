const state = {
  view: "home", // "home", "explore", "models", "datasets", "repo", "swarm", "archive", "node", "guides"
  type: "model", // "", "model", or "dataset" when in Explore
  prevExploreView: "models",
  openGuide: "",
  q: "",
  status: "",
  official: "",
  tier: "-1",
  license: "",
  health: "",
  tag: "",
  org: "",
  format: "",
  size: "",
  sort: "endangered",
  userPickedSort: false,
  page: 1,
  limit: 25,
  total: 0,
  totalPages: 1,
  layout: "cards", // "cards" or "list"
  facets: { licenses: [], tags: [] },
  lastFacetsKey: "",
  fetchSeq: 0,
  fetchAbort: null,
  filteredEntries: [],
  catalogError: "",
  catalogLoaded: false,
  archiveJobs: null,
  archiveFeedback: null,
  repoMessage: null,
  stats: null,
  homeFeatured: null,
  homeEndangered: null,
  allEntries: [],
  plannerPicked: [],
  plannerLoaded: false,
  plannerFailed: false,
  plannerLoading: false,
  openRepo: "",
  openSubset: "",
  repoFetchSeq: 0,
  repoFetchAbort: null,
  selectedEntry: null,
  repoTab: "overview",
  repoPullSubtab: "pull",
  repoPullP2P: true,
  repoPullSeed: true,
  repoPullHFCache: false,
  repoPullQuant: "",
  repoPullTarget: "", // "", "ollama", "lmstudio", "comfyui"
  repoQuantUserPicked: false,
  vramGB: 0, // 0 = Any, or 8/16/24/32/64/128
  repoFileShowAll: false,
  fullEntryCache: new Map(),
  budget: "500GB",
  region: "global",
  plannerRuntime: "docker",
  nodeRole: "seeder",
  nodeBudget: "500GB",
  nodeRuntime: "docker",
  cacheMode: "auto",
  mirrorMode: "docker",
  installMode: "pkg",
  previewSeq: 0,
  previewAbort: null,
  previewState: null,
  staticMode: false,
  staticConfig: null,
  staticCatalog: null,
  staticCatalogPromise: null,
  staticConfigPromise: null,
  siteConfig: {
    github_repo: "openface-ai/openface",
    docker_image: "ghcr.io/openface-ai/openface-seeder:latest",
    api_docker_image: "ghcr.io/openface-ai/openface-api:latest",
    onion_url: "http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion",
    opencollective_url: "",
    github_sponsors_url: "",
    contact_email: "",
    crypto: { btc: "", eth: "", sol: "", xmr: "" },
  },
};

const DEFAULT_ONION_URL = "http://khhesi4kbuidv7rxsrvxhzfltwpfycnfhqu6ss2tlml347o7xlu5krid.onion";
const BECOME_WITNESS_URL = "https://github.com/openface-ai/openface/blob/main/docs/become-a-witness.md";
const MAX_PREVIEW_BYTES = 512 * 1024;
const VRAM_BUCKETS = [0, 8, 16, 24, 32, 64, 128];
const GIB_BYTES = 1024 * 1024 * 1024;
const MIB_BYTES = 1024 * 1024;
const KNOWN_GGUF_QUANTS = [
  ["UD-Q8_K_XL", 92], ["UD-Q6_K_XL", 82], ["UD-Q5_K_XL", 74], ["UD-Q4_K_XL", 56],
  ["UD-Q3_K_XL", 36], ["UD-Q2_K_XL", 22], ["UD-IQ4_XS", 45], ["UD-IQ3_XXS", 24],
  ["UD-IQ2_XXS", 12], ["UD-IQ1_M", 10], ["UD-IQ1_S", 8], ["MXFP4_MOE", 44],
  ["MXFP4", 44], ["Q8_K_XL", 92], ["Q6_K_XL", 82], ["Q6_K_L", 82], ["Q5_K_XL", 74],
  ["Q5_K_L", 74], ["Q5_K_M", 70], ["Q5_K_S", 66], ["Q4_K_XL", 56], ["Q4_K_L", 56],
  ["Q4_K_M", 52], ["Q4_K_S", 49], ["Q3_K_XL", 36], ["Q3_K_L", 36], ["Q3_K_M", 34],
  ["Q3_K_S", 31], ["Q2_K_XL", 22], ["Q2_K_L", 22], ["Q2_K_S", 19], ["IQ4_NL", 47],
  ["IQ4_XS", 45], ["IQ3_XXS", 24], ["IQ3_XS", 26], ["IQ3_M", 30], ["IQ3_S", 28],
  ["IQ2_XXS", 12], ["IQ2_XS", 14], ["IQ2_M", 18], ["IQ2_S", 16], ["IQ1_M", 10],
  ["IQ1_S", 8], ["BF16", 105], ["FP16", 100], ["F32", 110], ["F16", 100],
  ["Q8_0", 90], ["Q6_K", 80], ["Q5_K", 68], ["Q5_1", 64], ["Q5_0", 62],
  ["Q4_K", 50], ["Q4_1", 42], ["Q4_0", 40], ["Q3_K", 32], ["Q2_K", 20],
];
const PREVIEW_EXTENSIONS = new Set([
  ".md", ".txt", ".json", ".py", ".yaml", ".yml", ".jinja",
  ".cfg", ".toml", ".ini", ".sh", ".rst", ".csv",
]);
const PREVIEW_EXACT_NAMES = new Set(["README", "LICENSE", "NOTICE", ".gitattributes"]);

const BUDGET_BYTES = { "50GB": 50e9, "100GB": 100e9, "250GB": 250e9, "500GB": 500e9, "2TB": 2e12, "20TB": 20e12 };
const SIZE_LABELS = { "lt10g": "< 10 GB", "10g-50g": "10–50 GB", "50g-250g": "50–250 GB", "gt250g": "250 GB+" };
const FORMAT_LABELS = { "gguf": "GGUF", "safetensors": "Safetensors", "parquet": "Parquet", "multimodal": "Multimodal" };
const verifiedIcon = label => `<svg class="verified-check" width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-label="${escapeHTML(label)}" title="${escapeHTML(label)}"><path d="M12 2a10 10 0 1 0 10 10A10 10 0 0 0 12 2Zm4.7 8.3-5.2 5.2a1 1 0 0 1-1.4 0l-2.8-2.8a1 1 0 1 1 1.4-1.4l2.1 2.1 4.5-4.5a1 1 0 0 1 1.4 1.4Z"/></svg>`;

const $ = (sel) => document.querySelector(sel);
const $$ = (sel) => Array.from(document.querySelectorAll(sel));
let searchTimer = null;
let lastModalFocusEl = null;

function escapeHTML(str) {
  return String(str ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

// POSIX shell-safe quoting: strips control/line-separator/bidi characters, leaves clean
// alphanumeric/path tokens bare for readability, and single-quotes anything else.
function shellQuote(raw) {
  const s = String(raw ?? "").replace(/[\x00-\x1f\x7f-\x9f\u2028\u2029\u202a-\u202e\u2066-\u2069\u200e\u200f]/g, "");
  if (/^[A-Za-z0-9._/@:+-]+$/.test(s)) return s;
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

// Strict cross-shell (POSIX sh, PowerShell, cmd.exe) safe relative path / identifier allowlist.
// Rejects quotes, whitespace, shell metacharacters, leading dashes, and `..` path segments.
function isCrossShellSafePath(p) {
  if (typeof p !== "string") return false;
  if (!p || p.length > 512 || p.startsWith("-")) return false;
  if (!/^[A-Za-z0-9][A-Za-z0-9._\/\-+]*$/.test(p)) return false;
  const segs = p.split("/");
  if (segs.some((seg) => !seg || seg === "." || seg === "..")) return false;
  return true;
}

// Detect Tor .onion hostnames even with trailing FQDN dots (e.g. "example.onion.").
function isOnionHostname(hostname = window.location?.hostname) {
  const host = String(hostname || "").toLowerCase().replace(/\.+$/, "");
  return host.endsWith(".onion");
}

function encodeRepoPath(repoID) {
  return String(repoID || "")
    .split("/")
    .filter(Boolean)
    .map((seg) => encodeURIComponent(seg))
    .join("/");
}

function isValidCleanRepoSegment(seg) {
  const s = String(seg || "");
  return s.length > 0 && s.length <= 120 && !s.startsWith(".") && !s.includes("..") && /^[A-Za-z0-9._-]+$/.test(s);
}

function hasStaticMetaTag() {
  return document.querySelector('meta[name="openface-static"]')?.content === "1";
}

function isStaticMode() {
  return Boolean(state.staticMode || hasStaticMetaTag());
}

function effectiveAPIOrigin() {
  if (isStaticMode()) return "https://openface.co";
  return window.location.origin || "https://openface.co";
}

function supportsCleanPaths() {
  if (isStaticMode()) return false;
  const p = String(window.location?.pathname || "/");
  return p === "/" || p.startsWith("/models/") || p.startsWith("/datasets/");
}

function parseCleanRepoPathname(pathname) {
  const p = String(pathname || "");
  const m = p.match(/^\/(models|datasets)\/([^/?#]+)(?:\/([^/?#]+))?\/?$/);
  if (!m) return null;
  let seg1 = "";
  let seg2 = "";
  try {
    seg1 = decodeURIComponent(m[2]);
    if (m[3] !== undefined) seg2 = decodeURIComponent(m[3]);
  } catch {
    return null;
  }
  if (m[3] === undefined) {
    if (!isValidCleanRepoSegment(seg1)) return null;
    return {
      type: m[1] === "datasets" ? "dataset" : "model",
      repoID: seg1,
    };
  }
  if (!isValidCleanRepoSegment(seg1) || !isValidCleanRepoSegment(seg2)) return null;
  return {
    type: m[1] === "datasets" ? "dataset" : "model",
    repoID: `${seg1}/${seg2}`,
  };
}

function buildCleanRepoPath(repoType, repoID, subset = "") {
  const rType = repoType === "dataset" ? "dataset" : "model";
  const raw = String(repoID || "");
  if (!raw || raw.startsWith("/") || raw.endsWith("/") || raw.includes("//")) return "";
  const segs = raw.split("/");
  if ((segs.length === 1 || segs.length === 2) && segs.every((seg) => isValidCleanRepoSegment(seg))) {
    const plural = rType === "dataset" ? "datasets" : "models";
    const base = `/${plural}/${segs.map((seg) => encodeURIComponent(seg)).join("/")}`;
    return subset ? `${base}?subset=${encodeURIComponent(String(subset))}` : base;
  }
  return "";
}

function buildRepoHref(m) {
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const rID = String(m?.repo_id || "");
  if (!rID) return "#models";
  if (supportsCleanPaths()) {
    const clean = buildCleanRepoPath(rType, rID, m?.subset || "");
    if (clean) return clean;
  }
  const params = new URLSearchParams();
  params.set("repo", `${rType}/${rID}`);
  if (m?.subset) params.set("subset", String(m.subset));
  const basePath = supportsCleanPaths() ? "/" : String(window.location?.pathname || "/");
  return `${basePath}?${params.toString()}`;
}

function buildBadgePath(m) {
  if (isStaticMode()) return "";
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const raw = String(m?.repo_id || "");
  if (!raw || raw.startsWith("/") || raw.endsWith("/") || raw.includes("//")) return "";
  const segs = raw.split("/");
  if ((segs.length !== 1 && segs.length !== 2) || !segs.every((seg) => isValidCleanRepoSegment(seg))) return "";
  const base = `/api/v1/badge/${rType}/${segs.map((seg) => encodeURIComponent(seg)).join("/")}.svg`;
  return m?.subset ? `${base}?subset=${encodeURIComponent(String(m.subset))}` : base;
}

/* ==================== HARDWARE VRAM FIT & AUTO-MMPROJ ==================== */
function loadSavedVRAM() {
  try {
    const raw = parseInt(localStorage.getItem("openface-vram-gb") || "0", 10);
    if (VRAM_BUCKETS.includes(raw)) return raw;
  } catch {}
  return 0;
}

function setVRAM(gb) {
  const next = VRAM_BUCKETS.includes(Number(gb)) ? Number(gb) : 0;
  state.vramGB = next;
  try {
    if (typeof localStorage !== "undefined" && typeof localStorage.setItem === "function") {
      localStorage.setItem("openface-vram-gb", String(next));
    }
  } catch {}
  syncVRAMBars();
  renderHomeShelves();
  if (state.catalogLoaded && !state.catalogError) renderCatalog();
  if (state.view === "repo" && state.selectedEntry) {
    if (!state.repoQuantUserPicked) {
      state.repoPullQuant = "";
      initRepoPullState(state.selectedEntry, true);
    }
    renderRepoDetail($("#repo-file-filter")?.value || "");
  }
}

function syncVRAMBars() {
  const cur = String(state.vramGB || 0);
  $$("[data-vram]").forEach((btn) => {
    const active = btn.dataset.vram === cur;
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-pressed", String(active));
  });
  const exploreBar = $("#explore-vram-bar");
  if (exploreBar) {
    exploreBar.classList.toggle("hidden", state.type === "dataset");
  }
}

function estimateMemoryBytes(weightBytes) {
  const w = Number(weightBytes) || 0;
  if (w <= 0) return 0;
  const overhead = Math.max(512 * MIB_BYTES, Math.floor((w * 18) / 100));
  return w + overhead;
}

function classifyHardwareFit(estMemoryBytes, vramGB) {
  const v = Number(vramGB) || 0;
  if (v <= 0) return "";
  const est = Number(estMemoryBytes) || 0;
  if (est <= 0) return "comfortable";
  const vramBytes = v * GIB_BYTES;
  if (est <= vramBytes * 0.82) return "comfortable";
  if (est <= vramBytes * 0.98) return "tight";
  return "wont_fit";
}

function isMMProjPath(p) {
  const s = String(p || "").replace(/\\/g, "/");
  const low = s.toLowerCase();
  if (!low.endsWith(".gguf")) return false;
  const base = low.split("/").pop() || "";
  return base.includes("mmproj");
}

function isAuxiliaryGGUFPath(p) {
  const s = String(p || "").replace(/\\/g, "/").replace(/^\/+/, "");
  const low = s.toLowerCase();
  if (!low.endsWith(".gguf")) return false;
  const parts = low.split("/");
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
    const dir = p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "";
    out.push({
      path: p,
      base: p.split("/").pop() || p,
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
      const fit = classifyHardwareFit(estimateMemoryBytes((Number(quantBytes) || 0) + c.size_bytes), vramGB);
      if (fit === "comfortable") return c;
    }
    for (const c of pool) {
      const fit = classifyHardwareFit(estimateMemoryBytes((Number(quantBytes) || 0) + c.size_bytes), vramGB);
      if (fit === "tight") return c;
    }
    // When every mmproj exceeds the VRAM budget (wont_fit), fall back to the smallest
    // projector to minimize memory pressure (parity with pkg/hwfit.selectBestMMProj).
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

function extractGGUFQuantRank(str) {
  const up = String(str || "").toUpperCase();
  for (const [tok, rank] of KNOWN_GGUF_QUANTS) {
    const idx = up.indexOf(tok);
    if (idx === -1) continue;
    const before = idx > 0 ? up[idx - 1] : "";
    const after = idx + tok.length < up.length ? up[idx + tok.length] : "";
    const bOk = !before || !/[A-Z0-9]/.test(before);
    const aOk = !after || !/[A-Z0-9]/.test(after);
    if (bOk && aOk) return rank;
  }
  return 45;
}

function fitChipLabel(fit) {
  if (fit === "comfortable") return t("hw.fitsComfortably");
  if (fit === "tight") return t("hw.tightFit");
  if (fit === "wont_fit") return t("hw.tooLarge");
  return "";
}

function fitChipClass(fit) {
  if (fit === "comfortable") return "chip-fit-ok";
  if (fit === "tight") return "chip-fit-tight";
  return "chip-fit-large";
}

function renderFitChip(weightBytes, vramGB = state.vramGB) {
  if (!vramGB || vramGB <= 0 || !weightBytes || weightBytes <= 0) return "";
  const est = estimateMemoryBytes(weightBytes);
  const fit = classifyHardwareFit(est, vramGB);
  if (!fit) return "";
  const tip = t("hw.fitTip", { est: formatBytes(est), vram: vramGB });
  return `<span class="chip ${fitChipClass(fit)}" title="${escapeHTML(tip)}">${escapeHTML(fitChipLabel(fit))}</span>`;
}

function cardFitWeightBytes(entry, vramGB = state.vramGB) {
  const minQuant = Number(entry?.min_quant_bytes) || 0;
  if (minQuant > 0) return minQuant;
  const m = entry?.manifest || {};
  const files = Array.isArray(m.files) ? m.files : [];
  if (files.length > 0) {
    const quants = getGGUFQuantOptions(files, vramGB);
    if (quants.length > 0) {
      const rec = quants.find((q) => q.recommended) || quants[quants.length - 1];
      if (rec && rec.totalWeightBytes > 0) return rec.totalWeightBytes;
    }
  }
  return Number(m.total_size_bytes) || Number(entry?.total_size_bytes) || 0;
}

function renderCardFitChip(entry) {
  if (!state.vramGB || state.vramGB <= 0) return "";
  const m = entry?.manifest;
  if (!m || m.repo_type === "dataset") return "";
  return renderFitChip(cardFitWeightBytes(entry, state.vramGB), state.vramGB);
}

function detectEntryFormat(entry) {
  const m = entry?.manifest || {};
  if (m.repo_type === "dataset") return "Dataset";
  const repoID = String(m.repo_id || "");
  const lowID = repoID.toLowerCase();
  const orgLow = lowID.includes("/") ? lowID.split("/")[0] : "";
  const tags = new Set((m.tags || []).map((tg) => String(tg || "").toLowerCase().trim()));
  const files = Array.isArray(m.files) ? m.files : [];
  let hasGGUF = false;
  let hasST = false;
  let hasPickle = false;
  let hasMLX = false;
  for (const f of files) {
    const p = String(f.path || "").toLowerCase();
    if (p.endsWith(".gguf")) hasGGUF = true;
    else if (p.endsWith(".safetensors")) hasST = true;
    else if (/\.(bin|pt|pth|pkl|pickle|ckpt)$/.test(p)) hasPickle = true;
    else if (p.endsWith("weights.npz") || p.includes("mlx")) hasMLX = true;
  }
  const hasTok = (...toks) => toks.some((tok) => new RegExp(`(^|[^a-z0-9])${tok}([^a-z0-9]|$)`).test(lowID));
  if (hasGGUF || tags.has("gguf") || hasTok("gguf")) return "GGUF";
  if (orgLow === "mlx-community" || tags.has("mlx") || tags.has("apple-mlx") || hasMLX || hasTok("mlx")) return "MLX";
  if (tags.has("nvfp4") || tags.has("fp4") || tags.has("mxfp4") || hasTok("nvfp4", "fp4", "mxfp4")) return "NVFP4";
  if (tags.has("exl2") || tags.has("exllamav2") || hasTok("exl2", "exllamav2")) return "EXL2";
  if (tags.has("awq") || hasTok("awq")) return "AWQ";
  if (tags.has("gptq") || hasTok("gptq")) return "GPTQ";
  if (tags.has("fp8") || tags.has("f8_e4m3") || tags.has("fp8_e4m3") || hasTok("fp8")) return "FP8";
  if (tags.has("bf16") || tags.has("bfloat16") || hasTok("bf16", "bfloat16")) return "BF16";
  if (hasST || tags.has("safetensors")) return "Safetensors";
  if (hasPickle) return "PyTorch";
  return "Safetensors";
}

function formatBytes(bytes) {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1000)), units.length - 1);
  return `${(bytes / Math.pow(1000, i)).toFixed(i >= 3 ? 1 : 0)} ${units[i]}`;
}

function formatPieceSize(bytes) {
  if (!bytes || bytes <= 0) return "";
  if (bytes >= 1024 * 1024) return `${Math.round(bytes / (1024 * 1024))} MiB`;
  if (bytes >= 1024) return `${Math.round(bytes / 1024)} KiB`;
  return `${bytes} B`;
}

function seederLabel(n) {
  return n === 1 ? t("card.seederCountOne", { count: n }) : t("card.seederCount", { count: n });
}

function parseBudgetBytes(raw) {
  const s = String(raw || "").trim().toUpperCase().replace(/\s+/g, "");
  if (BUDGET_BYTES[s]) return BUDGET_BYTES[s];
  const m = s.match(/^(\d+(?:\.\d+)?)(MB|GB|TB|PB)$/);
  if (!m) return 0;
  const mult = { MB: 1e6, GB: 1e9, TB: 1e12, PB: 1e15 }[m[2]] || 0;
  const n = parseFloat(m[1]);
  return n > 0 ? Math.floor(n * mult) : 0;
}

function normalizeBudgetLabel(raw) {
  const s = String(raw || "").trim().toUpperCase().replace(/\s+/g, "");
  return /^\d+(?:\.\d+)?(MB|GB|TB|PB)$/.test(s) ? s : "500GB";
}

function safeHTTPSURL(raw) {
  const s = String(raw || "").trim();
  return /^https:\/\/[^\s"'<>]+$/i.test(s) ? s : "";
}

function showToast(msg) {
  const toast = $("#toast");
  if (!toast) return;
  toast.textContent = msg;
  toast.classList.remove("hidden");
  clearTimeout(window.__toastTimer);
  window.__toastTimer = setTimeout(() => toast.classList.add("hidden"), 2400);
}

async function copyText(text, label = t("toast.copied")) {
  const val = String(text ?? "");
  try {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function" && window.isSecureContext) {
      await navigator.clipboard.writeText(val);
      showToast(label);
      return;
    }
  } catch {}
  // Fallback for Tor .onion and plain-HTTP mirrors where navigator.clipboard is unavailable.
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
      showToast(label);
      return;
    }
  } catch {}
  showToast(t("toast.failed"));
}

/* ==================== THEME (SYSTEM + MANUAL TOGGLE) ==================== */
function getCurrentTheme() {
  return document.documentElement.getAttribute("data-theme") === "light" ? "light" : "dark";
}

function applyTheme(theme, persist = true) {
  const next = theme === "light" ? "light" : "dark";
  document.documentElement.setAttribute("data-theme", next);
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute("content", next === "light" ? "#f8f9fb" : "#09090b");
  const btn = $("#theme-toggle");
  if (btn) {
    const label = next === "light" ? t("nav.dark") : t("nav.light");
    btn.setAttribute("aria-label", label);
    btn.setAttribute("title", label);
    btn.setAttribute("aria-pressed", String(next === "light"));
  }
  if (persist) {
    try { localStorage.setItem("openface-theme", next); } catch {}
  }
}

/* ==================== SAFE HISTORY & URL STATE ==================== */
function safeUpdateHistoryURL(nextURL, push = false) {
  if (!window.history) return;
  const currentURL = window.location.pathname + window.location.search + window.location.hash;
  if (nextURL === currentURL) return;
  try {
    if (push && typeof window.history.pushState === "function") {
      window.history.pushState(null, "", nextURL);
    } else if (typeof window.history.replaceState === "function") {
      window.history.replaceState(null, "", nextURL);
    }
  } catch {}
}

function isExploreView(v) {
  return v === "explore" || v === "models" || v === "datasets";
}

function updateDocumentTitle() {
  const base = "OpenFace";
  if (state.view === "repo" && state.selectedEntry?.manifest?.repo_id) {
    const m = state.selectedEntry.manifest;
    document.title = `${m.repo_id}${m.subset ? ` [${m.subset}]` : ""} — ${base}`;
  } else if (isExploreView(state.view)) {
    document.title = `${state.q ? state.q + " · " : ""}${catalogTitle()} — ${base}`;
  } else if (state.view === "swarm") {
    document.title = `${t("swarm.page")} — ${base}`;
  } else if (state.view === "archive") {
    document.title = `${t("archive.page")} — ${base}`;
  } else if (state.view === "node") {
    document.title = `${t("nav.node")} — ${base}`;
  } else if (state.view === "guides") {
    const gTitle = window.OpenFaceGuides?.titleFor(state.openGuide);
    document.title = gTitle ? `${gTitle} · ${t("nav.guides")} — ${base}` : `${t("nav.guides")} — ${base}`;
  } else {
    document.title = t("home.title");
  }
}

function writeURLState(push = false) {
  const cleanPaths = supportsCleanPaths();
  const basePath = cleanPaths ? "/" : String(window.location?.pathname || "/");
  const params = new URLSearchParams();
  if (state.view === "repo" && state.openRepo) {
    const slash = state.openRepo.indexOf("/");
    const rType = slash > 0 && state.openRepo.slice(0, slash) === "dataset" ? "dataset" : "model";
    const rID = slash > 0 ? state.openRepo.slice(slash + 1) : state.openRepo;
    if (cleanPaths) {
      const cleanPath = buildCleanRepoPath(rType, rID, state.openSubset);
      if (cleanPath) {
        safeUpdateHistoryURL(cleanPath, push);
        updateDocumentTitle();
        return;
      }
    }
    params.set("repo", state.openRepo);
    if (state.openSubset) params.set("subset", state.openSubset);
  } else if (isExploreView(state.view)) {
    if (state.q) params.set("q", state.q);
    if (state.status) params.set("status", state.status);
    if (state.official === "1") params.set("official", "1");
    if (state.type === "dataset") params.set("type", "dataset");
    else if (state.type === "model") params.set("type", "model");
    if (state.tier !== "-1") params.set("tier", state.tier);
    if (state.license) params.set("license", state.license);
    if (state.health) params.set("health", state.health);
    if (state.tag) params.set("tag", state.tag);
    if (state.org) params.set("org", state.org);
    if (state.format) params.set("format", state.format);
    if (state.size) params.set("size", state.size);
    if (state.userPickedSort && state.sort !== "endangered") params.set("sort", state.sort);
    if (state.page > 1) params.set("page", String(state.page));
    if (state.limit !== 25) params.set("limit", String(state.limit));
  }
  const qs = params.toString();
  const hash = (state.view === "home" || state.view === "repo")
    ? ""
    : (state.view === "guides" && state.openGuide ? `#guides/${state.openGuide}` : `#${state.view}`);
  safeUpdateHistoryURL(basePath + (qs ? `?${qs}` : "") + hash, push);
  updateDocumentTitle();
}

function readInitialURLState() {
  const params = new URLSearchParams(window.location?.search || "");
  state.q = (params.get("q") || "").trim();
  const st = (params.get("status") || "").toLowerCase();
  state.status = st === "verified" || st === "target" ? st : "";
  const off = (params.get("official") || "").toLowerCase();
  state.official = (off === "1" || off === "true") ? "1" : "";
  const tp = (params.get("type") || "").toLowerCase();
  state.type = tp === "dataset" ? "dataset" : (tp === "model" ? "model" : "");
  const tr = params.get("tier");
  state.tier = tr === "0" || tr === "1" || tr === "2" ? tr : "-1";
  state.license = (params.get("license") || "").trim();
  const hl = (params.get("health") || "").toLowerCase();
  state.health = ["endangered", "vulnerable", "immortal", "rescued"].includes(hl) ? hl : "";
  state.tag = (params.get("tag") || "").trim().toLowerCase();
  state.org = (params.get("org") || "").trim();
  const fm = (params.get("format") || "").toLowerCase();
  state.format = ["gguf", "safetensors", "parquet", "multimodal"].includes(fm) ? fm : "";
  const sz = (params.get("size") || "").toLowerCase();
  state.size = ["lt10g", "10g-50g", "50g-250g", "gt250g"].includes(sz) ? sz : "";
  state.openRepo = (params.get("repo") || "").trim();
  state.openSubset = (params.get("subset") || "").trim();
  if (!state.openRepo) {
    const clean = parseCleanRepoPathname(window.location?.pathname || "");
    if (clean) {
      state.openRepo = `${clean.type}/${clean.repoID}`;
      state.type = clean.type;
    }
  }
  const so = (params.get("sort") || "").toLowerCase();
  const validSorts = new Set(["endangered", "relevance", "size_desc", "size_asc", "seeders_desc", "recent", "name_asc"]);
  if (validSorts.has(so)) {
    state.sort = so;
    state.userPickedSort = true;
  } else {
    state.sort = state.q ? "relevance" : "endangered";
    state.userPickedSort = false;
  }
  const pg = parseInt(params.get("page") || "1", 10);
  state.page = Number.isFinite(pg) && pg >= 1 ? pg : 1;
  const lm = parseInt(params.get("limit") || "25", 10);
  state.limit = [25, 50, 100].includes(lm) ? lm : 25;

  // Decide initial view cleanly (supports /models/{org}/{repo}, /datasets/{org}/{repo}, ?repo=, ?q=, #...)
  const rawHash = (window.location?.hash || "").replace(/^#/, "").toLowerCase();
  if (state.openRepo) {
    state.view = "repo";
  } else if (rawHash === "models") {
    state.view = "models";
    state.type = "model";
  } else if (rawHash === "datasets") {
    state.view = "datasets";
    state.type = "dataset";
  } else if (rawHash === "explore") {
    state.view = state.type === "dataset" ? "datasets" : (state.type === "model" ? "models" : "explore");
  } else if (rawHash === "swarm") {
    state.view = "swarm";
  } else if (rawHash === "archive") {
    state.view = "archive";
  } else if (rawHash === "node" || rawHash === "contribute") {
    state.view = "node";
  } else if (rawHash === "guides" || rawHash.startsWith("guides/")) {
    state.view = "guides";
    state.openGuide = rawHash.startsWith("guides/") ? rawHash.slice("guides/".length) : "";
  } else if (hasExploreParams(params)) {
    state.view = state.type === "dataset" ? "datasets" : (state.type === "model" ? "models" : "explore");
  } else {
    state.view = "home";
  }
}

function hasExploreParams(params) {
  for (const k of ["q", "status", "official", "type", "tier", "license", "health", "tag", "org", "format", "size", "page", "sort"]) {
    if (params.get(k)) return true;
  }
  return false;
}

function navigate(view, opts = {}) {
  closePreviewModal();
  closeCryptoModal();
  if (view === "contribute") view = "node";
  if (!["home", "explore", "models", "datasets", "repo", "swarm", "archive", "node", "guides"].includes(view)) view = "home";

  const prevType = state.type;
  state.view = view;
  if (view === "explore") {
    state.type = "";
    state.prevExploreView = "explore";
  } else if (view === "models") {
    state.type = "model";
    state.prevExploreView = "models";
  } else if (view === "datasets") {
    state.type = "dataset";
    state.prevExploreView = "datasets";
  }
  if (opts.role) state.nodeRole = opts.role;
  if (view === "guides" && opts.guide !== undefined) {
    state.openGuide = opts.guide;
  } else if (view !== "guides") {
    state.openGuide = "";
  }
  if (view !== "repo") {
    state.openRepo = "";
    state.openSubset = "";
  }
  if (isExploreView(view) && prevType !== state.type) {
    state.page = 1;
    state.lastFacetsKey = "";
    if (!opts.keepFilters && state.health) state.health = "";
    if (state.type === "model" && state.format === "parquet") state.format = "";
    if (state.type === "dataset" && (state.format === "safetensors" || state.format === "gguf")) state.format = "";
  }

  $$(".view").forEach((el) => el.classList.remove("active"));
  const targetId = isExploreView(view) ? "view-explore" : `view-${view}`;
  $(`#${targetId}`)?.classList.add("active");

  $$(".nav-link").forEach((btn) => {
    const active = btn.dataset.nav === view || (view === "repo" && btn.dataset.nav === (state.type === "dataset" ? "datasets" : "models"));
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-selected", String(active));
  });

  if (!opts.skipURL) writeURLState(!opts.replaceHistory);
  else updateDocumentTitle();

  if (opts.scroll === "support") {
    renderNodeRole();
    setTimeout(() => $("#support-panel")?.scrollIntoView({ behavior: "smooth", block: "start" }), 30);
  } else {
    window.scrollTo({ top: 0, behavior: "instant" });
  }

  if (isExploreView(view)) {
    syncExploreUI();
    fetchRepos(false, true, false);
  } else if (view === "repo") {
    renderRepoDetail();
  } else if (view === "swarm") {
    ensurePlannerEntries();
    renderRescuePlanner();
  } else if (view === "archive") {
    fetchArchiveJobs();
  } else if (view === "node") {
    renderNodeRole();
  } else if (view === "guides") {
    window.OpenFaceGuides?.render(state.openGuide);
  }
}

window.__openfaceJumpFilter = function (f) {
  state.q = "";
  state.status = "";
  state.official = f?.official || "";
  state.tier = "-1";
  state.license = "";
  state.health = "";
  state.tag = "";
  state.org = "";
  state.format = f?.format || "";
  state.size = "";
  state.page = 1;
  navigate("models", { keepFilters: true });
};

/* ==================== SITE CONFIG & FUNDING ==================== */
async function loadSiteConfig() {
  try {
    const cfgPath = isStaticMode() ? "./site-config.json" : "/site-config.json";
    const res = await fetch(cfgPath);
    if (res.ok) {
      const cfg = await res.json();
      state.siteConfig = { ...state.siteConfig, ...cfg };
    }
  } catch {}
  renderFundingChannels();
  renderOpenProtocols();
  renderNodeRole();
  renderRescuePlanner();
  const origin = effectiveAPIOrigin();
  const snip = $("#home-mirror-snippet");
  const copyBtn = $("#home-mirror-copy");
  const mCmd = `openface-api --upstream-mirror ${origin}`;
  if (snip) snip.textContent = mCmd;
  if (copyBtn) copyBtn.dataset.copy = mCmd;
}

function renderOpenProtocols() {
  const origin = effectiveAPIOrigin();
  const onionURL = String(state.siteConfig.onion_url || DEFAULT_ONION_URL).trim() || DEFAULT_ONION_URL;
  const witnesses = Number(state.stats?.verified_witness_count) || 0;
  const witnessChip = witnesses > 0
    ? `<span class="chip chip-safe">${escapeHTML(witnesses === 1 ? t("stats.witnessOne", { count: witnesses }) : t("stats.witnesses", { count: witnesses }))}</span>`
    : "";

  const snapshotSlimURL = `${origin}/api/v1/snapshot/catalog.jsonl?slim=1`;
  const snapshotFullURL = `${origin}/api/v1/snapshot/catalog.jsonl`;
  const dhtSyncCmd = "openface sync --dht";
  const dhtResolveCmd = "openface resolve --dht <org/repo>";
  const rssURL = `${origin}/feed.xml?tier=0&official=1&org=Qwen`;
  const jsonFeedURL = `${origin}/feed.json?tier=0&official=1`;
  const torznabURL = `${origin}/api/v1/torznab`;
  const nostrWellKnown = `${origin}/.well-known/nostr.json`;
  const nostrEventsURL = `${origin}/api/v1/nostr/events`;
  const apHandle = "@archive@openface.co";
  const apWebFingerURL = `${origin}/.well-known/webfinger?resource=acct:archive@openface.co`;
  const didURL = `${origin}/.well-known/did.json`;
  const codebergCatalogURL = "https://codeberg.org/openface-ai/openface-catalog-mirror";
  const radicleRID = "rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n";
  const radicleCloneCmd = `rad clone ${radicleRID} --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776`;
  const dnsCmd = "openface resolve --dns openface.co --doh https://cloudflare-dns.com/dns-query --require-dnssec";
  const dnsFallbackCmd = "openface resolve --dns openface.fi --doh https://cloudflare-dns.com/dns-query --require-dnssec";
  const ipnsCmd = "openface resolve --ipns openface.co";
  const webhookEnv = "OPENFACE_WEBHOOK_URLS=https://your-hook.example/openface OPENFACE_WEBHOOK_SECRET=<hex>";

  const protocols = [
    {
      title: t("protocols.httpsSnapshot"),
      desc: t("protocols.httpsSnapshotDesc"),
      value: snapshotSlimURL,
      copy: snapshotSlimURL,
      extraCopy: { label: t("protocols.copyFull"), value: snapshotFullURL },
    },
    {
      title: t("protocols.torOnion"),
      desc: t("protocols.torOnionDesc"),
      value: onionURL,
      copy: onionURL,
    },
    {
      title: t("protocols.dht"),
      desc: t("protocols.dhtDesc"),
      value: dhtSyncCmd,
      copy: dhtSyncCmd,
      extraCopy: { label: t("protocols.copyResolve"), value: dhtResolveCmd },
    },
    {
      title: t("protocols.rss"),
      desc: t("protocols.rssDesc"),
      value: rssURL,
      copy: rssURL,
    },
    {
      title: t("protocols.jsonFeed"),
      desc: t("protocols.jsonFeedDesc"),
      value: jsonFeedURL,
      copy: jsonFeedURL,
    },
    {
      title: t("protocols.torznab"),
      desc: t("protocols.torznabDesc"),
      value: torznabURL,
      copy: torznabURL,
    },
    {
      title: t("protocols.nostr"),
      desc: t("protocols.nostrDesc"),
      value: `${nostrWellKnown} · /api/v1/nostr/events`,
      copy: nostrWellKnown,
      extraCopy: { label: t("protocols.copyEvents"), value: nostrEventsURL },
    },
    {
      title: t("protocols.activitypub"),
      desc: t("protocols.activitypubDesc"),
      value: apHandle,
      copy: apHandle,
      extraCopy: { label: "WebFinger", value: apWebFingerURL },
    },
    {
      title: t("protocols.atproto"),
      desc: t("protocols.atprotoDesc"),
      value: didURL,
      copy: didURL,
    },
    {
      title: t("protocols.gitMirror"),
      desc: t("protocols.gitMirrorDesc"),
      value: `${codebergCatalogURL} · ${radicleRID}`,
      copy: codebergCatalogURL,
      extraCopy: { label: "rad clone", value: radicleCloneCmd },
    },
    {
      title: t("protocols.dnssec"),
      desc: t("protocols.dnssecDesc"),
      value: dnsCmd,
      copy: dnsCmd,
      extraCopy: { label: "openface.fi", value: dnsFallbackCmd },
    },
    {
      title: t("protocols.ipns"),
      desc: t("protocols.ipnsDesc"),
      value: ipnsCmd,
      copy: ipnsCmd,
    },
    {
      title: t("protocols.webhooks"),
      desc: t("protocols.webhooksDesc"),
      value: "X-OpenFace-Signature-256: sha256=<hmac>",
      copy: webhookEnv,
    },
  ];

  const cardsHTML = protocols.map((p) => `
    <div class="protocol-card">
      <div class="protocol-head">
        <span class="protocol-title">${escapeHTML(p.title)}</span>
      </div>
      <p class="protocol-desc">${escapeHTML(p.desc)}</p>
      <div class="protocol-endpoint">
        <code title="${escapeHTML(p.value)}">${escapeHTML(p.value)}</code>
        <div class="protocol-btn-group">
          <button type="button" class="copy-btn" data-copy="${escapeHTML(p.copy)}">${ht("start.copy")}</button>
          ${p.extraCopy ? `<button type="button" class="copy-btn" data-copy="${escapeHTML(p.extraCopy.value)}">${escapeHTML(p.extraCopy.label)}</button>` : ""}
        </div>
      </div>
    </div>
  `).join("");

  const html = `
    <div class="panel">
      <div class="shelf-head" style="margin-bottom:4px;">
        <div>
          <h2 style="margin:0 0 4px;">${ht("protocols.title")}</h2>
          <p class="muted" style="margin:0;font-size:0.85rem;">${ht("protocols.desc")}</p>
        </div>
      </div>
      <div class="protocols-grid">${cardsHTML}</div>
    </div>
    <div class="witness-panel">
      <div class="witness-panel-copy">
        <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:4px;">
          <h3 style="margin:0;">${ht("witness.title")}</h3>
          ${witnessChip}
        </div>
        <p>${ht("witness.desc")}</p>
      </div>
      <a class="btn-outline" href="${escapeHTML(BECOME_WITNESS_URL)}" target="_blank" rel="noopener noreferrer">${ht("witness.becomeLink")}</a>
    </div>
  `;

  const homeEl = $("#home-protocols-section");
  if (homeEl) homeEl.innerHTML = html;
  const nodeEl = $("#node-protocols-section");
  if (nodeEl) nodeEl.innerHTML = html;
}

function renderFundingChannels() {
  const box = $("#fund-channels-list");
  if (!box) return;
  const cfg = state.siteConfig;
  const rows = [];

  const ocURL = safeHTTPSURL(cfg.opencollective_url);
  if (ocURL) {
    rows.push(`<div class="infra-row"><span>Open Source Collective</span><a class="copy-inline" href="${escapeHTML(ocURL)}" target="_blank" rel="noopener">${ht("node.sponsor")}</a></div>`);
  }
  const ghURL = safeHTTPSURL(cfg.github_sponsors_url);
  if (ghURL) {
    rows.push(`<div class="infra-row"><span>GitHub Sponsors</span><a class="copy-inline" href="${escapeHTML(ghURL)}" target="_blank" rel="noopener">${ht("node.sponsor")}</a></div>`);
  }
  if (cfg.contact_email) {
    rows.push(`<div class="infra-row"><span>${ht("node.university")}</span><a class="copy-inline" href="mailto:${escapeHTML(cfg.contact_email)}">${ht("node.contact")}</a></div>`);
  }
  const c = cfg.crypto || {};
  const nets = [c.btc && "BTC", c.eth && "ETH", c.sol && "SOL", c.xmr && "XMR"].filter(Boolean);
  if (nets.length) {
    rows.push(`<div class="infra-row"><span>${ht("node.crypto")} (${nets.join(" / ")})</span><button type="button" class="copy-inline" id="open-crypto-btn">${ht("node.view")}</button></div>`);
  }
  rows.push(`<div class="infra-row"><span>${ht("node.donate")}</span><button type="button" class="copy-inline" data-nav="swarm">${ht("node.simulator")}</button></div>`);
  if (cfg.github_repo) {
    rows.push(`<div class="infra-row"><span>${ht("node.source")}</span><a class="text-link-sm" href="https://github.com/${escapeHTML(cfg.github_repo)}" target="_blank" rel="noopener">${escapeHTML(cfg.github_repo)} →</a></div>`);
  }
  rows.push(`<div class="infra-row"><span>Codeberg Mirror</span><a class="text-link-sm" href="https://codeberg.org/openface-ai/openface" target="_blank" rel="noopener">codeberg.org/openface-ai/openface →</a></div>`);
  rows.push(`<div class="infra-row"><span>Radicle P2P (<code>rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n</code>)</span><button type="button" class="copy-inline" data-copy="rad clone rad:z2hKdoupZfFStHJheoc8UjD6MkQ4n --seed z6Mkt7SBHSvu9Kjw26RRNzZSXPRNnRzijppkWszxbZ22gKRM@openface.cx:8776">${ht("start.copy")}</button></div>`);

  box.innerHTML = rows.join("");
  $("#open-crypto-btn")?.addEventListener("click", openCryptoModal);
}

function openCryptoModal() {
  lastModalFocusEl = document.activeElement;
  const c = state.siteConfig.crypto || {};
  const blocks = [];
  if (c.btc) blocks.push(`<div class="code-box"><div class="code-box-head"><span>Bitcoin (BTC · Taproot)</span><button type="button" class="copy-btn" data-copy="${escapeHTML(c.btc)}">${ht("start.copy")}</button></div><pre>${escapeHTML(c.btc)}</pre></div>`);
  if (c.eth) blocks.push(`<div class="code-box"><div class="code-box-head"><span>Ethereum / EVM (ETH / USDC)</span><button type="button" class="copy-btn" data-copy="${escapeHTML(c.eth)}">${ht("start.copy")}</button></div><pre>${escapeHTML(c.eth)}</pre></div>`);
  if (c.sol) blocks.push(`<div class="code-box"><div class="code-box-head"><span>Solana (SOL / USDC)</span><button type="button" class="copy-btn" data-copy="${escapeHTML(c.sol)}">${ht("start.copy")}</button></div><pre>${escapeHTML(c.sol)}</pre></div>`);
  if (c.xmr) blocks.push(`<div class="code-box"><div class="code-box-head"><span>Monero (XMR)</span><button type="button" class="copy-btn" data-copy="${escapeHTML(c.xmr)}">${ht("start.copy")}</button></div><pre>${escapeHTML(c.xmr)}</pre></div>`);
  $("#crypto-modal-body").innerHTML = `<p class="muted" style="margin:0;font-size:0.84rem;">${ht("node.funding")}</p>${blocks.join("")}`;
  $("#crypto-backdrop").classList.remove("hidden");
  $("#crypto-modal").classList.remove("hidden");
  $("#crypto-close-btn")?.focus();
}

function closeCryptoModal() {
  const modal = $("#crypto-modal");
  const wasOpen = Boolean(modal && !modal.classList.contains("hidden"));
  $("#crypto-backdrop")?.classList.add("hidden");
  modal?.classList.add("hidden");
  if (wasOpen && lastModalFocusEl && typeof lastModalFocusEl.focus === "function") {
    try { lastModalFocusEl.focus(); } catch {}
    lastModalFocusEl = null;
  }
}

/* ==================== STATIC SNAPSHOT MODE (ZERO-BACKEND) ==================== */
const STATIC_NOISY_TAGS = new Set([
  "safetensors", "llm", "apache-2.0", "mit", "endpoints_compatible",
  "transformers", "pytorch", "text-generation", "conversational",
  "custom_code", "autotrain_compatible",
]);

function isSafeStaticDetailPath(p) {
  if (typeof p !== "string") return false;
  if (!p.startsWith("data/repos/") || !p.endsWith(".json")) return false;
  if (p.includes("..") || p.includes("\\") || /[\x00-\x1f\x7f?#]/.test(p)) return false;
  return /^data\/repos\/[0-9a-f]{2}\/[0-9a-f]{16,64}\.json$/.test(p);
}

function formatStaticTimestamp(raw) {
  const s = String(raw || "").trim();
  if (!s) return "";
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return s;
  return d.toISOString().replace("T", " ").replace(/:\d{2}\.\d+Z$/, " UTC");
}

function canonicalStaticLicense(raw) {
  const s = String(raw || "").trim();
  switch (s.toLowerCase()) {
    case "mit": return "MIT";
    case "apache-2.0": return "Apache-2.0";
    case "odc-by": return "ODC-BY";
    case "cc-by-4.0": return "CC-BY-4.0";
    case "cc-by-sa-4.0": return "CC-BY-SA-4.0";
    case "cc0-1.0": return "CC0-1.0";
    case "bsd-3-clause": return "BSD-3-Clause";
    case "gpl-3.0": return "GPL-3.0";
    case "lgpl-3.0": return "LGPL-3.0";
    default: return s;
  }
}

function normalizeStaticEntry(raw) {
  if (!raw || typeof raw !== "object") return null;
  const rm = raw.manifest && typeof raw.manifest === "object" ? raw.manifest : {};
  const repoID = String(rm.repo_id || "").trim();
  if (!repoID) return null;
  const repoType = String(rm.repo_type || "").toLowerCase() === "dataset" ? "dataset" : "model";
  const totalBytes = Number(rm.total_size_bytes ?? rm.total_bytes ?? 0) || 0;
  const seeders = Number(raw.seeder_count ?? raw.active_seeders ?? 0) || 0;
  const tier = Number.isFinite(Number(rm.tier ?? raw.tier)) ? Number(rm.tier ?? raw.tier) : 1;
  const verifiedOrg = Boolean(raw.verified_org ?? raw.official_org);
  const hasTorrent = raw.has_torrent_blob !== undefined ? Boolean(raw.has_torrent_blob) : (raw.status === "verified");
  const minQuant = Number(raw.min_quant_bytes ?? raw.min_gguf_bytes ?? 0) || 0;
  const fileCount = Number(raw.file_count ?? rm.file_count ?? (Array.isArray(rm.files) ? rm.files.length : 0)) || 0;
  const health = raw.health || (seeders >= 10 ? "immortal" : seeders >= 3 ? "vulnerable" : "endangered");
  const sec = rm.security && typeof rm.security === "object" ? rm.security : { status: "unknown" };
  const formats = Array.isArray(raw.formats)
    ? raw.formats.map((f) => String(f || "").toLowerCase()).filter(Boolean)
    : [];
  const detailPath = isSafeStaticDetailPath(raw.detail_path) ? raw.detail_path : "";
  const repoKey = String(raw.repo_key || `${repoType}/${repoID.toLowerCase()}${rm.subset ? "::" + String(rm.subset).toLowerCase() : ""}`);

  return {
    ...raw,
    status: hasTorrent ? "verified" : (raw.status || "target"),
    has_torrent_blob: hasTorrent,
    verified_org: verifiedOrg,
    official_org: verifiedOrg,
    seeder_count: seeders,
    active_seeders: seeders,
    syncing_count: Number(raw.syncing_count) || 0,
    tracker_leechers: Number(raw.tracker_leechers) || 0,
    health,
    tier,
    file_count: fileCount,
    min_quant_bytes: minQuant,
    min_gguf_bytes: minQuant,
    verified_witnesses: Number(raw.verified_witnesses) || 0,
    has_pickle_files: Boolean(raw.has_pickle_files || sec.has_pickle_files),
    has_python_code: Boolean(raw.has_python_code || sec.has_python_code),
    upstream_status: String(raw.upstream_status || ""),
    revision_count: Number(raw.revision_count) || (Array.isArray(raw.revisions) && raw.revisions.length > 0 ? 1 + raw.revisions.length : 0),
    formats,
    repo_key: repoKey,
    detail_path: detailPath,
    manifest: {
      ...rm,
      repo_id: repoID,
      repo_type: repoType,
      revision: String(rm.revision || rm.commit_sha || ""),
      commit_sha: String(rm.commit_sha || rm.revision || ""),
      subset: String(rm.subset || ""),
      tier,
      license: String(rm.license || ""),
      tags: Array.isArray(rm.tags) ? rm.tags : [],
      summary: String(rm.summary || ""),
      total_size_bytes: totalBytes,
      total_bytes: totalBytes,
      file_count: fileCount,
      infohash_v1: String(rm.infohash_v1 || ""),
      infohash_v2: String(rm.infohash_v2 || ""),
      magnet_uri: String(rm.magnet_uri || ""),
      security: sec,
    },
  };
}

function renderStaticSnapshotBanner() {
  if (!isStaticMode()) return;
  let banner = $("#static-snapshot-banner");
  const mainEl = document.querySelector("main");
  if (!mainEl) return;
  if (!banner) {
    banner = document.createElement("div");
    banner.id = "static-snapshot-banner";
    banner.setAttribute("role", "status");
    banner.style.cssText = "border-bottom:1px solid var(--border, #27272a);background:var(--bg-elevated, rgba(255,255,255,0.03));padding:8px 16px;font-size:0.82rem;color:var(--text-secondary, #a1a1aa);";
    mainEl.insertBefore(banner, mainEl.firstChild);
  }
  clearElement(banner);
  const inner = document.createElement("div");
  inner.className = "shell";
  inner.style.cssText = "display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;";

  const left = document.createElement("div");
  left.style.cssText = "display:flex;align-items:center;gap:8px;flex-wrap:wrap;";
  const badge = document.createElement("span");
  badge.className = "chip chip-safe";
  badge.textContent = "Read-Only Static Snapshot";
  left.appendChild(badge);

  const ts = formatStaticTimestamp(state.staticConfig?.generated_at || state.stats?.generated_at);
  const text = document.createElement("span");
  text.textContent = ts
    ? `Snapshot built ${ts} · Zero-backend mode (search, filter, magnet URIs, and openface CLI commands work offline).`
    : "Zero-backend static snapshot mode (search, filter, magnet URIs, and openface CLI commands work offline).";
  left.appendChild(text);

  inner.appendChild(left);
  banner.appendChild(inner);
  updateArchiveFormStaticState();
}

function updateArchiveFormStaticState() {
  if (!isStaticMode()) return;
  const form = $("#archive-form");
  if (!form) return;
  const submitBtn = form.querySelector('button[type="submit"]');
  if (submitBtn) {
    submitBtn.disabled = true;
    submitBtn.title = "Archive submissions require a live OpenFace API server";
  }
  const fb = $("#archive-feedback");
  if (fb) {
    const ts = formatStaticTimestamp(state.staticConfig?.generated_at || state.stats?.generated_at);
    fb.style.color = "var(--text-secondary)";
    fb.textContent = ts
      ? `Read-only static snapshot (${ts}) — live archive submissions are unavailable without a backend API.`
      : "Read-only static snapshot — live archive submissions are unavailable without a backend API.";
  }
}

async function loadStaticConfig() {
  if (state.staticConfig) return state.staticConfig;
  if (!state.staticConfigPromise) {
    state.staticConfigPromise = fetch("./data/static-config.json")
      .then((res) => (res.ok ? res.json() : null))
      .then((cfg) => {
        if (cfg && typeof cfg === "object") {
          state.staticConfig = cfg;
          if (cfg.static_mode === true) {
            state.staticMode = true;
          }
        }
        return state.staticConfig;
      })
      .catch(() => null);
  }
  const cfg = await state.staticConfigPromise;
  if (isStaticMode()) renderStaticSnapshotBanner();
  return cfg;
}

async function activateStaticFallback() {
  const cfg = await loadStaticConfig();
  if (!cfg || cfg.static_mode !== true) return false;
  state.staticMode = true;
  renderStaticSnapshotBanner();
  return true;
}

async function ensureStaticCatalog() {
  if (Array.isArray(state.staticCatalog)) return state.staticCatalog;
  if (!state.staticCatalogPromise) {
    state.staticCatalogPromise = fetch("./data/catalog-slim.json")
      .then((res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return res.json();
      })
      .then((raw) => {
        const list = Array.isArray(raw) ? raw : (Array.isArray(raw?.items) ? raw.items : []);
        const normalized = [];
        for (const item of list) {
          const norm = normalizeStaticEntry(item);
          if (norm) normalized.push(norm);
        }
        state.staticCatalog = normalized;
        return normalized;
      })
      .catch((err) => {
        state.staticCatalogPromise = null;
        throw err;
      });
  }
  return state.staticCatalogPromise;
}

function staticEntryMatchesFormat(entry, fmt) {
  const f = String(fmt || "").toLowerCase().trim();
  if (!f) return true;
  if (Array.isArray(entry.formats) && entry.formats.includes(f)) return true;
  const m = entry.manifest || {};
  const repoLower = String(m.repo_id || "").toLowerCase();
  const sumLower = String(m.summary || "").toLowerCase();
  const tags = new Set((m.tags || []).map((tg) => String(tg || "").toLowerCase().trim()));
  if (f === "gguf") return repoLower.includes("gguf") || tags.has("gguf");
  if (f === "safetensors") return tags.has("safetensors");
  if (f === "parquet") return m.repo_type === "dataset" && tags.has("parquet");
  if (f === "multimodal") {
    const mmTags = ["multimodal", "vision", "image-to-text", "text-to-image", "text-to-video", "image-to-video", "audio", "speech", "automatic-speech-recognition", "text-to-speech", "diffusion", "ocr", "vlm", "video"];
    if (mmTags.some((kw) => tags.has(kw))) return true;
    const mmKws = ["-vl-", "vl-", "vision", "flux", "wan2", "whisper", "kokoro", "chatterbox", "sam2", "stable-diffusion", "ocr", "qwen-image", "molmo"];
    return mmKws.some((kw) => repoLower.includes(kw) || sumLower.includes(kw));
  }
  return true;
}

function staticSizeBounds(sizeBucket) {
  switch (String(sizeBucket || "").toLowerCase()) {
    case "lt10g": return [0, 10e9];
    case "10g-50g": return [10e9, 50e9];
    case "50g-250g": return [50e9, 250e9];
    case "gt250g": return [250e9, 0];
    default: return [0, 0];
  }
}

function scoreStaticSearchTokens(entry, tokens) {
  const m = entry.manifest || {};
  const repoLower = String(m.repo_id || "").toLowerCase();
  const slash = repoLower.indexOf("/");
  const orgLower = slash > 0 ? repoLower.slice(0, slash) : "";
  const repoName = slash >= 0 ? repoLower.slice(slash + 1) : repoLower;
  const subLower = String(m.subset || "").toLowerCase();
  const sumLower = String(m.summary || "").toLowerCase();
  const licLower = String(m.license || "").toLowerCase();
  const typeLower = String(m.repo_type || "").toLowerCase();
  const ih2Lower = String(m.infohash_v2 || "").toLowerCase();
  const ih1Lower = String(m.infohash_v1 || "").toLowerCase();
  const tagsLower = (m.tags || []).map((tg) => String(tg || "").toLowerCase());

  let total = 0;
  for (const tok of tokens) {
    let sc = 0;
    if (repoLower === tok || repoName === tok) sc += 200;
    else if (repoName.startsWith(tok) || repoLower.startsWith(tok)) sc += 100;
    else if (repoLower.includes(tok)) sc += 60;
    if (orgLower && orgLower === tok) sc += 60;
    if (subLower) {
      if (subLower === tok) sc += 70;
      else if (subLower.includes(tok)) sc += 45;
    }
    for (const tg of tagsLower) {
      if (tg === tok) { sc += 45; break; }
      if (tg.includes(tok)) { sc += 25; break; }
    }
    if (sumLower.includes(tok)) sc += 20;
    if (licLower.includes(tok)) sc += 15;
    if (typeLower === tok) sc += 10;
    if (tok.length >= 8 && ((ih2Lower && ih2Lower.startsWith(tok)) || (ih1Lower && ih1Lower.startsWith(tok)))) {
      sc += 180;
    }
    if (sc === 0) return { score: 0, matched: false };
    total += sc;
  }
  return { score: total, matched: true };
}

function queryStaticCatalog(entries, opts = {}) {
  const q = String(opts.q || "").trim();
  const tokens = q ? q.toLowerCase().split(/\s+/).filter(Boolean).slice(0, 12) : [];
  const repoType = String(opts.type || "").toLowerCase().trim();
  const status = String(opts.status || "").toLowerCase().trim();
  const official = opts.official === "1" || opts.official === true;
  const tierNum = (opts.tier !== undefined && opts.tier !== "" && opts.tier !== "-1") ? Number(opts.tier) : -1;
  const lic = String(opts.license || "").toLowerCase().trim();
  const health = String(opts.health || "").toLowerCase().trim();
  const tag = String(opts.tag || "").toLowerCase().trim();
  const orgRaw = String(opts.org || "").trim();
  const orgSet = orgRaw
    ? new Set(orgRaw.split(",").map((s) => s.trim().toLowerCase()).filter(Boolean).slice(0, 25))
    : null;
  const format = String(opts.format || "").toLowerCase().trim();
  const [bucketMin, bucketMax] = staticSizeBounds(opts.size);
  const minBytes = Number(opts.min_bytes) > 0 ? Number(opts.min_bytes) : bucketMin;
  const maxBytes = Number(opts.max_bytes) > 0 ? Number(opts.max_bytes) : bucketMax;
  const vramGB = Number(opts.vramGB) > 0 ? Number(opts.vramGB) : 0;
  const dedupe = Boolean(opts.dedupe);

  const licenseCounts = new Map();
  const licenseLabels = new Map();
  const tagCounts = new Map();
  const matched = [];

  for (const e of entries) {
    const m = e.manifest || {};
    if (repoType && m.repo_type !== repoType) continue;

    // Facets scoped to requested repoType (matches pkg/catalog/store.go)
    const rawLic = String(m.license || "").trim();
    if (rawLic) {
      const lk = rawLic.toLowerCase();
      licenseCounts.set(lk, (licenseCounts.get(lk) || 0) + 1);
      const canon = canonicalStaticLicense(rawLic);
      if (!licenseLabels.has(lk) || (licenseLabels.get(lk) === lk && canon !== lk)) {
        licenseLabels.set(lk, canon);
      }
    }
    for (const tg of m.tags || []) {
      const tl = String(tg || "").toLowerCase().trim();
      if (!tl || tl.includes(":") || STATIC_NOISY_TAGS.has(tl)) continue;
      tagCounts.set(tl, (tagCounts.get(tl) || 0) + 1);
    }

    if (status === "verified" && !e.has_torrent_blob) continue;
    if (status === "target" && e.has_torrent_blob) continue;
    if (official && !e.verified_org) continue;
    if (tierNum >= 0 && m.tier !== tierNum) continue;
    if (health) {
      if (health === "rescued") {
        if (!e.has_torrent_blob || (e.upstream_status !== "deleted" && e.upstream_status !== "gated")) continue;
      } else if (String(e.health || "").toLowerCase() !== health) {
        continue;
      }
    }
    if (lic && !String(m.license || "").toLowerCase().includes(lic)) continue;
    if (tag && !(m.tags || []).some((tg) => String(tg || "").toLowerCase().trim() === tag)) continue;
    if (orgSet) {
      const rid = String(m.repo_id || "");
      const org = rid.includes("/") ? rid.slice(0, rid.indexOf("/")).toLowerCase() : "";
      if (!orgSet.has(org)) continue;
    }
    if (format && !staticEntryMatchesFormat(e, format)) continue;
    const sz = Number(m.total_size_bytes) || 0;
    if (minBytes > 0 && sz < minBytes) continue;
    if (maxBytes > 0 && sz > maxBytes) continue;
    if (vramGB > 0 && m.repo_type !== "dataset") {
      const fitBytes = cardFitWeightBytes(e, vramGB);
      if (fitBytes > 0 && classifyHardwareFit(estimateMemoryBytes(fitBytes), vramGB) === "wont_fit") {
        continue;
      }
    }

    let score = 0;
    if (tokens.length > 0) {
      const res = scoreStaticSearchTokens(e, tokens);
      if (!res.matched) continue;
      score = res.score;
    }
    matched.push({ entry: e, score, subsetCount: 0 });
  }

  let sortMode = String(opts.sort || "").toLowerCase().trim();
  if (!sortMode && tokens.length > 0) sortMode = "relevance";
  if (sortMode === "newest") sortMode = "recent";
  else if (sortMode === "largest") sortMode = "size_desc";
  else if (sortMode === "smallest") sortMode = "size_asc";
  else if (sortMode === "seeders") sortMode = "seeders_desc";

  const cmpTie = (a, b) => {
    if (Boolean(a.has_torrent_blob) !== Boolean(b.has_torrent_blob)) return a.has_torrent_blob ? -1 : 1;
    if (Boolean(a.verified_org) !== Boolean(b.verified_org)) return a.verified_org ? -1 : 1;
    const aSafe = a.manifest?.security?.status === "safe";
    const bSafe = b.manifest?.security?.status === "safe";
    if (aSafe !== bSafe) return aSafe ? -1 : 1;
    if ((a.manifest?.tier ?? 1) !== (b.manifest?.tier ?? 1)) return (a.manifest?.tier ?? 1) - (b.manifest?.tier ?? 1);
    if ((a.seeder_count || 0) !== (b.seeder_count || 0)) return (b.seeder_count || 0) - (a.seeder_count || 0);
    const aid = String(a.manifest?.repo_id || "").toLowerCase();
    const bid = String(b.manifest?.repo_id || "").toLowerCase();
    if (aid !== bid) return aid < bid ? -1 : 1;
    const asub = String(a.manifest?.subset || "").toLowerCase();
    const bsub = String(b.manifest?.subset || "").toLowerCase();
    return asub < bsub ? -1 : (asub > bsub ? 1 : 0);
  };

  const entryUpdatedMs = (e) => {
    const raw = e.updated_at || e.manifest?.created_at || "";
    const ms = raw ? Date.parse(raw) : 0;
    return Number.isFinite(ms) ? ms : 0;
  };
  const coveragePct = (e) => {
    const sh = e.slice_health;
    if (sh && sh.total_slices > 1) return Number(sh.coverage_pct) || 0;
    return (e.seeder_count || 0) > 0 ? 100 : 0;
  };

  if (sortMode === "relevance") {
    matched.sort((x, y) => (y.score - x.score) || cmpTie(x.entry, y.entry));
  } else if (sortMode === "size_desc") {
    matched.sort((x, y) => ((y.entry.manifest?.total_size_bytes || 0) - (x.entry.manifest?.total_size_bytes || 0)) || cmpTie(x.entry, y.entry));
  } else if (sortMode === "size_asc") {
    matched.sort((x, y) => ((x.entry.manifest?.total_size_bytes || 0) - (y.entry.manifest?.total_size_bytes || 0)) || cmpTie(x.entry, y.entry));
  } else if (sortMode === "seeders_desc") {
    matched.sort((x, y) => ((y.entry.seeder_count || 0) - (x.entry.seeder_count || 0)) || cmpTie(x.entry, y.entry));
  } else if (sortMode === "recent") {
    matched.sort((x, y) => (entryUpdatedMs(y.entry) - entryUpdatedMs(x.entry)) || cmpTie(x.entry, y.entry));
  } else if (sortMode === "name_asc") {
    matched.sort((x, y) => {
      const aid = String(x.entry.manifest?.repo_id || "").toLowerCase();
      const bid = String(y.entry.manifest?.repo_id || "").toLowerCase();
      if (aid !== bid) return aid < bid ? -1 : 1;
      const asub = String(x.entry.manifest?.subset || "").toLowerCase();
      const bsub = String(y.entry.manifest?.subset || "").toLowerCase();
      return asub < bsub ? -1 : (asub > bsub ? 1 : 0);
    });
  } else {
    matched.sort((x, y) => {
      const a = x.entry;
      const b = y.entry;
      if (Boolean(a.has_torrent_blob) !== Boolean(b.has_torrent_blob)) return a.has_torrent_blob ? -1 : 1;
      const aRes = (a.upstream_status === "deleted" || a.upstream_status === "gated") && (a.seeder_count || 0) < 10;
      const bRes = (b.upstream_status === "deleted" || b.upstream_status === "gated") && (b.seeder_count || 0) < 10;
      if (aRes !== bRes) return aRes ? -1 : 1;
      if ((a.manifest?.tier ?? 1) !== (b.manifest?.tier ?? 1)) return (a.manifest?.tier ?? 1) - (b.manifest?.tier ?? 1);
      if ((a.seeder_count || 0) !== (b.seeder_count || 0)) return (a.seeder_count || 0) - (b.seeder_count || 0);
      const ca = coveragePct(a);
      const cb = coveragePct(b);
      if (ca !== cb) return ca - cb;
      const aModel = a.manifest?.repo_type !== "dataset";
      const bModel = b.manifest?.repo_type !== "dataset";
      if (aModel !== bModel) return aModel ? -1 : 1;
      const aid = String(a.manifest?.repo_id || "");
      const bid = String(b.manifest?.repo_id || "");
      if (aid !== bid) return aid < bid ? -1 : 1;
      const asub = String(a.manifest?.subset || "");
      const bsub = String(b.manifest?.subset || "");
      return asub < bsub ? -1 : (asub > bsub ? 1 : 0);
    });
  }

  let rows = matched;
  if (dedupe && rows.length > 1) {
    const seen = new Map();
    const deduped = [];
    for (const r of rows) {
      const m = r.entry.manifest || {};
      const rk = `${m.repo_type || "model"}:${String(m.repo_id || "").toLowerCase()}`;
      if (seen.has(rk)) {
        deduped[seen.get(rk)].subsetCount++;
        continue;
      }
      r.subsetCount = 1;
      seen.set(rk, deduped.length);
      deduped.push(r);
    }
    rows = deduped;
  }

  const total = rows.length;
  const limit = Number(opts.limit) > 0 ? Number(opts.limit) : Math.max(25, total);
  const page = Math.max(1, Number(opts.page) || 1);
  const totalPages = total > 0 ? Math.max(1, Math.ceil(total / limit)) : 1;
  const offset = (page - 1) * limit;
  const slice = rows.slice(offset, offset + limit).map((r) => (
    dedupe && r.subsetCount > 1 ? { ...r.entry, subset_count: r.subsetCount } : r.entry
  ));

  const topFacetList = (map, labelMap, maxItems) => Array.from(map.entries())
    .map(([k, count]) => ({ value: labelMap ? (labelMap.get(k) || k) : k, count }))
    .sort((a, b) => (b.count - a.count) || a.value.localeCompare(b.value))
    .slice(0, maxItems);

  return {
    items: slice,
    count: slice.length,
    total,
    page,
    limit,
    total_pages: totalPages,
    offset,
    facets: {
      licenses: topFacetList(licenseCounts, licenseLabels, 20),
      tags: topFacetList(tagCounts, null, 16),
    },
  };
}

async function fetchStaticRepoDetail(entryOrSpec, signal) {
  let detailPath = isSafeStaticDetailPath(entryOrSpec?.detail_path) ? entryOrSpec.detail_path : "";
  if (!detailPath) {
    const catalog = await ensureStaticCatalog();
    const wantType = entryOrSpec?.repo_type === "dataset" ? "dataset" : "model";
    const wantID = String(entryOrSpec?.repo_id || "").toLowerCase();
    const wantSub = String(entryOrSpec?.subset || "").toLowerCase();
    let match = catalog.find((e) =>
      e.manifest?.repo_type === wantType &&
      String(e.manifest?.repo_id || "").toLowerCase() === wantID &&
      String(e.manifest?.subset || "").toLowerCase() === wantSub
    );
    if (!match && !wantSub) {
      match = catalog.find((e) =>
        e.manifest?.repo_type === wantType &&
        String(e.manifest?.repo_id || "").toLowerCase() === wantID
      );
    }
    if (match && isSafeStaticDetailPath(match.detail_path)) {
      detailPath = match.detail_path;
    }
  }
  if (!isSafeStaticDetailPath(detailPath)) return null;
  const res = await fetch(`./${detailPath}`, signal ? { signal } : undefined);
  if (!res.ok) return null;
  const full = await res.json();
  if (!full || !full.manifest) return null;
  const norm = normalizeStaticEntry({ ...full, detail_path: detailPath });
  if (norm) norm.__hydrated = true;
  return norm;
}

/* ==================== LIVE DATA FETCHING ==================== */
async function fetchStats() {
  if (isStaticMode()) {
    try {
      await loadStaticConfig();
      const res = await fetch("./data/stats.json");
      if (!res.ok) return;
      state.stats = await res.json();
      renderStats(state.stats);
      renderStaticSnapshotBanner();
    } catch (err) {
      console.error("static stats error", err);
    }
    return;
  }
  try {
    const res = await fetch("/api/v1/stats");
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    state.stats = await res.json();
    renderStats(state.stats);
  } catch (err) {
    if (await activateStaticFallback()) {
      await fetchStats();
      fetchHomeShelves();
      fetchArchiveJobs();
      if (isExploreView(state.view)) fetchRepos(false, true, false);
      else if (state.view === "repo") openRepoFromURL();
      else if (state.view === "swarm") ensurePlannerEntries();
      return;
    }
    console.error("stats error", err);
  }
}

function renderStats(st) {
  const verified = Number(st.verified_repos) || 0;
  const total = Number(st.total_repos) || 0;
  const models = Number(st.total_models) || 0;
  const datasets = Number(st.total_datasets) || 0;
  const autoNodes = Number(st.active_seed_nodes) || 0;
  const syncingNodes = Number(st.active_syncing_nodes) || 0;
  const swarmSeeders = Number(st.active_swarm_seeders) || 0;
  const maxSeeders = Number(st.max_swarm_seeders) || 0;
  const activeDL = Number(st.active_swarm_leechers) || 0;
  const rescued = Number(st.rescued_count) || 0;
  const witnesses = Number(st.verified_witness_count) || 0;
  const queued = Number(st.queued_jobs) || 0;

  // Homepage telemetry bar
  $("#stat-verified").textContent = verified.toLocaleString();
  $("#stat-verified-bytes").textContent = verified > 0
    ? `${formatBytes(st.verified_bytes)} · ${models} ${t("stats.models")} · ${datasets} ${t("stats.datasets")}`
    : `${models} ${t("stats.models")} · ${datasets} ${t("stats.datasets")}`;

  const displaySeeders = Math.max(swarmSeeders, autoNodes);
  $("#stat-seeders").textContent = displaySeeders.toLocaleString();
  const seedParts = [];
  if (!(isStaticMode() && autoNodes === 0 && maxSeeders > 0)) {
    seedParts.push(autoNodes === 1 ? t("stats.uniqueNodeOne", { count: autoNodes }) : t("stats.uniqueNodes", { count: autoNodes }));
  }
  if (maxSeeders > 0) seedParts.push(t("stats.peakPerSwarm", { count: maxSeeders }));
  $("#stat-seeders-sub").textContent = seedParts.join(" · ");

  $("#stat-leechers").textContent = activeDL.toLocaleString();
  const dlParts = [];
  if (syncingNodes > 0) dlParts.push(`${syncingNodes} ${t("card.syncing")}`);
  dlParts.push(`${queued} ${t("stats.queued")}`);
  if (activeDL === 0 && syncingNodes === 0) dlParts.unshift(t("stats.p2pDownloading"));
  $("#stat-leechers-sub").textContent = dlParts.join(" · ");

  const pct = Number(st.tier0_coverage_pct) || 0;
  $("#stat-coverage").textContent = `${pct}%`;
  $("#stat-coverage-bar").style.width = `${pct}%`;
  const covParts = [];
  if (rescued > 0) covParts.push(t("stats.rescuedCount", { count: rescued }));
  if (witnesses > 0) covParts.push(witnesses === 1 ? t("stats.witnessOne", { count: witnesses }) : t("stats.witnesses", { count: witnesses }));
  covParts.push(t("stats.catalogTotal", { count: total.toLocaleString() }));
  $("#stat-coverage-sub").textContent = covParts.join(" · ");

  const rescuedPill = $("#home-pill-rescued");
  if (rescuedPill) {
    rescuedPill.textContent = rescued > 0 ? t("home.rescuedCount", { count: rescued }) : t("home.rescued");
  }

  // Swarm Health page live telemetry cards
  if ($("#swarm-stat-nodes")) {
    $("#swarm-stat-nodes").textContent = autoNodes.toLocaleString();
    $("#swarm-stat-nodes-sub").textContent = syncingNodes > 0
      ? t("swarm.nodesSyncing", { count: syncingNodes })
      : t("swarm.nodesActive");
  }
  if ($("#swarm-stat-seeders")) {
    $("#swarm-stat-seeders").textContent = displaySeeders.toLocaleString();
    $("#swarm-stat-seeders-sub").textContent = maxSeeders > 0
      ? t("swarm.seedersPeak", { count: maxSeeders })
      : t("swarm.seedersTracked");
  }
  if ($("#swarm-stat-leechers")) {
    $("#swarm-stat-leechers").textContent = activeDL.toLocaleString();
    $("#swarm-stat-leechers-sub").textContent = queued === 1
      ? t("swarm.jobsQueuedOne", { count: queued })
      : t("swarm.jobsQueued", { count: queued });
  }
  if ($("#swarm-stat-rescued")) {
    $("#swarm-stat-rescued").textContent = rescued.toLocaleString();
    const wLabel = witnesses === 1 ? t("stats.witnessOne", { count: witnesses }) : t("stats.witnesses", { count: witnesses });
    $("#swarm-stat-rescued-sub").innerHTML = rescued > 0
      ? `<button type="button" class="text-link-sm" data-jump-health="rescued">${ht("swarm.viewRescued", { count: rescued })}</button> · ${escapeHTML(wLabel)}`
      : ht("swarm.zeroUpstreamDeleted", { witnesses: wLabel });
  }

  // Swarm survival breakdown bar
  const imm = Number(st.immortal_count) || 0;
  const vul = Number(st.vulnerable_count) || 0;
  const end = Number(st.endangered_count) || 0;
  const partialSlices = Number(st.partial_slice_repos) || 0;
  const sum = Math.max(1, imm + vul + end);
  $("#swarm-cnt-immortal").textContent = imm;
  $("#swarm-cnt-vulnerable").textContent = vul;
  $("#swarm-cnt-endangered").textContent = end;
  const partialEl = $("#swarm-cnt-partial");
  if (partialEl) {
    if (partialSlices > 0) {
      partialEl.textContent = `(${t("swarm.partialSlices", { count: partialSlices.toLocaleString() })})`;
      partialEl.hidden = false;
    } else {
      partialEl.textContent = "";
      partialEl.hidden = true;
    }
  }
  $("#sbar-immortal").style.width = `${Math.max(imm ? 3 : 0, Math.round((imm / sum) * 100))}%`;
  $("#sbar-vulnerable").style.width = `${Math.max(vul ? 3 : 0, Math.round((vul / sum) * 100))}%`;
  $("#sbar-endangered").style.width = `${Math.max(end ? 3 : 0, Math.round((end / sum) * 100))}%`;
  $("#swarm-live-meta").textContent = t("swarm.liveMeta", { verified, seeders: displaySeeders, leechers: activeDL });
  renderOpenProtocols();
}

function renderHomeShelves() {
  if (state.homeFeatured) {
    $("#home-featured-grid").innerHTML = state.homeFeatured.length
      ? state.homeFeatured.map((e, i) => renderRepoCard(e, "home-feat", i)).join("")
      : `<div class="panel muted">${ht("home.emptyFeatured")}</div>`;
  }
  if (state.homeEndangered) {
    $("#home-endangered-grid").innerHTML = state.homeEndangered.length
      ? state.homeEndangered.map((e, i) => renderRepoCard(e, "home-end", i)).join("")
      : `<div class="panel muted">${ht("home.emptyEndangered")}</div>`;
  }
}

async function fetchHomeShelves() {
  if (isStaticMode()) {
    try {
      const catalog = await ensureStaticCatalog();
      let featPage = queryStaticCatalog(catalog, {
        status: "verified", type: "model", official: "1",
        min_bytes: 1_000_000_000, sort: "seeders_desc", dedupe: true, limit: 4,
      });
      if (!featPage.items.length) {
        featPage = queryStaticCatalog(catalog, {
          status: "verified", type: "model", sort: "seeders_desc", dedupe: true, limit: 4,
        });
      }
      state.homeFeatured = featPage.items;
      const featKeys = new Set(state.homeFeatured.map((e) => `${e.manifest?.repo_type || "model"}:${String(e.manifest?.repo_id || "").toLowerCase()}`));
      const endPage = queryStaticCatalog(catalog, {
        status: "verified", tier: "0", sort: "endangered", dedupe: true, limit: 8,
      });
      const raw = endPage.items || [];
      const uniqueEnd = raw.filter((e) => !featKeys.has(`${e.manifest?.repo_type || "model"}:${String(e.manifest?.repo_id || "").toLowerCase()}`));
      state.homeEndangered = (uniqueEnd.length >= 4 ? uniqueEnd : raw).slice(0, 4);
    } catch (err) {
      console.error("static home shelves error", err);
    } finally {
      renderHomeShelves();
    }
    return;
  }
  try {
    const [featRes, endRes] = await Promise.all([
      fetch("/api/v1/repos?status=verified&type=model&official=1&min_bytes=1000000000&sort=seeders_desc&dedupe=1&limit=4&slim=1"),
      fetch("/api/v1/repos?status=verified&tier=0&sort=endangered&dedupe=1&limit=8&slim=1"),
    ]);
    const featKeys = new Set();
    if (featRes.ok) {
      let d = await featRes.json();
      if (!Array.isArray(d.items) || d.items.length === 0) {
        const fb = await fetch("/api/v1/repos?status=verified&type=model&sort=seeders_desc&dedupe=1&limit=4&slim=1");
        if (fb.ok) d = await fb.json();
      }
      state.homeFeatured = d.items || [];
      for (const e of state.homeFeatured) {
        featKeys.add(`${e.manifest?.repo_type || "model"}:${String(e.manifest?.repo_id || "").toLowerCase()}`);
      }
    }
    if (endRes.ok) {
      const d = await endRes.json();
      const raw = d.items || [];
      const uniqueEnd = raw.filter((e) => !featKeys.has(`${e.manifest?.repo_type || "model"}:${String(e.manifest?.repo_id || "").toLowerCase()}`));
      state.homeEndangered = (uniqueEnd.length >= 4 ? uniqueEnd : raw).slice(0, 4);
    }
  } catch (err) {
    console.error("home shelves error", err);
  } finally {
    renderHomeShelves();
  }
}

async function ensurePlannerEntries() {
  if (state.plannerLoaded || state.plannerLoading) return;
  state.plannerLoading = true;
  state.plannerFailed = false;
  try {
    if (isStaticMode()) {
      const catalog = await ensureStaticCatalog();
      const page = queryStaticCatalog(catalog, {
        status: "verified", sort: "endangered", limit: 500,
      });
      state.allEntries = page.items || [];
      state.plannerLoaded = true;
      return;
    }
    const res = await fetch("/api/v1/swarm/endangered?limit=500&verified=true&slim=1&include_slices=1");
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    state.allEntries = data.items || [];
    state.plannerLoaded = true;
  } catch (err) {
    state.plannerFailed = true;
    console.error("planner fetch error", err);
  } finally {
    state.plannerLoading = false;
    renderRescuePlanner();
  }
}

async function fetchRepos(scrollToTop = false, allowPageClamp = true, pushHistory = false) {
  const seq = ++state.fetchSeq;
  if (state.fetchAbort) {
    try { state.fetchAbort.abort(); } catch {}
  }
  const controller = typeof AbortController !== "undefined" ? new AbortController() : null;
  state.fetchAbort = controller;

  const params = new URLSearchParams();
  if (state.q) params.set("q", state.q);
  if (state.status) params.set("status", state.status);
  if (state.official === "1") params.set("official", "1");
  if (state.type) params.set("type", state.type);
  if (state.tier !== "-1") params.set("tier", state.tier);
  if (state.license) params.set("license", state.license);
  if (state.health) params.set("health", state.health);
  if (state.tag) params.set("tag", state.tag);
  if (state.org) params.set("org", state.org);
  if (state.format) params.set("format", state.format);
  if (state.size) params.set("size", state.size);
  if (state.sort) params.set("sort", state.sort);
  const useDedupe = state.type === "dataset" && !state.q && !state.tag && !state.org;
  if (useDedupe) params.set("dedupe", "1");
  params.set("page", String(state.page));
  params.set("limit", String(state.limit));
  params.set("slim", "1");

  writeURLState(pushHistory);

  try {
    let data;
    if (isStaticMode()) {
      const catalog = await ensureStaticCatalog();
      if (seq !== state.fetchSeq) return;
      data = queryStaticCatalog(catalog, {
        q: state.q,
        status: state.status,
        official: state.official,
        type: state.type,
        tier: state.tier,
        license: state.license,
        health: state.health,
        tag: state.tag,
        org: state.org,
        format: state.format,
        size: state.size,
        sort: state.sort,
        dedupe: useDedupe,
        page: state.page,
        limit: state.limit,
      });
    } else {
      const res = await fetch(`/api/v1/repos?${params.toString()}`, controller ? { signal: controller.signal } : undefined);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      data = await res.json();
      if (seq !== state.fetchSeq) return;
    }

    const total = Number(data.total ?? (data.items || []).length);
    const totalPages = Math.max(1, Number(data.total_pages ?? 1));
    if (allowPageClamp && state.page > totalPages && total > 0) {
      state.page = totalPages;
      return fetchRepos(scrollToTop, false);
    }

    state.catalogLoaded = true;
    state.catalogError = "";
    state.filteredEntries = data.items || [];
    state.total = total;
    state.totalPages = totalPages;
    if (data.facets) {
      state.facets = data.facets;
      renderFacets();
    }
    renderCatalog();
    renderResultsMeta();
    renderPagination();

    if (scrollToTop) {
      $(".explore-main")?.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  } catch (err) {
    if (err && err.name === "AbortError") return;
    if (seq !== state.fetchSeq) return;
    if (!isStaticMode() && await activateStaticFallback()) {
      return fetchRepos(scrollToTop, allowPageClamp, false);
    }
    state.catalogError = err.message;
    renderCatalog();
  }
}

/* ==================== RENDERING HELPERS ==================== */
function entryHasPickle(entry) {
  const m = entry?.manifest || {};
  return Boolean(entry?.has_pickle_files || m.security?.has_pickle_files);
}

function entryHasPythonCode(entry) {
  const m = entry?.manifest || {};
  if (entry?.has_python_code || m.security?.has_python_code) return true;
  return (m.files || []).some((f) => /\.(py|pyc|pyo)$/i.test(String(f.path || "")));
}

function entryPythonFiles(entry) {
  const m = entry?.manifest || {};
  if (Array.isArray(entry?.python_files) && entry.python_files.length) return entry.python_files;
  if (Array.isArray(m.security?.python_files) && m.security.python_files.length) return m.security.python_files;
  return (m.files || []).map((f) => f.path).filter((p) => /\.(py|pyc|pyo)$/i.test(String(p || "")));
}

function isHFGated(m) {
  return (m.tags || []).some((t) => String(t).toLowerCase() === "hf-gated");
}

function isOversizedForPublicWorker(m) {
  return (m.total_size_bytes || 0) > 250e9;
}

function defaultRepoPullP2P(entry) {
  if (!entry) return false;
  if (entry.upstream_status === "deleted" || entry.upstream_status === "gated") return true;
  return Boolean(entry.has_torrent_blob && (Number(entry.seeder_count) || 0) > 0);
}

function getGGUFQuantOptions(files, vramGB = state.vramGB) {
  const allGGUFs = (Array.isArray(files) ? files : []).filter((f) => String(f.path || "").toLowerCase().endsWith(".gguf"));
  if (!allGGUFs.length) return [];
  const mmprojs = findMMProjFiles(allGGUFs);
  const ggufs = allGGUFs.filter((f) => !isMMProjPath(f.path) && !isAuxiliaryGGUFPath(f.path));
  if (!ggufs.length) return [];

  const splitGroups = new Map();
  const singles = [];
  for (const f of ggufs) {
    const p = String(f.path || "");
    const match = p.match(/^(.+)-(\d{4,5})-of-(\d{4,5})\.gguf$/i);
    if (match) {
      const prefix = match[1];
      const key = prefix.toLowerCase();
      if (!splitGroups.has(key)) splitGroups.set(key, { prefix, count: 0, totalSize: 0, paths: [] });
      const g = splitGroups.get(key);
      g.count += 1;
      g.totalSize += Math.max(0, Number(f.size_bytes) || 0);
      g.paths.push(p);
    } else {
      singles.push(f);
    }
  }
  const opts = [];
  for (const f of singles) {
    const p = String(f.path || "");
    const base = p.split("/").pop() || p;
    const dir = p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "";
    const sizeBytes = Math.max(0, Number(f.size_bytes) || 0);
    const mmproj = selectBestMMProj(mmprojs, dir, sizeBytes, vramGB);
    const totalWeightBytes = sizeBytes + (mmproj ? mmproj.size_bytes : 0);
    const estMemoryBytes = estimateMemoryBytes(totalWeightBytes);
    const fit = classifyHardwareFit(estMemoryBytes, vramGB);
    opts.push({
      value: "exact:" + p,
      shortName: base,
      baseLabel: `${base} (${formatBytes(sizeBytes)})`,
      label: `${base} (${formatBytes(sizeBytes)})`,
      testStr: p,
      sizeBytes,
      mmproj,
      totalWeightBytes,
      estMemoryBytes,
      fit,
      qualityRank: extractGGUFQuantRank(base),
      recommended: false,
      filePaths: [p],
    });
  }
  for (const g of splitGroups.values()) {
    const base = g.prefix.split("/").pop() || g.prefix;
    const dir = g.prefix.includes("/") ? g.prefix.slice(0, g.prefix.lastIndexOf("/")) : "";
    const glob = g.prefix + "-*-of-*.gguf";
    const sizeBytes = g.totalSize;
    const mmproj = selectBestMMProj(mmprojs, dir, sizeBytes, vramGB);
    const totalWeightBytes = sizeBytes + (mmproj ? mmproj.size_bytes : 0);
    const estMemoryBytes = estimateMemoryBytes(totalWeightBytes);
    const fit = classifyHardwareFit(estMemoryBytes, vramGB);
    opts.push({
      value: "glob:" + glob,
      shortName: base,
      baseLabel: `${base} (${g.count} shards, ${formatBytes(sizeBytes)})`,
      label: `${base} (${g.count} shards, ${formatBytes(sizeBytes)})`,
      testStr: g.prefix,
      sizeBytes,
      mmproj,
      totalWeightBytes,
      estMemoryBytes,
      fit,
      qualityRank: extractGGUFQuantRank(base),
      recommended: false,
      filePaths: g.paths,
    });
  }

  opts.sort((a, b) => (b.qualityRank - a.qualityRank) || (b.sizeBytes - a.sizeBytes) || a.shortName.localeCompare(b.shortName));

  if (vramGB > 0) {
    const best = opts.find((o) => o.fit === "comfortable") || opts.find((o) => o.fit === "tight") || null;
    if (best) best.recommended = true;
    for (const o of opts) {
      const fLbl = fitChipLabel(o.fit);
      o.label = `${o.recommended ? "★ " : ""}${o.baseLabel}${fLbl ? ` · ${fLbl}` : ""}`;
    }
  }
  return opts;
}

function buildPullCommand(m, origin, seedOrOpts = true, withHFCache = false) {
  const opts = (typeof seedOrOpts === "object" && seedOrOpts !== null)
    ? seedOrOpts
    : { seed: Boolean(seedOrOpts), hfCache: Boolean(withHFCache) };
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const p2pFlag = opts.p2p === true ? "--p2p " : (opts.p2p === false ? "--http " : "");
  const hfFlag = opts.hfCache ? "--hf-cache " : "";
  const typeFlag = rType !== "model" ? `--type ${rType} ` : "";
  const subFlag = m?.subset ? ` --subset ${shellQuote(m.subset)}` : "";
  let fileFlag = "";
  const quant = String(opts.quant || "");
  const mmprojPath = String(opts.mmproj || "");
  if (opts.exactFile) {
    fileFlag = ` --file ${shellQuote(opts.exactFile)}`;
  } else if (opts.include) {
    fileFlag = ` --include ${shellQuote(opts.include)}`;
  } else if (quant.startsWith("exact:")) {
    fileFlag = ` --file ${shellQuote(quant.slice(6))}`;
    if (mmprojPath) fileFlag += ` --file ${shellQuote(mmprojPath)}`;
  } else if (quant.startsWith("glob:")) {
    fileFlag = ` --include ${shellQuote(quant.slice(5))}`;
    if (mmprojPath) fileFlag += ` --include ${shellQuote(mmprojPath)}`;
  }
  const target = opts.target || (opts.ollama ? "ollama" : "");
  const targetFlag = target === "ollama"
    ? " --ollama"
    : target === "lmstudio"
    ? " --lmstudio"
    : target === "comfyui"
    ? " --comfyui"
    : "";
  const seedFlag = opts.seed ? " --seed" : "";
  const apiOrigin = isStaticMode() ? effectiveAPIOrigin() : (origin || effectiveAPIOrigin());
  const catFlag = apiOrigin && apiOrigin !== "https://openface.co" ? ` --catalog ${shellQuote(apiOrigin)}` : "";
  return `openface pull ${p2pFlag}${hfFlag}${typeFlag}${shellQuote(m?.repo_id || "")}${subFlag}${fileFlag}${targetFlag}${seedFlag}${catFlag}`;
}

function extractGGUFQuantLabel(str) {
  const up = String(str || "").toUpperCase();
  for (const [tok] of KNOWN_GGUF_QUANTS) {
    const idx = up.indexOf(tok);
    if (idx === -1) continue;
    const before = idx > 0 ? up[idx - 1] : "";
    const after = idx + tok.length < up.length ? up[idx + tok.length] : "";
    const bOk = !before || !/[A-Z0-9]/.test(before);
    const aOk = !after || !/[A-Z0-9]/.test(after);
    if (bOk && aOk) return tok;
  }
  return "";
}

function buildRunCommand(m, origin, opts = {}) {
  const subFlag = m?.subset ? ` --subset ${shellQuote(m.subset)}` : "";
  const vramFlag = opts.vramGB > 0 ? ` --vram ${Number(opts.vramGB)}` : "";
  let fileFlag = "";
  const quant = String(opts.quant || "");
  const mmprojPath = String(opts.mmproj || "");
  if (quant.startsWith("exact:")) {
    fileFlag = ` --file ${shellQuote(quant.slice(6))}`;
    if (mmprojPath) fileFlag += ` --file ${shellQuote(mmprojPath)}`;
  } else if (quant.startsWith("glob:")) {
    const qTok = extractGGUFQuantLabel(quant.slice(5));
    if (qTok) {
      // `openface run --quant` auto-attaches VLM mmproj; --file and --quant are mutually exclusive.
      fileFlag = ` --quant ${shellQuote(qTok)}`;
    } else {
      const shards = Array.isArray(opts.filePaths) ? opts.filePaths.filter(Boolean) : [];
      if (shards.length > 0) {
        fileFlag = shards.map((p) => ` --file ${shellQuote(p)}`).join("");
        if (mmprojPath && !shards.includes(mmprojPath)) {
          fileFlag += ` --file ${shellQuote(mmprojPath)}`;
        }
      }
    }
  }
  const apiOrigin = isStaticMode() ? effectiveAPIOrigin() : (origin || effectiveAPIOrigin());
  const catFlag = apiOrigin && apiOrigin !== "https://openface.co" ? ` --catalog ${shellQuote(apiOrigin)}` : "";
  return `openface run ${shellQuote(m?.repo_id || "")}${subFlag}${vramFlag}${fileFlag}${catFlag}`;
}

function buildCLIIndexCommand(m, origin) {
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const tierNum = Number.isInteger(Number(m?.tier)) && Number(m.tier) >= 0 && Number(m.tier) <= 2 ? Number(m.tier) : 1;
  const tokenPrefix = isHFGated(m) ? "HF_TOKEN=<your-hf-token> " : "";
  const chunkFlag = isOversizedForPublicWorker(m) ? " --max-archive-size 250GB" : "";
  const apiOrigin = isStaticMode() ? effectiveAPIOrigin() : (origin || effectiveAPIOrigin());
  return `${tokenPrefix}openface index-hf --type ${rType} --repo ${shellQuote(m?.repo_id || "")} --tier ${tierNum}${chunkFlag} --out ./indexed\n# Authorized witness nodes can also append: --publish ${shellQuote(apiOrigin)} --sign-key witness.key`;
}

function renderRepoName(entry, asLink = false) {
  const m = entry?.manifest || {};
  const s = String(m.repo_id || "");
  const rType = m.repo_type === "dataset" ? "dataset" : "model";
  const check = entry?.verified_org ? verifiedIcon(t("card.official")) : "";
  const href = asLink ? buildRepoHref(m) : "";
  const idx = s.indexOf("/");
  if (idx <= 0 || idx === s.length - 1) {
    const label = asLink
      ? `<a class="repo-name-link" href="${escapeHTML(href)}" data-open-link="1" title="${escapeHTML(s)}">${escapeHTML(s)}</a>`
      : `<span>${escapeHTML(s)}</span>`;
    return `<span class="repo-id">${label}${check}</span>`;
  }
  const org = s.slice(0, idx);
  const name = s.slice(idx + 1);
  const nameEl = asLink
    ? `<a class="repo-name-link" href="${escapeHTML(href)}" data-open-link="1" title="${escapeHTML(s)}">${escapeHTML(name)}</a>`
    : `<span title="${escapeHTML(s)}">${escapeHTML(name)}</span>`;
  return `<span class="repo-id"><button type="button" class="repo-org-btn" data-org="${escapeHTML(org)}" data-repo-type="${rType}" title="${ht("card.filter")}${escapeHTML(org)}">${escapeHTML(org)}</button>${check}<span class="repo-slash">/</span>${nameEl}</span>`;
}

function formatEntrySummary(entry) {
  const m = entry?.manifest || {};
  const raw = String(m.summary || "").trim();
  const low = raw.toLowerCase();
  if (
    raw &&
    low !== "open-source ai repository tracked in openface." &&
    low !== "open-source ai repository tracked under openface canonical packing spec v1."
  ) {
    return raw;
  }

  const typeLabel = m.repo_type === "dataset" ? t("card.dataset") : t("card.model");
  const org = String(m.repo_id || "").includes("/") ? String(m.repo_id).split("/")[0] : "";
  const fCount = Math.max(Array.isArray(m.files) ? m.files.length : 0, Number(entry?.file_count || 0));
  const cleanTags = (m.tags || [])
    .map((t) => String(t || "").trim())
    .filter((t) => t && !t.includes(":") && !["safetensors", "pytorch", "transformers", "endpoints_compatible", "autotrain_compatible", "custom_code", "text-generation", "conversational", "llm", "mit", "apache-2.0"].includes(t.toLowerCase()))
    .slice(0, 3);

  const parts = [];
  if (entry?.subset_count > 1) {
    parts.push(`${typeLabel}${t("card.partitions", { count: entry.subset_count })}`);
  } else if (m.subset) {
    const partInfo = m.part_total > 1 ? ` (${t("card.part")} ${m.part_index}/${m.part_total})` : "";
    parts.push(`${typeLabel}${t("card.partition")} ${m.subset}${partInfo}`);
  } else if (org) {
    parts.push(`${org} ${typeLabel.toLowerCase()}${t("card.archive")}`);
  } else {
    parts.push(`${typeLabel}${t("card.archive")}`);
  }

  if (fCount > 0) {
    parts.push(`${fCount} ${fCount === 1 ? t("card.filesOne") : t("card.files")}`);
  }
  if (m.piece_length > 0 && entry?.has_torrent_blob) {
    parts.push(`${formatPieceSize(m.piece_length)} ${t("card.pieces")}`);
  }
  if (cleanTags.length) {
    parts.push(cleanTags.join(", "));
  }
  return parts.join(" · ");
}

function formatSignedBytes(bytes) {
  const n = Number(bytes);
  if (!Number.isFinite(n) || Math.abs(n) < 1) return "";
  return `${n > 0 ? "+" : "-"}${formatBytes(Math.abs(n))}`;
}

function formatShortDate(raw) {
  const s = String(raw || "").trim();
  if (!s) return "";
  const d = new Date(s);
  if (Number.isNaN(d.getTime()) || d.getUTCFullYear() < 1971) return "";
  return d.toISOString().slice(0, 10);
}

function getRevisionCount(entry) {
  if (!entry || typeof entry !== "object") return 0;
  const explicit = Number(entry.revision_count) || 0;
  const histLen = Array.isArray(entry.revisions) ? entry.revisions.length : 0;
  const inferred = histLen > 0 ? 1 + histLen : 0;
  return Math.max(explicit, inferred);
}

const DEFAULT_PUBLIC_TRACKERS = [
  "udp://tracker.openface.co:6969/announce",
  "udp://tracker.opentrackr.org:1337/announce",
  "https://tracker.aburaya.live:443/announce",
  "https://tracker.pmman.tech:443/announce",
  "udp://open.stealth.si:80/announce",
  "udp://tracker.torrent.eu.org:451/announce",
  "udp://exodus.desync.com:6969/announce",
  "udp://open.demonii.com:1337/announce",
];

function isBitTorrentNativeEntry(e) {
  if (!e || typeof e !== "object") return false;
  if (String(e.upstream_status || "").trim().toLowerCase() === "bittorrent_native") return true;
  const tags = Array.isArray(e?.manifest?.tags) ? e.manifest.tags : [];
  return tags.some((tag) => String(tag).trim().toLowerCase() === "bittorrent-native");
}

function hasManifestWebSeeds(m) {
  const ws = Array.isArray(m?.webseeds) ? m.webseeds : (Array.isArray(m?.web_seeds) ? m.web_seeds : []);
  return ws.some((u) => String(u || "").trim().length > 0);
}

function effectiveMagnetURI(m) {
  if (!m || typeof m !== "object") return "";
  const raw = String(m.magnet_uri || "").trim();
  if (raw) return raw;
  const v1 = String(m.infohash_v1 || "").trim().toLowerCase();
  if (!/^[0-9a-f]{40}$/.test(v1)) return "";
  const parts = [`xt=urn:btih:${v1}`];
  const dn = String(m.repo_id || "").trim();
  if (dn) parts.push(`dn=${encodeURIComponent(dn)}`);
  const manifestTrackers = Array.isArray(m.trackers)
    ? m.trackers.map((tr) => String(tr || "").trim()).filter((tr) => /^(?:udp|https):\/\//i.test(tr))
    : [];
  const trackers = manifestTrackers.length > 0 ? manifestTrackers : DEFAULT_PUBLIC_TRACKERS;
  for (const tr of trackers) {
    parts.push(`tr=${encodeURIComponent(tr)}`);
  }
  return `magnet:?${parts.join("&")}`;
}

function buildHFCommitLink(entryOrManifest, sha, displayLen = 7) {
  const isEntry = Boolean(entryOrManifest && typeof entryOrManifest === "object" && entryOrManifest.manifest);
  const e = isEntry ? entryOrManifest : { manifest: entryOrManifest };
  const m = e.manifest || {};
  const clean = String(sha || "").trim();
  const shortSHA = clean ? clean.slice(0, displayLen) : "HEAD";
  if (isBitTorrentNativeEntry(e) && !hasManifestWebSeeds(m)) {
    return `<code title="${escapeHTML(clean || shortSHA)}">${escapeHTML(shortSHA)}</code>`;
  }
  const validSHA = /^[0-9a-f]{7,40}$/i.test(clean);
  const encRepo = encodeRepoPath(m?.repo_id);
  if (validSHA && encRepo) {
    const prefix = m?.repo_type === "dataset" ? "datasets/" : "";
    return `<a class="drift-commit-link" href="https://huggingface.co/${prefix}${encRepo}/commit/${encodeURIComponent(clean)}" target="_blank" rel="noopener noreferrer" data-stop-open="1" title="${escapeHTML(clean)}"><code>${escapeHTML(shortSHA)}</code></a>`;
  }
  return `<code title="${escapeHTML(clean || shortSHA)}">${escapeHTML(shortSHA)}</code>`;
}

function buildRevisionPullCommand(m, revSHA, origin) {
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const typeFlag = rType !== "model" ? `--type ${rType} ` : "";
  const subFlag = m?.subset ? ` --subset ${shellQuote(m.subset)}` : "";
  const revFlag = revSHA ? ` --rev ${shellQuote(revSHA)}` : "";
  const apiOrigin = isStaticMode() ? effectiveAPIOrigin() : (origin || effectiveAPIOrigin());
  const catFlag = apiOrigin && apiOrigin !== "https://openface.co" ? ` --catalog ${shellQuote(apiOrigin)}` : "";
  return `openface pull ${typeFlag}${shellQuote(m?.repo_id || "")}${subFlag}${revFlag}${catFlag}`;
}

function getDriftPresentation(drift, sha7) {
  switch (drift?.class) {
    case "docs_only":
      return {
        tone: "info",
        bannerClass: "drift-info",
        chipClass: "chip-drift-info",
        chipLabel: t("card.driftDocs"),
        headline: t("drift.docsBanner", { sha: sha7 }),
      };
    case "config_fix":
      return {
        tone: "accent",
        bannerClass: "drift-accent",
        chipClass: "chip-drift-accent",
        chipLabel: t("card.driftConfig"),
        headline: t("drift.configBanner", { sha: sha7 }),
      };
    case "weights_added":
      return {
        tone: "accent",
        bannerClass: "drift-accent",
        chipClass: "chip-drift-accent",
        chipLabel: t("card.driftWeightsAdded"),
        headline: t("drift.weightsAddedBanner", { sha: sha7 }),
      };
    case "weights_modified":
      return {
        tone: "warn",
        bannerClass: "drift-warn",
        chipClass: "chip-drift-warn",
        chipLabel: t("card.driftWeightsModified"),
        headline: t("drift.weightsModifiedBanner", { sha: sha7 }),
      };
    case "destructive_or_unsafe":
      return {
        tone: "danger",
        bannerClass: "drift-danger",
        chipClass: "chip-drift-danger",
        chipLabel: `⚠ ${t("card.driftDanger")}`,
        headline: t("drift.dangerBanner"),
      };
    default:
      return null;
  }
}

function getActiveSemanticDrift(e) {
  if (!e || e.upstream_ahead !== true || !e.drift || typeof e.drift !== "object") {
    return null;
  }
  const entryUpSHA = String(e.upstream_commit_sha || "").trim().toLowerCase();
  const driftUpSHA = String(e.drift.upstream_commit_sha || "").trim().toLowerCase();
  if (entryUpSHA && driftUpSHA && entryUpSHA !== driftUpSHA) {
    return null;
  }
  return e.drift;
}

function renderSemanticDriftBanner(e) {
  const m = e?.manifest || {};
  const drift = getActiveSemanticDrift(e);
  if (!drift) return "";
  const upSHA = String(drift.upstream_commit_sha || e.upstream_commit_sha || e.upstream_latest_rev || "").trim();
  const sha7 = upSHA ? upSHA.slice(0, 7) : "HEAD";
  const meta = getDriftPresentation(drift, sha7);
  if (!meta) return "";

  const commitLink = buildHFCommitLink(e, upSHA, 7);
  const commitDate = formatShortDate(drift.commit_date);
  const commitTitle = String(drift.commit_title || "").trim();
  const pinnedShort = String(m.revision || "").slice(0, 12);

  const metaBits = [];
  if (commitTitle) metaBits.push(`<span class="drift-commit-title">${escapeHTML(commitTitle)}</span>`);
  metaBits.push(commitLink);
  if (commitDate) metaBits.push(`<span class="mono-sm">${escapeHTML(commitDate)}</span>`);

  const detailLines = [];
  const unsafeFiles = Array.isArray(drift.new_unsafe_files) ? drift.new_unsafe_files.filter(Boolean) : [];
  const remWeights = Number(drift.removed_weights) || 0;
  const modWeights = Number(drift.modified_weights) || 0;
  const addWeights = Number(drift.added_weights) || 0;
  const calloutParts = [];
  if (unsafeFiles.length > 0) {
    const shown = unsafeFiles.slice(0, 6).map((f) => `<code class="drift-file-code drift-file-unsafe">${escapeHTML(f)}</code>`).join(" ");
    const extra = unsafeFiles.length > 6 ? ` <span class="mono-sm">+${unsafeFiles.length - 6}</span>` : "";
    calloutParts.push(`<span><strong>${ht("drift.unsafeFiles")}</strong> ${shown}${extra}</span>`);
  }
  if (remWeights > 0) {
    calloutParts.push(`<span class="drift-stat-pill drift-stat-danger">${escapeHTML(remWeights === 1 ? t("drift.removedWeightsOne", { count: remWeights }) : t("drift.removedWeights", { count: remWeights }))}</span>`);
  }
  if (modWeights > 0) {
    calloutParts.push(`<span class="drift-stat-pill drift-stat-warn">${escapeHTML(modWeights === 1 ? t("drift.modifiedWeightsOne", { count: modWeights }) : t("drift.modifiedWeights", { count: modWeights }))}</span>`);
  }
  if (addWeights > 0) {
    calloutParts.push(`<span class="drift-stat-pill drift-stat-accent">${escapeHTML(addWeights === 1 ? t("drift.addedWeightsOne", { count: addWeights }) : t("drift.addedWeights", { count: addWeights }))}</span>`);
  }
  if (drift.soft_delete_suspected) {
    calloutParts.push(`<span class="drift-stat-pill drift-stat-danger">${ht("drift.softDelete")}</span>`);
  }
  if (calloutParts.length > 0) {
    detailLines.push(`<div class="drift-callouts">${calloutParts.join(" ")}</div>`);
  }

  const sampleFiles = Array.isArray(drift.sample_changed) ? drift.sample_changed.filter(Boolean) : [];
  const added = Number(drift.added_files) || 0;
  const modified = Number(drift.modified_files) || 0;
  const removed = Number(drift.removed_files) || 0;
  const totalChanged = added + modified + removed;
  const deltaStr = formatSignedBytes(drift.size_delta_bytes);

  const footParts = [];
  if (sampleFiles.length > 0) {
    const shown = sampleFiles.slice(0, 6).map((f) => `<code class="drift-file-code">${escapeHTML(f)}</code>`).join(" ");
    const extra = totalChanged > sampleFiles.slice(0, 6).length ? ` <span class="mono-sm">+${totalChanged - sampleFiles.slice(0, 6).length}</span>` : "";
    footParts.push(`<span>${ht("drift.changedFiles")} ${shown}${extra}</span>`);
  } else if (drift.summary) {
    footParts.push(`<span>${escapeHTML(drift.summary)}</span>`);
  }
  if (totalChanged > 0) {
    footParts.push(`<span class="rev-diff-counts"><span class="rev-diff-add">+${added}</span> <span class="rev-diff-mod">~${modified}</span> <span class="rev-diff-rem">-${removed}</span>${deltaStr ? ` <span class="drift-delta">(${escapeHTML(deltaStr)})</span>` : ""}</span>`);
  } else if (deltaStr) {
    footParts.push(`<span class="mono-sm">${escapeHTML(deltaStr)}</span>`);
  }
  if (pinnedShort) {
    footParts.push(`<span class="drift-pinned">${ht("drift.pinnedSnapshot", { rev: pinnedShort })}</span>`);
  }
  if (footParts.length > 0) {
    detailLines.push(`<div class="drift-foot">${footParts.join(`<span class="drift-sep" aria-hidden="true">·</span>`)}</div>`);
  }

  return `
    <div class="alert-box drift-banner ${meta.bannerClass}" role="status">
      <div class="drift-banner-head">
        <strong>${escapeHTML(meta.headline)}</strong>
      </div>
      ${metaBits.length ? `<div class="drift-banner-meta">${metaBits.join(`<span class="drift-sep" aria-hidden="true">·</span>`)}</div>` : ""}
      ${detailLines.join("")}
    </div>
  `;
}

function renderRevisionsPanel(e, apiOrigin, wasOpen = false, repoKey = "") {
  if (!e || !Array.isArray(e.revisions) || e.revisions.length === 0) return "";
  const m = e.manifest || {};
  const totalCount = 1 + e.revisions.length;
  const repoID = String(m.repo_id || "");
  const hideHFLinks = isBitTorrentNativeEntry(e) && !hasManifestWebSeeds(m);

  const renderRow = (opts) => {
    const revFull = String(opts.revision || "").trim();
    const shaTarget = revFull || String(opts.infohashV2 || "").trim();
    const shaLink = hideHFLinks
      ? `<code title="${escapeHTML(revFull || shaTarget || "HEAD")}">${escapeHTML((revFull || shaTarget || "HEAD").slice(0, 12))}</code>`
      : buildHFCommitLink(e, revFull || shaTarget, 12);
    const pullCmd = buildRevisionPullCommand(m, shaTarget, apiOrigin);
    const witnesses = Number(opts.verifiedWitnesses) || 0;
    const witnessTxt = witnesses === 1 ? t("stats.witnessOne", { count: witnesses }) : t("stats.witnesses", { count: witnesses });
    const seeders = Number(opts.seederCount) || 0;
    const seederTxt = seederLabel(seeders);
    const sizeTxt = formatBytes(Number(opts.totalSizeBytes) || 0);

    const dateBits = [];
    const archivedDate = formatShortDate(opts.archivedAt);
    const supersededDate = formatShortDate(opts.supersededAt);
    if (archivedDate) {
      dateBits.push(opts.isCurrent ? escapeHTML(archivedDate) : ht("rev.archived", { date: archivedDate }));
    }
    if (!opts.isCurrent && supersededDate) {
      dateBits.push(ht("rev.superseded", { date: supersededDate }));
    }

    const badges = [];
    if (opts.isCurrent) {
      badges.push(`<span class="rev-badge rev-badge-current">${ht("rev.current")}</span>`);
    }
    if (opts.isGenesis) {
      badges.push(`<span class="rev-badge rev-badge-genesis">${ht("rev.genesis")}</span>`);
    }

    const actions = [];
    if (shaTarget) {
      actions.push(`<button type="button" class="copy-inline" data-copy="${escapeHTML(pullCmd)}" data-copy-toast="${ht("toast.pull", { repo: repoID })}" title="${escapeHTML(pullCmd)}">${ht("rev.copyPull")}</button>`);
    }
    const magnetURI = String(opts.magnetURI || "").trim();
    if (magnetURI) {
      actions.push(`<button type="button" class="copy-inline" data-copy="${escapeHTML(magnetURI)}" data-copy-toast="${ht("toast.magnet", { repo: repoID })}">${ht("card.magnet")}</button>`);
    }
    const ih2 = String(opts.infohashV2 || "").trim();
    if (!isStaticMode() && opts.hasTorrentBlob && ih2) {
      actions.push(`<a class="copy-inline rev-torrent-link" href="/api/v1/torrents/${encodeURIComponent(ih2)}.torrent" download data-stop-open="1" title="${ht("card.torrent")}">.torrent</a>`);
    }

    let diffHTML = "";
    if (!opts.isCurrent && opts.diff && typeof opts.diff === "object") {
      const a = Number(opts.diff.added_files) || 0;
      const mod = Number(opts.diff.modified_files) || 0;
      const rem = Number(opts.diff.removed_files) || 0;
      const summary = String(opts.diff.summary || "").trim();
      const dClass = getDriftPresentation({ class: opts.driftClass }, "");
      const toneCls = dClass ? ` rev-diff-${dClass.tone}` : "";
      if (a > 0 || mod > 0 || rem > 0 || summary) {
        diffHTML = `
          <div class="rev-row-diff${toneCls}">
            ${(a > 0 || mod > 0 || rem > 0) ? `<span class="rev-diff-counts"><span class="rev-diff-add">+${a}</span> <span class="rev-diff-mod">~${mod}</span> <span class="rev-diff-rem">-${rem}</span></span>` : ""}
            ${summary ? `<span class="rev-diff-summary">${escapeHTML(summary)}</span>` : ""}
          </div>
        `;
      }
    }

    return `
      <div class="rev-row${opts.isCurrent ? " rev-row-current" : ""}" role="listitem">
        <div class="rev-row-main">
          <div class="rev-row-id">
            ${badges.join("")}
            <span class="rev-sha">${shaLink}</span>
            ${dateBits.length ? `<span class="rev-dates">${dateBits.join(" · ")}</span>` : ""}
          </div>
          <div class="rev-row-actions">${actions.join("")}</div>
        </div>
        <div class="rev-row-meta">
          <span>${sizeTxt}</span>
          <span class="drift-sep" aria-hidden="true">·</span>
          <span>${escapeHTML(witnessTxt)}</span>
          <span class="drift-sep" aria-hidden="true">·</span>
          <span>${escapeHTML(seederTxt)}</span>
        </div>
        ${diffHTML}
      </div>
    `;
  };

  const rows = [];
  rows.push(renderRow({
    isCurrent: true,
    isGenesis: false,
    revision: m.revision,
    infohashV2: m.infohash_v2,
    magnetURI: effectiveMagnetURI(m),
    totalSizeBytes: m.total_size_bytes,
    verifiedWitnesses: e.verified_witnesses,
    seederCount: e.seeder_count,
    hasTorrentBlob: e.has_torrent_blob,
    archivedAt: m.created_at || e.updated_at,
  }));

  for (let i = e.revisions.length - 1; i >= 0; i--) {
    const rev = e.revisions[i];
    if (!rev || typeof rev !== "object") continue;
    const rm = rev.manifest && typeof rev.manifest === "object" ? rev.manifest : {};
    rows.push(renderRow({
      isCurrent: false,
      isGenesis: i === 0,
      revision: rm.revision || rm.commit_sha,
      infohashV2: rm.infohash_v2,
      magnetURI: effectiveMagnetURI({ ...rm, repo_id: rm.repo_id || m.repo_id, trackers: rm.trackers || m.trackers }),
      totalSizeBytes: rm.total_size_bytes ?? rm.total_bytes,
      verifiedWitnesses: rev.verified_witnesses,
      seederCount: rev.seeder_count,
      hasTorrentBlob: Boolean(rev.has_torrent_blob),
      archivedAt: rev.archived_at || rm.created_at,
      supersededAt: rev.superseded_at,
      driftClass: rev.drift_class,
      diff: rev.diff,
    }));
  }

  const rTypeFlag = m.repo_type === "dataset" ? "--type dataset " : "";
  const subFlag = m.subset ? ` --subset ${shellQuote(m.subset)}` : "";
  const catFlag = apiOrigin && apiOrigin !== "https://openface.co" ? ` --catalog ${shellQuote(apiOrigin)}` : "";
  const cliRevCmd = `openface revisions ${rTypeFlag}${shellQuote(repoID)}${subFlag}${catFlag}`;

  return `
    <details class="panel revisions-panel" id="repo-revisions-panel" data-repo-key="${escapeHTML(repoKey)}"${wasOpen ? " open" : ""}>
      <summary class="revisions-summary">
        <span class="revisions-summary-left">
          <span class="revisions-chevron" aria-hidden="true">▸</span>
          <span class="revisions-title">${ht("rev.title", { count: totalCount })}</span>
          <span class="rev-badge rev-badge-genesis">${ht("rev.genesis")}</span>
        </span>
        <span class="mono-sm muted">${escapeHTML(String(m.revision || "").slice(0, 12))}</span>
      </summary>
      <div class="revisions-body">
        <p class="muted revisions-sub">${ht("rev.subtitle")}</p>
        <div class="rev-table" role="list">
          ${rows.join("")}
        </div>
        <div class="rev-cli-foot">
          <span class="muted">${ht("rev.cliHint")}</span>
          <code class="mono-sm">${escapeHTML(cliRevCmd)}</code>
          <button type="button" class="copy-inline" data-copy="${escapeHTML(cliRevCmd)}">${ht("start.copy")}</button>
        </div>
      </div>
    </details>
  `;
}

function renderOutlierChips(entry, includeFit = true) {
  const m = entry.manifest;
  const out = [];
  const drift = getActiveSemanticDrift(entry);
  const driftUpSHA = String(drift?.upstream_commit_sha || entry.upstream_commit_sha || entry.upstream_latest_rev || "").trim();
  const driftSha7 = driftUpSHA ? driftUpSHA.slice(0, 7) : "HEAD";
  const driftMeta = drift ? getDriftPresentation(drift, driftSha7) : null;
  if (entry.upstream_status === "deleted") {
    out.push(`<span class="chip chip-rescued" title="${ht("card.rescuedDeletedTip")}">${ht("card.rescuedDeleted")}</span>`);
  } else if (entry.upstream_status === "gated") {
    out.push(`<span class="chip chip-rescued" title="${ht("card.rescuedGatedTip")}">${ht("card.rescuedGated")}</span>`);
  } else if (driftMeta) {
    const tipParts = [driftMeta.headline];
    if (drift.commit_title) tipParts.push(String(drift.commit_title));
    out.push(`<span class="chip ${driftMeta.chipClass}" title="${escapeHTML(tipParts.join(" — "))}">${escapeHTML(driftMeta.chipLabel)}</span>`);
  } else if (entry.upstream_ahead === true) {
    const latest = String(entry.upstream_commit_sha || entry.upstream_latest_rev || "").slice(0, 12);
    out.push(`<span class="chip chip-update" title="${ht("card.updateAvailableTip", { latest: latest || "HEAD", rev: (m.revision || "").slice(0, 12) })}">${ht("card.updateAvailable")}</span>`);
  } else if (entry.upstream_status === "modified") {
    out.push(`<span class="chip chip-modified" title="${ht("card.modifiedTip", { rev: (m.revision || "").slice(0, 12) })}">${ht("card.modified")}</span>`);
  }
  if (isBitTorrentNativeEntry(entry)) {
    out.push(`<span class="chip chip-bt-native" title="${ht("card.btNativeTip")}">${ht("card.btNative")}</span>`);
  }
  if (includeFit) {
    const fitChip = renderCardFitChip(entry);
    if (fitChip) out.push(fitChip);
  }
  if (m.tier === 0) out.push(`<span class="chip chip-tier0">Tier 0</span>`);
  const revCount = getRevisionCount(entry);
  if (revCount > 1) {
    out.push(`<span class="chip chip-revisions" title="${ht("card.revisionsTip", { count: revCount })}">${ht("card.revisions", { count: revCount })}</span>`);
  }
  const subCount = Number(entry.subset_count) || 0;
  if (subCount > 1) {
    out.push(`<button type="button" class="chip chip-subset chip-subset-btn" data-expand-repo="${escapeHTML(m.repo_id)}" data-expand-type="${escapeHTML(m.repo_type || "model")}" title="${ht("card.viewAll", { count: subCount })}">${subCount} ${ht("card.subsets")} →</button>`);
  }
  if (m.subset) {
    const pIdx = Number(m.part_index) || 0;
    const pTot = Number(m.part_total) || 0;
    const extra = pTot > 1 ? ` (${pIdx}/${pTot})` : "";
    out.push(`<span class="chip chip-subset">${ht("card.subset")}${escapeHTML(m.subset)}${extra}</span>`);
  }
  if (!entry.verified_org) out.push(`<span class="chip chip-warn" title="${ht("card.unverifiedTip")}">⚠ ${ht("card.unverified")}</span>`);
  if (entryHasPickle(entry)) out.push(`<span class="chip chip-danger" title="${ht("card.pickle")}">⚠ Pickle</span>`);
  if (entryHasPythonCode(entry)) out.push(`<span class="chip chip-warn" title="${ht("card.pythonTip")}">⚠ ${ht("card.python")}</span>`);
  if (!entry.has_torrent_blob) out.push(`<span class="chip chip-warn">${ht("card.needsIndex")}</span>`);
  return out.join("");
}

function healthDotClass(entry) {
  if (!entry.has_torrent_blob) return "dot-warn";
  if ((entry.seeder_count || 0) === 0 && (entry.syncing_count || 0) > 0) return "dot-warn";
  return entry.health === "immortal" ? "dot-safe" : entry.health === "vulnerable" ? "dot-warn" : "dot-danger";
}

function swarmStatusText(entry) {
  if (!entry.has_torrent_blob) return t("card.pending");
  const dl = entry.tracker_leechers || 0;
  const dlSuffix = dl > 0 ? ` · ${dl} ${t("card.downloading")}` : "";
  const syncing = entry.syncing_count || 0;
  const rescued = entry.upstream_status === "deleted" || entry.upstream_status === "gated";
  const btNativeNoWS = isBitTorrentNativeEntry(entry) && !hasManifestWebSeeds(entry.manifest);
  const sh = entry.slice_health;
  if (sh && sh.total_slices > 1) {
    const effFull = Math.max(sh.full_seeders || 0, entry.seeder_count || 0);
    if (effFull === 0 && sh.covered_slices > 0) return `${sh.covered_slices}/${sh.total_slices} ${t("card.slices")}${dlSuffix}`;
    if (effFull > 0 && sh.partial_seeders > 0) return `${effFull} ${t("card.full")} · +${sh.partial_seeders} ${t("card.partial")}${dlSuffix}`;
  }
  const seeders = entry.seeder_count || 0;
  if (seeders === 0) {
    if (rescued) {
      return syncing > 0
        ? `0 P2P · ${syncing} ${t("card.syncing")}${dlSuffix}`
        : `0 P2P · ${t("card.needsRescue")}${dlSuffix}`;
    }
    if (btNativeNoWS) {
      return syncing > 0
        ? `0 P2P · ${syncing} ${t("card.syncing")}${dlSuffix}`
        : `0 P2P${dlSuffix}`;
    }
    return syncing > 0
      ? `0 P2P · ${syncing} ${t("card.syncing")} · ${t("card.webseedActive")}${dlSuffix}`
      : `0 P2P · ${t("card.webseedActive")}${dlSuffix}`;
  }
  return seederLabel(seeders) + dlSuffix;
}

function renderActionButtons(entry, source, idx, includePull = false) {
  const m = entry.manifest;
  if (entry.has_torrent_blob) {
    const tHref = `/api/v1/torrents/${encodeURIComponent(m.infohash_v2)}.torrent`;
    const torrentLink = isStaticMode()
      ? ""
      : `<a class="act-btn" href="${tHref}" download data-stop-open="1" title="${ht("card.torrent")}">.torrent</a>`;
    return `
      ${torrentLink}
      <button type="button" class="act-btn" data-act="magnet" data-src="${source}" data-idx="${idx}">${ht("card.magnet")}</button>
      ${includePull || isStaticMode() ? `<button type="button" class="act-btn" data-act="pull" data-src="${source}" data-idx="${idx}">${ht("card.pull")}</button>` : ""}
    `;
  }
  if (isHFGated(m) || isOversizedForPublicWorker(m)) {
    return `<button type="button" class="act-btn" data-act="cli-index" data-src="${source}" data-idx="${idx}">${ht("card.cli")}</button>`;
  }
  return `<button type="button" class="act-btn" data-act="queue" data-src="${source}" data-idx="${idx}">${ht("card.queue")}</button>`;
}

function renderRepoCard(entry, source, idx) {
  const m = entry.manifest;
  return `
    <article class="repo-card" tabindex="0" data-open-src="${escapeHTML(source)}" data-open-idx="${Number(idx) || 0}">
      <div class="repo-card-top">${renderRepoName(entry, true)}</div>
      <div class="repo-outliers">${renderOutlierChips(entry)}</div>
      <p class="repo-summary">${escapeHTML(formatEntrySummary(entry))}</p>
      <div class="repo-card-foot">
        <div class="meta-inline">
          <span class="meta-item">${escapeHTML(m.license || t("card.unknown"))}</span>
          <span class="meta-item">${formatBytes(m.total_size_bytes)}</span>
          <span class="meta-item"><i class="dot ${healthDotClass(entry)}"></i> ${escapeHTML(swarmStatusText(entry))}</span>
        </div>
        <div class="card-actions">${renderActionButtons(entry, source, idx, false)}</div>
      </div>
    </article>
  `;
}

function renderQuietRow(entry, source, idx) {
  const m = entry.manifest;
  return `
    <div class="quiet-row" tabindex="0" data-open-src="${escapeHTML(source)}" data-open-idx="${Number(idx) || 0}">
      <div class="quiet-row-left">
        <div class="quiet-row-head">
          ${renderRepoName(entry, true)}
          <div class="repo-outliers">${renderOutlierChips(entry)}</div>
        </div>
        <div class="meta-inline">
          <span class="meta-item">${escapeHTML(m.license || t("card.unknown"))}</span>
          <span class="meta-item">${formatBytes(m.total_size_bytes)}</span>
          <span class="meta-item"><i class="dot ${healthDotClass(entry)}"></i> ${escapeHTML(swarmStatusText(entry))}</span>
        </div>
      </div>
      <div class="quiet-row-right">
        <div class="card-actions">${renderActionButtons(entry, source, idx, true)}</div>
      </div>
    </div>
  `;
}

/* ==================== EXPLORE VIEW (HF-STYLE) ==================== */
function catalogTitle() {
  if (state.type === "dataset") return t("nav.datasets");
  if (state.type === "model") return t("nav.models");
  return t("explore.allArchives");
}

function syncExploreUI() {
  $("#explore-heading").textContent = catalogTitle();
  $$("#explore-type-tabs .seg").forEach((b) => b.classList.toggle("active", b.dataset.etype === state.type));
  const input = $("#hero-search");
  if (input && input.value !== state.q) input.value = state.q;
  $("#search-clear-btn")?.classList.toggle("hidden", !state.q);
  if ($("#sort-select")) $("#sort-select").value = state.sort;
  if ($("#page-size-select")) $("#page-size-select").value = String(state.limit);

  $$("#filter-status .filter-opt").forEach((b) => b.classList.toggle("active", b.dataset.status === state.status));
  $$("#filter-official .filter-opt").forEach((b) => b.classList.toggle("active", b.dataset.official === state.official));
  $$("#filter-tier .filter-opt").forEach((b) => b.classList.toggle("active", b.dataset.tier === state.tier));
  $$("#filter-health .filter-opt").forEach((b) => b.classList.toggle("active", b.dataset.health === state.health));
  $$("#filter-format .fpill").forEach((b) => {
    const fmt = b.dataset.format;
    const hide = (state.type === "model" && fmt === "parquet") || (state.type === "dataset" && (fmt === "safetensors" || fmt === "gguf"));
    b.classList.toggle("hidden", hide);
    b.classList.toggle("active", !hide && fmt === state.format);
  });
  $$("#filter-size .fpill").forEach((b) => b.classList.toggle("active", b.dataset.size === state.size));
  $$("#layout-toggle .seg").forEach((b) => b.classList.toggle("active", b.dataset.layout === state.layout));
  syncVRAMBars();
}

function renderFacets() {
  const key = JSON.stringify([state.facets.licenses || [], state.facets.tags || [], state.license, state.tag]);
  if (key === state.lastFacetsKey) return;
  state.lastFacetsKey = key;

  const licBox = $("#filter-licenses");
  if (licBox && Array.isArray(state.facets.licenses)) {
    licBox.innerHTML = state.facets.licenses.slice(0, 10).map((f) => {
      const active = state.license.toLowerCase() === String(f.value || "").toLowerCase();
      return `<button type="button" class="fpill${active ? " active" : ""}" data-license="${escapeHTML(f.value)}">${escapeHTML(f.value)} (${Number(f.count) || 0})</button>`;
    }).join("");
  }

  const tagBox = $("#filter-tags");
  if (tagBox && Array.isArray(state.facets.tags)) {
    const visible = state.facets.tags.filter((t) => !String(t.value || "").includes(":")).slice(0, 12);
    tagBox.innerHTML = visible.map((t) => {
      const active = state.tag === String(t.value || "").toLowerCase();
      return `<button type="button" class="fpill${active ? " active" : ""}" data-tag="${escapeHTML(String(t.value || "").toLowerCase())}">${escapeHTML(t.value)} (${Number(t.count) || 0})</button>`;
    }).join("");
  }
}

function renderCatalog() {
  const box = $("#catalog-container");
  if (state.catalogError) {
    box.innerHTML = `<div class="panel muted">${ht("results.error")}${escapeHTML(state.catalogError)}</div>`;
    $("#results-summary").textContent = t("results.failed");
    return;
  }
  if (!state.catalogLoaded) return;
  $("#explore-count").textContent = String(state.total);
  if (!state.filteredEntries.length) {
    box.className = "";
    box.innerHTML = `<div class="panel muted" style="text-align:center;padding:48px 20px;">${ht("results.empty")}</div>`;
    return;
  }
  if (state.layout === "list") {
    box.className = "quiet-list";
    box.innerHTML = state.filteredEntries.map((e, i) => renderQuietRow(e, "explore", i)).join("");
  } else {
    box.className = "card-grid-2";
    box.innerHTML = state.filteredEntries.map((e, i) => renderRepoCard(e, "explore", i)).join("");
  }
}

function renderResultsMeta() {
  const pills = [];
  if (state.org) pills.push(["org", t("filter.org"), state.org]);
  if (state.status) pills.push(["status", t("pill.status"), ({ verified: t("pill.hashIndexed"), target: t("pill.target") })[state.status] || state.status]);
  if (state.official === "1") pills.push(["official", t("pill.publisher"), t("pill.officialOnly")]);
  if (state.format) pills.push(["format", t("pill.format"), state.format === "multimodal" ? t("home.multimodal") : FORMAT_LABELS[state.format] || state.format]);
  if (state.size) pills.push(["size", t("pill.size"), SIZE_LABELS[state.size] || state.size]);
  if (state.tier !== "-1") pills.push(["tier", t("pill.tier"), state.tier]);
  if (state.health) pills.push(["health", t("pill.health"), ({ rescued: t("pill.rescued"), endangered: t("pill.endangered"), vulnerable: t("pill.vulnerable"), immortal: t("pill.immortal") })[state.health] || state.health]);
  if (state.license) pills.push(["license", t("pill.license"), state.license]);
  if (state.tag) pills.push(["tag", t("filter.tag"), state.tag]);

  $("#sidebar-reset-btn")?.classList.toggle("hidden", pills.length === 0 && !state.q);
  $("#active-filter-pills").innerHTML = pills.map(([k, lbl, value]) =>
    `<button type="button" class="active-chip" data-clear-filter="${k}">${escapeHTML(lbl)}: ${escapeHTML(value)} ×</button>`
  ).join("");

  const summary = $("#results-summary");
  if (!summary) return;
  if (state.total === 0) {
    summary.textContent = state.q ? t("results.noMatch", { query: state.q }) : t("results.zero");
    return;
  }
  const start = (state.page - 1) * state.limit + 1;
  const end = Math.min(state.total, start + state.filteredEntries.length - 1);
  summary.textContent = state.q
    ? t("results.matching", { start, end, total: state.total, query: state.q })
    : t("results.summary", { start, end, total: state.total });
}

function buildPageRange(current, total) {
  if (total <= 7) return Array.from({ length: total }, (_, i) => i + 1);
  const pages = [1];
  if (current > 3) pages.push("...");
  for (let p = Math.max(2, current - 1); p <= Math.min(total - 1, current + 1); p++) pages.push(p);
  if (current < total - 2) pages.push("...");
  pages.push(total);
  return pages;
}

function renderPagination() {
  const info = $("#pagination-info");
  const pagesEl = $("#pagination-pages");
  if (!info || !pagesEl) return;
  if (state.total === 0) {
    info.textContent = t("results.none");
    pagesEl.innerHTML = "";
    return;
  }
  const start = (state.page - 1) * state.limit + 1;
  const end = Math.min(state.total, start + state.filteredEntries.length - 1);
  info.textContent = t("results.page", { page: state.page, pages: state.totalPages, start, end, total: state.total });
  const btns = [`<button type="button" class="page-btn" data-page="${state.page - 1}" ${state.page <= 1 ? "disabled" : ""}>${ht("results.prev")}</button>`];
  for (const item of buildPageRange(state.page, state.totalPages)) {
    if (item === "...") btns.push(`<span class="page-ellipsis">…</span>`);
    else btns.push(`<button type="button" class="page-btn${item === state.page ? " active" : ""}" data-page="${item}">${item}</button>`);
  }
  btns.push(`<button type="button" class="page-btn" data-page="${state.page + 1}" ${state.page >= state.totalPages ? "disabled" : ""}>${ht("results.next")}</button>`);
  pagesEl.innerHTML = btns.join("");
}

function clearExploreFiltersState() {
  clearTimeout(searchTimer);
  state.q = state.status = state.official = state.license = state.health = state.tag = state.org = state.format = state.size = "";
  state.tier = "-1";
  state.sort = "endangered";
  state.userPickedSort = false;
  state.page = 1;
  state.lastFacetsKey = "";
}

function resetExploreFilters() {
  clearExploreFiltersState();
  syncExploreUI();
  fetchRepos(false, true, true);
}

/* ==================== FULL-WIDTH REPO DETAIL VIEW ==================== */
function entryCacheKey(m) {
  return `${m.repo_type || "model"}/${m.repo_id}${m.subset ? "::" + m.subset : ""}`;
}

function initRepoPullState(entry, preserveUserChoice = false) {
  if (!preserveUserChoice) {
    state.repoPullP2P = defaultRepoPullP2P(entry);
    state.repoPullQuant = "";
    state.repoPullTarget = "";
    state.repoQuantUserPicked = false;
  }
  const files = Array.isArray(entry?.manifest?.files) ? entry.manifest.files : [];
  const quants = getGGUFQuantOptions(files, state.vramGB);
  if (!state.repoQuantUserPicked && quants.length > 0 && !state.repoPullQuant) {
    const rec = state.vramGB > 0 ? quants.find((q) => q.recommended) : null;
    const q4 = quants.find((q) => /q4_k_m/i.test(q.testStr));
    if (rec) state.repoPullQuant = rec.value;
    else if (q4) state.repoPullQuant = q4.value;
    else if (quants.length === 1) state.repoPullQuant = quants[0].value;
  }
}

function openEntryDetail(entry, syncURL = true) {
  if (state.repoFetchAbort) {
    state.repoFetchAbort.abort();
    state.repoFetchAbort = null;
  }
  state.repoFetchSeq++;
  const key = entryCacheKey(entry.manifest);
  if (!entry.__hydrated && state.fullEntryCache.has(key)) {
    entry = state.fullEntryCache.get(key);
  }
  state.selectedEntry = entry;
  state.repoMessage = null;
  if (!isExploreView(state.view)) {
    state.prevExploreView = entry.manifest.repo_type === "dataset" ? "datasets" : "models";
  }
  state.openRepo = `${entry.manifest.repo_type || "model"}/${entry.manifest.repo_id}`;
  state.openSubset = entry.manifest.subset || "";
  state.type = entry.manifest.repo_type === "dataset" ? "dataset" : "model";
  state.repoTab = "overview";
  state.repoPullSubtab = "pull";
  state.repoFileShowAll = false;
  initRepoPullState(entry, false);
  navigate("repo", { skipURL: !syncURL });

  // Lazily hydrate full files[], variants[], slice_health.slices[], and subsets[] when opened from a slim list entry
  if (!entry.__hydrated) {
    const m = entry.manifest;
    const wantRepo = state.openRepo;
    const wantSub = state.openSubset;
    const hydratePromise = isStaticMode()
      ? fetchStaticRepoDetail({
          detail_path: entry.detail_path,
          repo_type: m.repo_type,
          repo_id: m.repo_id,
          subset: m.subset,
        })
      : fetch(`/api/v1/repos/${encodeURIComponent(m.repo_type || "model")}/${encodeRepoPath(m.repo_id)}${m.subset ? `?subset=${encodeURIComponent(m.subset)}` : ""}`)
          .then((r) => (r.ok ? r.json() : null));
    hydratePromise
      .then((full) => {
        if (!full || !full.manifest) return;
        full.__hydrated = true;
        state.fullEntryCache.set(key, full);
        if (state.view === "repo" && state.openRepo === wantRepo && state.openSubset === wantSub) {
          state.selectedEntry = full;
          initRepoPullState(full, true);
          renderRepoDetail();
        }
      })
      .catch(() => {});
  }
}

async function openRepoFromURL() {
  if (!state.openRepo) return;
  const parts = state.openRepo.split("/");
  if (parts.length < 2) return;
  const repoType = parts[0] === "dataset" ? "dataset" : "model";
  const repoID = parts.slice(1).join("/");
  if (!repoID) return;

  const cacheKey = `${repoType}/${repoID}${state.openSubset ? "::" + state.openSubset : ""}`;
  if (state.fullEntryCache.has(cacheKey)) {
    const cached = state.fullEntryCache.get(cacheKey);
    if (cached?.manifest?.repo_id) {
      if (state.repoFetchAbort) {
        state.repoFetchAbort.abort();
        state.repoFetchAbort = null;
      }
      state.repoFetchSeq++;
      state.repoMessage = null;
      state.selectedEntry = cached;
      state.openSubset = cached.manifest.subset || "";
      state.type = cached.manifest.repo_type === "dataset" ? "dataset" : "model";
      state.repoFileShowAll = false;
      initRepoPullState(cached, false);
      renderRepoDetail();
      updateDocumentTitle();
      return;
    }
  }

  const seq = ++state.repoFetchSeq;
  if (state.repoFetchAbort) state.repoFetchAbort.abort();
  const ac = new AbortController();
  state.repoFetchAbort = ac;

  const subQS = state.openSubset
    ? `?subset=${encodeURIComponent(state.openSubset)}`
    : "?default_subset=1";
  state.repoMessage = () => t("repo.loading", { repo: repoID });
  state.selectedEntry = null;
  state.type = repoType;
  state.repoFileShowAll = false;
  renderRepoDetail();
  updateDocumentTitle();
  try {
    let entry = null;
    if (isStaticMode()) {
      entry = await fetchStaticRepoDetail({ repo_type: repoType, repo_id: repoID, subset: state.openSubset }, ac.signal);
      if (seq !== state.repoFetchSeq) return;
      if (!entry) {
        state.repoMessage = () => t("repo.notFound");
        renderRepoDetail();
        return;
      }
    } else {
      const res = await fetch(`/api/v1/repos/${repoType}/${encodeRepoPath(repoID)}${subQS}`, { signal: ac.signal });
      if (seq !== state.repoFetchSeq) return;
      if (!res.ok) {
        state.repoMessage = () => t("repo.notFound");
        renderRepoDetail();
        return;
      }
      entry = await res.json();
      if (seq !== state.repoFetchSeq) return;
    }
    if (!entry?.manifest?.repo_id) {
      state.repoMessage = () => t("repo.notFound");
    } else {
      entry.__hydrated = true;
      const resolvedSub = entry.manifest.subset || "";
      state.repoMessage = null;
      state.fullEntryCache.set(entryCacheKey(entry.manifest), entry);
      state.selectedEntry = entry;
      state.openSubset = resolvedSub;
      state.type = entry.manifest.repo_type === "dataset" ? "dataset" : "model";
      state.repoFileShowAll = false;
      initRepoPullState(entry, false);
    }
  } catch (err) {
    if (err && err.name === "AbortError") return;
    if (seq !== state.repoFetchSeq) return;
    if (!isStaticMode() && await activateStaticFallback()) {
      return openRepoFromURL();
    }
    state.repoMessage = () => t("repo.error") + err.message;
  }
  if (state.view === "repo") {
    renderRepoDetail();
    updateDocumentTitle();
  }
}

function buildFileDownloadURL(entryOrManifest, filePath) {
  const isEntry = Boolean(entryOrManifest && typeof entryOrManifest === "object" && entryOrManifest.manifest);
  const e = isEntry ? entryOrManifest : { manifest: entryOrManifest };
  const m = e.manifest || {};
  if (isBitTorrentNativeEntry(e) && !hasManifestWebSeeds(m)) return "";
  const clean = String(filePath || "").replace(/^\/+/, "");
  if (!clean || clean.includes("..")) return "";
  const encoded = clean.split("/").map((s) => encodeURIComponent(s)).join("/");
  const prefix = m.repo_type === "dataset" ? "datasets/" : "";
  const encodedRepo = encodeRepoPath(m.repo_id);
  if (!encodedRepo) return "";
  return `https://huggingface.co/${prefix}${encodedRepo}/resolve/${encodeURIComponent(m.revision || "main")}/${encoded}`;
}

/* ==================== IN-BROWSER SHA-256 VERIFIED FILE PREVIEWER ==================== */
function isPreviewableFile(f) {
  if (!f || typeof f.path !== "string") return false;
  const p = f.path;
  if (!p || p.length > 512 || p.startsWith("/") || p.endsWith("/") || p.includes("\\") || p.includes("..")) return false;
  if (/[\x00-\x1f\x7f]/.test(p)) return false;
  const segs = p.split("/");
  if (segs.some((seg) => !seg || seg === "." || seg === ".." || seg.toLowerCase() === ".pad")) return false;
  const sizeOk = f.size_bytes == null || (typeof f.size_bytes === "number" && Number.isFinite(f.size_bytes) && f.size_bytes >= 0 && f.size_bytes <= MAX_PREVIEW_BYTES);
  if (!sizeOk) return false;
  const sha = String(f.sha256 || "").trim();
  if (!/^[0-9a-f]{64}$/i.test(sha)) return false;
  const base = segs[segs.length - 1];
  if (PREVIEW_EXACT_NAMES.has(base)) return true;
  const dot = base.lastIndexOf(".");
  if (dot <= 0) return false;
  return PREVIEW_EXTENSIONS.has(base.slice(dot).toLowerCase());
}

function isMarkdownPreviewPath(filePath) {
  const base = String(filePath || "").split("/").pop() || "";
  return base === "README" || base.toLowerCase().endsWith(".md");
}

function findModelCardFile(files) {
  const list = (Array.isArray(files) ? files : []).filter(isPreviewableFile);
  return (
    list.find((f) => f.path === "README.md") ||
    list.find((f) => f.path.toLowerCase() === "readme.md") ||
    list.find((f) => f.path === "README") ||
    null
  );
}

function findPreviewablePythonFiles(files) {
  return (Array.isArray(files) ? files : []).filter((f) => isPreviewableFile(f) && /\.py$/i.test(f.path));
}

function clearElement(el) {
  if (!el) return;
  while (el.firstChild) el.removeChild(el.firstChild);
}

function parseSafeHTTPS(raw) {
  const s = String(raw || "").trim();
  if (!s || /[\x00-\x1f\x7f]/.test(s)) return "";
  try {
    const u = new URL(s);
    if (u.protocol !== "https:" || u.username || u.password || !u.hostname) return "";
    return u.href;
  } catch {
    return "";
  }
}

function firstWhitespaceToken(str) {
  const trimmed = String(str || "").trim();
  let end = 0;
  while (end < trimmed.length && !/\s/.test(trimmed[end])) end++;
  return trimmed.slice(0, end);
}

// Strict zero-innerHTML single-pass O(N) inline Markdown scanner: text nodes, inline code,
// strong/em, https://-only links, and privacy-preserving plain-text placeholders for images.
// Monotone delimiter cursors guarantee every character is scanned O(1) times with zero ReDoS.
function appendInlineMarkdown(parent, rawText) {
  const s = String(rawText || "");
  const len = s.length;
  if (len === 0) return;
  let pos = 0;
  let textStart = 0;
  let cachedNewline = -2;
  let cachedBacktick = -2;
  let cachedStar = -2;
  let cachedCloseBracket = -2;
  let cachedCloseParen = -2;

  while (pos < len) {
    const ch = s[pos];
    if (ch === "`") {
      if (cachedNewline !== -1 && cachedNewline < pos) cachedNewline = s.indexOf("\n", pos);
      if (cachedBacktick !== -1 && cachedBacktick < pos + 1) cachedBacktick = s.indexOf("`", pos + 1);
      if (cachedBacktick > pos + 1 && (cachedNewline === -1 || cachedBacktick < cachedNewline)) {
        if (pos > textStart) parent.appendChild(document.createTextNode(s.slice(textStart, pos)));
        const code = document.createElement("code");
        code.textContent = s.slice(pos + 1, cachedBacktick);
        parent.appendChild(code);
        pos = cachedBacktick + 1;
        textStart = pos;
        continue;
      }
      pos++;
      continue;
    }
    if (ch === "!" && pos + 1 < len && s[pos + 1] === "[") {
      if (cachedNewline !== -1 && cachedNewline < pos) cachedNewline = s.indexOf("\n", pos);
      if (cachedCloseBracket !== -1 && cachedCloseBracket < pos + 2) cachedCloseBracket = s.indexOf("]", pos + 2);
      if (
        cachedCloseBracket !== -1 &&
        (cachedNewline === -1 || cachedCloseBracket < cachedNewline) &&
        cachedCloseBracket + 1 < len &&
        s[cachedCloseBracket + 1] === "("
      ) {
        const urlStart = cachedCloseBracket + 2;
        if (cachedCloseParen !== -1 && cachedCloseParen < urlStart) cachedCloseParen = s.indexOf(")", urlStart);
        if (cachedCloseParen > urlStart && (cachedNewline === -1 || cachedCloseParen < cachedNewline)) {
          if (pos > textStart) parent.appendChild(document.createTextNode(s.slice(textStart, pos)));
          const rawImgTarget = firstWhitespaceToken(s.slice(urlStart, cachedCloseParen));
          const span = document.createElement("span");
          span.className = "md-img-omitted";
          span.textContent = t("preview.imageOmitted", { url: rawImgTarget });
          parent.appendChild(span);
          pos = cachedCloseParen + 1;
          textStart = pos;
          continue;
        }
      }
      pos++;
      continue;
    }
    if (ch === "[") {
      if (cachedNewline !== -1 && cachedNewline < pos) cachedNewline = s.indexOf("\n", pos);
      if (cachedCloseBracket !== -1 && cachedCloseBracket < pos + 1) cachedCloseBracket = s.indexOf("]", pos + 1);
      if (
        cachedCloseBracket > pos + 1 &&
        (cachedNewline === -1 || cachedCloseBracket < cachedNewline) &&
        cachedCloseBracket + 1 < len &&
        s[cachedCloseBracket + 1] === "("
      ) {
        const urlStart = cachedCloseBracket + 2;
        if (cachedCloseParen !== -1 && cachedCloseParen < urlStart) cachedCloseParen = s.indexOf(")", urlStart);
        if (cachedCloseParen > urlStart && (cachedNewline === -1 || cachedCloseParen < cachedNewline)) {
          const label = s.slice(pos + 1, cachedCloseBracket);
          const rawHref = firstWhitespaceToken(s.slice(urlStart, cachedCloseParen));
          const safeHref = parseSafeHTTPS(rawHref);
          if (safeHref) {
            if (pos > textStart) parent.appendChild(document.createTextNode(s.slice(textStart, pos)));
            const a = document.createElement("a");
            a.href = safeHref;
            a.target = "_blank";
            a.rel = "noopener noreferrer";
            a.textContent = label;
            parent.appendChild(a);
            pos = cachedCloseParen + 1;
            textStart = pos;
            continue;
          }
          // Non-https links stay literal text; advance past the token without re-scanning inside.
          pos = cachedCloseParen + 1;
          continue;
        }
      }
      pos++;
      continue;
    }
    if (ch === "*") {
      if (pos + 1 < len && s[pos + 1] === "*") {
        if (cachedNewline !== -1 && cachedNewline < pos) cachedNewline = s.indexOf("\n", pos);
        if (cachedStar !== -1 && cachedStar < pos + 2) cachedStar = s.indexOf("*", pos + 2);
        if (
          cachedStar > pos + 2 &&
          (cachedNewline === -1 || cachedStar < cachedNewline) &&
          cachedStar + 1 < len &&
          s[cachedStar + 1] === "*"
        ) {
          if (pos > textStart) parent.appendChild(document.createTextNode(s.slice(textStart, pos)));
          const strong = document.createElement("strong");
          strong.textContent = s.slice(pos + 2, cachedStar);
          parent.appendChild(strong);
          pos = cachedStar + 2;
          textStart = pos;
          continue;
        }
        pos++;
        continue;
      }
      if (cachedNewline !== -1 && cachedNewline < pos) cachedNewline = s.indexOf("\n", pos);
      if (cachedStar !== -1 && cachedStar < pos + 1) cachedStar = s.indexOf("*", pos + 1);
      if (cachedStar > pos + 1 && (cachedNewline === -1 || cachedStar < cachedNewline)) {
        if (pos > textStart) parent.appendChild(document.createTextNode(s.slice(textStart, pos)));
        const em = document.createElement("em");
        em.textContent = s.slice(pos + 1, cachedStar);
        parent.appendChild(em);
        pos = cachedStar + 1;
        textStart = pos;
        continue;
      }
      pos++;
      continue;
    }
    pos++;
  }
  if (len > textStart) {
    parent.appendChild(document.createTextNode(s.slice(textStart)));
  }
}

function isHorizontalRuleLine(line) {
  let count = 0;
  for (let k = 0; k < line.length; k++) {
    const c = line[k];
    if (c === "-" || c === "*" || c === "_") {
      count++;
    } else if (c !== " " && c !== "\t") {
      return false;
    }
  }
  return count >= 3;
}

function isClosingFenceLine(line, fenceChar, fenceLen) {
  let k = 0;
  while (k < line.length && (line[k] === " " || line[k] === "\t")) k++;
  let count = 0;
  while (k < line.length && line[k] === fenceChar) {
    count++;
    k++;
  }
  if (count < fenceLen) return false;
  while (k < line.length && (line[k] === " " || line[k] === "\t")) k++;
  return k === line.length;
}

// Strict zero-innerHTML O(N) Markdown block builder (h1-h4, paragraphs, code fences, lists,
// blockquotes, rules, YAML frontmatter). Raw HTML is treated strictly as literal text.
function renderSafeMarkdownDOM(rawText) {
  const frag = document.createDocumentFragment();
  let text = String(rawText || "").replace(/\r\n?/g, "\n");

  if (text.startsWith("---\n")) {
    let searchFrom = 4;
    let fmEnd = -1;
    let sliceFrom = 0;
    while (searchFrom < text.length) {
      const idx = text.indexOf("\n---", searchFrom);
      if (idx === -1) break;
      const after = idx + 4;
      if (after === text.length || text[after] === "\n") {
        fmEnd = idx;
        sliceFrom = after === text.length ? after : after + 1;
        break;
      }
      searchFrom = after;
    }
    if (fmEnd !== -1) {
      const details = document.createElement("details");
      details.className = "md-frontmatter";
      const summary = document.createElement("summary");
      summary.textContent = t("preview.frontmatter");
      const pre = document.createElement("pre");
      const code = document.createElement("code");
      code.textContent = text.slice(4, fmEnd).trim();
      pre.appendChild(code);
      details.appendChild(summary);
      details.appendChild(pre);
      frag.appendChild(details);
      text = text.slice(sliceFrom);
    }
  }

  const lines = text.split("\n");
  let i = 0;
  while (i < lines.length) {
    const startI = i;
    const line = lines[i];
    let ns = 0;
    while (ns < line.length && (line[ns] === " " || line[ns] === "\t" || line[ns] === "\v" || line[ns] === "\f")) ns++;
    if (ns === line.length) {
      i++;
      continue;
    }
    const ch0 = line[ns];

    // Fenced code block (``` or ~~~)
    if (ch0 === "`" || ch0 === "~") {
      const fenceMatch = line.match(/^\s*(`{3,}|~{3,})/);
      if (fenceMatch) {
        const fenceChar = fenceMatch[1][0];
        const fenceLen = fenceMatch[1].length;
        i++;
        const codeLines = [];
        while (i < lines.length && !isClosingFenceLine(lines[i], fenceChar, fenceLen)) {
          codeLines.push(lines[i]);
          i++;
        }
        if (i < lines.length) i++;
        const pre = document.createElement("pre");
        const code = document.createElement("code");
        code.textContent = codeLines.join("\n");
        pre.appendChild(code);
        frag.appendChild(pre);
        continue;
      }
    }

    // Horizontal rule
    if ((ch0 === "-" || ch0 === "*" || ch0 === "_") && isHorizontalRuleLine(line)) {
      frag.appendChild(document.createElement("hr"));
      i++;
      continue;
    }

    // Headings h1-h4 (clamp h5/h6 to h4); O(N) backward trim with zero backtracking regex.
    if (ns === 0 && ch0 === "#") {
      const headMatch = line.match(/^(#{1,6})\s+(.*)$/);
      if (headMatch) {
        const lvl = Math.min(4, headMatch[1].length);
        let headingText = headMatch[2];
        let end = headingText.length;
        while (end > 0 && /\s/.test(headingText[end - 1])) end--;
        let hashEnd = end;
        while (hashEnd > 0 && headingText[hashEnd - 1] === "#") hashEnd--;
        if (hashEnd < end && (hashEnd === 0 || /\s/.test(headingText[hashEnd - 1]))) {
          end = hashEnd;
          while (end > 0 && /\s/.test(headingText[end - 1])) end--;
        }
        headingText = headingText.slice(0, end);
        const h = document.createElement(`h${lvl}`);
        if (headingText) appendInlineMarkdown(h, headingText);
        frag.appendChild(h);
        i++;
        continue;
      }
    }

    // Blockquote
    if (ch0 === ">" && /^\s*>\s?/.test(line)) {
      const qLines = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        qLines.push(lines[i].replace(/^\s*>\s?/, ""));
        i++;
      }
      const bq = document.createElement("blockquote");
      const p = document.createElement("p");
      appendInlineMarkdown(p, qLines.join(" ").trim());
      bq.appendChild(p);
      frag.appendChild(bq);
      continue;
    }

    // Unordered list
    if ((ch0 === "-" || ch0 === "*" || ch0 === "+") && /^\s*[-*+]\s+/.test(line)) {
      const ul = document.createElement("ul");
      while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i])) {
        const li = document.createElement("li");
        appendInlineMarkdown(li, lines[i].replace(/^\s*[-*+]\s+/, ""));
        ul.appendChild(li);
        i++;
      }
      frag.appendChild(ul);
      continue;
    }

    // Ordered list
    if (ch0 >= "0" && ch0 <= "9" && /^\s*\d+\.\s+/.test(line)) {
      const ol = document.createElement("ol");
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
        const li = document.createElement("li");
        appendInlineMarkdown(li, lines[i].replace(/^\s*\d+\.\s+/, ""));
        ol.appendChild(li);
        i++;
      }
      frag.appendChild(ol);
      continue;
    }

    // Paragraph (stop before blank line or next block construct)
    const paraLines = [];
    while (
      i < lines.length &&
      lines[i].trim() !== "" &&
      !/^\s*(`{3,}|~{3,})/.test(lines[i]) &&
      !/^(#{1,6})\s+/.test(lines[i]) &&
      !isHorizontalRuleLine(lines[i]) &&
      !/^\s*>\s?/.test(lines[i]) &&
      !/^\s*[-*+]\s+/.test(lines[i]) &&
      !/^\s*\d+\.\s+/.test(lines[i])
    ) {
      paraLines.push(lines[i].trim());
      i++;
    }
    if (paraLines.length) {
      const p = document.createElement("p");
      appendInlineMarkdown(p, paraLines.join(" "));
      frag.appendChild(p);
    }

    // Mandatory forward-progress guard: malformed input can never stall this loop.
    if (i === startI) {
      i++;
    }
  }
  return frag;
}

function buildPreviewCommandBoxDOM(cmd) {
  const box = document.createElement("div");
  box.className = "code-box";
  const head = document.createElement("div");
  head.className = "code-box-head";
  const lbl = document.createElement("span");
  lbl.textContent = t("repo.verifiedPull");
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "copy-btn";
  btn.dataset.copy = cmd;
  btn.textContent = t("start.copy");
  head.appendChild(lbl);
  head.appendChild(btn);
  const pre = document.createElement("pre");
  pre.textContent = cmd;
  box.appendChild(head);
  box.appendChild(pre);
  return box;
}

function renderPreviewNoticeDOM(kind, titleText, descText, extraNodes = []) {
  const statusBar = $("#preview-status-bar");
  const body = $("#preview-modal-body");
  clearElement(statusBar);
  clearElement(body);

  const badge = document.createElement("span");
  badge.className = `preview-badge ${kind === "danger" ? "preview-badge-error" : "preview-badge-warn"}`;
  badge.textContent = titleText;
  statusBar.appendChild(badge);

  const box = document.createElement("div");
  box.className = `preview-notice ${kind === "danger" ? "preview-notice-danger" : "preview-notice-warn"}`;
  const h3 = document.createElement("h3");
  h3.textContent = titleText;
  const p = document.createElement("p");
  p.textContent = descText;
  box.appendChild(h3);
  box.appendChild(p);
  for (const n of extraNodes) {
    if (n) box.appendChild(n);
  }
  body.appendChild(box);
}

function renderPreviewSwitcherDOM(entry, activePath, pyFiles) {
  const sw = $("#preview-switcher");
  if (!sw) return;
  clearElement(sw);
  if (!Array.isArray(pyFiles) || pyFiles.length <= 1) {
    sw.classList.add("hidden");
    return;
  }
  sw.classList.remove("hidden");
  const lbl = document.createElement("span");
  lbl.className = "preview-switcher-lbl";
  lbl.textContent = t("preview.pyFiles");
  sw.appendChild(lbl);
  for (const f of pyFiles) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = `subset-pill${f.path === activePath ? " active" : ""}`;
    btn.dataset.previewPath = f.path;
    btn.textContent = f.path;
    sw.appendChild(btn);
  }
}

function renderVerifiedPreviewContent() {
  const ps = state.previewState;
  if (!ps || ps.kind !== "verified") return;
  const statusBar = $("#preview-status-bar");
  const body = $("#preview-modal-body");
  clearElement(statusBar);
  clearElement(body);

  const left = document.createElement("div");
  left.className = "preview-status-left";

  const badge = document.createElement("span");
  badge.className = "preview-badge preview-badge-verified";
  badge.textContent = `✓ ${t("preview.verifiedBadge")}`;
  left.appendChild(badge);

  const hashSpan = document.createElement("span");
  hashSpan.className = "mono-sm muted";
  hashSpan.title = ps.computedHex;
  hashSpan.textContent = `SHA-256: ${ps.computedHex.slice(0, 16)}…`;
  left.appendChild(hashSpan);

  const right = document.createElement("div");
  right.className = "preview-status-right";

  if (ps.isMarkdown) {
    const seg = document.createElement("div");
    seg.className = "segmented";
    for (const m of ["rendered", "raw"]) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = `seg${ps.mode === m ? " active" : ""}`;
      b.textContent = m === "rendered" ? t("preview.viewRendered") : t("preview.viewRaw");
      b.addEventListener("click", () => {
        if (state.previewState) {
          state.previewState.mode = m;
          renderVerifiedPreviewContent();
        }
      });
      seg.appendChild(b);
    }
    right.appendChild(seg);
  }

  const copyShaBtn = document.createElement("button");
  copyShaBtn.type = "button";
  copyShaBtn.className = "copy-btn";
  copyShaBtn.dataset.copy = ps.computedHex;
  copyShaBtn.textContent = t("preview.copySha");
  right.appendChild(copyShaBtn);

  const copyRawBtn = document.createElement("button");
  copyRawBtn.type = "button";
  copyRawBtn.className = "copy-btn";
  copyRawBtn.textContent = t("preview.copyRaw");
  copyRawBtn.addEventListener("click", () => copyText(ps.rawText, t("preview.copiedRaw")));
  right.appendChild(copyRawBtn);

  statusBar.appendChild(left);
  statusBar.appendChild(right);

  if (ps.isMarkdown && ps.mode === "rendered") {
    const mdWrap = document.createElement("div");
    mdWrap.className = "preview-markdown";
    mdWrap.appendChild(renderSafeMarkdownDOM(ps.rawText));
    body.appendChild(mdWrap);
  } else {
    const pre = document.createElement("pre");
    pre.className = "preview-code";
    const code = document.createElement("code");
    code.textContent = ps.rawText;
    pre.appendChild(code);
    body.appendChild(pre);
  }

  const note = document.createElement("p");
  note.className = "preview-verified-note";
  note.textContent = t("preview.verifiedNote");
  body.appendChild(note);
}

function buildExpectedHashBoxDOM(expectedHex, actualHex = "") {
  const hashBox = document.createElement("div");
  hashBox.className = "preview-hash-box";
  const expRow = document.createElement("div");
  expRow.textContent = `${t("preview.expectedHash")} ${expectedHex}`;
  hashBox.appendChild(expRow);
  if (actualHex) {
    const gotRow = document.createElement("div");
    gotRow.textContent = `${t("preview.actualHash")} ${actualHex}`;
    hashBox.appendChild(gotRow);
  }
  return hashBox;
}

// Re-render any open preview modal state (used both during state transitions and on UI language switch).
function renderPreviewModalState() {
  const ps = state.previewState;
  if (!ps) return;
  if (ps.entry && ps.file) {
    renderPreviewSwitcherDOM(ps.entry, ps.file.path, ps.pyFiles || []);
  }
  const cmdNode = ps.canCopyPull && ps.pullFileCmd ? buildPreviewCommandBoxDOM(ps.pullFileCmd) : null;
  if (ps.kind === "verified") {
    renderVerifiedPreviewContent();
  } else if (ps.kind === "loading") {
    const statusBar = $("#preview-status-bar");
    const body = $("#preview-modal-body");
    clearElement(statusBar);
    clearElement(body);
    const loadingSpan = document.createElement("span");
    loadingSpan.className = "muted";
    loadingSpan.textContent = t("preview.loading");
    statusBar.appendChild(loadingSpan);
    const loadingP = document.createElement("p");
    loadingP.className = "muted";
    loadingP.textContent = t("preview.loading");
    body.appendChild(loadingP);
  } else if (ps.kind === "onion") {
    renderPreviewNoticeDOM(
      "warn",
      t("preview.onionTitle"),
      t("preview.onionDesc"),
      [buildExpectedHashBoxDOM(ps.expectedHex), cmdNode]
    );
  } else if (ps.kind === "static") {
    renderPreviewNoticeDOM(
      "warn",
      "Static Snapshot Mode",
      "In-browser file streaming requires a live OpenFace API backend. Use the verified openface pull command below to download and SHA-256 verify this file locally.",
      [buildExpectedHashBoxDOM(ps.expectedHex), cmdNode]
    );
  } else if (ps.kind === "nocrypto") {
    renderPreviewNoticeDOM(
      "warn",
      t("preview.noCryptoTitle"),
      t("preview.noCryptoDesc"),
      [buildExpectedHashBoxDOM(ps.expectedHex), cmdNode]
    );
  } else if (ps.kind === "mismatch") {
    renderPreviewNoticeDOM(
      "danger",
      t("preview.mismatchTitle"),
      t("preview.mismatchDesc"),
      [buildExpectedHashBoxDOM(ps.expectedHex, ps.computedHex)]
    );
  } else if (ps.kind === "error") {
    const extra = [];
    if (ps.showHash && ps.expectedHex) extra.push(buildExpectedHashBoxDOM(ps.expectedHex));
    if (cmdNode) extra.push(cmdNode);
    renderPreviewNoticeDOM(
      ps.severity || "warn",
      t("preview.fetchError", { error: ps.error || "error" }),
      "",
      extra
    );
  }
}

function closePreviewModal() {
  const modal = $("#preview-modal");
  const wasOpen = modal && !modal.classList.contains("hidden");
  if (state.previewAbort) {
    try { state.previewAbort.abort(); } catch {}
    state.previewAbort = null;
  }
  state.previewSeq++;
  state.previewState = null;
  $("#preview-backdrop")?.classList.add("hidden");
  modal?.classList.add("hidden");
  if (wasOpen && lastModalFocusEl && typeof lastModalFocusEl.focus === "function") {
    try { lastModalFocusEl.focus(); } catch {}
    lastModalFocusEl = null;
  }
}

async function openFilePreview(entry, filePath, opts = {}) {
  const m = entry?.manifest;
  if (!m) return;
  const files = Array.isArray(m.files) ? m.files : [];
  const file = files.find((f) => f.path === filePath);
  if (!file || !isPreviewableFile(file)) return;

  const modal = $("#preview-modal");
  if (modal && modal.classList.contains("hidden")) {
    lastModalFocusEl = document.activeElement;
  }
  if (state.previewAbort) {
    try { state.previewAbort.abort(); } catch {}
  }
  const seq = ++state.previewSeq;
  const ac = typeof AbortController !== "undefined" ? new AbortController() : null;
  state.previewAbort = ac;

  const expectedHex = String(file.sha256 || "").trim().toLowerCase();
  const isMd = isMarkdownPreviewPath(file.path);
  const pyFiles = (opts.pyAudit || /\.py$/i.test(file.path)) ? findPreviewablePythonFiles(files) : [];

  const hasSubSize = typeof file.size_bytes === "number" && Number.isFinite(file.size_bytes) && file.size_bytes >= 0;
  $("#preview-modal-title").textContent = file.path;
  $("#preview-modal-sub").textContent = `${m.repo_id}${m.subset ? ` [${m.subset}]` : ""}${hasSubSize ? ` · ${formatBytes(file.size_bytes)}` : ""}`;
  renderPreviewSwitcherDOM(entry, file.path, pyFiles);

  $("#preview-backdrop").classList.remove("hidden");
  modal.classList.remove("hidden");
  $("#preview-close-btn")?.focus();

  const origin = effectiveAPIOrigin();
  const canCopyPull = isCrossShellSafePath(m.repo_id) && isCrossShellSafePath(file.path) && (!m.subset || isCrossShellSafePath(m.subset));
  const pullFileCmd = canCopyPull ? buildPullCommand(m, origin, { p2p: true, seed: false, hfCache: false, exactFile: file.path }) : "";

  // Tor .onion privacy guard: NEVER issue clearnet-correlated /api/v1/preview fetches on .onion (including trailing-dot .onion.).
  if (isOnionHostname()) {
    state.previewState = { kind: "onion", entry, file, expectedHex, pullFileCmd, canCopyPull, pyFiles };
    renderPreviewModalState();
    return;
  }

  // Static snapshot mode has no /api/v1/preview backend endpoint.
  if (isStaticMode()) {
    state.previewState = { kind: "static", entry, file, expectedHex, pullFileCmd, canCopyPull, pyFiles };
    renderPreviewModalState();
    return;
  }

  // Require WebCrypto SHA-256 so client-side cryptographic verification never fails open.
  if (!window.crypto || !window.crypto.subtle || typeof window.crypto.subtle.digest !== "function") {
    state.previewState = { kind: "nocrypto", entry, file, expectedHex, pullFileCmd, canCopyPull, pyFiles };
    renderPreviewModalState();
    return;
  }

  state.previewState = { kind: "loading", entry, file, expectedHex, pullFileCmd, canCopyPull, pyFiles };
  renderPreviewModalState();

  const rType = m.repo_type === "dataset" ? "dataset" : "model";
  const subQS = m.subset ? `&subset=${encodeURIComponent(m.subset)}` : "";
  const url = `/api/v1/preview/${encodeURIComponent(rType)}/${encodeRepoPath(m.repo_id)}?path=${encodeURIComponent(file.path)}${subQS}`;

  try {
    const res = await fetch(url, ac ? { signal: ac.signal } : undefined);
    if (seq !== state.previewSeq) return;
    if (!res.ok) {
      let errMsg = `HTTP ${res.status}`;
      try {
        const j = await res.json();
        if (j && j.error) errMsg = String(j.error);
      } catch {}
      state.previewState = { kind: "error", entry, file, expectedHex, pullFileCmd, canCopyPull, pyFiles, error: errMsg, showHash: true, severity: "warn" };
      renderPreviewModalState();
      return;
    }

    const clHeader = res.headers?.get?.("content-length");
    if (clHeader !== null && clHeader !== undefined && clHeader !== "") {
      const clBytes = Number(clHeader);
      if (Number.isFinite(clBytes) && clBytes > MAX_PREVIEW_BYTES) {
        try { ac?.abort(); } catch {}
        state.previewState = {
          kind: "error",
          entry,
          file,
          expectedHex,
          pullFileCmd,
          canCopyPull,
          pyFiles,
          error: `preview exceeds ${formatBytes(MAX_PREVIEW_BYTES)} limit`,
          showHash: true,
          severity: "danger",
        };
        renderPreviewModalState();
        return;
      }
    }

    const srvHeaderSHA = String(res.headers?.get?.("x-openface-sha256") || "").trim().toLowerCase();
    if (srvHeaderSHA && srvHeaderSHA !== expectedHex) {
      try { ac?.abort(); } catch {}
      state.previewState = {
        kind: "mismatch",
        entry,
        file,
        computedHex: srvHeaderSHA,
        expectedHex,
        pullFileCmd,
        canCopyPull,
        pyFiles,
      };
      renderPreviewModalState();
      return;
    }

    const buf = await res.arrayBuffer();
    if (seq !== state.previewSeq) return;

    const hasExpectedSize = typeof file.size_bytes === "number" && Number.isFinite(file.size_bytes) && file.size_bytes >= 0;
    const expectedSize = hasExpectedSize ? file.size_bytes : -1;
    if (buf.byteLength > MAX_PREVIEW_BYTES || (hasExpectedSize && buf.byteLength !== expectedSize)) {
      const sizeErr = buf.byteLength > MAX_PREVIEW_BYTES
        ? `preview exceeds ${formatBytes(MAX_PREVIEW_BYTES)} limit`
        : `size mismatch (expected ${expectedSize} B, got ${buf.byteLength} B)`;
      state.previewState = {
        kind: "error",
        entry,
        file,
        expectedHex,
        pullFileCmd,
        canCopyPull,
        pyFiles,
        error: sizeErr,
        showHash: true,
        severity: "danger",
      };
      renderPreviewModalState();
      return;
    }

    const digestBuf = await window.crypto.subtle.digest("SHA-256", buf);
    if (seq !== state.previewSeq) return;

    const computedHex = Array.from(new Uint8Array(digestBuf))
      .map((b) => b.toString(16).padStart(2, "0"))
      .join("");

    if (computedHex !== expectedHex) {
      state.previewState = { kind: "mismatch", entry, file, computedHex, expectedHex, pullFileCmd, canCopyPull, pyFiles };
      renderPreviewModalState();
      return;
    }

    const rawText = new TextDecoder("utf-8", { fatal: false }).decode(buf);
    state.previewState = {
      kind: "verified",
      entry,
      file,
      rawText,
      computedHex,
      expectedHex,
      pullFileCmd,
      canCopyPull,
      isMarkdown: isMd,
      mode: isMd ? "rendered" : "raw",
      pyFiles,
    };
    renderPreviewModalState();
  } catch (err) {
    if (err && err.name === "AbortError") return;
    if (seq !== state.previewSeq) return;
    const msg = err?.message || "network error";
    state.previewState = { kind: "error", entry, file, expectedHex, pullFileCmd, canCopyPull, pyFiles, error: msg, showHash: false, severity: "warn" };
    renderPreviewModalState();
  }
}

function renderRepoFilesTable(m, files, query, showAll, upstreamStatus = "") {
  const q = String(query || "").trim().toLowerCase();
  const matched = q
    ? files.filter((f) => String(f.path || "").toLowerCase().includes(q) || String(f.sha256 || "").toLowerCase().includes(q))
    : files;
  const limit = showAll ? matched.length : 60;
  const slice = matched.slice(0, limit);
  const entryRef = { upstream_status: upstreamStatus, manifest: m };
  const hideUpstreamDL = upstreamStatus === "deleted" || (isBitTorrentNativeEntry(entryRef) && !hasManifestWebSeeds(m));
  const origin = effectiveAPIOrigin();
  const repoSafe = isCrossShellSafePath(m?.repo_id) && (!m?.subset || isCrossShellSafePath(m.subset));

  // Map every GGUF file path to its quant fit metadata when VRAM picker is active.
  const ggufFitByPath = new Map();
  if (m?.repo_type !== "dataset") {
    for (const qOpt of getGGUFQuantOptions(files, state.vramGB)) {
      for (const fp of qOpt.filePaths || []) {
        ggufFitByPath.set(fp, qOpt);
      }
    }
  }

  const rows = slice.map((f) => {
    const sha = String(f.sha256 || "");
    const dl = hideUpstreamDL ? "" : buildFileDownloadURL(entryRef, f.path);
    const canCopyPull = repoSafe && isCrossShellSafePath(f.path);
    const pullFileCmd = canCopyPull ? buildPullCommand(m, origin, { p2p: true, seed: false, hfCache: false, exactFile: f.path }) : "";
    const canPreview = isPreviewableFile(f);
    const qMeta = ggufFitByPath.get(f.path);
    const isMMProj = isMMProjPath(f.path);
    const rowCls = qMeta && qMeta.recommended && state.vramGB > 0 ? ' class="file-row-rec"' : "";
    let fitBadges = "";
    if (isMMProj) {
      fitBadges = `<span class="file-fit-meta"><span class="chip chip-mmproj">mmproj</span></span>`;
    } else if (qMeta && state.vramGB > 0 && qMeta.fit) {
      const tip = t("hw.fitTip", { est: formatBytes(qMeta.estMemoryBytes), vram: state.vramGB });
      const recChip = qMeta.recommended ? `<span class="chip chip-fit-rec">★ ${ht("hw.recommended")}</span>` : "";
      fitBadges = `<span class="file-fit-meta">${recChip}<span class="chip ${fitChipClass(qMeta.fit)}" title="${escapeHTML(tip)}">${escapeHTML(fitChipLabel(qMeta.fit))}</span></span>`;
    }
    return `
      <tr${rowCls}>
        <td class="mono-sm">${escapeHTML(f.path)}${fitBadges}</td>
        <td class="mono-sm muted sha-col">${sha ? escapeHTML(sha.slice(0, 16)) + "…" : "—"}</td>
        <td class="mono-sm">${formatBytes(f.size_bytes)}</td>
        <td style="white-space:nowrap;">
          <div class="file-actions-cell">
            ${canPreview ? `<button type="button" class="copy-inline copy-inline-accent" data-preview-path="${escapeHTML(f.path)}">${ht("preview.btn")}</button>` : ""}
            ${canCopyPull ? `<button type="button" class="copy-inline" data-copy="${escapeHTML(pullFileCmd)}">${ht("repo.copyPull")}</button>` : ""}
            ${sha ? `<button type="button" class="copy-inline" data-copy="${escapeHTML(sha)}">SHA</button>` : ""}
            ${dl ? `<a class="copy-inline" href="${escapeHTML(dl)}" target="_blank" rel="noopener">${ht("repo.dl")}</a>` : ""}
          </div>
        </td>
      </tr>
    `;
  }).join("") || `<tr><td colspan="4" class="muted">${ht("repo.noFiles")}</td></tr>`;
  return {
    rows,
    countLabel: q ? `${matched.length} / ${files.length} ${t("repo.fileUnit")}` : `${files.length} ${t("card.files")}`,
    hasMore: matched.length > limit,
    remaining: matched.length - limit,
  };
}

function moreFilesLabel(n) {
  return t("repo.moreFiles", { count: n });
}

function selectedQuantAndMMProj(e) {
  const files = Array.isArray(e?.manifest?.files) ? e.manifest.files : [];
  const quants = getGGUFQuantOptions(files, state.vramGB);
  const mmprojs = findMMProjFiles(files);
  const selectedQuant = quants.find((q) => q.value === state.repoPullQuant) || null;
  const activeMMProj = selectedQuant?.mmproj || (mmprojs.length > 0 ? mmprojs[0] : null);
  return { quants, mmprojs, selectedQuant, activeMMProj };
}

function currentRepoPullCommand(e) {
  if (!e?.manifest) return "";
  const { quants, selectedQuant, activeMMProj } = selectedQuantAndMMProj(e);
  const multiGGUF = quants.length > 1;
  const ollamaAllowed = quants.length > 0 && !(multiGGUF && !state.repoPullQuant);
  let target = state.repoPullTarget;
  if (e.manifest.repo_type === "dataset") target = "";
  if (target === "ollama" && !ollamaAllowed) target = "";
  return buildPullCommand(e.manifest, effectiveAPIOrigin(), {
    p2p: state.repoPullP2P,
    hfCache: state.repoPullHFCache,
    seed: state.repoPullSeed,
    quant: state.repoPullQuant,
    mmproj: selectedQuant && activeMMProj ? activeMMProj.path : "",
    target,
  });
}

function currentRepoRunCommand(e) {
  if (!e?.manifest) return "";
  const { selectedQuant, activeMMProj } = selectedQuantAndMMProj(e);
  return buildRunCommand(e.manifest, effectiveAPIOrigin(), {
    vramGB: state.vramGB,
    quant: state.repoPullQuant,
    mmproj: selectedQuant && activeMMProj ? activeMMProj.path : "",
    filePaths: selectedQuant && Array.isArray(selectedQuant.filePaths) ? selectedQuant.filePaths : [],
  });
}

function updateRepoPullCommandDOM() {
  const e = state.selectedEntry;
  if (!e?.manifest) return;
  const { quants } = selectedQuantAndMMProj(e);
  const multiGGUF = quants.length > 1;
  const ollamaDisabled = multiGGUF && !state.repoPullQuant;
  if (ollamaDisabled && state.repoPullTarget === "ollama") {
    state.repoPullTarget = "";
  }
  const ollamaBtn = $("#repo-target-ollama");
  if (ollamaBtn) {
    ollamaBtn.disabled = ollamaDisabled;
    ollamaBtn.title = ollamaDisabled ? t("repo.ollamaNeedSingle") : "";
  }
  $$("[data-pull-target]").forEach((btn) => {
    btn.classList.toggle("active", (btn.dataset.pullTarget || "") === state.repoPullTarget);
  });
  const pullCmd = currentRepoPullCommand(e);
  const pre = $("#repo-pull-cmd");
  const copyBtn = $("#repo-pull-copy");
  if (pre) pre.textContent = pullCmd;
  if (copyBtn) copyBtn.dataset.copy = pullCmd;

  const runCmd = currentRepoRunCommand(e);
  const runPre = $("#repo-run-cmd");
  const runCopy = $("#repo-run-copy");
  if (runPre) runPre.textContent = runCmd;
  if (runCopy) runCopy.dataset.copy = runCmd;
}

function renderRepoDetail(fileFilter = "") {
  $("#repo-back-btn").textContent = state.prevExploreView === "explore"
    ? t("repo.allBack")
    : (state.type === "dataset" ? t("repo.datasets") : t("repo.models"));
  if (state.repoMessage) {
    $("#repo-detail-root").innerHTML = `<div class="panel muted">${escapeHTML(state.repoMessage())}</div>`;
    return;
  }
  const e = state.selectedEntry;
  if (!e) return;
  const m = e.manifest;
  const pageOrigin = window.location.origin || "https://openface.co";
  const apiOrigin = effectiveAPIOrigin();
  const isModel = m.repo_type !== "dataset";

  const files = Array.isArray(m.files) ? m.files : [];
  const fCount = Math.max(files.length, Number(e.file_count || 0));
  const modelCardFile = findModelCardFile(files);
  const previewablePyFiles = findPreviewablePythonFiles(files);
  const { quants, selectedQuant, activeMMProj } = selectedQuantAndMMProj(e);
  const hasGGUF = quants.length > 0;
  const multiGGUF = quants.length > 1;
  const recQuant = state.vramGB > 0 ? quants.find((q) => q.recommended) : null;
  const ollamaDisabled = multiGGUF && !state.repoPullQuant;
  if (ollamaDisabled && state.repoPullTarget === "ollama") state.repoPullTarget = "";
  if (!isModel && state.repoPullSubtab === "run") state.repoPullSubtab = "pull";

  const pullCmd = currentRepoPullCommand(e);
  const runCmd = currentRepoRunCommand(e);
  const dhtCmd = `openface pull --dht ${m.repo_type === "dataset" ? "--type dataset " : ""}${shellQuote(m.repo_id || "")}${m.subset ? " --subset " + shellQuote(m.subset) : ""}`;
  const hfCmd = `# 1. Start local P2P + WebSeed proxy\nopenface serve --p2p --addr 127.0.0.1:8081 --catalog ${shellQuote(apiOrigin)}\n# 2. Point transformers / vllm / diffusers at your proxy\nexport HF_ENDPOINT=http://127.0.0.1:8081`;
  const indexCmd = buildCLIIndexCommand(m, apiOrigin);
  const repoHref = buildRepoHref(m);
  const shareURL = repoHref.startsWith("/") ? `${pageOrigin}${repoHref}` : `${pageOrigin}/${repoHref}`;
  const badgePath = buildBadgePath(m);
  const badgeFullURL = badgePath ? `${apiOrigin}${badgePath}` : "";
  const badgeMarkdown = badgeFullURL ? `[![OpenFace Verified](${badgeFullURL})](${shareURL})` : "";

  const revPanelEl = $("#repo-revisions-panel");
  const revPanelKey = `${m.repo_type || "model"}/${m.repo_id || ""}::${m.subset || ""}`;
  const revPanelWasOpen = Boolean(revPanelEl && revPanelEl.dataset?.repoKey === revPanelKey && revPanelEl.open);

  const alerts = [];
  if (e.upstream_status === "deleted" || e.upstream_status === "gated") {
    const reason = e.upstream_status === "deleted" ? t("repo.removedUpstream") : t("repo.gatedUpstream");
    alerts.push(`<div class="alert-box alert-rescued">${richText("repo.rescuedAlert", { reason, rev: (m.revision || "").slice(0, 12) })}</div>`);
  } else {
    const driftBannerHTML = renderSemanticDriftBanner(e);
    if (driftBannerHTML) {
      alerts.push(driftBannerHTML);
    } else if (e.upstream_ahead === true) {
      const upSHA = String(e.upstream_commit_sha || e.upstream_latest_rev || "").trim();
      const shortUp = upSHA ? upSHA.slice(0, 12) : "HEAD";
      const pinnedShort = String(m.revision || "").slice(0, 12);
      const validSHA = /^[0-9a-f]{7,40}$/i.test(upSHA);
      const commitLink = validSHA && encodeRepoPath(m.repo_id) && !(isBitTorrentNativeEntry(e) && !hasManifestWebSeeds(m))
        ? `<a href="https://huggingface.co/${m.repo_type === "dataset" ? "datasets/" : ""}${encodeRepoPath(m.repo_id)}/commit/${encodeURIComponent(upSHA)}" target="_blank" rel="noopener noreferrer"><code>${escapeHTML(shortUp)}</code></a>`
        : `<code>${escapeHTML(shortUp)}</code>`;
      alerts.push(`<div class="alert-box alert-update"><strong>${ht("repo.updateAvailableTitle")}</strong> ${ht("repo.updateAvailableLead")} ${commitLink} ${richText("repo.updateAvailableTail", { rev: pinnedShort })}</div>`);
    } else if (e.upstream_status === "modified" && e.upstream_latest_rev) {
      alerts.push(`<div class="alert-box alert-info">${richText("repo.modifiedAlert", { latest: String(e.upstream_latest_rev).slice(0, 12), rev: (m.revision || "").slice(0, 12) })}</div>`);
    }
  }
  if (!e.verified_org) {
    alerts.push(`<div class="alert-box alert-warn"><strong>${ht("repo.unverified")}</strong> ${ht("repo.warnOrg")}</div>`);
  }
  if (entryHasPickle(e)) {
    const pk = (m.security?.pickle_files || []).slice(0, 4).map((p) => `<code>${escapeHTML(p)}</code>`).join(", ");
    alerts.push(`<div class="alert-box alert-danger"><strong>${ht("repo.pickle")}</strong> ${ht("repo.executable")} (${pk || ".bin/.pt/.pkl"}). ${richText("repo.prefer")}</div>`);
  }
  if (entryHasPythonCode(e)) {
    const py = entryPythonFiles(e);
    const list = py.slice(0, 4).map((p) => `<code>${escapeHTML(p)}</code>`).join(", ");
    const includes = py.length === 1 ? ht("repo.pythonCountOne", { count: py.length }) : ht("repo.pythonCount", { count: py.length });
    const extra = py.length > 4 ? ht("repo.morePython", { count: py.length - 4 }) : "";
    const auditBtn = previewablePyFiles.length > 0
      ? `<div class="alert-actions"><button type="button" class="alert-action-btn" data-audit-py="1">${ht("preview.auditPy")}</button></div>`
      : "";
    alerts.push(`<div class="alert-box alert-warn"><strong>${richText("repo.custom")}</strong> ${includes} (${list}${extra}). ${richText("repo.inspect")}${auditBtn}</div>`);
  }

  let tabBody = "";
  if (state.repoTab === "overview") {
    let downloadCard = "";
    if (e.has_torrent_blob) {
      const quantSelectHTML = hasGGUF ? `
        <div class="repo-quant-row">
          <label for="repo-quant-select">${ht("repo.quantLabel")}</label>
          <select id="repo-quant-select" class="select-input repo-quant-select">
            <option value=""${state.repoPullQuant === "" ? " selected" : ""}>${escapeHTML(t("repo.quantFull", { count: fCount, size: formatBytes(m.total_size_bytes) }))}</option>
            ${quants.map((q) => `<option value="${escapeHTML(q.value)}"${state.repoPullQuant === q.value ? " selected" : ""}>${escapeHTML(q.label)}</option>`).join("")}
          </select>
        </div>
      ` : "";
      const mmprojBarHTML = activeMMProj ? `
        <div class="repo-mmproj-bar">
          <span class="chip chip-mmproj">${ht("hw.mmprojAuto")}</span>
          <code class="mono-sm" title="${escapeHTML(activeMMProj.path)}">${escapeHTML(activeMMProj.base)} (${formatBytes(activeMMProj.size_bytes)})</code>
        </div>
      ` : "";

      let boxHTML = "";
      if (state.repoPullSubtab === "run" && isModel) {
        const unsafeHint = (entryHasPickle(e) || entryHasPythonCode(e))
          ? `<p class="muted" style="font-size:0.78rem;margin:8px 0 0;">${richText("repo.runUnsafeNote")}</p>`
          : "";
        boxHTML = `
          <div class="code-box">
            <div class="code-box-head">
              <span>${ht("repo.runHeading")}</span>
              <button type="button" class="copy-btn" id="repo-run-copy" data-copy="${escapeHTML(runCmd)}">${ht("start.copy")}</button>
            </div>
            ${quantSelectHTML}
            ${mmprojBarHTML}
            <pre id="repo-run-cmd">${escapeHTML(runCmd)}</pre>
          </div>
          <p class="muted" style="font-size:0.78rem;margin:10px 0 0;">${richText("repo.runDesc")}</p>
          ${unsafeHint}
        `;
      } else if (state.repoPullSubtab === "hf") {
        boxHTML = `<div class="code-box"><div class="code-box-head"><span>${ht("repo.proxy")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(hfCmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(hfCmd)}</pre></div>`;
      } else if (state.repoPullSubtab === "bt") {
        const effMagnet = effectiveMagnetURI(m);
        boxHTML = `
          <div class="code-box">
            <div class="code-box-head"><span>${ht("repo.hybrid")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(effMagnet)}">${ht("repo.copyMagnet")}</button></div>
            <pre>${escapeHTML(effMagnet)}</pre>
          </div>
          ${isStaticMode() ? "" : `<div style="margin-top:12px;display:flex;align-items:center;gap:12px;flex-wrap:wrap;">
            <a class="btn-outline" href="/api/v1/torrents/${encodeURIComponent(m.infohash_v2)}.torrent" download>${ht("repo.torrent")}</a>
          </div>`}
          <p class="muted" style="font-size:0.78rem;margin:10px 0 0;">${richText("repo.recommend")}</p>
        `;
      } else {
        const runnerRowHTML = isModel ? `
          <div class="repo-runner-row">
            <span class="repo-runner-lbl">${ht("repo.targetLabel")}</span>
            <div class="segmented">
              <button type="button" class="seg${state.repoPullTarget === "" ? " active" : ""}" data-pull-target="">${ht("repo.targetDefault")}</button>
              ${hasGGUF ? `<button type="button" id="repo-target-ollama" class="seg${state.repoPullTarget === "ollama" ? " active" : ""}" data-pull-target="ollama"${ollamaDisabled ? " disabled" : ""} title="${ollamaDisabled ? ht("repo.ollamaNeedSingle") : ""}">${ht("repo.ollamaFlag")}<code>--ollama</code>)</button>` : ""}
              <button type="button" class="seg${state.repoPullTarget === "lmstudio" ? " active" : ""}" data-pull-target="lmstudio">${ht("repo.lmstudioFlag")}<code>--lmstudio</code>)</button>
              <button type="button" class="seg${state.repoPullTarget === "comfyui" ? " active" : ""}" data-pull-target="comfyui">${ht("repo.comfyuiFlag")}<code>--comfyui</code>)</button>
            </div>
          </div>
        ` : "";
        boxHTML = `
          <div class="code-box">
            <div class="code-box-head">
              <span>${ht("repo.verifiedPull")}</span>
              <div class="repo-pull-flags">
                <label class="repo-flag-lbl"><input type="checkbox" id="repo-p2p-cb" ${state.repoPullP2P ? "checked" : ""}/>${ht("repo.p2pFlag")}<code>--p2p</code>)</label>
                <label class="repo-flag-lbl"><input type="checkbox" id="repo-hfcache-cb" ${state.repoPullHFCache ? "checked" : ""}/>${ht("repo.hfCache")}<code>--hf-cache</code>)</label>
                <label class="repo-flag-lbl"><input type="checkbox" id="repo-seed-cb" ${state.repoPullSeed ? "checked" : ""}/>${ht("repo.autoSeed")}<code>--seed</code>)</label>
                <button type="button" class="copy-btn" id="repo-pull-copy" data-copy="${escapeHTML(pullCmd)}">${ht("start.copy")}</button>
              </div>
            </div>
            ${quantSelectHTML}
            ${mmprojBarHTML}
            ${runnerRowHTML}
            <pre id="repo-pull-cmd">${escapeHTML(pullCmd)}</pre>
          </div>
          ${e.dht_record ? `<p class="muted" style="font-size:0.78rem;margin:10px 0 0;">${ht("repo.fallback")}<code>${escapeHTML(dhtCmd)}</code>${ht("repo.resolve")}</p>` : ""}
        `;
      }
      downloadCard = `
        <div class="panel">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap;">
            <h2 style="margin:0;">${ht("repo.use")}</h2>
            <div class="segmented" id="repo-pull-subtabs">
              <button type="button" class="seg${state.repoPullSubtab === "pull" ? " active" : ""}" data-sub="pull">${ht("repo.pull")}</button>
              ${isModel ? `<button type="button" class="seg${state.repoPullSubtab === "run" ? " active" : ""}" data-sub="run">${ht("repo.runTab")}</button>` : ""}
              <button type="button" class="seg${state.repoPullSubtab === "hf" ? " active" : ""}" data-sub="hf">HF_ENDPOINT</button>
              <button type="button" class="seg${state.repoPullSubtab === "bt" ? " active" : ""}" data-sub="bt">BitTorrent</button>
            </div>
          </div>
          ${boxHTML}
        </div>
      `;
    } else {
      const gated = isHFGated(m);
      const multiTB = isOversizedForPublicWorker(m);
      const note = gated
        ? t("repo.gated")
        : multiTB
        ? t("repo.oversize")
        : t("repo.notIndexed");
      downloadCard = `
        <div class="panel">
          <h2>${ht("repo.awaiting")}</h2>
          <p class="muted" style="margin-bottom:14px;">${escapeHTML(note)}</p>
          ${(!gated && !multiTB) ? `<button type="button" class="btn-primary" id="repo-queue-btn" style="margin-bottom:14px;">${ht("repo.queue")}</button>` : ""}
          <div class="code-box"><div class="code-box-head"><span>${ht("repo.index")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(indexCmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(indexCmd)}</pre></div>
        </div>
      `;
    }

    const revFull = m.revision || "main";
    const badgeBoxHTML = badgePath ? `
      <div class="readme-badge-box">
        <div class="readme-badge-head">
          <strong>${ht("repo.readmeBadge")}</strong>
          <button type="button" class="copy-btn" data-copy="${escapeHTML(badgeMarkdown)}" data-copy-toast="${ht("toast.badge")}">${ht("repo.copyMarkdown")}</button>
        </div>
        <div class="readme-badge-preview">
          <img class="readme-badge-img" src="${escapeHTML(badgePath)}" alt="${ht("repo.readmeBadgeAlt")}" height="20" loading="lazy" />
        </div>
        <div class="readme-badge-code">
          <code title="${escapeHTML(badgeMarkdown)}">${escapeHTML(badgeMarkdown)}</code>
        </div>
      </div>
    ` : "";

    const revisionsHTML = renderRevisionsPanel(e, apiOrigin, revPanelWasOpen, revPanelKey);

    tabBody = `
      <div class="repo-overview-grid">
        <div>
          ${alerts.join("")}
          <div class="panel" style="margin-bottom:20px;">
            <div style="display:flex;justify-content:space-between;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:8px;">
              <h2 style="margin:0;">${ht("repo.about")}</h2>
              ${modelCardFile ? `<button type="button" class="copy-inline copy-inline-accent" data-preview-path="${escapeHTML(modelCardFile.path)}">${ht("preview.modelCard")}</button>` : ""}
            </div>
            <p class="muted" style="margin:0;">${escapeHTML(formatEntrySummary(e))}</p>
          </div>
          ${downloadCard}
          ${revisionsHTML}
        </div>

        <div class="panel">
          <h3>${ht("repo.provenance")}</h3>
          <table class="kv-table">
            <tr><td>${ht("filter.status")}</td><td><i class="dot ${healthDotClass(e)}"></i> ${escapeHTML(swarmStatusText(e))}</td></tr>
            ${e.has_torrent_blob ? `<tr><td>${ht("repo.downloadSource")}</td><td>${(e.upstream_status === "deleted" || e.upstream_status === "gated") ? ht("repo.sourceRescued") : ((isBitTorrentNativeEntry(e) && !hasManifestWebSeeds(m)) ? ht("card.btNative") : ((e.seeder_count || 0) > 0 ? ht("repo.sourceP2PWebSeed") : ht("repo.sourceWebSeedNow")))}</td></tr>` : ""}
            ${(Number(e.syncing_count) || 0) > 0 ? `<tr><td>${ht("repo.syncing")}</td><td>${Number(e.syncing_count) || 0}${ht("repo.activeDownload")}</td></tr>` : ""}
            <tr><td>${ht("filter.size")}</td><td>${formatBytes(m.total_size_bytes)}</td></tr>
            <tr><td>${ht("filter.license")}</td><td>${escapeHTML(m.license || t("card.unknown"))}</td></tr>
            <tr><td>${ht("repo.files")}</td><td>${fCount} ${fCount === 1 ? ht("repo.fileUnitOne") : ht("repo.fileUnit")}</td></tr>
            ${m.subset ? `<tr><td>${ht("repo.subset")}</td><td>${escapeHTML(m.subset)}</td></tr>` : ""}
            <tr><td>${ht("repo.commit")}</td><td><span class="kv-copy-cell"><span title="${escapeHTML(revFull)}">${escapeHTML(revFull.slice(0, 14))}</span><button type="button" class="copy-inline" data-copy="${escapeHTML(revFull)}">${ht("start.copy")}</button></span></td></tr>
            <tr><td>${ht("repo.witnesses")}</td><td>${Number(e.verified_witnesses) || 0} ${ht("repo.verifiedCount")}</td></tr>
            ${m.infohash_v2 ? `<tr><td>InfoHash v2</td><td><span class="kv-copy-cell"><span title="${escapeHTML(m.infohash_v2)}">${escapeHTML(m.infohash_v2.slice(0, 16))}…</span><button type="button" class="copy-inline" data-copy="${escapeHTML(m.infohash_v2)}">${ht("start.copy")}</button></span></td></tr>` : ""}
            ${m.infohash_v1 ? `<tr><td>InfoHash v1</td><td><span class="kv-copy-cell"><span title="${escapeHTML(m.infohash_v1)}">${escapeHTML(m.infohash_v1.slice(0, 16))}…</span><button type="button" class="copy-inline" data-copy="${escapeHTML(m.infohash_v1)}">${ht("start.copy")}</button></span></td></tr>` : ""}
          </table>
          ${badgeBoxHTML}
        </div>
      </div>
    `;
  } else if (state.repoTab === "files") {
    if (e.has_torrent_blob && files.length === 0 && fCount > 0) {
      tabBody = `<div class="panel muted">${ht("repo.loadingFiles", { count: fCount })}</div>`;
    } else {
      const rendered = renderRepoFilesTable(m, files, fileFilter, state.repoFileShowAll, e.upstream_status);
      tabBody = `
        <div class="panel">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:12px;margin-bottom:14px;flex-wrap:wrap;">
            <input type="text" id="repo-file-filter" class="select-input file-filter-input" value="${escapeHTML(fileFilter)}" placeholder="${ht("repo.filter")}" autocomplete="off" />
            <span class="mono-sm muted" id="repo-file-count">${escapeHTML(rendered.countLabel)}</span>
          </div>
          <div class="table-scroll">
            <table class="file-table">
              <thead><tr><th>${ht("repo.path")}</th><th class="sha-col">SHA-256</th><th>${ht("repo.size")}</th><th></th></tr></thead>
              <tbody id="repo-files-tbody">${rendered.rows}</tbody>
            </table>
          </div>
          <button type="button" class="btn-outline${rendered.hasMore ? "" : " hidden"}" id="repo-files-more" style="margin-top:14px;">${escapeHTML(moreFilesLabel(rendered.remaining))}</button>
        </div>
      `;
    }
  } else if (state.repoTab === "swarm") {
    const sh = e.slice_health;
    let sliceHTML = "";
    if (sh && sh.total_slices > 1) {
      if (!Array.isArray(sh.slices) || sh.slices.length === 0) {
        sliceHTML = `<p class="muted">${escapeHTML(t("repo.loadingSlices", sh))}</p>`;
      } else {
        const cells = sh.slices.map((sl) => {
          const cls = sl.seeder_count >= 3 ? "sc-ok" : sl.seeder_count >= 1 ? "sc-low" : "sc-zero";
          return `<div class="slice-cell ${cls}" title="${escapeHTML(`${sl.slice_id}: ${sl.file_count} ${t("repo.fileUnit")} (${formatBytes(sl.size_bytes)}) — ${seederLabel(sl.seeder_count)}`)}"></div>`;
        }).join("");
        const rows = sh.slices.slice(0, 32).map((sl) => `
          <tr>
            <td class="mono-sm">${escapeHTML(sl.slice_id)}</td>
            <td class="mono-sm">${Number(sl.file_count) || 0} ${ht("repo.fileUnit")}</td>
            <td class="mono-sm">${formatBytes(sl.size_bytes)}</td>
            <td class="mono-sm">${escapeHTML(seederLabel(sl.seeder_count))}</td>
          </tr>
        `).join("");
        sliceHTML = `
          <p class="muted">${escapeHTML(t("repo.coverage", sh))}</p>
          <div class="slice-strip">${cells}</div>
          <div class="table-scroll" style="margin-top:14px;">
            <table class="file-table"><thead><tr><th>${ht("repo.slice")}</th><th>${ht("repo.files")}</th><th>${ht("repo.size")}</th><th>${ht("repo.seeders")}</th></tr></thead><tbody>${rows}</tbody></table>
          </div>
        `;
      }
    } else {
      sliceHTML = `<p class="muted">${ht("repo.activeSwarm")}${escapeHTML(swarmStatusText(e))}.</p>`;
    }
    tabBody = `
      <div class="panel">
        <h2>${ht("repo.replication")}</h2>
        ${sliceHTML}
        <div class="code-box"><div class="code-box-head"><span>${ht("repo.help")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(pullCmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(pullCmd)}</pre></div>
      </div>
    `;
  } else {
    const cosignCmd = `openface co-sign ${m.repo_type === "dataset" ? "--type dataset " : ""}${shellQuote(m.repo_id || "")}${m.subset ? " --subset " + shellQuote(m.subset) : ""} --from-hf --sign-key witness.key --witness-id my-org --api ${shellQuote(apiOrigin)}`;
    tabBody = `
      <div class="panel">
        <h2>${ht("repo.json")}</h2>
        <div class="code-box">
          <div class="code-box-head"><span>${Number(e.verified_witnesses) || 0}${ht("repo.attestations")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(JSON.stringify(m, null, 2))}">${ht("repo.copyJSON")}</button></div>
          <pre style="max-height:460px;">${escapeHTML(JSON.stringify(m, null, 2))}</pre>
        </div>
        ${e.has_torrent_blob ? `
          <h3 style="margin:20px 0 6px;">${ht("repo.cosignTitle")}</h3>
          <p class="muted" style="font-size:0.84rem;margin:0 0 8px;">${richText("repo.cosignDesc")}</p>
          <div class="code-box">
            <div class="code-box-head"><span>${ht("repo.cosignCmdLabel")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(cosignCmd)}">${ht("start.copy")}</button></div>
            <pre>${escapeHTML(cosignCmd)}</pre>
          </div>
          <p class="muted" style="font-size:0.82rem;margin:12px 0 0;">
            <a class="text-link-sm" href="${escapeHTML(BECOME_WITNESS_URL)}" target="_blank" rel="noopener noreferrer">${ht("witness.becomeLink")}</a>
          </p>
        ` : ""}
      </div>
    `;
  }

  // Format & Quantization Switcher (consumes entry.variants from GET /api/v1/repos/{type}/{id})
  let variantSwitcherHTML = "";
  if (Array.isArray(e.variants) && e.variants.length > 0) {
    const curFmt = detectEntryFormat(e);
    const curCheck = e.verified_org ? verifiedIcon(t("card.official")) : "";
    const curSeedTxt = (Number(e.seeder_count) || 0) > 0 ? seederLabel(Number(e.seeder_count)) : "WebSeed";
    const curPill = `<span class="variant-pill active" aria-current="page" title="${escapeHTML(m.repo_id)}">${curCheck}<span class="variant-fmt">${escapeHTML(curFmt)}</span><span class="variant-meta">${formatBytes(m.total_size_bytes)} · ${escapeHTML(curSeedTxt)}</span></span>`;
    const sibPills = e.variants.map((v) => {
      const vType = v.repo_type === "dataset" ? "dataset" : "model";
      const vID = String(v.repo_id || "");
      const vSub = String(v.subset || "");
      const vHref = buildRepoHref({ repo_type: vType, repo_id: vID, subset: vSub });
      const vCheck = v.verified_org ? verifiedIcon(t("card.official")) : "";
      const vDot = !v.has_torrent_blob ? "dot-warn" : v.health === "immortal" ? "dot-safe" : v.health === "vulnerable" ? "dot-warn" : "dot-danger";
      const vOrg = vID.includes("/") ? vID.split("/")[0] : "";
      const vSeed = (Number(v.seeder_count) || 0) > 0 ? seederLabel(Number(v.seeder_count)) : "WebSeed";
      const tip = `${vID} (${v.format || "Model"}) · ${formatBytes(v.total_size_bytes)} · ${vSeed}`;
      return `<a class="variant-pill" href="${escapeHTML(vHref)}" data-switch-variant-type="${escapeHTML(vType)}" data-switch-variant-id="${escapeHTML(vID)}" data-switch-variant-subset="${escapeHTML(vSub)}" title="${escapeHTML(tip)}"><span class="dot ${vDot}"></span>${vCheck}<span class="variant-fmt">${escapeHTML(v.format || "Model")}</span>${vOrg ? `<span class="variant-meta">${escapeHTML(vOrg)}</span>` : ""}<span class="variant-meta">${formatBytes(v.total_size_bytes)} · ${escapeHTML(vSeed)}</span></a>`;
    }).join("");
    variantSwitcherHTML = `
      <div class="variant-switcher">
        <span class="subset-switcher-lbl">${ht("repo.variantsLabel", { count: e.variants.length + 1 })}</span>
        <div class="variant-pill-row">${curPill}${sibPills}</div>
      </div>
    `;
  }

  let subsetSwitcherHTML = "";
  if (Array.isArray(e.subsets) && e.subsets.length > 1) {
    const curSub = String(m.subset || "");
    const pills = e.subsets.map((s) => {
      const subName = String(s.subset || "");
      const active = subName === curSub;
      const dotCls = !s.has_torrent_blob ? "dot-warn" : s.health === "immortal" ? "dot-safe" : s.health === "vulnerable" ? "dot-warn" : "dot-danger";
      const label = subName || t("card.full");
      const sz = Number(s.size_bytes) || 0;
      const sc = Number(s.seeder_count) || 0;
      const tip = `${label} · ${formatBytes(sz)} · ${seederLabel(sc)}`;
      return `<button type="button" class="subset-pill${active ? " active" : ""}" data-switch-subset="${escapeHTML(subName)}" title="${escapeHTML(tip)}"><span class="dot ${dotCls}"></span><span>${escapeHTML(label)}</span><span class="subset-pill-sz">${formatBytes(sz)}</span></button>`;
    }).join("");
    subsetSwitcherHTML = `
      <div class="subset-switcher">
        <span class="subset-switcher-lbl">${ht("repo.partitions", { count: e.subsets.length })}</span>
        <div class="subset-pill-row">${pills}</div>
      </div>
    `;
  }

  // Hardware VRAM Picker inside Repo Detail (models only)
  let repoVRAMBarHTML = "";
  if (isModel) {
    const activeBytes = selectedQuant ? selectedQuant.totalWeightBytes : m.total_size_bytes;
    const activeFitChip = state.vramGB > 0 ? renderFitChip(activeBytes, state.vramGB) : "";
    const recBtnHTML = recQuant
      ? `<button type="button" class="chip chip-fit-rec" data-pick-rec-quant="${escapeHTML(recQuant.value)}" title="${escapeHTML(recQuant.label)}">★ ${ht("hw.recommended")}: ${escapeHTML(recQuant.shortName)}</button>`
      : "";
    const mmprojChipHTML = activeMMProj
      ? `<span class="chip chip-mmproj" title="${escapeHTML(activeMMProj.path)}">${ht("hw.mmprojAuto")}</span>`
      : "";
    const vramBtns = VRAM_BUCKETS.map((gb) => {
      const lbl = gb === 0 ? ht("hw.any") : `${gb} GB`;
      const active = state.vramGB === gb;
      return `<button type="button" class="fpill${active ? " active" : ""}" data-vram="${gb}" aria-pressed="${active}">${lbl}</button>`;
    }).join("");
    repoVRAMBarHTML = `
      <div class="hw-vram-bar repo-vram-bar" role="group" aria-label="${ht("hw.vramAria")}">
        <span class="hw-vram-lbl">${ht("hw.myHardware")}</span>
        <div class="hw-vram-pills">${vramBtns}</div>
        ${activeFitChip}${recBtnHTML}${mmprojChipHTML}
      </div>
    `;
  }

  $("#repo-detail-root").innerHTML = `
    <div class="repo-head">
      <div>
        <h1>${renderRepoName(e)}</h1>
        <div class="repo-outliers">
          ${e.has_torrent_blob ? `<span class="chip chip-safe">${ht("repo.verified")}</span>` : ""}
          ${e.dht_record ? `<span class="chip chip-safe" title="${ht("repo.dhtTip")}">BEP-44 DHT</span>` : ""}
          ${renderOutlierChips(e, false)}
        </div>
      </div>
      <div class="repo-head-actions">
        ${e.has_torrent_blob ? `${isStaticMode() ? "" : `<a class="btn-primary" href="/api/v1/torrents/${encodeURIComponent(m.infohash_v2)}.torrent" download>${ht("repo.download")}</a>`}<button type="button" class="${isStaticMode() ? "btn-primary" : "btn-outline"}" data-copy="${escapeHTML(effectiveMagnetURI(m))}">${ht("repo.copyMagnet")}</button>` : ""}
        ${modelCardFile ? `<button type="button" class="btn-outline" data-preview-path="${escapeHTML(modelCardFile.path)}">${ht("preview.modelCard")}</button>` : ""}
        <button type="button" class="btn-outline" data-copy="${escapeHTML(shareURL)}">${ht("repo.share")}</button>
      </div>
    </div>

    ${variantSwitcherHTML}
    ${subsetSwitcherHTML}
    ${repoVRAMBarHTML}

    <div class="repo-tabs" id="repo-tabs">
      <button type="button" class="rtab${state.repoTab === "overview" ? " active" : ""}" data-rtab="overview">${ht("repo.overview")}</button>
      <button type="button" class="rtab${state.repoTab === "files" ? " active" : ""}" data-rtab="files">${ht("repo.fileTab")}${fCount})</button>
      <button type="button" class="rtab${state.repoTab === "swarm" ? " active" : ""}" data-rtab="swarm">${ht("repo.slices")}</button>
      <button type="button" class="rtab${state.repoTab === "manifest" ? " active" : ""}" data-rtab="manifest">${ht("repo.manifest")}</button>
    </div>

    ${tabBody}
  `;

  $("#repo-queue-btn")?.addEventListener("click", () => queueRepoForIndexing(e));
}

/* ==================== SWARM PLEDGE SIMULATOR ==================== */
function buildSeederCommand(budgetLabel, runtime, region = "global") {
  const budget = normalizeBudgetLabel(budgetLabel);
  const budgetBytes = parseBudgetBytes(budget) || 500e9;
  const strategy = budgetBytes >= 15e12 ? "tier0-only" : "endangered-first";
  const api = shellQuote(effectiveAPIOrigin());
  const reg = shellQuote(/^[a-z0-9-]+$/i.test(String(region || "")) ? region : "global");
  const image = shellQuote(state.siteConfig.docker_image || "ghcr.io/openface-ai/openface-seeder:latest");

  if (runtime === "native") {
    return {
      label: t("node.nativeLabel"),
      cmd: `curl -fsSL ${api}/install.sh | OPENFACE_BINS="openface openface-seeder" sh\nopenface-seeder --api ${api} --data-dir ~/.openface-seeder --budget ${budget} --strategy ${strategy} --region ${reg} --metrics-addr 127.0.0.1:9090`,
    };
  }
  if (runtime === "watchdir") {
    return {
      label: t("node.watchLabel"),
      cmd: `docker run -d --name openface-seeder --restart unless-stopped \\\n  --security-opt no-new-privileges:true \\\n  -v openface-data:/data -v /path/to/torrent-watch:/data/watch \\\n  -e OPENFACE_API=${api} -e STORAGE_BUDGET=${budget} \\\n  -e STRATEGY=${strategy} -e OPENFACE_REGION=${reg} -e ENABLE_P2P=false ${image}`,
    };
  }
  return {
    label: t("node.dockerLabel"),
    cmd: `docker run -d --name openface-seeder --restart unless-stopped \\\n  --security-opt no-new-privileges:true \\\n  -v openface-data:/data -p 6881:6881/tcp -p 6881:6881/udp -p 127.0.0.1:9090:9090 \\\n  -e OPENFACE_API=${api} -e STORAGE_BUDGET=${budget} \\\n  -e STRATEGY=${strategy} -e OPENFACE_REGION=${reg} -e ENABLE_REBALANCE=true -e OPENFACE_METRICS_ADDR=0.0.0.0:9090 ${image}`,
  };
}

function renderRescuePlanner() {
  const budgetLabel = normalizeBudgetLabel(state.budget);
  const budgetBytes = parseBudgetBytes(budgetLabel) || 500e9;
  const strategy = budgetBytes >= 15e12 ? "tier0-only" : "endangered-first";
  const built = buildSeederCommand(budgetLabel, state.plannerRuntime, state.region);

  const cmdLabel = $("#planner-cmd-label");
  const cmdPre = $("#seeder-docker-cmd");
  if (cmdLabel) cmdLabel.textContent = built.label;
  if (cmdPre) cmdPre.textContent = built.cmd;
  if ($("#copy-docker-cmd")) $("#copy-docker-cmd").dataset.copy = built.cmd;
  $("#planner-tier0-note")?.classList.toggle("hidden", strategy !== "tier0-only");

  if (!state.plannerLoaded) {
    $("#planner-summary").textContent = state.plannerFailed ? t("swarm.error") : t("swarm.loadingArchives");
    $("#planner-rescue-list").textContent = state.plannerFailed ? "" : t("swarm.loadingSnapshot");
    return;
  }

  let activeUsed = 0;
  const picked = [];
  const allowPartialSlices = state.plannerRuntime !== "watchdir";
  // Focus on archives that actually need volunteer copies (exclude already Immortal >=10 seeders).
  const candidates = state.allEntries.filter((e) => e.has_torrent_blob && (e.seeder_count || 0) < 10);
  for (const entry of candidates) {
    if (strategy === "tier0-only" && entry.manifest.tier !== 0) continue;
    const sz = entry.manifest.total_size_bytes || 0;
    const rem = budgetBytes - activeUsed;
    if (sz > 0 && sz <= rem) {
      picked.push({ entry, mode: "full", bytes: sz, totalBytes: sz, sliceCount: 0, totalSlices: entry.slice_health?.total_slices || 1 });
      activeUsed += sz;
    } else if (allowPartialSlices && entry.slice_health?.slices?.length > 1 && rem > 0) {
      const sortedSlices = [...entry.slice_health.slices].sort((a, b) => (a.seeder_count || 0) - (b.seeder_count || 0));
      let sliceBytes = 0;
      let count = 0;
      for (const sl of sortedSlices) {
        if (sl.size_bytes > 0 && sliceBytes + sl.size_bytes <= rem) {
          sliceBytes += sl.size_bytes;
          count++;
        }
      }
      // Avoid picking tiny leftover metadata dust slices (<32 MiB) on multi-GB archives.
      const isDustSlice = sz >= 1e9 && sliceBytes < 32 * 1024 * 1024;
      if (count > 0 && !isDustSlice) {
        picked.push({ entry, mode: "slice", bytes: sliceBytes, totalBytes: sz, sliceCount: count, totalSlices: entry.slice_health.total_slices });
        activeUsed += sliceBytes;
      }
    }
  }

  state.plannerPicked = picked.map((p) => p.entry);
  const fullCount = picked.filter((p) => p.mode === "full").length;
  const sliceCount = picked.filter((p) => p.mode === "slice").length;
  const summaryEl = $("#planner-summary");
  if (summaryEl) {
    summaryEl.innerHTML = richText("swarm.summary", {
      budget: budgetLabel, used: formatBytes(activeUsed),
      archives: fullCount === 1 ? t("swarm.one", { count: fullCount }) : t("swarm.many", { count: fullCount }),
      partial: sliceCount ? t("swarm.partial", { count: sliceCount }) : "",
    });
  }
  if ($("#planner-utilization")) $("#planner-utilization").textContent = `${formatBytes(activeUsed)} / ${budgetLabel} ${t("swarm.cap")}`;

  const listEl = $("#planner-rescue-list");
  if (!listEl) return;
  if (!picked.length) {
    listEl.innerHTML = `<div class="muted" style="padding:18px 0;">${ht("swarm.empty")}</div>`;
    return;
  }
  listEl.innerHTML = picked.map(({ entry: e, mode, bytes, totalBytes, sliceCount: sc, totalSlices }, idx) => {
    const label = e.manifest.subset ? `${e.manifest.repo_id} [${e.manifest.subset}]` : e.manifest.repo_id;
    const sizeText = mode === "slice" ? t("swarm.sliceOf", { slice: formatBytes(bytes), total: formatBytes(totalBytes) }) : formatBytes(bytes);
    const statusTxt = mode === "slice" ? `${sc}/${totalSlices} ${t("card.slices")}` : seederLabel(e.seeder_count || 0);
    return `
      <button type="button" class="rescue-row" data-open-src="planner" data-open-idx="${idx}">
        <span class="mono-sm" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;"><i class="dot ${healthDotClass(e)}"></i> ${escapeHTML(label)}</span>
        <span class="mono-sm muted" style="flex-shrink:0;">${escapeHTML(sizeText)} · ${escapeHTML(statusTxt)}</span>
      </button>
    `;
  }).join("");
}

/* ==================== ARCHIVE QUEUE ==================== */
function archiveError(message) {
  switch (message) {
    case "archive submissions are disabled on read-only mirrors": return t("archive.readOnly");
    case "archive submission rate limit exceeded; please retry in a minute": return t("archive.rateLimit");
    case "catalog: repo_id must be a valid org/name identifier": return t("archive.invalidRepo");
    case "catalog: invalid revision identifier": return t("archive.invalidRev");
    case "catalog: too many active archive jobs from your network (max 5 concurrent); wait for queued jobs to finish": return t("archive.busy");
    case "catalog: archive queue is temporarily full (200 active jobs); please retry later": return t("archive.full");
    default: return message || t("archive.error");
  }
}

function archiveType(type) {
  if (type === "model") return t("archive.model");
  if (type === "dataset") return t("archive.dataset");
  return type;
}

async function queueRepoForIndexing(entry) {
  if (isStaticMode()) {
    showToast("Read-only static snapshot — live archive submissions require an OpenFace API server.");
    return;
  }
  const m = entry.manifest;
  try {
    const res = await fetch("/api/v1/archive/jobs", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ repo_id: m.repo_id, repo_type: m.repo_type, revision: m.revision || "main", submitted_by: "catalog-ui" }),
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error || "");
    showToast(t("toast.queued", { repo: m.repo_id, job: data.id }));
    fetchStats();
    fetchArchiveJobs();
  } catch (err) {
    showToast(t("toast.error") + archiveError(err.message));
  }
}

async function fetchArchiveJobs() {
  if (isStaticMode()) {
    state.archiveJobs = [];
    renderArchiveJobs();
    updateArchiveFormStaticState();
    return;
  }
  try {
    const res = await fetch("/api/v1/archive/jobs");
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    state.archiveJobs = data.items || [];
  } catch (err) {
    state.archiveJobs = false;
    console.error("jobs error", err);
  }
  renderArchiveJobs();
}

function renderArchiveJobs() {
  const items = state.archiveJobs;
  if (items === null) return;
  const list = $("#archive-queue-list");
  if (isStaticMode()) {
    const ts = formatStaticTimestamp(state.staticConfig?.generated_at || state.stats?.generated_at);
    $("#queue-count").textContent = "Read-only snapshot";
    list.innerHTML = `<div class="muted" style="padding:18px 0;text-align:center;">${escapeHTML(ts ? `Static snapshot built ${ts} — live archival queue is disabled in read-only mode.` : "Static snapshot mode — live archival queue is disabled in read-only mode.")}</div>`;
    return;
  }
  $("#queue-count").textContent = items ? (items.length === 1 ? t("archive.countOne", { count: items.length }) : t("archive.count", { count: items.length })) : "—";
  if (!items.length) {
    const msg = items ? t("archive.empty") : t("archive.loadError");
    list.innerHTML = `<div class="muted" style="padding:18px 0;text-align:center;">${escapeHTML(msg)}</div>`;
    return;
  }
  const labels = { queued: t("archive.waiting"), indexing: t("archive.indexing"), completed: t("archive.completed"), failed: t("archive.failed") };
  list.innerHTML = items.map((j) => `
    <div class="queue-item">
      <div>
        <strong class="mono-sm">${escapeHTML(j.repo_id)}</strong>
        <div class="mono-sm muted">${escapeHTML(archiveType(j.repo_type))} @ ${escapeHTML(j.revision)}${j.error ? " · " + escapeHTML(j.error) : ""}</div>
      </div>
      <span class="chip ${j.status === "completed" ? "chip-safe" : j.status === "indexing" ? "chip-subset" : ""}">${escapeHTML(labels[j.status] || j.status)}</span>
    </div>
  `).join("");
}

/* ==================== ROLE-BASED RUN A NODE ==================== */
function renderNodeRole() {
  $$("#node-role-tabs .role-tab").forEach((b) => b.classList.toggle("active", b.dataset.role === state.nodeRole));
  const panel = $("#node-role-panel");
  if (!panel) return;
  const origin = shellQuote(effectiveAPIOrigin());
  const apiImg = shellQuote(state.siteConfig.api_docker_image || "ghcr.io/openface-ai/openface-api:latest");
  const r = state.nodeRole;

  if (r === "cache") {
    let cmd = `openface cross-seed --auto --api ${origin} --daemon`;
    let lbl = t("node.autoLabel");
    if (state.cacheMode === "custom") {
      lbl = t("node.customLabel");
      cmd = `openface cross-seed \\\n  ~/Downloads/pirateface \\\n  ~/.cache/lm-studio/models \\\n  /mnt/nas/models \\\n  --api ${origin} --seed`;
    } else if (state.cacheMode === "seed") {
      lbl = t("node.hfLabel");
      cmd = `openface seed-hf-cache --api ${origin} --seed`;
    } else if (state.cacheMode === "dryrun") {
      lbl = t("node.dryLabel");
      cmd = `openface cross-seed --auto --api ${origin}`;
    }
    panel.innerHTML = `
      <h2>${ht("node.cacheTitle")}</h2>
      <p class="muted">${richText("node.cacheInfo")}</p>
      <div class="segmented" style="margin-top:12px;">
        <button type="button" class="seg${state.cacheMode === "auto" ? " active" : ""}" data-cache-mode="auto">${ht("node.auto")}</button>
        <button type="button" class="seg${state.cacheMode === "custom" ? " active" : ""}" data-cache-mode="custom">${ht("node.custom")}</button>
        <button type="button" class="seg${state.cacheMode === "seed" ? " active" : ""}" data-cache-mode="seed">${ht("node.hf")}</button>
        <button type="button" class="seg${state.cacheMode === "dryrun" ? " active" : ""}" data-cache-mode="dryrun">${ht("node.dry")}</button>
      </div>
      <div class="code-box"><div class="code-box-head"><span>${escapeHTML(lbl)}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(cmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(cmd)}</pre></div>
    `;
  } else if (r === "cli") {
    const ghRepo = state.siteConfig.github_repo || "openface-ai/openface";
    const releasesURL = `https://github.com/${ghRepo}/releases/latest`;
    const codebergReleasesURL = "https://codeberg.org/openface-ai/openface/releases/latest";
    const sumsURL = `https://github.com/${ghRepo}/releases/latest/download/SHA256SUMS.txt`;
    const sigURL = `https://github.com/${ghRepo}/releases/latest/download/SHA256SUMS.txt.sig`;
    const scriptFile = state.installMode === "windows" ? "install.ps1" : "install.sh";
    const scriptSrcURL = `https://github.com/${ghRepo}/blob/main/web/${scriptFile}`;

    let cmd = `# macOS / Linux (Homebrew):\nbrew install openface-ai/tap/openface\n# Python / uvx (includes huggingface_hub P2P hook):\npip install openface-ai\nuvx openface-ai pull Qwen/Qwen3-0.6B-FP8 --hf-cache\n# Windows (Scoop):\nscoop bucket add openface https://github.com/openface-ai/scoop-bucket\nscoop install openface`;
    let lbl = t("node.installPkgLbl");
    let auditLbl = t("node.installAuditUnix");
    let auditCmd = `VER=v0.5.0\n# Multi-forge fallback: GitHub → Codeberg (https://codeberg.org/openface-ai/openface/releases/latest) → openface.fi / openface.cx\nBASE=https://github.com/${ghRepo}/releases/download/$VER\ncurl -fsSLO $BASE/openface-linux-amd64\ncurl -fsSLO $BASE/SHA256SUMS.txt && curl -fsSLO $BASE/SHA256SUMS.txt.sig\nsha256sum -c --ignore-missing SHA256SUMS.txt`;

    if (state.installMode === "cli") {
      lbl = t("node.installQuickUnix");
      cmd = `curl -fsSL ${origin}/install.sh | sh`;
      auditLbl = t("node.installAuditUnix");
      auditCmd = `# Multi-forge fallback: GitHub → Codeberg → openface.fi / openface.cx (verifies Ed25519 SHA256SUMS.txt.sig)\ncurl -fsSL https://raw.githubusercontent.com/${ghRepo}/v0.5.0/web/install.sh -o install.sh\nless install.sh   # review before running (or curl -fsSL https://openface.fi/install.sh -o install.sh)\nOPENFACE_VERSION=v0.5.0 sh install.sh`;
    } else if (state.installMode === "windows") {
      lbl = t("node.installQuickWin");
      cmd = `# Scoop (verifiable package manager):\nscoop bucket add openface https://github.com/openface-ai/scoop-bucket\nscoop install openface\n# Or PowerShell quick installer (verifies SHA256SUMS.txt + .sig; fallbacks: openface.fi / openface.cx):\nirm ${origin}/install.ps1 | iex`;
      auditLbl = t("node.installAuditWin");
      auditCmd = `# Multi-forge fallback: GitHub → Codeberg → openface.fi / openface.cx (verifies Ed25519 SHA256SUMS.txt.sig)\nirm https://raw.githubusercontent.com/${ghRepo}/v0.5.0/web/install.ps1 -OutFile install.ps1\nnotepad install.ps1   # review before running (or irm https://openface.fi/install.ps1 -OutFile install.ps1)\n$env:OPENFACE_VERSION="v0.5.0"; .\\install.ps1`;
    } else if (state.installMode === "python") {
      lbl = t("node.installPythonLbl");
      cmd = `pip install openface-ai\n# Or run without installing:\nuvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8`;
      auditLbl = "";
      auditCmd = "";
    } else if (state.installMode === "all") {
      lbl = t("node.installQuickAll");
      cmd = `curl -fsSL ${origin}/install.sh | OPENFACE_INSTALL_ALL=1 sh`;
      auditLbl = t("node.installAuditAll");
      auditCmd = `# Multi-forge fallback: GitHub → Codeberg → openface.fi / openface.cx (verifies Ed25519 SHA256SUMS.txt.sig)\ncurl -fsSL https://raw.githubusercontent.com/${ghRepo}/v0.5.0/web/install.sh -o install.sh\nless install.sh   # review before running (or curl -fsSL https://openface.fi/install.sh -o install.sh)\nOPENFACE_VERSION=v0.5.0 OPENFACE_INSTALL_ALL=1 sh install.sh`;
    }
    const auditBox = auditCmd
      ? `<div class="code-box" style="margin-top:12px;"><div class="code-box-head"><span>${escapeHTML(auditLbl)}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(auditCmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(auditCmd)}</pre></div>`
      : "";
    panel.innerHTML = `
      <h2>${ht("node.installTitle")}</h2>
      <p class="muted">${richText("node.installInfoV4")}</p>
      <div class="segmented" style="margin-top:12px;">
        <button type="button" class="seg${state.installMode === "pkg" ? " active" : ""}" data-install-mode="pkg">${ht("node.installPkgTab")}</button>
        <button type="button" class="seg${state.installMode === "cli" ? " active" : ""}" data-install-mode="cli">macOS / Linux</button>
        <button type="button" class="seg${state.installMode === "windows" ? " active" : ""}" data-install-mode="windows">Windows</button>
        <button type="button" class="seg${state.installMode === "python" ? " active" : ""}" data-install-mode="python">Python / uvx</button>
        <button type="button" class="seg${state.installMode === "all" ? " active" : ""}" data-install-mode="all">${ht("node.suiteShort")}</button>
      </div>
      <div class="code-box"><div class="code-box-head"><span>${escapeHTML(lbl)}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(cmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(cmd)}</pre></div>
      ${auditBox}
      <p class="muted" style="font-size:0.8rem;margin:12px 0 0;display:flex;gap:14px;flex-wrap:wrap;">
        <a class="text-link-sm" href="${escapeHTML(releasesURL)}" target="_blank" rel="noopener">${ht("node.directBinaries")}</a>
        <a class="text-link-sm" href="${escapeHTML(codebergReleasesURL)}" target="_blank" rel="noopener">Codeberg Releases →</a>
        <a class="text-link-sm" href="${escapeHTML(sumsURL)}" target="_blank" rel="noopener">SHA256SUMS.txt →</a>
        <a class="text-link-sm" href="${escapeHTML(sigURL)}" target="_blank" rel="noopener">${ht("node.installSignedSig")}</a>
        <a class="text-link-sm" href="${escapeHTML(scriptSrcURL)}" target="_blank" rel="noopener">${ht("node.inspectScript", { file: scriptFile })}</a>
      </p>
    `;
  } else if (r === "mirror") {
    const cmd = state.mirrorMode === "native"
      ? `# Native read-only mirror (failover: openface.co · openface.fi · openface.cx · Codeberg catalog: https://codeberg.org/openface-ai/openface-catalog-mirror)\ncurl -fsSL ${origin}/install.sh | OPENFACE_INSTALL_ALL=1 sh\nopenface mirror-sync --upstream ${origin} --data-dir ./mirror --with-torrents\nopenface-api --data-dir ./mirror --read-only --upstream-mirror ${origin} --dht-republish --addr :8080\n\n# v0.5.0 zero-backend static site export (IPFS / Codeberg Pages / Tor .onion):\n#   openface build-static --out ./static-site\n# 1-command community HTTPS + Tor .onion mirror kit:\n#   deploy/community-mirror/ (cp .env.example .env && docker compose --profile tor up -d)`
      : `# Read-only Docker mirror (failover: openface.co · openface.fi · openface.cx · Codeberg catalog: https://codeberg.org/openface-ai/openface-catalog-mirror)\ndocker run -d --name openface-mirror --restart unless-stopped \\\n  --security-opt no-new-privileges:true \\\n  -p 8080:8080 -v openface-mirror:/data \\\n  -e OPENFACE_READ_ONLY=true \\\n  -e OPENFACE_UPSTREAM_MIRROR=${origin} \\\n  -e OPENFACE_DHT_REPUBLISH=true \\\n  ${apiImg}\n\n# 1-command community HTTPS + Tor .onion mirror kit (deploy/community-mirror/):\n#   git clone https://codeberg.org/openface-ai/openface.git && cd openface/deploy/community-mirror\n#   cp .env.example .env && docker compose --profile tor up -d\n# v0.5.0 zero-backend static site export (IPFS / Codeberg Pages / Tor .onion):\n#   openface build-static --out ./static-site`;
    panel.innerHTML = `
      <h2>${ht("node.mirrorTitle")}</h2>
      <p class="muted">${richText("node.mirrorInfo")}</p>
      <div class="segmented" style="margin-top:12px;">
        <button type="button" class="seg${state.mirrorMode === "docker" ? " active" : ""}" data-mirror-mode="docker">${ht("node.docker")}</button>
        <button type="button" class="seg${state.mirrorMode === "native" ? " active" : ""}" data-mirror-mode="native">${ht("node.native")}</button>
      </div>
      <div class="code-box"><div class="code-box-head"><span>${ht("node.sync")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(cmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(cmd)}</pre></div>
    `;
  } else if (r === "worker") {
    const cmd = `# 1. Generate your Ed25519 witness keypair\nopenface keygen --out witness.key\n# 2. Independently stream-verify & co-sign an existing commit (zero disk; allowlisted witnesses)\nopenface co-sign Qwen/Qwen3-0.6B-FP8 --from-hf --sign-key witness.key --witness-id my-org --api ${origin}\n# 3. Index any repo locally (zero disk) or run an authorized witness worker\nopenface index-hf --repo Qwen/Qwen3-0.6B-FP8 --sign-key witness.key --out ./indexed\nopenface worker --api ${origin} --webseed-gateway ${origin} --sign-key witness.key --witness-id my-node --publish-token <token>`;
    panel.innerHTML = `
      <h2>${ht("node.workerTitleV4")}</h2>
      <p class="muted">${richText("node.workerInfoV4")}</p>
      <div class="code-box"><div class="code-box-head"><span>${ht("node.workerLabelV4")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(cmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(cmd)}</pre></div>
    `;
  } else if (r === "agent") {
    const ghRepo = state.siteConfig.github_repo || "openface-ai/openface";
    const docURL = `https://github.com/${ghRepo}/blob/main/docs/node-setup.md`;
    const prompt = t("node.prompt", { url: docURL });
    panel.innerHTML = `
      <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:12px;flex-wrap:wrap;">
        <div>
          <h2>${ht("node.agentTitle")}</h2>
          <p class="muted">${richText("node.agentInfo")}</p>
        </div>
        <a class="btn-outline" href="${escapeHTML(docURL)}" target="_blank" rel="noopener">${ht("node.docs")}</a>
      </div>
      <div class="code-box"><div class="code-box-head"><span>${ht("node.promptLabel")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(prompt)}">${ht("node.copyPrompt")}</button></div><pre>${escapeHTML(prompt)}</pre></div>
    `;
  } else {
    const budget = normalizeBudgetLabel(state.nodeBudget);
    const built = buildSeederCommand(budget, state.nodeRuntime, state.region);
    panel.innerHTML = `
      <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:12px;flex-wrap:wrap;">
        <div>
          <h2>${ht("node.seedTitle")}</h2>
          <p class="muted">${richText("node.seedInfo")}</p>
        </div>
        <button type="button" class="btn-outline" data-nav="swarm">${ht("node.previewImpact")}</button>
      </div>
      <div style="display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap;margin-top:14px;">
        <div class="pledge-pills" style="margin:0;">
          ${["50GB", "100GB", "250GB", "500GB", "2TB", "20TB"].map((b) => `<button type="button" class="pill-btn${budget === b ? " active" : ""}" data-nbudget="${b}">${b}</button>`).join("")}
        </div>
        <div class="segmented">
          <button type="button" class="seg${state.nodeRuntime === "docker" ? " active" : ""}" data-nruntime="docker">Docker</button>
          <button type="button" class="seg${state.nodeRuntime === "native" ? " active" : ""}" data-nruntime="native">${ht("node.native")}</button>
          <button type="button" class="seg${state.nodeRuntime === "watchdir" ? " active" : ""}" data-nruntime="watchdir">${ht("node.watch")}</button>
        </div>
      </div>
      <div class="code-box"><div class="code-box-head"><span>${escapeHTML(built.label)}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(built.cmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(built.cmd)}</pre></div>
      <p class="muted" style="font-size:0.8rem;margin:12px 0 0;">${richText("node.nasHint")} <a class="text-link" href="https://github.com/${escapeHTML(state.siteConfig.github_repo || "openface-ai/openface")}/tree/main/deploy/nas" target="_blank" rel="noopener"><code>deploy/nas/</code> →</a></p>
    `;
  }
}

/* ==================== EVENT WIRING ==================== */
function lookupEntry(source, idx) {
  const i = Number(idx);
  if (source === "home-feat") return state.homeFeatured[i];
  if (source === "home-end") return state.homeEndangered[i];
  if (source === "planner") return state.plannerPicked[i];
  return state.filteredEntries[i];
}

function wireEvents() {
  $("#theme-toggle")?.addEventListener("click", () => {
    applyTheme(getCurrentTheme() === "light" ? "dark" : "light", true);
  });

  $("#crypto-close-btn")?.addEventListener("click", closeCryptoModal);
  $("#crypto-backdrop")?.addEventListener("click", closeCryptoModal);
  $("#preview-close-btn")?.addEventListener("click", closePreviewModal);
  $("#preview-backdrop")?.addEventListener("click", closePreviewModal);

  document.addEventListener("keydown", (e) => {
    const previewModal = $("#preview-modal");
    const cryptoModal = $("#crypto-modal");
    const activeModal = (previewModal && !previewModal.classList.contains("hidden"))
      ? previewModal
      : (cryptoModal && !cryptoModal.classList.contains("hidden"))
      ? cryptoModal
      : null;
    if (e.key === "Tab" && activeModal) {
      const focusable = Array.from(activeModal.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex]:not([tabindex="-1"])'))
        .filter((el) => !el.classList.contains("hidden") && el.offsetParent !== null);
      if (focusable.length) {
        const first = focusable[0];
        const last = focusable[focusable.length - 1];
        if (e.shiftKey) {
          if (document.activeElement === first || !activeModal.contains(document.activeElement)) {
            e.preventDefault();
            last.focus();
          }
        } else if (document.activeElement === last || !activeModal.contains(document.activeElement)) {
          e.preventDefault();
          first.focus();
        }
      }
      return;
    }
    if (e.key === "/" && !activeModal && !["INPUT", "TEXTAREA", "SELECT"].includes(document.activeElement?.tagName)) {
      e.preventDefault();
      navigate("explore");
      setTimeout(() => $("#hero-search")?.focus(), 20);
    } else if (e.key === "Escape") {
      if (previewModal && !previewModal.classList.contains("hidden")) closePreviewModal();
      else closeCryptoModal();
    } else if ((e.key === "Enter" || e.key === " ") && document.activeElement?.matches("[data-open-idx]")) {
      if (e.target.closest("a, button, input, select, textarea")) return;
      e.preventDefault();
      const el = document.activeElement;
      const entry = lookupEntry(el.dataset.openSrc, el.dataset.openIdx);
      if (entry) openEntryDetail(entry, true);
    }
  });

  $("#nav-search-trigger")?.addEventListener("click", () => {
    navigate("explore");
    setTimeout(() => $("#hero-search")?.focus(), 20);
  });

  $("#home-search-form")?.addEventListener("submit", (e) => {
    e.preventDefault();
    const val = ($("#home-search-input")?.value || "").trim();
    clearExploreFiltersState();
    state.q = val;
    state.sort = val ? "relevance" : "endangered";
    navigate("explore");
  });

  $("#explore-type-tabs")?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-etype]");
    if (!btn) return;
    const nextType = btn.dataset.etype || "";
    const targetView = nextType === "dataset" ? "datasets" : (nextType === "model" ? "models" : "explore");
    navigate(targetView, { keepFilters: true });
  });

  $("#mobile-filter-toggle")?.addEventListener("click", () => $("#filter-sidebar")?.classList.toggle("open"));
  $("#repo-back-btn")?.addEventListener("click", () => {
    const back = isExploreView(state.prevExploreView) ? state.prevExploreView : (state.type === "dataset" ? "datasets" : "models");
    navigate(back, { keepFilters: true });
  });

  // Bulletproof debounced search with no-op guard & AbortController
  $("#hero-search")?.addEventListener("input", (e) => {
    clearTimeout(searchTimer);
    const val = e.target.value.trim();
    $("#search-clear-btn")?.classList.toggle("hidden", !val);
    if (val === state.q) return;
    searchTimer = setTimeout(() => {
      if (val === state.q) return;
      state.q = val;
      state.page = 1;
      if (!state.userPickedSort) {
        state.sort = val ? "relevance" : "endangered";
        if ($("#sort-select")) $("#sort-select").value = state.sort;
      }
      fetchRepos(false, true, false);
    }, 220);
  });

  $("#search-clear-btn")?.addEventListener("click", () => {
    clearTimeout(searchTimer);
    state.q = "";
    state.page = 1;
    if (!state.userPickedSort) state.sort = "endangered";
    syncExploreUI();
    fetchRepos(false, true, true);
    $("#hero-search")?.focus();
  });

  $("#sort-select")?.addEventListener("change", (e) => {
    state.sort = e.target.value;
    state.userPickedSort = true;
    state.page = 1;
    fetchRepos(false, true, true);
  });

  $("#layout-toggle")?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-layout]");
    if (!btn) return;
    state.layout = btn.dataset.layout;
    syncExploreUI();
    renderCatalog();
  });

  $("#page-size-select")?.addEventListener("change", (e) => {
    const v = parseInt(e.target.value, 10);
    if (![25, 50, 100].includes(v)) return;
    state.limit = v;
    state.page = 1;
    fetchRepos(false, true, true);
  });

  $("#pagination-pages")?.addEventListener("click", (e) => {
    const btn = e.target.closest("button[data-page]");
    if (!btn || btn.disabled) return;
    const p = parseInt(btn.dataset.page, 10);
    if (!Number.isFinite(p) || p < 1 || p > state.totalPages || p === state.page) return;
    state.page = p;
    fetchRepos(true, true, true);
  });

  $("#filter-sidebar")?.addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b) return;
    if (b.id === "sidebar-reset-btn") return resetExploreFilters();
    if (b.dataset.status !== undefined) state.status = b.dataset.status;
    else if (b.dataset.official !== undefined) state.official = b.dataset.official;
    else if (b.dataset.tier !== undefined) state.tier = b.dataset.tier;
    else if (b.dataset.health !== undefined) state.health = b.dataset.health;
    else if (b.dataset.format !== undefined) state.format = state.format === b.dataset.format ? "" : b.dataset.format;
    else if (b.dataset.size !== undefined) state.size = state.size === b.dataset.size ? "" : b.dataset.size;
    else if (b.dataset.license !== undefined) state.license = state.license.toLowerCase() === b.dataset.license.toLowerCase() ? "" : b.dataset.license;
    else if (b.dataset.tag !== undefined) state.tag = state.tag === b.dataset.tag ? "" : b.dataset.tag;
    state.page = 1;
    syncExploreUI();
    fetchRepos(false, true, true);
  });

  $("#active-filter-pills")?.addEventListener("click", (e) => {
    const pill = e.target.closest("button[data-clear-filter]");
    if (!pill) return;
    const k = pill.dataset.clearFilter;
    if (k === "tier") state.tier = "-1";
    else state[k] = "";
    state.page = 1;
    syncExploreUI();
    fetchRepos(false, true, true);
  });

  // Swarm planner events
  $("#budget-buttons")?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-budget]");
    if (!btn) return;
    $$("#budget-buttons .pill-btn").forEach((b) => b.classList.remove("active"));
    btn.classList.add("active");
    state.budget = btn.dataset.budget;
    const customInput = $("#custom-budget-input");
    if (customInput) {
      customInput.value = "";
      customInput.removeAttribute("aria-invalid");
    }
    const errEl = $("#custom-budget-error");
    if (errEl) {
      errEl.textContent = "";
      errEl.classList.add("hidden");
    }
    renderRescuePlanner();
  });

  $("#custom-budget-input")?.addEventListener("input", (e) => {
    const val = e.target.value.trim();
    const errEl = $("#custom-budget-error");
    if (!val) {
      e.target.removeAttribute("aria-invalid");
      if (errEl) {
        errEl.textContent = "";
        errEl.classList.add("hidden");
      }
      return;
    }
    if (parseBudgetBytes(val) > 0) {
      e.target.removeAttribute("aria-invalid");
      if (errEl) {
        errEl.textContent = "";
        errEl.classList.add("hidden");
      }
      $$("#budget-buttons .pill-btn").forEach((b) => b.classList.remove("active"));
      state.budget = normalizeBudgetLabel(val);
      renderRescuePlanner();
    } else {
      e.target.setAttribute("aria-invalid", "true");
      if (errEl) {
        errEl.style.color = "var(--danger-text)";
        errEl.textContent = t("swarm.invalidBudget");
        errEl.classList.remove("hidden");
      }
    }
  });

  $("#planner-region-select")?.addEventListener("change", (e) => {
    state.region = e.target.value;
    renderRescuePlanner();
  });

  $("#planner-runtime-tabs")?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-runtime]");
    if (!btn) return;
    $$("#planner-runtime-tabs .seg").forEach((b) => b.classList.remove("active"));
    btn.classList.add("active");
    state.plannerRuntime = btn.dataset.runtime;
    renderRescuePlanner();
  });

  // Archive submit form
  $("#archive-form")?.addEventListener("submit", async (e) => {
    e.preventDefault();
    const fb = $("#archive-feedback");
    if (isStaticMode()) {
      updateArchiveFormStaticState();
      return;
    }
    const repoInput = ($("#archive-input")?.value || "").trim();
    const repoType = $("#archive-type")?.value || "model";
    const rev = ($("#archive-rev")?.value || "").trim() || "main";
    fb.style.color = "var(--text-secondary)";
    state.archiveFeedback = () => t("archive.submitting");
    fb.textContent = state.archiveFeedback();
    try {
      const res = await fetch("/api/v1/archive/jobs", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ repo_url: repoInput, repo_type: repoType, revision: rev, submitted_by: "web-studio" }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "");
      fb.style.color = "var(--safe)";
      state.archiveFeedback = () => t("archive.success", { repo: data.repo_id, type: archiveType(data.repo_type), revision: data.revision, job: data.id });
      $("#archive-input").value = "";
      fetchArchiveJobs();
      fetchStats();
    } catch (err) {
      fb.style.color = "var(--danger)";
      state.archiveFeedback = () => archiveError(err.message);
    }
    fb.textContent = state.archiveFeedback();
  });

  // Delegated global clicks (navigation, copy, cards, repo detail tabs, node role switcher)
  document.addEventListener("click", (e) => {
    if (e.target.closest("[data-stop-open]")) {
      e.stopPropagation();
      return;
    }
    const copyEl = e.target.closest("[data-copy]");
    if (copyEl) {
      e.stopPropagation();
      copyText(copyEl.dataset.copy, copyEl.dataset.copyToast || undefined);
      return;
    }
    const vramBtn = e.target.closest("button[data-vram]");
    if (vramBtn) {
      e.stopPropagation();
      setVRAM(Number(vramBtn.dataset.vram));
      return;
    }
    const pickRecBtn = e.target.closest("button[data-pick-rec-quant]");
    if (pickRecBtn && state.selectedEntry) {
      e.stopPropagation();
      state.repoPullQuant = pickRecBtn.dataset.pickRecQuant || "";
      state.repoQuantUserPicked = true;
      renderRepoDetail($("#repo-file-filter")?.value || "");
      return;
    }
    const pullTargetBtn = e.target.closest("button[data-pull-target]");
    if (pullTargetBtn && !pullTargetBtn.disabled) {
      e.stopPropagation();
      state.repoPullTarget = pullTargetBtn.dataset.pullTarget || "";
      updateRepoPullCommandDOM();
      return;
    }
    const variantLink = e.target.closest("a[data-switch-variant-id]");
    if (variantLink) {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) {
        e.stopPropagation();
        return;
      }
      e.preventDefault();
      const vType = variantLink.dataset.switchVariantType === "dataset" ? "dataset" : "model";
      const vID = variantLink.dataset.switchVariantId || "";
      const vSub = variantLink.dataset.switchVariantSubset || "";
      if (vID) {
        state.openRepo = `${vType}/${vID}`;
        state.openSubset = vSub;
        state.type = vType;
        state.repoTab = "overview";
        state.repoFileShowAll = false;
        writeURLState(true);
        openRepoFromURL();
        window.scrollTo({ top: 0, behavior: "instant" });
      }
      return;
    }
    const previewBtn = e.target.closest("[data-preview-path]");
    if (previewBtn) {
      const targetEntry = previewBtn.closest("#preview-switcher")
        ? (state.previewState?.entry || state.selectedEntry)
        : state.selectedEntry;
      if (targetEntry) {
        e.stopPropagation();
        openFilePreview(targetEntry, previewBtn.dataset.previewPath || "");
        return;
      }
    }
    const auditPyBtn = e.target.closest("[data-audit-py]");
    if (auditPyBtn && state.selectedEntry) {
      e.stopPropagation();
      const pyFiles = findPreviewablePythonFiles(state.selectedEntry.manifest?.files || []);
      if (pyFiles.length > 0) {
        openFilePreview(state.selectedEntry, pyFiles[0].path, { pyAudit: true });
      }
      return;
    }
    const expBtn = e.target.closest("button[data-expand-repo]");
    if (expBtn) {
      e.stopPropagation();
      const repoID = expBtn.dataset.expandRepo || "";
      const repoType = expBtn.dataset.expandType === "dataset" ? "dataset" : "model";
      clearExploreFiltersState();
      state.q = repoID;
      state.sort = "name_asc";
      state.userPickedSort = true;
      navigate(repoType === "dataset" ? "datasets" : "models");
      return;
    }
    const orgBtn = e.target.closest("button[data-org]");
    if (orgBtn) {
      e.stopPropagation();
      const org = orgBtn.dataset.org || "";
      const targetType = orgBtn.dataset.repoType === "dataset" ? "dataset" : (orgBtn.dataset.repoType === "model" ? "model" : state.type);
      const sameOrg = state.org.toLowerCase() === org.toLowerCase() && isExploreView(state.view) && state.type === targetType;
      if (!isExploreView(state.view)) {
        clearExploreFiltersState();
      }
      state.org = sameOrg ? "" : org;
      state.page = 1;
      navigate(targetType === "dataset" ? "datasets" : (targetType === "model" ? "models" : "explore"));
      return;
    }
    const openLink = e.target.closest("a[data-open-link]");
    if (openLink) {
      // Allow Cmd/Ctrl/Shift/middle-click to open in a new tab natively.
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) {
        e.stopPropagation();
        return;
      }
      e.preventDefault();
    }
    const actBtn = e.target.closest("button[data-act]");
    if (actBtn) {
      e.stopPropagation();
      const entry = lookupEntry(actBtn.dataset.src, actBtn.dataset.idx);
      if (!entry) return;
      const act = actBtn.dataset.act;
      if (act === "magnet") copyText(effectiveMagnetURI(entry.manifest), t("toast.magnet", { repo: entry.manifest.repo_id }));
      else if (act === "pull") copyText(buildPullCommand(entry.manifest, effectiveAPIOrigin(), true), t("toast.pull", { repo: entry.manifest.repo_id }));
      else if (act === "queue") queueRepoForIndexing(entry);
      else if (act === "cli-index") copyText(buildCLIIndexCommand(entry.manifest, effectiveAPIOrigin()), t("toast.cli", { repo: entry.manifest.repo_id }));
      return;
    }
    const openEl = e.target.closest("[data-open-idx]");
    if (openEl) {
      const entry = lookupEntry(openEl.dataset.openSrc, openEl.dataset.openIdx);
      if (entry) openEntryDetail(entry, true);
      return;
    }
    const navEl = e.target.closest("[data-nav]");
    if (navEl) {
      e.preventDefault();
      navigate(navEl.dataset.nav, { role: navEl.dataset.role, scroll: navEl.dataset.scroll, guide: navEl.dataset.guide ?? "" });
      return;
    }
    const jumpFmt = e.target.closest("[data-jump-format]");
    if (jumpFmt) {
      clearExploreFiltersState();
      state.format = jumpFmt.dataset.jumpFormat;
      navigate("models");
      return;
    }
    const jumpHealth = e.target.closest("[data-jump-health]");
    if (jumpHealth) {
      clearExploreFiltersState();
      state.health = jumpHealth.dataset.jumpHealth;
      navigate("explore", { keepFilters: true });
      return;
    }
    const switchSub = e.target.closest("button[data-switch-subset]");
    if (switchSub && state.selectedEntry) {
      const nextSub = switchSub.dataset.switchSubset || "";
      if (nextSub !== state.openSubset) {
        state.openSubset = nextSub;
        state.repoFileShowAll = false;
        writeURLState(true);
        openRepoFromURL();
      }
      return;
    }
    const rtab = e.target.closest("[data-rtab]");
    if (rtab) {
      state.repoTab = rtab.dataset.rtab;
      renderRepoDetail();
      return;
    }
    const sub = e.target.closest("[data-sub]");
    if (sub) {
      state.repoPullSubtab = sub.dataset.sub;
      renderRepoDetail();
      return;
    }
    if (e.target.id === "repo-files-more" && state.selectedEntry) {
      state.repoFileShowAll = true;
      const q = $("#repo-file-filter")?.value || "";
      const out = renderRepoFilesTable(state.selectedEntry.manifest, state.selectedEntry.manifest.files || [], q, true, state.selectedEntry.upstream_status);
      $("#repo-files-tbody").innerHTML = out.rows;
      $("#repo-file-count").textContent = out.countLabel;
      e.target.classList.add("hidden");
      return;
    }
    const roleBtn = e.target.closest("#node-role-tabs [data-role]");
    if (roleBtn) {
      state.nodeRole = roleBtn.dataset.role;
      renderNodeRole();
      return;
    }
    const nb = e.target.closest("[data-nbudget]");
    if (nb) { state.nodeBudget = nb.dataset.nbudget; renderNodeRole(); return; }
    const nr = e.target.closest("[data-nruntime]");
    if (nr) { state.nodeRuntime = nr.dataset.nruntime; renderNodeRole(); return; }
    const cm = e.target.closest("[data-cache-mode]");
    if (cm) { state.cacheMode = cm.dataset.cacheMode; renderNodeRole(); return; }
    const mm = e.target.closest("[data-mirror-mode]");
    if (mm) { state.mirrorMode = mm.dataset.mirrorMode; renderNodeRole(); return; }
    const im = e.target.closest("[data-install-mode]");
    if (im) { state.installMode = im.dataset.installMode; renderNodeRole(); return; }
  });

  document.addEventListener("change", (e) => {
    if (e.target.id === "repo-p2p-cb") {
      state.repoPullP2P = e.target.checked;
      updateRepoPullCommandDOM();
    } else if (e.target.id === "repo-seed-cb") {
      state.repoPullSeed = e.target.checked;
      updateRepoPullCommandDOM();
    } else if (e.target.id === "repo-hfcache-cb") {
      state.repoPullHFCache = e.target.checked;
      updateRepoPullCommandDOM();
    } else if (e.target.id === "repo-quant-select") {
      state.repoPullQuant = e.target.value || "";
      state.repoQuantUserPicked = true;
      renderRepoDetail($("#repo-file-filter")?.value || "");
    }
  });

  document.addEventListener("input", (e) => {
    if (e.target.id === "repo-file-filter" && state.selectedEntry) {
      state.repoFileShowAll = false;
      const out = renderRepoFilesTable(state.selectedEntry.manifest, state.selectedEntry.manifest.files || [], e.target.value, false, state.selectedEntry.upstream_status);
      $("#repo-files-tbody").innerHTML = out.rows;
      $("#repo-file-count").textContent = out.countLabel;
      const more = $("#repo-files-more");
      if (more) {
        more.classList.toggle("hidden", !out.hasMore);
        if (out.hasMore) more.textContent = moreFilesLabel(out.remaining);
      }
    }
  });
}

document.addEventListener("DOMContentLoaded", async () => {
  await initLanguage(() => {
    applyTheme(getCurrentTheme(), false);
    updateDocumentTitle();
    if (state.stats) renderStats(state.stats);
    renderHomeShelves();
    renderArchiveJobs();
    if (state.archiveFeedback) $("#archive-feedback").textContent = state.archiveFeedback();
    renderRescuePlanner();
    $("#explore-heading").textContent = catalogTitle();
    renderCatalog();
    if (state.catalogLoaded && !state.catalogError) {
      renderResultsMeta();
      renderPagination();
    }
    if (state.view === "repo") renderRepoDetail($("#repo-file-filter")?.value);
    renderNodeRole();
    renderFundingChannels();
    renderOpenProtocols();
    if ($("#custom-budget-input")?.getAttribute("aria-invalid") === "true" && $("#custom-budget-error")) {
      $("#custom-budget-error").textContent = t("swarm.invalidBudget");
    }
    if (state.previewState) {
      renderPreviewModalState();
    }
    if (state.view === "guides" && window.OpenFaceGuides) {
      window.OpenFaceGuides.render(state.openGuide);
    }
  });
  applyTheme(getCurrentTheme(), false);
  if (window.matchMedia) {
    const mq = window.matchMedia("(prefers-color-scheme: light)");
    const onSys = (ev) => {
      try {
        const saved = localStorage.getItem("openface-theme");
        if (saved === "light" || saved === "dark") return;
      } catch {}
      applyTheme(ev.matches ? "light" : "dark", false);
    };
    if (mq.addEventListener) mq.addEventListener("change", onSys);
  }
  requestAnimationFrame(() => document.documentElement.classList.add("theme-ready"));

  state.vramGB = loadSavedVRAM();
  syncVRAMBars();
  readInitialURLState();
  wireEvents();

  window.addEventListener("popstate", () => {
    closePreviewModal();
    closeCryptoModal();
    readInitialURLState();
    if (state.view === "repo") {
      state.selectedEntry = null;
    }
    navigate(state.view, { skipURL: true });
    if (state.view === "repo") openRepoFromURL();
  });

  if (hasStaticMetaTag()) {
    state.staticMode = true;
    renderStaticSnapshotBanner();
    loadStaticConfig();
  }

  renderOpenProtocols();
  loadSiteConfig();
  fetchStats();
  fetchHomeShelves();
  fetchArchiveJobs();

  navigate(state.view, { skipURL: true });
  if (state.view === "repo") openRepoFromURL();
});
