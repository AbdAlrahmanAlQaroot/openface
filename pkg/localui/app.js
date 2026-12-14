(function () {
  "use strict";

  const CSRF = document.querySelector('meta[name="openface-csrf"]')?.content || "";
  const $ = (sel) => document.querySelector(sel);
  const $$ = (sel) => Array.from(document.querySelectorAll(sel));

  const state = {
    q: "",
    official: true,
    gguf: false,
    tier0: false,
    items: [],
    selectedRepo: null,
    modalSeq: 0,
    jobs: [],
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

  function switchTab(tab) {
    $$(".tab-btn").forEach((b) => {
      const on = b.dataset.tab === tab;
      b.classList.toggle("active", on);
      b.setAttribute("aria-selected", String(on));
    });
    $$(".pane").forEach((p) => p.classList.toggle("active", p.id === `pane-${tab}`));
    if (tab === "seeder") loadLocalStatus();
  }

  async function searchCatalog() {
    const status = $("#catalog-status");
    const grid = $("#catalog-grid");
    status.textContent = "Searching verified OpenFace catalog…";
    const params = new URLSearchParams();
    params.set("status", "verified");
    params.set("limit", "18");
    if (state.q) params.set("q", state.q);
    if (state.official) params.set("official", "1");
    if (state.gguf) params.set("format", "gguf");
    if (state.tier0) params.set("tier", "0");
    try {
      const data = await apiGet("/api/catalog/search?" + params.toString());
      state.items = data.items || [];
      status.textContent = `Showing ${state.items.length} of ${(data.total || state.items.length).toLocaleString()} hash-indexed archives`;
      if (!state.items.length) {
        grid.innerHTML = `<div class="muted" style="grid-column:1/-1;padding:24px 0;">No matching archives. Try clearing a filter or searching another model.</div>`;
        return;
      }
      grid.innerHTML = state.items.map((entry, idx) => {
        const m = entry.manifest || {};
        const seeders = Number(entry.seeder_count) || 0;
        const badge = entry.verified_org ? `<span class="badge badge-safe">Official ✓</span>` : `<span class="badge">Community</span>`;
        const tBadge = m.tier === 0 ? `<span class="badge badge-accent">Tier 0</span>` : "";
        const peerTxt = seeders > 0 ? `${seeders} P2P ${seeders === 1 ? "seeder" : "seeders"}` : "WebSeed active";
        return `
          <article class="card">
            <div style="display:flex;gap:6px;flex-wrap:wrap;">${badge}${tBadge}</div>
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
    } catch (err) {
      status.textContent = `Could not reach catalog: ${err.message}`;
      grid.innerHTML = "";
    }
  }

  async function openPullModal(idx) {
    const entry = state.items[idx];
    if (!entry || !entry.manifest) return;
    const m = entry.manifest;
    const seq = ++state.modalSeq;
    state.selectedRepo = { repo_id: m.repo_id, repo_type: m.repo_type || "model", files: [] };

    $("#pull-modal-title").textContent = m.repo_id;
    $("#pull-modal-sub").textContent = `${fmtBytes(m.total_size_bytes)} · ${m.license || "open weights"} · loading file list…`;
    const sel = $("#pull-quant-select");
    sel.innerHTML = `<option value="">Full repository (${fmtBytes(m.total_size_bytes)})</option>`;
    $("#pull-ollama-row").classList.add("hidden");
    $("#pull-ollama").checked = false;
    $("#pull-modal-backdrop").classList.add("open");

    try {
      const full = await apiGet(`/api/catalog/repo?type=${encodeURIComponent(m.repo_type || "model")}&repo=${encodeURIComponent(m.repo_id)}`);
      if (seq !== state.modalSeq) return; // Ignore stale async response if user opened another model.
      const files = (full.manifest && full.manifest.files) || [];
      state.selectedRepo.files = files;
      const ggufs = files.filter((f) => String(f.path || "").toLowerCase().endsWith(".gguf"));
      $("#pull-modal-sub").textContent = `${fmtBytes(m.total_size_bytes)} · ${files.length} files · Ed25519 verified`;
      if (ggufs.length > 0) {
        $("#pull-ollama-row").classList.remove("hidden");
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
    } catch {
      if (seq !== state.modalSeq) return;
      $("#pull-modal-sub").textContent = `${fmtBytes(m.total_size_bytes)} · Ed25519 verified`;
    }
  }

  function closePullModal() {
    state.modalSeq++;
    $("#pull-modal-backdrop").classList.remove("open");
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
    const ollama = $("#pull-ollama").checked;
    try {
      await apiPost("/api/jobs/pull", {
        repo_id: state.selectedRepo.repo_id,
        repo_type: state.selectedRepo.repo_type,
        exact_file: exactFile,
        include,
        p2p: $("#pull-p2p").checked,
        hf_cache: $("#pull-hf-cache").checked,
        seed: $("#pull-seed").checked,
        ollama,
      });
      closePullModal();
      toast(`Started download: ${state.selectedRepo.repo_id}`);
      loadJobs();
    } catch (err) {
      toast(`Download failed: ${err.message}`);
    }
  }

  function renderJobsInto(el) {
    if (!el) return;
    if (!state.jobs.length) {
      el.innerHTML = `<p class="muted" style="margin:10px 0 0;font-size:0.84rem;">No local tasks started in this session yet.</p>`;
      return;
    }
    el.innerHTML = state.jobs.map((j) => {
      const cls = j.status === "completed" ? "badge-safe" : j.status === "failed" ? "badge-danger" : j.status === "canceled" ? "badge-warn" : "badge-accent";
      const cancelBtn = j.status === "running"
        ? `<button type="button" class="btn btn-sm btn-danger" data-cancel-job="${esc(j.id)}">Cancel</button>`
        : "";
      const logTail = (j.logs || []).slice(-18).join("\n") + (j.error ? `\nERROR: ${j.error}` : "");
      return `
        <div class="job-item">
          <div class="job-head">
            <div><strong>${esc(j.title)}</strong> <span class="badge ${cls}">${esc(j.status)}</span></div>
            ${cancelBtn}
          </div>
          <pre class="job-log">${esc(logTail)}</pre>
        </div>
      `;
    }).join("");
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
      renderJobsInto($("#jobs-list-seeder"));
    } catch {}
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
    $("#scan-status").textContent = `Scanned ${res.stats?.files_visited || 0} files across ${(sum.dirs_scanned || []).length} folder(s) → matched ${matches.length} verified archive(s) (${fmtBytes(res.stats?.matched_bytes || 0)}, 0 extra disk).`;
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
    const btn = $("#btn-scan-pc");
    btn.disabled = true;
    $("#scan-status").textContent = "Scanning local model caches by size + SHA-256 (read-only, 0 bytes copied)…";
    const extra = $("#scan-extra-dir").value.trim();
    try {
      const sum = await apiPost("/api/cross-seed/scan", {
        auto: true,
        dirs: extra ? [extra] : [],
      });
      renderScanSummary(sum);
      toast("Local scan complete");
    } catch (err) {
      $("#scan-status").textContent = `Scan failed: ${err.message}`;
    } finally {
      btn.disabled = false;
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

  async function loadLocalStatus() {
    try {
      const payload = await apiGet("/api/local/status");
      if (payload.last_scan) renderScanSummary(payload.last_scan);
      const st = payload.status || {};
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

      const capBytes = Number(st.upload_cap_bytes) || 0;
      const capMap = { "2MB": 2_000_000, "5MB": 5_000_000, "25MB": 25_000_000, "0": 0 };
      $$("[data-cap]").forEach((btn) => {
        const expected = capMap[btn.dataset.cap];
        btn.classList.toggle("active", expected !== undefined && expected === capBytes);
      });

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

    $("#theme-btn").addEventListener("click", () => {
      const next = document.documentElement.getAttribute("data-theme") === "light" ? "dark" : "light";
      document.documentElement.setAttribute("data-theme", next);
      try { localStorage.setItem("openface-local-theme", next); } catch {}
    });
    try {
      if (localStorage.getItem("openface-local-theme") === "light") {
        document.documentElement.setAttribute("data-theme", "light");
      }
    } catch {}

    $("#search-form").addEventListener("submit", (e) => {
      e.preventDefault();
      state.q = $("#search-input").value.trim();
      searchCatalog();
    });

    $("#pill-official").addEventListener("click", (e) => {
      state.official = !state.official;
      e.currentTarget.classList.toggle("active", state.official);
      searchCatalog();
    });
    $("#pill-gguf").addEventListener("click", (e) => {
      state.gguf = !state.gguf;
      e.currentTarget.classList.toggle("active", state.gguf);
      searchCatalog();
    });
    $("#pill-tier0").addEventListener("click", (e) => {
      state.tier0 = !state.tier0;
      e.currentTarget.classList.toggle("active", state.tier0);
      searchCatalog();
    });

    document.addEventListener("click", async (e) => {
      const pullBtn = e.target.closest("[data-open-pull]");
      if (pullBtn) {
        openPullModal(Number(pullBtn.dataset.openPull));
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
      const capBtn = e.target.closest("[data-cap]");
      if (capBtn) {
        try {
          await apiPost("/api/seed/control", { action: "cap", max_upload: capBtn.dataset.cap });
          toast(`Upload cap set to ${capBtn.dataset.cap === "0" ? "Unlimited" : capBtn.dataset.cap + "/s"}`);
          loadJobs();
          setTimeout(loadLocalStatus, 1200);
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
    $("#btn-seed-matched").addEventListener("click", seedMatched);

    $("#btn-seed-on").addEventListener("click", async () => {
      try {
        await apiPost("/api/seed/control", { action: "on" });
        toast("Starting background seeder…");
        loadJobs();
        setTimeout(loadLocalStatus, 1500);
      } catch (err) { toast(err.message); }
    });
    $("#btn-seed-off").addEventListener("click", async () => {
      try {
        await apiPost("/api/seed/control", { action: "off" });
        toast("Stopping background seeder…");
        loadJobs();
        setTimeout(loadLocalStatus, 1200);
      } catch (err) { toast(err.message); }
    });
  }

  document.addEventListener("DOMContentLoaded", () => {
    wire();
    searchCatalog();
    loadLocalStatus();
    loadJobs();
    setInterval(loadJobs, 3000);
  });
})();
