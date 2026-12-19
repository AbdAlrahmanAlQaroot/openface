// Lightweight zero-dependency, CSP-safe i18n engine for OpenFace Web UI & Guides.
// Add a locale here and a matching /i18n/<code>.json file.
const I18N_VERSION = "56";
const locales = [
  { code: "en", label: "English", dir: "ltr" },
  { code: "zh-CN", label: "简体中文", dir: "ltr" },
  { code: "zh-TW", label: "繁體中文", dir: "ltr" },
  { code: "es", label: "Español", dir: "ltr" },
  { code: "hi", label: "हिन्दी", dir: "ltr" },
  { code: "ar", label: "العربية", dir: "rtl" },
  { code: "pt-BR", label: "Português", dir: "ltr" },
  { code: "ru", label: "Русский", dir: "ltr" },
  { code: "ja", label: "日本語", dir: "ltr" },
  { code: "de", label: "Deutsch", dir: "ltr" },
  { code: "fr", label: "Français", dir: "ltr" },
  { code: "ko", label: "한국어", dir: "ltr" },
  { code: "tr", label: "Türkçe", dir: "ltr" },
  { code: "id", label: "Bahasa Indonesia", dir: "ltr" },
  { code: "vi", label: "Tiếng Việt", dir: "ltr" },
  { code: "it", label: "Italiano", dir: "ltr" },
  { code: "pl", label: "Polski", dir: "ltr" },
  { code: "fa", label: "فارسی", dir: "rtl" },
];
const dictionaries = new Map();

function preferredLanguage() {
  try {
    const saved = localStorage.getItem("openface-language");
    if (locales.some((l) => l.code === saved)) return saved;
  } catch {}

  const language = (typeof navigator !== "undefined" && navigator.language) || "en";
  const exact = locales.find((l) => l.code.toLowerCase() === language.toLowerCase());
  if (exact) return exact.code;
  // Match regional variants without treating different scripts as interchangeable (e.g. zh-Hant-TW != zh-Hans-CN).
  let preferred;
  try {
    preferred = new Intl.Locale(language).maximize();
  } catch {
    return "en";
  }
  return (
    locales.find(({ code }) => {
      try {
        const locale = new Intl.Locale(code).maximize();
        return locale.language === preferred.language && locale.script === preferred.script;
      } catch {
        return false;
      }
    })?.code || "en"
  );
}

async function loadDictionary(code) {
  if (dictionaries.has(code)) return;
  try {
    const isStatic = typeof document !== "undefined" && document.querySelector('meta[name="openface-static"]')?.content === "1";
    const base = isStatic ? "./i18n" : "/i18n";
    const response = await fetch(`${base}/${encodeURIComponent(code)}.json?v=${I18N_VERSION}`);
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const data = await response.json();
    if (!data || typeof data !== "object" || Array.isArray(data)) throw new Error("Invalid dictionary");
    dictionaries.set(code, data);
  } catch (err) {
    console.warn(`Could not load ${code} translations`, err);
  }
}

function t(key, vars = {}) {
  const lang = document.documentElement.lang || "en";
  const value = dictionaries.get(lang)?.[key];
  const text = typeof value === "string" ? value : dictionaries.get("en")?.[key];
  if (typeof text !== "string") return key;
  return text.replace(/\{(\w+)\}/g, (token, name) => (Object.hasOwn(vars, name) ? vars[name] : token));
}

function escapeI18nHTML(str) {
  return String(str ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function ht(key, vars) {
  return escapeI18nHTML(t(key, vars));
}

// Only add fixed formatting tags after escaping the entire translated message.
function richText(key, vars) {
  return ht(key, vars)
    .replace(/`([^`]+)`/g, "<code>$1</code>")
    .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>")
    .replace(/\*([^*]+)\*/g, "<em>$1</em>");
}

function applyLanguage(code) {
  const loc = locales.find((l) => l.code === code);
  document.documentElement.lang = code;
  document.documentElement.dir = loc?.dir || "ltr";
  for (const attr of ["", "placeholder", "title", "aria-label", "alt"]) {
    const marker = attr ? `data-i18n-${attr}` : "data-i18n";
    for (const el of document.querySelectorAll(`[${marker}]`)) {
      const key = el.getAttribute(marker);
      const text = t(key);
      if (text === key) continue;
      if (attr) el.setAttribute(attr, text);
      else el.textContent = text;
    }
  }
  for (const el of document.querySelectorAll("[data-i18n-rich]")) {
    const key = el.getAttribute("data-i18n-rich");
    if (t(key) === key) continue;
    el.innerHTML = richText(key);
  }
}

async function initLanguage(onChange) {
  const select = document.getElementById("language-select");
  const preferred = preferredLanguage();
  await Promise.all([...new Set(["en", preferred])].map(loadDictionary));
  const active = dictionaries.has(preferred) ? preferred : "en";
  if (select) {
    select.innerHTML = "";
    for (const { code, label } of locales) {
      const option = document.createElement("option");
      option.value = option.lang = code;
      option.textContent = label;
      select.append(option);
    }
    select.value = active;
    select.addEventListener("change", async () => {
      const code = select.value;
      await loadDictionary(code);
      if (select.value !== code) return;
      if (!dictionaries.has(code)) {
        select.value = document.documentElement.lang;
        return;
      }
      applyLanguage(code);
      try {
        localStorage.setItem("openface-language", code);
      } catch {}
      if (typeof onChange === "function") onChange();
    });
  }
  applyLanguage(active);
}
