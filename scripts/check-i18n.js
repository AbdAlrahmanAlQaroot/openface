// Run with: node scripts/check-i18n.js (zero dependencies or build step required).
const assert = require("node:assert/strict");
const { existsSync, readdirSync, readFileSync } = require("node:fs");
const { dirname, join, resolve } = require("node:path");
const { runInNewContext } = require("node:vm");

const read = (file) => readFileSync(join(__dirname, "../web", file), "utf8");
const html = read("index.html").split("<body>")[1];
const app = read("app.js");
const guides = read("guides.js");

const keys = new Set();
for (const [, key] of html.matchAll(/data-i18n(?:-[a-z-]+)?="([^"]+)"/g)) keys.add(key);
for (const [, key] of app.matchAll(/\b(?:t|ht|richText)\("([^"]+)"/g)) keys.add(key);
for (const [, key] of guides.matchAll(/\b(?:_t|_ht|_rt)\("([^"]+)"/g)) keys.add(key);
for (const [, key] of guides.matchAll(/(?:key|tagKey|timeKey|titleKey|summaryKey|labelKey):\s*"([^"]+)"/g)) keys.add(key);
for (const [, block] of guides.matchAll(/highlightKeys:\s*\[([^\]]+)\]/g)) {
  for (const [, key] of block.matchAll(/"([^"]+)"/g)) keys.add(key);
}

// Catch unmarked English prose in index.html as well as missing dictionary keys.
assert.doesNotMatch(html, /<section[^>]*lang="en"/);
for (const [, tag, text] of html.matchAll(/<([a-z][^>]*)>([^<>]+)/g)) {
  if (tag.includes("data-i18n=") || tag.includes("data-i18n-rich=") || tag.startsWith("code") || text.trim() === "UDP Tracker (BEP-15)") continue;
  assert.doesNotMatch(text, /[A-Za-z]+\s+[A-Za-z]+/, `Unmarked label in index.html: ${text.trim()}`);
}

const elements = { "#archive-queue-list": {}, "#queue-count": {}, "#results-summary": {}, "#active-filter-pills": {} };
const document = { documentElement: { lang: "zh-CN", dir: "ltr" }, querySelector: (sel) => elements[sel], querySelectorAll: () => [], addEventListener() {} };
const navigator = { language: "zh-CN" };
let saved;
const { locales, dictionaries, preferredLanguage, applyLanguage, t, richText, state, renderArchiveJobs, renderResultsMeta } = runInNewContext(
  `${read("i18n.js")}\n${app}\n({ locales, dictionaries, preferredLanguage, applyLanguage, t, richText, state, renderArchiveJobs, renderResultsMeta })`,
  { document, navigator, window: { location: { origin: "https://openface.co" } }, localStorage: { getItem: () => saved } }
);

for (const { code } of locales) {
  dictionaries.set(code, JSON.parse(read(`i18n/${code}.json`)));
}

const en = dictionaries.get("en");
assert.deepEqual(new Set(Object.keys(en)), keys, "en.json keys must match all referenced keys in index.html, app.js, and guides.js");

const placeholders = (text) => (text.match(/\{\w+\}/g) || []).sort();
for (const [code, messages] of dictionaries) {
  assert.deepEqual(new Set(Object.keys(messages)), keys, `${code}.json key set mismatch`);
  for (const [key, text] of Object.entries(messages)) {
    assert.ok(keys.has(key) && typeof text === "string" && text.length > 0, `${code}: empty or unknown key ${key}`);
    assert.deepEqual(placeholders(text), placeholders(en[key]), `${code}: placeholder mismatch in ${key}`);
    for (const token of en[key].match(/BEP-\d+|Ed25519|SHA-256|\b[A-Z]+_[A-Z_]+\b|--[a-z-]+|BitTorrent|WebSeed|MIT|`[^`]+`/g) || []) {
      assert.ok(text.includes(token), `${code}: ${key} missing technical token ${token}`);
    }
  }
}

// Locale matching & regional script checks
assert.equal(preferredLanguage(), "zh-CN");
saved = "en";
assert.equal(preferredLanguage(), "en");
saved = "unsupported";
assert.equal(preferredLanguage(), "zh-CN");
navigator.language = "zh-Hant-TW";
assert.equal(preferredLanguage(), "zh-TW");
navigator.language = "zh-Hant-HK";
assert.equal(preferredLanguage(), "zh-TW");
navigator.language = "ja-JP";
assert.equal(preferredLanguage(), "ja");
navigator.language = "es-MX";
assert.equal(preferredLanguage(), "es");
navigator.language = "pt-PT";
assert.equal(preferredLanguage(), "pt-BR");
navigator.language = "ar-AE";
assert.equal(preferredLanguage(), "ar");
navigator.language = "ar-SA";
assert.equal(preferredLanguage(), "ar");
navigator.language = "tr-TR";
assert.equal(preferredLanguage(), "tr");
navigator.language = "hi-IN";
assert.equal(preferredLanguage(), "hi");
navigator.language = "id-ID";
assert.equal(preferredLanguage(), "id");
navigator.language = "vi-VN";
assert.equal(preferredLanguage(), "vi");
navigator.language = "it-IT";
assert.equal(preferredLanguage(), "it");
navigator.language = "pl-PL";
assert.equal(preferredLanguage(), "pl");
navigator.language = "fa-IR";
assert.equal(preferredLanguage(), "fa");
navigator.language = "zh-CN";

// RTL direction switching checks
applyLanguage("ar");
assert.equal(document.documentElement.lang, "ar");
assert.equal(document.documentElement.dir, "rtl");
applyLanguage("fa");
assert.equal(document.documentElement.lang, "fa");
assert.equal(document.documentElement.dir, "rtl");
applyLanguage("tr");
assert.equal(document.documentElement.lang, "tr");
assert.equal(document.documentElement.dir, "ltr");
applyLanguage("zh-CN");
assert.equal(document.documentElement.lang, "zh-CN");
assert.equal(document.documentElement.dir, "ltr");

// Runtime translation + escaping checks
assert.equal(t("home.search"), "搜索");
assert.equal(t("archive.count", { count: 2 }), "2 个任务");
assert.equal(t("repo.moreFiles", { count: 5 }), "显示所有匹配的文件（还有 5 个）");
assert.equal(t("card.seederCount", { count: 3 }), "3 个做种节点");
assert.match(t("node.prompt", { url: "https://example.org" }), /得到我批准/);

state.archiveJobs = [];
renderArchiveJobs();
assert.match(elements["#archive-queue-list"].innerHTML, /队列为空/);
state.archiveJobs = [{ repo_id: "org/demo", status: "indexing", repo_type: "dataset", revision: "main" }];
renderArchiveJobs();
assert.match(elements["#archive-queue-list"].innerHTML, /数据集 @ main[\s\S]*正在索引/);

state.q = "demo";
renderResultsMeta();
assert.match(elements["#results-summary"].textContent, /没有与“demo”匹配的结果/);

document.documentElement.lang = "test";
dictionaries.set("test", { "archive.empty": "<example> & {label}", "test.rich": "`{value}`" });
assert.equal(t("archive.count", { count: 0 }), "0 jobs");
assert.equal(richText("test.rich", { value: '<abc>"' }), "<code>&lt;abc&gt;&quot;</code>");
state.archiveJobs = [];
renderArchiveJobs();
assert.match(elements["#archive-queue-list"].innerHTML, /&lt;example&gt; &amp; \{label\}/);

state.archiveJobs = [{ repo_id: "org/demo", status: "indexing", repo_type: "dataset", revision: "main" }];
document.documentElement.lang = "en";
renderArchiveJobs();
assert.equal(elements["#queue-count"].textContent, "1 job");
assert.match(elements["#archive-queue-list"].innerHTML, /dataset @ main[\s\S]*indexing/);
assert.equal(t("home.search"), "Search");

// Multilingual docs layout & relative link integrity checks
const repoRoot = resolve(__dirname, "..");
const strayRootReadmes = readdirSync(repoRoot).filter((name) => /^README\..+\.md$/.test(name));
assert.deepEqual(strayRootReadmes, [], `Translated READMEs belong in docs/i18n/, not repo root: ${strayRootReadmes.join(", ")}`);

for (const { code } of locales) {
  if (code === "en") continue;
  const translatedReadme = join(repoRoot, "docs", "i18n", `README.${code}.md`);
  assert.ok(existsSync(translatedReadme), `Missing translated README: docs/i18n/README.${code}.md`);
}

const docFiles = [
  join(repoRoot, "README.md"),
  join(repoRoot, "CONTRIBUTING.md"),
  join(repoRoot, "SECURITY.md"),
  ...readdirSync(join(repoRoot, "docs"))
    .filter((n) => n.endsWith(".md"))
    .map((n) => join(repoRoot, "docs", n)),
  ...readdirSync(join(repoRoot, "docs", "i18n"))
    .filter((n) => n.endsWith(".md"))
    .map((n) => join(repoRoot, "docs", "i18n", n)),
];

let checkedLinks = 0;
for (const file of docFiles) {
  const md = readFileSync(file, "utf8");
  for (const [, rawTarget] of md.matchAll(/\]\(([^)\s]+)\)/g)) {
    if (/^(?:https?:|mailto:|#)/.test(rawTarget)) continue;
    const targetPath = rawTarget.split("#")[0];
    if (!targetPath) continue;
    const resolved = resolve(dirname(file), targetPath);
    assert.ok(existsSync(resolved), `Broken relative link in ${file.slice(repoRoot.length + 1)}: ${rawTarget}`);
    checkedLinks++;
  }
}

console.log(`OK: verified ${locales.length} locales x ${keys.size} keys (${locales.map((l) => l.code).join(", ")}) + ${checkedLinks} doc links`);
