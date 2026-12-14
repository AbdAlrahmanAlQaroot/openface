(function () {
  "use strict";

  const CSRF = document.querySelector('meta[name="openface-csrf"]')?.content || "";
  const $ = (sel) => document.querySelector(sel);
  const $$ = (sel) => Array.from(document.querySelectorAll(sel));

  const PAGE_LIMIT = 18;
  const state = {
    q: "",
    repoType: "", // "", "model", "dataset"
    official: true,
    gguf: false,
    tier0: false,
    rescued: false,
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
    seedBudget: "500GB",
    seedPaused: false,
    daemonRunning: false,
    catalogAPI: "https://openface.co",
    latestUpdateVer: "",
  };

  function esc(s) {
    return String(s ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function fmtBytes(n) {
    const v = Number(n) || 0;
    if (v <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(Math.floor(Math.log(v) / Math.log(1000)), units.length - 1);
    return `${(v / Math.pow(1000, i)).toFixed(i >= 3 ? 2 : i >= 1 ? 1 : 0)} ${units[i]}`;
  }

  function toast(msg) {
    const el = $("#toast");
    if (!el) return;
    el.textContent = msg;
    el.classList.add("show");
    clearTimeout(window.__uiToast);
    window.__uiToast = setTimeout(() => el.classList.remove("show"), 2600);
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
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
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
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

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
    if (tab === "seeder" || tab === "scan") loadLocalStatus();
  }

  function syncDiscoverPills() {
    $("#pill-models")?.classList.toggle("active", state.repoType === "model");
    $("#pill-datasets")?.classList.toggle("active", state.repoType === "dataset");
    $("#pill-official")?.classList.toggle("active", state.official);
    $("#pill-gguf")?.classList.toggle("active", state.gguf);
    $("#pill-tier0")?.classList.toggle("active", state.tier0);
    $("#pill-rescued")?.classList.toggle("active", state.rescued);
  }

  async function searchCatalog() {
    const status = $("#catalog-status");
    const grid = $("#catalog-grid");
    const pager = $("#catalog-pager");
    status.textContent = "Searching verified OpenFace catalog…";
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
      state.items = data.items || [];
      state.total = Number(data.total ?? state.items.length) || 0;
      const start = state.total > 0 ? state.offset + 1 : 0;
      const end = state.offset + state.items.length;
      status.textContent = state.total > 0
        ? `Showing ${start}–${end} of ${state.total.toLocaleString()} hash-indexed archives`
        : "0 matching hash-indexed archives";

      if (!state.items.length) {
        const allPubsBtn = state.official
          ? `<button type="button" class="btn btn-primary btn-sm" id="btn-search-all-pubs">Search all publishers</button>`
          : "";
        grid.innerHTML = `<div class="empty-state muted"><div>No matching archives${state.official ? " under Official Orgs Only" : ""}. Try clearing a filter or searching another model.</div>${allPubsBtn}</div>`;
        pager?.classList.add("hidden");
        return;
      }

      grid.innerHTML = state.items.map((entry, idx) => {
        const m = entry.manifest || {};
        const seeders = Number(entry.seeder_count) || 0;
        const badge = entry.verified_org ? `<span class="badge badge-safe">Official ✓</span>` : `<span class="badge">Community</span>`;
        const typeBadge = m.repo_type === "dataset" ? `<span class="badge">Dataset</span>` : "";
        const tBadge = m.tier === 0 ? `<span class="badge badge-accent">Tier 0</span>` : "";
        const rescuedBadge = (entry.upstream_status === "deleted" || entry.upstream_status === "gated")
          ? `<span class="badge badge-safe">Rescued</span>`
          : "";
        const peerTxt = seeders > 0 ? `${seeders} P2P ${seeders === 1 ? "seeder" : "seeders"}` : "WebSeed active";
        return `
          <article class="card">
            <div style="display:flex;gap:6px;flex-wrap:wrap;">${badge}${typeBadge}${tBadge}${rescuedBadge}</div>
            <div class="card-title">${esc(m.repo_id)}</div>
            <div class="card-meta">
              <span>${fmtBytes(m.total_size_bytes)}</span>
              <span>·</span>
              <span>${esc(peerTxt)}</span>
            </div>
            <div style="margin-top:auto;padding-top:8px;display:flex;justify-content:flex-end;">
              <button type="button" class="btn btn-primary btn-sm" data-open-pull="${idx}">Download…</button>
            </div>
          </article>
        `;
      }).join("");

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
      status.textContent = `Could not reach catalog: ${err.message}`;
      grid.innerHTML = "";
      pager?.classList.add("hidden");
    }
  }

  function syncPullModalOptions() {
    const repo = state.selectedRepo;
    const hfChecked = $("#pull-hf-cache").checked;
    $("#pull-outdir-wrap").classList.toggle("hidden", hfChecked);

    const hasGGUF = Boolean(repo && repo.ggufOptionCount > 0);
    const multiGGUF = Boolean(repo && repo.ggufOptionCount > 1);
    const selVal = $("#pull-quant-select").value || "";
    const ollamaRow = $("#pull-ollama-row");
    const ollamaCb = $("#pull-ollama");
    const ollamaHint = $("#pull-ollama-hint");
    const ollamaNameWrap = $("#pull-ollama-name-wrap");
    const ollamaCacheNote = $("#pull-ollama-cache-note");

    ollamaRow.classList.toggle("hidden", !hasGGUF);
    if (!hasGGUF) {
      ollamaCb.checked = false;
      ollamaCb.disabled = false;
      ollamaRow.classList.remove("disabled");
      ollamaHint.classList.add("hidden");
      ollamaNameWrap.classList.add("hidden");
      ollamaCacheNote.classList.add("hidden");
      return;
    }

    const disableOllama = multiGGUF && selVal === "";
    ollamaCb.disabled = disableOllama;
    ollamaRow.classList.toggle("disabled", disableOllama);
    if (disableOllama) {
      ollamaCb.checked = false;
      ollamaHint.classList.remove("hidden");
    } else {
      ollamaHint.classList.add("hidden");
    }

    const showOllamaExtras = ollamaCb.checked && !disableOllama;
    ollamaNameWrap.classList.toggle("hidden", !showOllamaExtras);
    ollamaCacheNote.classList.toggle("hidden", !(showOllamaExtras && hfChecked));
  }

  async function openPullModal(idx, triggerEl) {
    const entry = state.items[idx];
    if (!entry || !entry.manifest) return;
    const m = entry.manifest;
    const seq = ++state.modalSeq;
    state.lastModalFocus = triggerEl || document.activeElement;
    state.selectedRepo = { repo_id: m.repo_id, repo_type: m.repo_type || "model", files: [], ggufOptionCount: 0 };

    $("#pull-modal-title").textContent = m.repo_id;
    $("#pull-modal-sub").textContent = `${fmtBytes(m.total_size_bytes)} · ${m.license || "open weights"} · loading file list…`;
    const sel = $("#pull-quant-select");
    sel.innerHTML = `<option value="">Full repository (${fmtBytes(m.total_size_bytes)})</option>`;
    $("#pull-out-dir").value = "";
    $("#pull-ollama-name").value = "";
    $("#pull-ollama").checked = false;
    syncPullModalOptions();
    $("#pull-modal-backdrop").classList.add("open");
    $("#pull-quant-select")?.focus();

    try {
      const full = await apiGet(`/api/catalog/repo?type=${encodeURIComponent(m.repo_type || "model")}&repo=${encodeURIComponent(m.repo_id)}`);
      if (seq !== state.modalSeq) return; // Ignore stale async response if user opened another model.
      const files = (full.manifest && full.manifest.files) || [];
      state.selectedRepo.files = files;
      const ggufs = files.filter((f) => String(f.path || "").toLowerCase().endsWith(".gguf"));
      $("#pull-modal-sub").textContent = `${fmtBytes(m.total_size_bytes)} · ${files.length} files · Ed25519 verified`;
      if (ggufs.length > 0) {
        const opts = [`<option value="">Full repository (${files.length} files, ${fmtBytes(m.total_size_bytes)})</option>`];
        // Group split multi-part GGUF shards (*-00001-of-00004.gguf) into a single selectable quant glob
        // so selecting a split quant pulls ALL shards and imports cleanly into Ollama.
        const splitGroups = new Map();
        const singles = [];
        ggufs.forEach((f) => {
          const path = String(f.path || "");
          const match = path.match(/^(.+)-(\d{5})-of-(\d{5})\.gguf$/i);
          if (match) {
            const prefix = match[1];
            const key = prefix.toLowerCase();
            if (!splitGroups.has(key)) {
              splitGroups.set(key, { prefix, count: 0, totalSize: 0 });
            }
            const g = splitGroups.get(key);
            g.count += 1;
            g.totalSize += Number(f.size_bytes) || 0;
          } else {
            singles.push(f);
          }
        });
        state.selectedRepo.ggufOptionCount = singles.length + splitGroups.size;
        let defaultVal = "";
        singles.forEach((f) => {
          const base = String(f.path).split("/").pop();
          const val = "exact:" + f.path;
          opts.push(`<option value="${esc(val)}">Single GGUF: ${esc(base)} (${fmtBytes(f.size_bytes)})</option>`);
          if (!defaultVal && /q4_k_m/i.test(f.path)) defaultVal = val;
        });
        splitGroups.forEach((g) => {
          const base = g.prefix.split("/").pop();
          const glob = g.prefix + "-*-of-*.gguf";
          const val = "glob:" + glob;
          opts.push(`<option value="${esc(val)}">Split GGUF (${g.count} shards): ${esc(base)} (${fmtBytes(g.totalSize)})</option>`);
          if (!defaultVal && /q4_k_m/i.test(g.prefix)) defaultVal = val;
        });
        sel.innerHTML = opts.join("");
        if (defaultVal) sel.value = defaultVal;
      }
      syncPullModalOptions();
    } catch {
      if (seq !== state.modalSeq) return;
      $("#pull-modal-sub").textContent = `${fmtBytes(m.total_size_bytes)} · Ed25519 verified`;
      syncPullModalOptions();
    }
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
    if (rawSel.startsWith("exact:")) {
      exactFile = rawSel.slice(6);
    } else if (rawSel.startsWith("glob:")) {
      include = rawSel.slice(5);
    } else if (rawSel) {
      exactFile = rawSel;
    }
    const hfCache = $("#pull-hf-cache").checked;
    const outDir = hfCache ? "" : ($("#pull-out-dir").value || "").trim();
    const ollama = $("#pull-ollama").checked && !$("#pull-ollama").disabled;
    const ollamaName = ollama ? ($("#pull-ollama-name").value || "").trim() : "";
    try {
      await apiPost("/api/jobs/pull", {
        repo_id: state.selectedRepo.repo_id,
        repo_type: state.selectedRepo.repo_type,
        exact_file: exactFile,
        include,
        out_dir: outDir,
        p2p: $("#pull-p2p").checked,
        hf_cache: hfCache,
        seed: $("#pull-seed").checked,
        ollama,
        ollama_name: ollamaName,
      });
      closePullModal();
      toast(`Started download: ${state.selectedRepo.repo_id}`);
      loadJobs();
    } catch (err) {
      toast(`Download failed: ${err.message}`);
    }
  }

  function parseJobProgress(job) {
    if (job.status === "completed") {
      return { pct: 100, label: "Completed", detail: "100%", fillClass: "done" };
    }
    if (job.status === "failed") {
      return { pct: 100, label: "Failed", detail: job.error ? "Error" : "Failed", fillClass: "err" };
    }
    if (job.status === "canceled") {
      return { pct: 100, label: "Canceled", detail: "Canceled", fillClass: "warn" };
    }
    const logs = job.logs || [];
    for (let i = logs.length - 1; i >= 0; i--) {
      const line = String(logs[i] || "");
      // Match P2P progress: [p2p] 42.3% (120 / 285 MB) | 18.4 MB/s | 6 peers
      const p2p = line.match(/(\d+(?:\.\d+)?)%\s*\(([^)]+)\)(?:\s*\|\s*([^|]+))?(?:\s*\|\s*(.+))?/i);
      if (p2p) {
        const pct = Math.max(0, Math.min(100, parseFloat(p2p[1])));
        const rate = (p2p[3] || "").trim();
        const peers = (p2p[4] || "").trim();
        const parts = [p2p[2].trim(), rate, peers].filter(Boolean);
        return { pct, label: parts.join(" · "), detail: `${pct.toFixed(1)}%`, fillClass: "" };
      }
      // Generic percentage + optional speed
      const pctMatch = line.match(/(\d+(?:\.\d+)?)%/);
      const spdMatch = line.match(/(\d+(?:\.\d+)?\s*(?:[KMGT]i?B|B)\/s)/i);
      if (pctMatch) {
        const pct = Math.max(0, Math.min(100, parseFloat(pctMatch[1])));
        return { pct, label: spdMatch ? spdMatch[1] : "Downloading…", detail: `${pct.toFixed(1)}%`, fillClass: "" };
      }
      // HTTP multi-file progress: [3/10] filename ... (42.1 MB/s, ...)
      const fileFrac = line.match(/\[(\d+)\/(\d+)\]/);
      if (fileFrac) {
        const cur = Number(fileFrac[1]) || 0;
        const tot = Math.max(1, Number(fileFrac[2]) || 1);
        const pct = Math.max(0, Math.min(100, (cur / tot) * 100));
        return {
          pct,
          label: `File ${cur}/${tot}${spdMatch ? " · " + spdMatch[1] : ""}`,
          detail: `${Math.round(pct)}%`,
          fillClass: "",
        };
      }
    }
    return { pct: null, label: "Running…", detail: "working", fillClass: "indet" };
  }

  // Update job cards incrementally so scrolling inside logs never resets during live polling.
  function renderJobsInto(el, filterKinds = null) {
    if (!el) return;
    const jobs = filterKinds ? state.jobs.filter((j) => filterKinds.includes(j.kind)) : state.jobs;
    if (!jobs.length) {
      if (!el.dataset.empty) {
        el.innerHTML = `<p class="muted" style="margin:10px 0 0;font-size:0.84rem;">No local tasks started in this session yet.</p>`;
        el.dataset.empty = "1";
      }
      return;
    }
    if (el.dataset.empty) {
      el.innerHTML = "";
      delete el.dataset.empty;
    }

    const wanted = new Set(jobs.map((j) => j.id));
    Array.from(el.children).forEach((child) => {
      if (!wanted.has(child.dataset.jobId)) child.remove();
    });

    jobs.forEach((j, idx) => {
      const badgeCls = j.status === "completed" ? "badge-safe" : j.status === "failed" ? "badge-danger" : j.status === "canceled" ? "badge-warn" : "badge-accent";
      const prog = parseJobProgress(j);
      const logTail = (j.logs || []).slice(-24).join("\n") + (j.error ? `\nERROR: ${j.error}` : "");

      let node = el.querySelector(`.job-item[data-job-id="${CSS.escape(j.id)}"]`);
      if (!node) {
        node = document.createElement("div");
        node.className = "job-item";
        node.dataset.jobId = j.id;
        node.innerHTML = `
          <div class="job-head">
            <div><strong class="job-title"></strong> <span class="badge job-badge"></span></div>
            <button type="button" class="btn btn-sm btn-danger job-cancel hidden"></button>
          </div>
          <div class="job-progress">
            <div class="job-progress-meta"><span class="job-prog-lbl"></span><span class="job-prog-val"></span></div>
            <div class="job-progress-track"><div class="job-progress-fill"></div></div>
          </div>
          <pre class="job-log"></pre>
        `;
        el.appendChild(node);
      }

      // Preserve exact order without tearing down existing nodes
      const expectedAt = el.children[idx];
      if (expectedAt !== node) {
        el.insertBefore(node, expectedAt || null);
      }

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
      const progFill = node.querySelector(".job-progress-fill");
      if (progLbl.textContent !== prog.label) progLbl.textContent = prog.label;
      if (progVal.textContent !== prog.detail) progVal.textContent = prog.detail;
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
      $("#jobs-summary").textContent = state.jobs.length
        ? `${running} running · ${state.jobs.length} total`
        : "No jobs yet";
      renderJobsInto($("#jobs-list-discover"));
      renderJobsInto($("#jobs-list-scan"), ["dedupe", "cross-seed"]);
      renderJobsInto($("#jobs-list-seeder"));
    } catch {}
  }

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
      if (!state.scanPollTimer) {
        state.scanPollTimer = setInterval(loadLocalStatus, 1200);
      }
    } else {
      if (state.scanPollTimer) {
        clearInterval(state.scanPollTimer);
        state.scanPollTimer = null;
      }
      if (scanError) {
        $("#scan-status").textContent = `Scan failed: ${scanError}`;
      } else if (scanStatus === "Scan canceled") {
        $("#scan-status").textContent = "Local scan canceled. Click Scan My PC anytime to run again.";
      }
    }
  }

  function renderScanSummary(sum) {
    const box = $("#scan-results");
    const seedBtn = $("#btn-seed-matched");
    if (!sum || !sum.result) {
      box.innerHTML = "";
      seedBtn.classList.add("hidden");
      return;
    }
    const res = sum.result;
    const matches = res.matches || [];
    const discovered = sum.discovered_sources || [];
    if (!state.scanning) {
      $("#scan-status").textContent = `Scanned ${res.stats?.files_visited || 0} files across ${(sum.dirs_scanned || []).length} folder(s) → matched ${matches.length} verified archive(s) (${fmtBytes(res.stats?.matched_bytes || 0)}, 0 extra disk).`;
    }
    seedBtn.classList.toggle("hidden", matches.length === 0);

    const srcHtml = discovered.length
      ? `<div class="panel"><h2>Auto-Discovered Model Caches</h2><div class="card-meta">${discovered.map((d) => `<span class="badge badge-accent">${esc(d.label)}: ${esc(d.path)}</span>`).join("")}</div></div>`
      : "";
    const matchHtml = matches.length
      ? `<div class="panel"><h2>Matched Verified OpenFace Archives (${matches.length})</h2><div class="grid-2">${matches.map((m) => `
          <div class="card">
            <div class="card-title">${esc(m.repo_id)}${m.subset ? ` [${esc(m.subset)}]` : ""}</div>
            <div class="card-meta">
              <span class="badge badge-safe">${m.full_match ? "Full archive" : `${(m.covered_slice_ids || []).length} slice(s)`}</span>
              <span>${fmtBytes(m.matched_bytes)} · 0 bytes copied</span>
            </div>
          </div>`).join("")}</div></div>`
      : `<div class="panel"><p class="muted" style="margin:0;">No local files matched OpenFace's verified catalog yet. Download a model from the Discover tab or point at another local folder above.</p></div>`;
    box.innerHTML = srcHtml + matchHtml;
  }

  async function scanMyPC() {
    const extra = $("#scan-extra-dir").value.trim();
    syncScanControls(true, "Starting background scan (read-only, 0 bytes copied)…", "");
    try {
      const resp = await apiPost("/api/cross-seed/scan", {
        auto: true,
        dirs: extra ? [extra] : [],
      });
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
      await apiPost("/api/dedupe", {
        apply: Boolean(apply),
        dry_run: !apply,
        dirs: dir ? [dir] : [],
      });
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
    box.innerHTML = `<div class="find-result"><span class="muted" style="font-size:0.84rem;">Hashing local file by SHA-256 and checking Ed25519-verified catalog…</span></div>`;
    try {
      const data = await apiPost("/api/find", {
        path: filePath,
        refresh: Boolean($("#find-refresh")?.checked),
      });
      const matches = Array.isArray(data.matches) ? data.matches : [];
      const sha = String(data.sha256 || "");
      const metaBadge = `<span class="badge">${fmtBytes(data.size_bytes)}</span> <span class="badge">${Number(data.verified_catalog) || 0} verified archives (${data.from_cache ? "cached" : "live"})</span>`;
      const hashHeader = `
        <div class="find-hash-row">
          <span><strong>${esc(data.file_name || filePath)}</strong> · SHA-256: <code>${esc(sha)}</code></span>
          <button type="button" class="btn btn-sm" data-copy-text="${esc(sha)}">Copy SHA-256</button>
        </div>
        <div class="card-meta">${metaBadge}</div>
      `;
      if (!matches.length) {
        box.innerHTML = `
          <div class="find-result">
            ${hashHeader}
            <div class="badge badge-warn" style="align-self:flex-start;">No match in verified OpenFace catalog</div>
            <p class="muted" style="margin:0;font-size:0.82rem;">This file's SHA-256 did not match any currently indexed archive in the verified catalog snapshot.</p>
          </div>
        `;
        return;
      }
      const rows = matches.map((m) => {
        const orgBadge = m.official_org
          ? `<span class="badge badge-safe">Official Org ✓</span>`
          : `<span class="badge">Community Org</span>`;
        const secBadge = (m.has_pickle_files || m.has_python_code)
          ? `<span class="badge badge-warn">${m.has_pickle_files ? "Pickle" : ""}${m.has_pickle_files && m.has_python_code ? " + " : ""}${m.has_python_code ? "Custom .py" : ""}</span>`
          : `<span class="badge badge-safe">SafeTensors / Clean</span>`;
        const witnesses = Array.isArray(m.witnesses) && m.witnesses.length
          ? `<div class="muted mono" style="font-size:0.74rem;">Witnesses: ${esc(m.witnesses.join(", "))}</div>`
          : "";
        return `
          <div class="card">
            <div style="display:flex;gap:6px;flex-wrap:wrap;">${orgBadge}${secBadge}<span class="badge badge-accent">${esc(m.repo_type || "model")}</span></div>
            <div class="card-title">${esc(m.repo_id)}${m.subset ? ` [${esc(m.subset)}]` : ""}</div>
            <div class="card-meta mono">
              <span>${esc(m.file_path)}</span>
              <span>·</span>
              <span>commit ${esc(String(m.revision || "").slice(0, 12))}</span>
            </div>
            ${witnesses}
          </div>
        `;
      }).join("");
      box.innerHTML = `
        <div class="find-result">
          ${hashHeader}
          <div class="badge badge-safe" style="align-self:flex-start;">✓ Cryptographic SHA-256 Match (${matches.length})</div>
          <div class="grid-2">${rows}</div>
        </div>
      `;
    } catch (err) {
      box.innerHTML = `
        <div class="find-result">
          <div class="badge badge-danger" style="align-self:flex-start;">Verification Error</div>
          <p class="muted" style="margin:0;font-size:0.83rem;">${esc(err.message)}</p>
        </div>
      `;
    } finally {
      if (btn) btn.disabled = false;
    }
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
  }

  async function seedMatched() {
    const extra = $("#scan-extra-dir").value.trim();
    try {
      await apiPost("/api/cross-seed/seed", {
        auto: true,
        dirs: extra ? [extra] : [],
      });
      toast("Registering matched weights into zero-copy background seeder…");
      switchTab("seeder");
      loadJobs();
    } catch (err) {
      toast(`Failed: ${err.message}`);
    }
  }

  function renderSeededArchives(archives) {
    const list = $("#seeded-archives-list");
    const countEl = $("#seeded-archives-count");
    if (!list) return;
    const rows = Array.isArray(archives) ? archives : [];
    if (countEl) {
      countEl.textContent = `${rows.length} ${rows.length === 1 ? "archive" : "archives"}`;
    }
    if (!rows.length) {
      list.innerHTML = `<p class="muted" style="margin:4px 0 0;font-size:0.84rem;">No seeded archives registered yet. Pull a model with <code>--seed</code> or use <strong>Scan My PC</strong>.</p>`;
      return;
    }
    list.innerHTML = rows.map((a) => {
      const label = a.subset ? `${a.repo_id} [${a.subset}]` : (a.repo_id || a.infohash_v2);
      const target = (a.subset && a.infohash_v2) ? a.infohash_v2 : (a.repo_id || a.infohash_v2);
      const pills = [];
      if (a.tier === 0) pills.push(`<span class="badge badge-accent">Tier-0</span>`);
      if (a.endangered) pills.push(`<span class="badge badge-danger">Endangered</span>`);
      if (a.rescued) pills.push(`<span class="badge badge-safe">Rescued</span>`);
      if (a.source === "openface-seeder") pills.push(`<span class="badge">openface-seeder</span>`);
      const rmBtn = a.source !== "openface-seeder" && target
        ? `<button type="button" class="btn btn-sm btn-danger" data-seed-rm="${esc(target)}" data-seed-label="${esc(label)}">Remove</button>`
        : "";
      return `
        <div class="archive-row">
          <div class="archive-main">
            <div class="archive-head">
              <strong class="mono" style="font-size:0.84rem;word-break:break-word;">${esc(label)}</strong>
              ${pills.join("")}
            </div>
            ${a.path ? `<div class="archive-path" title="${esc(a.path)}">${esc(a.path)}</div>` : ""}
          </div>
          <div class="archive-right">
            <span class="muted mono" style="font-size:0.78rem;">${fmtBytes(a.size_bytes)}</span>
            ${rmBtn}
          </div>
        </div>
      `;
    }).join("");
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
      if (payload.catalog_api) state.catalogAPI = payload.catalog_api;
      state.daemonRunning = Boolean(st.daemon_running);
      if (payload.seed_config) {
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
      if (rangeEl) {
        rangeEl.textContent = days.length >= 2 ? `${days[0].date} → ${days[days.length - 1].date}` : "";
      }
      $("#chart-14d").innerHTML = days.map((d) => {
        const pct = Math.max(2, Math.round(((Number(d.uploaded_bytes) || 0) / maxVal) * 100));
        const lbl = String(d.date || "").slice(8);
        return `<div class="bar-col" title="${esc(d.date)}: ${fmtBytes(d.uploaded_bytes)}"><div class="bar-track"><div class="bar-fill" style="height:${pct}%"></div></div><span class="bar-lbl">${esc(lbl)}</span></div>`;
      }).join("");

      const ms = st.milestones || [];
      $("#milestones-list").innerHTML = ms.map((m) => `
        <span class="ms-pill${m.earned ? " earned" : ""}" title="${esc(m.description || "")}">${m.earned ? "✓ " : ""}${esc(m.title)}</span>
      `).join("") || `<span class="muted" style="font-size:0.84rem;">Start seeding to unlock local milestones.</span>`;
    } catch {}
  }

  function wire() {
    $$(".tab-btn").forEach((b) => b.addEventListener("click", () => switchTab(b.dataset.tab)));

    applyPreferredTheme();
    $("#theme-btn").addEventListener("click", () => {
      const next = document.documentElement.getAttribute("data-theme") === "light" ? "dark" : "light";
      document.documentElement.setAttribute("data-theme", next);
      try { localStorage.setItem("openface-local-theme", next); } catch {}
    });
    if (window.matchMedia) {
      const mq = window.matchMedia("(prefers-color-scheme: light)");
      mq.addEventListener?.("change", () => applyPreferredTheme());
    }

    $("#search-form").addEventListener("submit", (e) => {
      e.preventDefault();
      state.q = $("#search-input").value.trim();
      state.offset = 0;
      searchCatalog();
    });

    $("#pill-models").addEventListener("click", () => {
      state.repoType = state.repoType === "model" ? "" : "model";
      state.offset = 0;
      syncDiscoverPills();
      searchCatalog();
    });
    $("#pill-datasets").addEventListener("click", () => {
      state.repoType = state.repoType === "dataset" ? "" : "dataset";
      state.offset = 0;
      syncDiscoverPills();
      searchCatalog();
    });
    $("#pill-official").addEventListener("click", () => {
      state.official = !state.official;
      state.offset = 0;
      syncDiscoverPills();
      searchCatalog();
    });
    $("#pill-gguf").addEventListener("click", () => {
      state.gguf = !state.gguf;
      state.offset = 0;
      syncDiscoverPills();
      searchCatalog();
    });
    $("#pill-tier0").addEventListener("click", () => {
      state.tier0 = !state.tier0;
      state.offset = 0;
      syncDiscoverPills();
      searchCatalog();
    });
    $("#pill-rescued").addEventListener("click", () => {
      state.rescued = !state.rescued;
      state.offset = 0;
      syncDiscoverPills();
      searchCatalog();
    });

    $("#btn-page-prev")?.addEventListener("click", () => {
      if (state.offset <= 0) return;
      state.offset = Math.max(0, state.offset - PAGE_LIMIT);
      searchCatalog();
    });
    $("#btn-page-next")?.addEventListener("click", () => {
      if (state.offset + state.items.length >= state.total) return;
      state.offset += PAGE_LIMIT;
      searchCatalog();
    });

    $("#pull-quant-select")?.addEventListener("change", syncPullModalOptions);
    $("#pull-hf-cache")?.addEventListener("change", syncPullModalOptions);
    $("#pull-ollama")?.addEventListener("change", syncPullModalOptions);

    document.addEventListener("keydown", (e) => {
      const backdrop = $("#pull-modal-backdrop");
      const isOpen = Boolean(backdrop && backdrop.classList.contains("open"));
      if (!isOpen) return;
      if (e.key === "Escape") {
        e.preventDefault();
        closePullModal();
        return;
      }
      if (e.key === "Tab") {
        const modal = backdrop.querySelector(".modal") || backdrop;
        const focusable = Array.from(modal.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'))
          .filter((el) => !el.classList.contains("hidden") && el.offsetParent !== null);
        if (!focusable.length) return;
        const first = focusable[0];
        const last = focusable[focusable.length - 1];
        if (e.shiftKey) {
          if (document.activeElement === first || !modal.contains(document.activeElement)) {
            e.preventDefault();
            last.focus();
          }
        } else if (document.activeElement === last || !modal.contains(document.activeElement)) {
          e.preventDefault();
          first.focus();
        }
      }
    });

    document.addEventListener("click", async (e) => {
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

    $("#pull-modal-close").addEventListener("click", closePullModal);
    $("#pull-modal-cancel").addEventListener("click", closePullModal);
    $("#pull-modal-backdrop").addEventListener("click", (e) => {
      if (e.target === $("#pull-modal-backdrop")) closePullModal();
    });
    $("#pull-modal-go").addEventListener("click", startPull);
    $("#btn-scan-pc").addEventListener("click", scanMyPC);
    $("#btn-scan-cancel").addEventListener("click", cancelScan);
    $("#btn-seed-matched").addEventListener("click", seedMatched);
    $("#find-file-form")?.addEventListener("submit", verifyLocalFile);
    $("#btn-dedupe-dry").addEventListener("click", () => runDedupe(false));
    $("#btn-dedupe-apply").addEventListener("click", () => runDedupe(true));
    $("#btn-copy-update")?.addEventListener("click", () => copyText("openface update", "Copied: openface update"));
    $("#btn-dismiss-update")?.addEventListener("click", () => {
      $("#update-banner")?.classList.add("hidden");
      if (state.latestUpdateVer) {
        try { localStorage.setItem("openface-local-dismissed-update", state.latestUpdateVer); } catch {}
      }
    });
    $("#btn-copy-seeder-cmd")?.addEventListener("click", () => {
      const cmd = `openface-seeder --api ${state.catalogAPI} --budget ${state.seedBudget} --data-dir ~/.openface-seeder --metrics-addr 127.0.0.1:9090`;
      copyText(cmd, `Copied ${state.seedBudget} seeder command`);
    });

    $("#seed-autostart").addEventListener("change", async (e) => {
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
    $("#btn-seed-off").addEventListener("click", async () => {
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
    syncDiscoverPills();
    syncSeedControlsUI();
    searchCatalog();
    loadLocalStatus();
    loadJobs();
    checkForUpdates();
    setInterval(loadJobs, 3000);
  });
})();
