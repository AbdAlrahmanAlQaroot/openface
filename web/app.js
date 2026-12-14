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
  repoPullOllama: false,
  repoQuantUserPicked: false,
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
  installMode: "cli",
  siteConfig: {
    github_repo: "openface-ai/openface",
    docker_image: "ghcr.io/openface-ai/openface-seeder:latest",
    api_docker_image: "ghcr.io/openface-ai/openface-api:latest",
    opencollective_url: "",
    github_sponsors_url: "",
    contact_email: "",
    crypto: { btc: "", eth: "", sol: "", xmr: "" },
  },
};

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

// POSIX shell-safe quoting: leaves clean alphanumeric/path tokens bare for readability,
// and single-quotes anything containing shell metacharacters, spaces, or quotes.
function shellQuote(raw) {
  const s = String(raw ?? "").replace(/[\r\n\0]/g, "");
  if (/^[A-Za-z0-9._/@:+-]+$/.test(s)) return s;
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

function encodeRepoPath(repoID) {
  return String(repoID || "")
    .split("/")
    .filter(Boolean)
    .map((seg) => encodeURIComponent(seg))
    .join("/");
}

function buildRepoHref(m) {
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const rID = String(m?.repo_id || "");
  if (!rID) return "#models";
  const params = new URLSearchParams();
  params.set("repo", `${rType}/${rID}`);
  if (m?.subset) params.set("subset", String(m.subset));
  return `${window.location.pathname}?${params.toString()}`;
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
  const params = new URLSearchParams();
  if (state.view === "repo" && state.openRepo) {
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
  safeUpdateHistoryURL(window.location.pathname + (qs ? `?${qs}` : "") + hash, push);
  updateDocumentTitle();
}

function readInitialURLState() {
  const params = new URLSearchParams(window.location.search);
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

  // Decide initial view cleanly (backward-compatible with #explore, #contribute, ?repo=, ?q=)
  const rawHash = (window.location.hash || "").replace(/^#/, "").toLowerCase();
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
  for (const k of ["q", "status", "type", "tier", "license", "health", "tag", "org", "format", "size", "page", "sort"]) {
    if (params.get(k)) return true;
  }
  return false;
}

function navigate(view, opts = {}) {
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
    const res = await fetch("/site-config.json");
    if (res.ok) {
      const cfg = await res.json();
      state.siteConfig = { ...state.siteConfig, ...cfg };
    }
  } catch {}
  renderFundingChannels();
  renderNodeRole();
  renderRescuePlanner();
  const origin = window.location.origin;
  const snip = $("#home-mirror-snippet");
  const copyBtn = $("#home-mirror-copy");
  const mCmd = `openface-api --upstream-mirror ${origin}`;
  if (snip) snip.textContent = mCmd;
  if (copyBtn) copyBtn.dataset.copy = mCmd;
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
  const wasOpen = !$("#crypto-modal")?.classList.contains("hidden");
  $("#crypto-backdrop")?.classList.add("hidden");
  $("#crypto-modal")?.classList.add("hidden");
  if (wasOpen && lastModalFocusEl && typeof lastModalFocusEl.focus === "function") {
    try { lastModalFocusEl.focus(); } catch {}
    lastModalFocusEl = null;
  }
}

/* ==================== LIVE DATA FETCHING ==================== */
async function fetchStats() {
  try {
    const res = await fetch("/api/v1/stats");
    if (!res.ok) return;
    state.stats = await res.json();
    renderStats(state.stats);
  } catch (err) {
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
  seedParts.push(autoNodes === 1 ? t("stats.uniqueNodeOne", { count: autoNodes }) : t("stats.uniqueNodes", { count: autoNodes }));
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
  const sum = Math.max(1, imm + vul + end);
  $("#swarm-cnt-immortal").textContent = imm;
  $("#swarm-cnt-vulnerable").textContent = vul;
  $("#swarm-cnt-endangered").textContent = end;
  $("#sbar-immortal").style.width = `${Math.max(imm ? 3 : 0, Math.round((imm / sum) * 100))}%`;
  $("#sbar-vulnerable").style.width = `${Math.max(vul ? 3 : 0, Math.round((vul / sum) * 100))}%`;
  $("#sbar-endangered").style.width = `${Math.max(end ? 3 : 0, Math.round((end / sum) * 100))}%`;
  $("#swarm-live-meta").textContent = t("swarm.liveMeta", { verified, seeders: displaySeeders, leechers: activeDL });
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
  if (state.type === "dataset" && !state.q && !state.tag && !state.org) params.set("dedupe", "1");
  params.set("page", String(state.page));
  params.set("limit", String(state.limit));
  params.set("slim", "1");

  writeURLState(pushHistory);

  try {
    const res = await fetch(`/api/v1/repos?${params.toString()}`, controller ? { signal: controller.signal } : undefined);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    if (seq !== state.fetchSeq) return;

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

function getGGUFQuantOptions(files) {
  const ggufs = (Array.isArray(files) ? files : []).filter((f) => String(f.path || "").toLowerCase().endsWith(".gguf"));
  if (!ggufs.length) return [];
  const splitGroups = new Map();
  const singles = [];
  for (const f of ggufs) {
    const p = String(f.path || "");
    const match = p.match(/^(.+)-(\d{5})-of-(\d{5})\.gguf$/i);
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
  const opts = [];
  for (const f of singles) {
    const base = String(f.path).split("/").pop();
    opts.push({ value: "exact:" + f.path, label: `${base} (${formatBytes(f.size_bytes)})`, testStr: f.path });
  }
  for (const g of splitGroups.values()) {
    const base = g.prefix.split("/").pop();
    const glob = g.prefix + "-*-of-*.gguf";
    opts.push({ value: "glob:" + glob, label: `${base} (${g.count} shards, ${formatBytes(g.totalSize)})`, testStr: g.prefix });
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
  if (opts.exactFile) {
    fileFlag = ` --file ${shellQuote(opts.exactFile)}`;
  } else if (opts.include) {
    fileFlag = ` --include ${shellQuote(opts.include)}`;
  } else if (quant.startsWith("exact:")) {
    fileFlag = ` --file ${shellQuote(quant.slice(6))}`;
  } else if (quant.startsWith("glob:")) {
    fileFlag = ` --include ${shellQuote(quant.slice(5))}`;
  }
  const ollamaFlag = opts.ollama ? " --ollama" : "";
  const seedFlag = opts.seed ? " --seed" : "";
  const catFlag = origin && origin !== "https://openface.co" ? ` --catalog ${shellQuote(origin)}` : "";
  return `openface pull ${p2pFlag}${hfFlag}${typeFlag}${shellQuote(m?.repo_id || "")}${subFlag}${fileFlag}${ollamaFlag}${seedFlag}${catFlag}`;
}

function buildCLIIndexCommand(m, origin) {
  const rType = m?.repo_type === "dataset" ? "dataset" : "model";
  const tierNum = Number.isInteger(Number(m?.tier)) && Number(m.tier) >= 0 && Number(m.tier) <= 2 ? Number(m.tier) : 1;
  const tokenPrefix = isHFGated(m) ? "HF_TOKEN=<your-hf-token> " : "";
  const chunkFlag = isOversizedForPublicWorker(m) ? " --max-archive-size 250GB" : "";
  return `${tokenPrefix}openface index-hf --type ${rType} --repo ${shellQuote(m?.repo_id || "")} --tier ${tierNum}${chunkFlag} --out ./indexed\n# Authorized witness nodes can also append: --publish ${shellQuote(origin)} --sign-key witness.key`;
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

function renderOutlierChips(entry) {
  const m = entry.manifest;
  const out = [];
  if (entry.upstream_status === "deleted") {
    out.push(`<span class="chip chip-rescued" title="${ht("card.rescuedDeletedTip")}">${ht("card.rescuedDeleted")}</span>`);
  } else if (entry.upstream_status === "gated") {
    out.push(`<span class="chip chip-rescued" title="${ht("card.rescuedGatedTip")}">${ht("card.rescuedGated")}</span>`);
  } else if (entry.upstream_status === "modified") {
    out.push(`<span class="chip chip-modified" title="${ht("card.modifiedTip", { rev: (m.revision || "").slice(0, 12) })}">${ht("card.modified")}</span>`);
  }
  if (m.tier === 0) out.push(`<span class="chip chip-tier0">Tier 0</span>`);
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
    return `
      <a class="act-btn" href="${tHref}" download data-stop-open="1" title="${ht("card.torrent")}">.torrent</a>
      <button type="button" class="act-btn" data-act="magnet" data-src="${source}" data-idx="${idx}">${ht("card.magnet")}</button>
      ${includePull ? `<button type="button" class="act-btn" data-act="pull" data-src="${source}" data-idx="${idx}">${ht("card.pull")}</button>` : ""}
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
    state.repoPullOllama = false;
    state.repoQuantUserPicked = false;
  }
  const files = Array.isArray(entry?.manifest?.files) ? entry.manifest.files : [];
  const quants = getGGUFQuantOptions(files);
  if (!state.repoQuantUserPicked && quants.length > 0 && !state.repoPullQuant) {
    const q4 = quants.find((q) => /q4_k_m/i.test(q.testStr));
    if (q4) state.repoPullQuant = q4.value;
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
  if ((!Array.isArray(entry.manifest.files) || entry.manifest.files.length === 0) && state.fullEntryCache.has(key)) {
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

  // Lazily hydrate full files[] + slice_health.slices[] + subsets[] when opened from a slim list entry
  const files = Array.isArray(entry.manifest.files) ? entry.manifest.files : [];
  const fCount = Math.max(files.length, Number(entry.file_count || 0));
  const needsSlices = Boolean(
    entry.slice_health &&
    entry.slice_health.total_slices > 1 &&
    (!Array.isArray(entry.slice_health.slices) || entry.slice_health.slices.length === 0)
  );
  const needsSubsets = Boolean(
    Number(entry.subset_count || 0) > 1 &&
    (!Array.isArray(entry.subsets) || entry.subsets.length <= 1)
  );
  if ((entry.has_torrent_blob && ((files.length === 0 && fCount > 0) || needsSlices)) || needsSubsets) {
    const m = entry.manifest;
    const subQS = m.subset ? `?subset=${encodeURIComponent(m.subset)}` : "";
    const wantRepo = state.openRepo;
    const wantSub = state.openSubset;
    fetch(`/api/v1/repos/${encodeURIComponent(m.repo_type || "model")}/${encodeRepoPath(m.repo_id)}${subQS}`)
      .then((r) => (r.ok ? r.json() : null))
      .then((full) => {
        if (!full || !full.manifest) return;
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
    const res = await fetch(`/api/v1/repos/${repoType}/${encodeRepoPath(repoID)}${subQS}`, { signal: ac.signal });
    if (seq !== state.repoFetchSeq) return;
    if (!res.ok) {
      state.repoMessage = () => t("repo.notFound");
      renderRepoDetail();
      return;
    }
    const entry = await res.json();
    if (seq !== state.repoFetchSeq) return;
    if (!entry?.manifest?.repo_id) {
      state.repoMessage = () => t("repo.notFound");
    } else {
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
    state.repoMessage = () => t("repo.error") + err.message;
  }
  if (state.view === "repo") {
    renderRepoDetail();
    updateDocumentTitle();
  }
}

function buildFileDownloadURL(m, filePath) {
  const clean = String(filePath || "").replace(/^\/+/, "");
  if (!clean || clean.includes("..")) return "";
  const encoded = clean.split("/").map((s) => encodeURIComponent(s)).join("/");
  const prefix = m.repo_type === "dataset" ? "datasets/" : "";
  const encodedRepo = encodeRepoPath(m.repo_id);
  if (!encodedRepo) return "";
  return `https://huggingface.co/${prefix}${encodedRepo}/resolve/${encodeURIComponent(m.revision || "main")}/${encoded}`;
}

function renderRepoFilesTable(m, files, query, showAll, upstreamStatus = "") {
  const q = String(query || "").trim().toLowerCase();
  const matched = q
    ? files.filter((f) => String(f.path || "").toLowerCase().includes(q) || String(f.sha256 || "").toLowerCase().includes(q))
    : files;
  const limit = showAll ? matched.length : 60;
  const slice = matched.slice(0, limit);
  const hideUpstreamDL = upstreamStatus === "deleted";
  const origin = window.location.origin;
  const rows = slice.map((f) => {
    const sha = String(f.sha256 || "");
    const dl = hideUpstreamDL ? "" : buildFileDownloadURL(m, f.path);
    const pullFileCmd = buildPullCommand(m, origin, { p2p: true, seed: false, hfCache: false, exactFile: f.path });
    return `
      <tr>
        <td class="mono-sm">${escapeHTML(f.path)}</td>
        <td class="mono-sm muted sha-col">${sha ? escapeHTML(sha.slice(0, 16)) + "…" : "—"}</td>
        <td class="mono-sm">${formatBytes(f.size_bytes)}</td>
        <td style="white-space:nowrap;">
          <button type="button" class="copy-inline" data-copy="${escapeHTML(pullFileCmd)}">${ht("repo.copyPull")}</button>
          ${sha ? `<button type="button" class="copy-inline" data-copy="${escapeHTML(sha)}">SHA</button>` : ""}
          ${dl ? `<a class="copy-inline" href="${escapeHTML(dl)}" target="_blank" rel="noopener">${ht("repo.dl")}</a>` : ""}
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

function currentRepoPullCommand(e) {
  if (!e?.manifest) return "";
  const files = Array.isArray(e.manifest.files) ? e.manifest.files : [];
  const quants = getGGUFQuantOptions(files);
  const multiGGUF = quants.length > 1;
  const ollamaAllowed = quants.length > 0 && !(multiGGUF && !state.repoPullQuant);
  return buildPullCommand(e.manifest, window.location.origin, {
    p2p: state.repoPullP2P,
    hfCache: state.repoPullHFCache,
    seed: state.repoPullSeed,
    quant: state.repoPullQuant,
    ollama: ollamaAllowed && state.repoPullOllama,
  });
}

function updateRepoPullCommandDOM() {
  const e = state.selectedEntry;
  if (!e?.manifest) return;
  const files = Array.isArray(e.manifest.files) ? e.manifest.files : [];
  const quants = getGGUFQuantOptions(files);
  const multiGGUF = quants.length > 1;
  const ollamaDisabled = multiGGUF && !state.repoPullQuant;
  const ollamaCb = $("#repo-ollama-cb");
  const ollamaLbl = $("#repo-ollama-lbl");
  if (ollamaCb) {
    ollamaCb.disabled = ollamaDisabled;
    if (ollamaDisabled) {
      ollamaCb.checked = false;
      state.repoPullOllama = false;
    }
  }
  if (ollamaLbl) {
    ollamaLbl.classList.toggle("disabled", ollamaDisabled);
    ollamaLbl.title = ollamaDisabled ? t("repo.ollamaNeedSingle") : "";
  }
  const cmd = currentRepoPullCommand(e);
  const pre = $("#repo-pull-cmd");
  const copyBtn = $("#repo-pull-copy");
  if (pre) pre.textContent = cmd;
  if (copyBtn) copyBtn.dataset.copy = cmd;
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
  const origin = window.location.origin;

  const files = Array.isArray(m.files) ? m.files : [];
  const fCount = Math.max(files.length, Number(e.file_count || 0));
  const quants = getGGUFQuantOptions(files);
  const hasGGUF = quants.length > 0;
  const multiGGUF = quants.length > 1;
  const ollamaDisabled = multiGGUF && !state.repoPullQuant;
  if (ollamaDisabled && state.repoPullOllama) state.repoPullOllama = false;

  const pullCmd = currentRepoPullCommand(e);
  const dhtCmd = `openface pull --dht ${m.repo_type === "dataset" ? "--type dataset " : ""}${shellQuote(m.repo_id || "")}${m.subset ? " --subset " + shellQuote(m.subset) : ""}`;
  const hfCmd = `# 1. Start local P2P + WebSeed proxy\nopenface serve --p2p --addr 127.0.0.1:8081 --catalog ${shellQuote(origin)}\n# 2. Point transformers / vllm / diffusers at your proxy\nexport HF_ENDPOINT=http://127.0.0.1:8081`;
  const indexCmd = buildCLIIndexCommand(m, origin);
  const shareURL = `${origin}${window.location.pathname}?repo=${encodeURIComponent((m.repo_type || "model") + "/" + m.repo_id)}${m.subset ? "&subset=" + encodeURIComponent(m.subset) : ""}`;

  const alerts = [];
  if (e.upstream_status === "deleted" || e.upstream_status === "gated") {
    const reason = e.upstream_status === "deleted" ? t("repo.removedUpstream") : t("repo.gatedUpstream");
    alerts.push(`<div class="alert-box alert-rescued">${richText("repo.rescuedAlert", { reason, rev: (m.revision || "").slice(0, 12) })}</div>`);
  } else if (e.upstream_status === "modified" && e.upstream_latest_rev) {
    alerts.push(`<div class="alert-box alert-info">${richText("repo.modifiedAlert", { latest: String(e.upstream_latest_rev).slice(0, 12), rev: (m.revision || "").slice(0, 12) })}</div>`);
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
    alerts.push(`<div class="alert-box alert-warn"><strong>${richText("repo.custom")}</strong> ${includes} (${list}${extra}). ${richText("repo.inspect")}</div>`);
  }

  let tabBody = "";
  if (state.repoTab === "overview") {
    let downloadCard = "";
    if (e.has_torrent_blob) {
      let boxHTML = "";
      if (state.repoPullSubtab === "hf") {
        boxHTML = `<div class="code-box"><div class="code-box-head"><span>${ht("repo.proxy")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(hfCmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(hfCmd)}</pre></div>`;
      } else if (state.repoPullSubtab === "bt") {
        boxHTML = `
          <div class="code-box">
            <div class="code-box-head"><span>${ht("repo.hybrid")}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(m.magnet_uri || "")}">${ht("repo.copyMagnet")}</button></div>
            <pre>${escapeHTML(m.magnet_uri || "")}</pre>
          </div>
          <div style="margin-top:12px;display:flex;align-items:center;gap:12px;flex-wrap:wrap;">
            <a class="btn-outline" href="/api/v1/torrents/${encodeURIComponent(m.infohash_v2)}.torrent" download>${ht("repo.torrent")}</a>
          </div>
          <p class="muted" style="font-size:0.78rem;margin:10px 0 0;">${richText("repo.recommend")}</p>
        `;
      } else {
        const quantSelectHTML = hasGGUF ? `
          <div class="repo-quant-row">
            <label for="repo-quant-select">${ht("repo.quantLabel")}</label>
            <select id="repo-quant-select" class="select-input repo-quant-select">
              <option value=""${state.repoPullQuant === "" ? " selected" : ""}>${escapeHTML(t("repo.quantFull", { count: fCount, size: formatBytes(m.total_size_bytes) }))}</option>
              ${quants.map((q) => `<option value="${escapeHTML(q.value)}"${state.repoPullQuant === q.value ? " selected" : ""}>${escapeHTML(q.label)}</option>`).join("")}
            </select>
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
                ${hasGGUF ? `<label class="repo-flag-lbl${ollamaDisabled ? " disabled" : ""}" id="repo-ollama-lbl" title="${ollamaDisabled ? ht("repo.ollamaNeedSingle") : ""}"><input type="checkbox" id="repo-ollama-cb" ${state.repoPullOllama ? "checked" : ""}${ollamaDisabled ? " disabled" : ""}/>${ht("repo.ollamaFlag")}<code>--ollama</code>)</label>` : ""}
                <button type="button" class="copy-btn" id="repo-pull-copy" data-copy="${escapeHTML(pullCmd)}">${ht("start.copy")}</button>
              </div>
            </div>
            ${quantSelectHTML}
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
    tabBody = `
      <div class="repo-overview-grid">
        <div>
          ${alerts.join("")}
          <div class="panel" style="margin-bottom:20px;">
            <h2>${ht("repo.about")}</h2>
            <p class="muted" style="margin:0;">${escapeHTML(formatEntrySummary(e))}</p>
          </div>
          ${downloadCard}
        </div>

        <div class="panel">
          <h3>${ht("repo.provenance")}</h3>
          <table class="kv-table">
            <tr><td>${ht("filter.status")}</td><td><i class="dot ${healthDotClass(e)}"></i> ${escapeHTML(swarmStatusText(e))}</td></tr>
            ${e.has_torrent_blob ? `<tr><td>${ht("repo.downloadSource")}</td><td>${(e.upstream_status === "deleted" || e.upstream_status === "gated") ? ht("repo.sourceRescued") : ((e.seeder_count || 0) > 0 ? ht("repo.sourceP2PWebSeed") : ht("repo.sourceWebSeedNow"))}</td></tr>` : ""}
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
    const cosignCmd = `openface co-sign ${m.repo_type === "dataset" ? "--type dataset " : ""}${shellQuote(m.repo_id || "")}${m.subset ? " --subset " + shellQuote(m.subset) : ""} --from-hf --sign-key witness.key --witness-id my-org --api ${shellQuote(origin)}`;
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
        ` : ""}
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
      const label = subName || "full";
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

  $("#repo-detail-root").innerHTML = `
    <div class="repo-head">
      <div>
        <h1>${renderRepoName(e)}</h1>
        <div class="repo-outliers">
          ${e.has_torrent_blob ? `<span class="chip chip-safe">${ht("repo.verified")}</span>` : ""}
          ${e.dht_record ? `<span class="chip chip-safe" title="${ht("repo.dhtTip")}">BEP-44 DHT</span>` : ""}
          ${renderOutlierChips(e)}
        </div>
      </div>
      <div class="repo-head-actions">
        ${e.has_torrent_blob ? `<a class="btn-primary" href="/api/v1/torrents/${encodeURIComponent(m.infohash_v2)}.torrent" download>${ht("repo.download")}</a><button type="button" class="btn-outline" data-copy="${escapeHTML(m.magnet_uri || "")}">${ht("repo.copyMagnet")}</button>` : ""}
        <button type="button" class="btn-outline" data-copy="${escapeHTML(shareURL)}">${ht("repo.share")}</button>
      </div>
    </div>

    ${subsetSwitcherHTML}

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
  const api = shellQuote(window.location.origin);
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
  const origin = shellQuote(window.location.origin);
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
    const sumsURL = `https://github.com/${ghRepo}/releases/latest/download/SHA256SUMS.txt`;
    const scriptFile = state.installMode === "windows" ? "install.ps1" : "install.sh";
    const scriptSrcURL = `https://github.com/${ghRepo}/blob/main/web/${scriptFile}`;

    let cmd = `curl -fsSL ${origin}/install.sh | sh`;
    let lbl = t("node.installQuickUnix");
    let auditLbl = t("node.installAuditUnix");
    let auditCmd = `curl -fsSL https://raw.githubusercontent.com/${ghRepo}/v0.4.2/web/install.sh -o install.sh\nless install.sh   # review before running\nOPENFACE_VERSION=v0.4.2 sh install.sh`;

    if (state.installMode === "windows") {
      lbl = t("node.installQuickWin");
      cmd = `irm ${origin}/install.ps1 | iex`;
      auditLbl = t("node.installAuditWin");
      auditCmd = `irm https://raw.githubusercontent.com/${ghRepo}/v0.4.2/web/install.ps1 -OutFile install.ps1\nnotepad install.ps1   # review before running\n$env:OPENFACE_VERSION="v0.4.2"; .\\install.ps1`;
    } else if (state.installMode === "python") {
      lbl = t("node.installPythonLbl");
      cmd = `pip install openface-ai\n# Or run without installing:\nuvx openface-ai pull --hf-cache Qwen/Qwen3-0.6B-FP8`;
      auditLbl = "";
      auditCmd = "";
    } else if (state.installMode === "all") {
      lbl = t("node.installQuickAll");
      cmd = `curl -fsSL ${origin}/install.sh | OPENFACE_INSTALL_ALL=1 sh`;
      auditLbl = t("node.installAuditAll");
      auditCmd = `curl -fsSL https://raw.githubusercontent.com/${ghRepo}/v0.4.2/web/install.sh -o install.sh\nless install.sh   # review before running\nOPENFACE_VERSION=v0.4.2 OPENFACE_INSTALL_ALL=1 sh install.sh`;
    }
    const auditBox = auditCmd
      ? `<div class="code-box" style="margin-top:12px;"><div class="code-box-head"><span>${escapeHTML(auditLbl)}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(auditCmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(auditCmd)}</pre></div>`
      : "";
    panel.innerHTML = `
      <h2>${ht("node.installTitle")}</h2>
      <p class="muted">${richText("node.installInfoV4")}</p>
      <div class="segmented" style="margin-top:12px;">
        <button type="button" class="seg${state.installMode === "cli" ? " active" : ""}" data-install-mode="cli">macOS / Linux</button>
        <button type="button" class="seg${state.installMode === "windows" ? " active" : ""}" data-install-mode="windows">Windows</button>
        <button type="button" class="seg${state.installMode === "python" ? " active" : ""}" data-install-mode="python">Python / uvx</button>
        <button type="button" class="seg${state.installMode === "all" ? " active" : ""}" data-install-mode="all">${ht("node.suiteShort")}</button>
      </div>
      <div class="code-box"><div class="code-box-head"><span>${escapeHTML(lbl)}</span><button type="button" class="copy-btn" data-copy="${escapeHTML(cmd)}">${ht("start.copy")}</button></div><pre>${escapeHTML(cmd)}</pre></div>
      ${auditBox}
      <p class="muted" style="font-size:0.8rem;margin:12px 0 0;display:flex;gap:14px;flex-wrap:wrap;">
        <a class="text-link-sm" href="${escapeHTML(releasesURL)}" target="_blank" rel="noopener">${ht("node.directBinaries")}</a>
        <a class="text-link-sm" href="${escapeHTML(sumsURL)}" target="_blank" rel="noopener">SHA256SUMS.txt →</a>
        <a class="text-link-sm" href="${escapeHTML(scriptSrcURL)}" target="_blank" rel="noopener">${ht("node.inspectScript", { file: scriptFile })}</a>
      </p>
    `;
  } else if (r === "mirror") {
    const cmd = state.mirrorMode === "native"
      ? `curl -fsSL ${origin}/install.sh | OPENFACE_INSTALL_ALL=1 sh\nopenface mirror-sync --upstream ${origin} --data-dir ./mirror\nopenface-api --data-dir ./mirror --upstream-mirror ${origin} --addr :8080`
      : `docker run -d --name openface-mirror --restart unless-stopped \\\n  --security-opt no-new-privileges:true \\\n  -p 8080:8080 -v openface-mirror:/data \\\n  -e OPENFACE_UPSTREAM_MIRROR=${origin} \\\n  ${apiImg}`;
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

  document.addEventListener("keydown", (e) => {
    const cryptoModal = $("#crypto-modal");
    if (e.key === "Tab" && cryptoModal && !cryptoModal.classList.contains("hidden")) {
      const focusable = Array.from(cryptoModal.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'));
      if (focusable.length) {
        const first = focusable[0];
        const last = focusable[focusable.length - 1];
        if (e.shiftKey) {
          if (document.activeElement === first || !cryptoModal.contains(document.activeElement)) {
            e.preventDefault();
            last.focus();
          }
        } else if (document.activeElement === last || !cryptoModal.contains(document.activeElement)) {
          e.preventDefault();
          first.focus();
        }
      }
      return;
    }
    if (e.key === "/" && !["INPUT", "TEXTAREA", "SELECT"].includes(document.activeElement?.tagName)) {
      e.preventDefault();
      navigate("explore");
      setTimeout(() => $("#hero-search")?.focus(), 20);
    } else if (e.key === "Escape") {
      closeCryptoModal();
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
      copyText(copyEl.dataset.copy);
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
      if (act === "magnet") copyText(entry.manifest.magnet_uri || "", t("toast.magnet", { repo: entry.manifest.repo_id }));
      else if (act === "pull") copyText(buildPullCommand(entry.manifest, window.location.origin, true), t("toast.pull", { repo: entry.manifest.repo_id }));
      else if (act === "queue") queueRepoForIndexing(entry);
      else if (act === "cli-index") copyText(buildCLIIndexCommand(entry.manifest, window.location.origin), t("toast.cli", { repo: entry.manifest.repo_id }));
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
    } else if (e.target.id === "repo-ollama-cb") {
      state.repoPullOllama = e.target.checked;
      updateRepoPullCommandDOM();
    } else if (e.target.id === "repo-quant-select") {
      state.repoPullQuant = e.target.value || "";
      state.repoQuantUserPicked = true;
      updateRepoPullCommandDOM();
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

  readInitialURLState();
  wireEvents();

  window.addEventListener("popstate", () => {
    readInitialURLState();
    if (state.view === "repo") {
      state.selectedEntry = null;
    }
    navigate(state.view, { skipURL: true });
    if (state.view === "repo") openRepoFromURL();
  });

  loadSiteConfig();
  fetchStats();
  fetchHomeShelves();
  fetchArchiveJobs();

  navigate(state.view, { skipURL: true });
  if (state.view === "repo") openRepoFromURL();
});
