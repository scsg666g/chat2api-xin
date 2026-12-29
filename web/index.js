import Alpine from "alpinejs";
import dayjs from "dayjs";
import { EventSourceParserStream } from "eventsource-parser/stream";

/* ---------- 请求与登录态 ---------- */
const SESSION_KEY = "chatgpt2api_session";
const THEME_KEY = "chatgpt2api_theme";
const THEME_MODES = ["system", "light", "dark"];
const THEME_OPTIONS = [
  { value: "system", label: "跟随系统", icon: "monitor" },
  { value: "light", label: "浅色", icon: "sun" },
  { value: "dark", label: "深色", icon: "moon" },
];
const colorSchemeQuery = matchMedia("(prefers-color-scheme: dark)");

function readThemeMode() {
  try {
    const stored = localStorage.getItem(THEME_KEY);
    return THEME_MODES.includes(stored) ? stored : "system";
  } catch {
    return "system";
  }
}

function applyTheme(mode) {
  const resolved = mode === "system" ? (colorSchemeQuery.matches ? "dark" : "light") : mode;
  const root = document.documentElement;
  root.dataset.theme = resolved;
  root.dataset.themeMode = mode;
  root.style.colorScheme = resolved;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute("content", getComputedStyle(root).getPropertyValue("--color-surface").trim());
  return resolved;
}

const session = {
  get: () => JSON.parse(localStorage.getItem(SESSION_KEY)),
  set: (value) => localStorage.setItem(SESSION_KEY, JSON.stringify(value)),
  clear: () => localStorage.removeItem(SESSION_KEY),
};

function errorText(value) {
  if (typeof value === "string") return value;
  if (!value || typeof value !== "object") return "";
  return typeof value.message === "string" ? value.message : errorText(value.error);
}

async function send(path, { method = "GET", body, headers = {}, key = session.get()?.key, signal } = {}) {
  const json = body !== undefined && !(body instanceof FormData);
  const response = await fetch(path, {
    method,
    signal,
    headers: { ...(key ? { Authorization: `Bearer ${key}` } : {}), ...(json ? { "Content-Type": "application/json" } : {}), ...headers },
    body: json ? JSON.stringify(body) : body,
  });
  if (response.status === 401 && path !== "/auth/login") {
    session.clear();
    location.replace("/login");
    return new Promise(() => {});
  }
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}));
    const error = new Error(errorText(payload.detail) || errorText(payload.error) || payload.message || `请求失败（${response.status}）`);
    error.status = response.status;
    throw error;
  }
  return response;
}

/** 发送请求并解析 JSON 响应；options 支持 method / body / headers / key / signal。 */
async function api(path, options) {
  return (await send(path, options)).json();
}

/** 获取二进制响应，用于音频与压缩包下载。 */
api.blob = async (path, options) => (await send(path, options)).blob();

/** 以 SSE 方式读取流式响应，逐条回调解析后的事件。 */
api.stream = async (path, body, onEvent) => {
  const response = await send(path, { method: "POST", body });
  const reader = response.body.pipeThrough(new TextDecoderStream()).pipeThrough(new EventSourceParserStream()).getReader();
  while (true) {
    const { done, value } = await reader.read();
    if (done || value.data === "[DONE]") return;
    const event = JSON.parse(value.data);
    if (event.error) throw new Error(errorText(event.error));
    onEvent(event);
  }
};

/* ---------- 通用函数与组件 ---------- */
/* ---------- 格式化 ---------- */
const fmtTime = (value) => value ? dayjs(value).format("YYYY-MM-DD HH:mm:ss") : "—";
const retryTimeFormat = new Intl.DateTimeFormat("sv-SE", {
  timeZone: "Asia/Shanghai", dateStyle: "short", timeStyle: "medium",
});
const fmtRetryTime = (value) => {
  const millis = Date.parse(value);
  return Number.isFinite(millis) ? `${retryTimeFormat.format(millis)}（北京时间）` : "—";
};
const fmtShort = (value) => value ? dayjs(value).format("MM-DD HH:mm") : "—";
const fmtNumber = (value) => new Intl.NumberFormat("zh-CN").format(value);

function fmtBytes(bytes) {
  const index = bytes === 0 ? 0 : Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), 4);
  return `${new Intl.NumberFormat("zh-CN", { maximumFractionDigits: 1 }).format(bytes / 1024 ** index)} ${["B", "KB", "MB", "GB", "TB"][index]}`;
}

function fmtDuration(ms) {
  if (typeof ms !== "number") return "—";
  if (ms < 1000) return `${ms} ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)} s`;
  return `${Math.floor(ms / 60000)}m ${Math.floor(ms % 60000 / 1000)}s`;
}

/* ---------- 文件与下载 ---------- */
const readDataUrl = (file) => new Promise((resolve, reject) => {
  const reader = new FileReader();
  reader.onload = () => resolve(reader.result);
  reader.onerror = () => reject(reader.error);
  reader.readAsDataURL(file);
});

const isUploadUrl = (url) => typeof url === "string" && url.startsWith("/api/uploads/");

async function uploadImage(file) {
  const form = new FormData();
  form.append("file", file, file.name || "image.png");
  return api("/api/uploads", { method: "POST", body: form });
}

async function urlToFile(url, name) {
  const blob = await (await fetch(url)).blob();
  return new File([blob], name, { type: blob.type });
}

function saveBlob(blob, name) {
  const url = URL.createObjectURL(blob);
  const link = Object.assign(document.createElement("a"), { href: url, download: name });
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

/** 生成唯一 ID。crypto.randomUUID 只在安全上下文（HTTPS、localhost）可用，HTTP 访问时降级。 */
function uid() {
  if (globalThis.crypto?.randomUUID) return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  if (globalThis.crypto?.getRandomValues) crypto.getRandomValues(bytes);
  else for (let index = 0; index < bytes.length; index++) bytes[index] = Math.floor(Math.random() * 256);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/** 复制文本。navigator.clipboard 同样只在安全上下文可用，HTTP 访问时退回 execCommand。 */
async function writeClipboard(text) {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch {
      // 权限被拒或页面不是安全上下文时退回下面的兜底方案
    }
  }
  const area = Object.assign(document.createElement("textarea"), { value: text });
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.opacity = "0";
  document.body.append(area);
  area.select();
  const copied = document.execCommand("copy");
  area.remove();
  if (!copied) throw new Error("当前浏览器不支持复制，请手动选择文本复制");
}

/* ---------- 反馈 ---------- */
/** 只在失败、需要等待或需要用户处理时调用，成功状态由界面变化体现。 */
function toast(text, type = "error", icon = "") {
  const store = Alpine.store("toast");
  const item = { id: uid(), text, type, icon };
  store.items.push(item);
  setTimeout(() => store.items.splice(store.items.indexOf(item), 1), type === "error" ? 6000 : 4000);
}

/** 确认弹窗，返回用户是否确认。 */
function confirmDialog({ title, text = "", ok = "确认", danger = true }) {
  return new Promise((resolve) => Object.assign(Alpine.store("confirm"), { open: true, title, text, ok, danger, resolve }));
}

/** 打开全屏图片查看器，images 为 { src, meta, prompt } 数组。 */
function lightbox(images, index) {
  const store = Alpine.store("lightbox");
  clearTimeout(store._copyTimer);
  Object.assign(store, { images, index, zoom: false, copied: false, open: true });
}

/** 复制文本，并让触发元素短暂高亮作为反馈。 */
async function copyText(text, el) {
  await writeClipboard(text);
  el.animate([{ background: "var(--color-success-soft)" }, { background: "transparent" }], { duration: 800 });
}

let markdownLib;
/** Markdown 渲染：按需加载 marked 与 DOMPurify。 */
async function markdown(text) {
  markdownLib ??= Promise.all([import("marked"), import("dompurify")]);
  const [{ marked }, { default: purify }] = await markdownLib;
  return purify.sanitize(marked.parse(text, { breaks: true }));
}

/* ---------- Web Components ---------- */
customElements.define("ui-icon", class extends HTMLElement {
  static observedAttributes = ["name"];
  attributeChangedCallback() {
    this.innerHTML = `<svg aria-hidden="true"><use href="#${this.getAttribute("name")}"></use></svg>`;
  }
});

/** 把浮层定位到触发按钮下方，空间不足时改为上方；支持右对齐以避免超出视口边界。 */
function anchor(button, panel, height, { align = "left", minWidth = true } = {}) {
  const rect = button.getBoundingClientRect();
  const panelHeight = panel.offsetHeight ? Math.min(height, panel.offsetHeight) : height;
  const spaceBelow = innerHeight - rect.bottom - 8;
  const spaceAbove = rect.top - 8;
  const above = spaceBelow < panelHeight && spaceAbove > spaceBelow;
  const width = minWidth ? Math.max(panel.offsetWidth, rect.width) : panel.offsetWidth;
  const rawLeft = align === "right" ? rect.right - width : rect.left;
  Object.assign(panel.style, {
    minWidth: minWidth ? `${rect.width}px` : "",
    left: `${Math.max(8, Math.min(rawLeft, innerWidth - width - 8))}px`,
    top: above ? "auto" : `${Math.max(8, rect.bottom + 4)}px`,
    bottom: above ? `${Math.max(8, innerHeight - rect.top + 4)}px` : "auto",
  });
}

/* ---------- Popover 兼容层（Safari < 17 降级） ---------- */
const supportsPopover = typeof HTMLElement.prototype.showPopover === "function";
const popoverMeta = new WeakMap();
const openPopovers = [];

function isPopoverOpen(el) {
  if (!el) return false;
  return supportsPopover ? el.matches(":popover-open") : el.hasAttribute("data-popover-open");
}

function getPopoverType(el) {
  const attr = el?.getAttribute("popover");
  if (attr === null || attr === undefined) return null;
  return attr.toLowerCase() === "manual" ? "manual" : "auto";
}

function dispatchPopoverEvent(el, type, oldState, newState) {
  const event = new Event(type, { cancelable: type === "beforetoggle" });
  event.oldState = oldState;
  event.newState = newState;
  return el.dispatchEvent(event);
}

function hideFallbackPopover(el) {
  if (!el || !el.hasAttribute("data-popover-open")) return false;
  dispatchPopoverEvent(el, "beforetoggle", "open", "closed");
  el.removeAttribute("data-popover-open");
  const index = openPopovers.indexOf(el);
  if (index !== -1) openPopovers.splice(index, 1);
  const meta = popoverMeta.get(el);
  if (meta?.hostDialog && meta.onDialogClose) {
    meta.hostDialog.removeEventListener("close", meta.onDialogClose);
    meta.hostDialog = null;
    meta.onDialogClose = null;
  }
  if (meta?.homeParent) {
    const parent = meta.homeParent;
    const ref = meta.homeNextSibling;
    meta.homeParent = null;
    meta.homeNextSibling = null;
    if (el.parentNode !== parent) {
      if (parent.isConnected || meta.owner === parent) {
        parent.insertBefore(el, ref?.parentNode === parent ? ref : null);
      } else {
        el.remove();
      }
    }
  }
  dispatchPopoverEvent(el, "toggle", "open", "closed");
  return false;
}

function showFallbackPopover(el) {
  if (!el) return false;
  if (el.hasAttribute("data-popover-open")) return true;
  if (getPopoverType(el) === "auto") {
    for (const other of [...openPopovers]) {
      if (other !== el && getPopoverType(other) === "auto" && !other.contains(el)) {
        hideFallbackPopover(other);
      }
    }
  }
  if (!dispatchPopoverEvent(el, "beforetoggle", "closed", "open")) return false;
  let meta = popoverMeta.get(el);
  if (!meta) {
    meta = {};
    popoverMeta.set(el, meta);
  }
  const trigger = meta.trigger;
  const hostDialog = trigger?.closest("dialog[open]") || el.closest("dialog[open]") || null;
  const targetHost = hostDialog || document.body;
  if (el.parentNode !== targetHost) {
    if (!meta.homeParent) {
      meta.homeParent = meta.owner || el.parentNode;
      meta.homeNextSibling = el.nextSibling;
    }
    targetHost.appendChild(el);
  }
  if (hostDialog) {
    if (meta.hostDialog && meta.onDialogClose) meta.hostDialog.removeEventListener("close", meta.onDialogClose);
    meta.hostDialog = hostDialog;
    meta.onDialogClose = () => hideFallbackPopover(el);
    hostDialog.addEventListener("close", meta.onDialogClose);
  }
  el.setAttribute("data-popover-open", "");
  if (!openPopovers.includes(el)) openPopovers.push(el);
  dispatchPopoverEvent(el, "toggle", "closed", "open");
  return true;
}

function toggleFallbackPopover(el, force) {
  const open = isPopoverOpen(el);
  if (force === undefined) return open ? hideFallbackPopover(el) : showFallbackPopover(el);
  if (force) return open ? true : showFallbackPopover(el);
  return open ? hideFallbackPopover(el) : false;
}

function bindPopover(panel, trigger, owner, anchorHeight = 320, anchorOptions = null) {
  panel.setAttribute("popover", "auto");
  if (!supportsPopover) popoverMeta.set(panel, { trigger, owner, anchorHeight, anchorOptions });
}

function updatePopoverTrigger(panel, trigger) {
  if (supportsPopover || !panel) return;
  const meta = popoverMeta.get(panel);
  if (meta) meta.trigger = trigger;
}

function cleanupPopover(panel) {
  if (supportsPopover || !panel) return;
  hideFallbackPopover(panel);
  const meta = popoverMeta.get(panel);
  if (meta?.owner && panel.parentNode !== meta.owner) {
    meta.owner.appendChild(panel);
  } else if (!meta?.owner && panel.parentNode) {
    panel.remove();
  }
}

if (!supportsPopover) {
  document.documentElement.classList.add("no-popover");
  Object.defineProperties(HTMLElement.prototype, {
    showPopover: { configurable: true, writable: true, value() { showFallbackPopover(this); } },
    hidePopover: { configurable: true, writable: true, value() { hideFallbackPopover(this); } },
    togglePopover: { configurable: true, writable: true, value(force) { return toggleFallbackPopover(this, force); } },
  });

  const handleOutsideInteraction = (event) => {
    if (!openPopovers.length) return;
    const path = typeof event.composedPath === "function" ? event.composedPath() : [];
    for (const panel of [...openPopovers]) {
      if (getPopoverType(panel) !== "auto") continue;
      const meta = popoverMeta.get(panel);
      const inPanel = path.includes(panel) || (event.target instanceof Node && panel.contains(event.target));
      const inTrigger = meta?.trigger && (path.includes(meta.trigger) || (event.target instanceof Node && meta.trigger.contains(event.target)));
      if (!inPanel && !inTrigger) hideFallbackPopover(panel);
    }
  };
  document.addEventListener("pointerdown", handleOutsideInteraction, true);
  document.addEventListener("click", handleOutsideInteraction, true);

  let recentEscapeDialog = null;
  let recentEscapeTimer = 0;
  window.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || !openPopovers.length) return;
    for (let i = openPopovers.length - 1; i >= 0; i--) {
      const panel = openPopovers[i];
      if (getPopoverType(panel) !== "auto") continue;
      const meta = popoverMeta.get(panel);
      const dialog = meta?.hostDialog || panel.closest("dialog[open]");
      event.preventDefault();
      event.stopPropagation();
      if (dialog) {
        recentEscapeDialog = dialog;
        clearTimeout(recentEscapeTimer);
        recentEscapeTimer = setTimeout(() => { recentEscapeDialog = null; }, 0);
      }
      hideFallbackPopover(panel);
      if (meta?.trigger?.isConnected) meta.trigger.focus({ preventScroll: true });
      return;
    }
  }, true);

  document.addEventListener("cancel", (event) => {
    if (recentEscapeDialog && event.target === recentEscapeDialog) {
      event.preventDefault();
      recentEscapeDialog = null;
    }
  }, true);

  const repositionOrClosePopovers = (event) => {
    if (!openPopovers.length) return;
    const scrollTarget = event?.type === "scroll" ? event.target : null;
    for (const panel of [...openPopovers]) {
      if (scrollTarget && (scrollTarget === panel || (scrollTarget instanceof Node && panel.contains(scrollTarget)))) continue;
      const meta = popoverMeta.get(panel);
      const trigger = meta?.trigger;
      if (!trigger || !trigger.isConnected) {
        hideFallbackPopover(panel);
        continue;
      }
      const rect = trigger.getBoundingClientRect();
      const box = trigger.closest(".modal-box") || trigger.closest(".table-wrap");
      const boxRect = box ? box.getBoundingClientRect() : null;
      const bounds = {
        top: Math.max(0, boxRect ? boxRect.top : 0),
        bottom: Math.min(innerHeight, boxRect ? boxRect.bottom : innerHeight),
        left: Math.max(0, boxRect ? boxRect.left : 0),
        right: Math.min(innerWidth, boxRect ? boxRect.right : innerWidth),
      };
      const visible = (rect.width > 0 || rect.height > 0)
        && rect.bottom > bounds.top && rect.top < bounds.bottom
        && rect.right > bounds.left && rect.left < bounds.right;
      if (!visible) hideFallbackPopover(panel);
      else anchor(trigger, panel, meta?.anchorHeight || 320, meta?.anchorOptions || undefined);
    }
  };
  document.addEventListener("scroll", repositionOrClosePopovers, true);
  window.addEventListener("resize", repositionOrClosePopovers);
}

/** 模型标签：显示 GPT 图标与模型名称，点击复制。 */
customElements.define("ui-model", class extends HTMLElement {
  static observedAttributes = ["name"];
  attributeChangedCallback() {
    const name = this.getAttribute("name");
    this.innerHTML = `<button type="button" class="model-chip" title="点击复制"><ui-icon name="openai" class="icon-sm"></ui-icon><span class="truncate"></span></button>`;
    this.querySelector("span").textContent = name;
    this.firstChild.onclick = () => writeClipboard(name).then(() => toast(`已复制 ${name}`, "success", "openai"), (error) => toast(error.message));
  }
});

/**
 * 下拉选择：替代浏览器原生选择面板。用法 <ui-select x-model="value"><option value="a">A</option></ui-select>，
 * 选项可由 x-for 生成；支持 placeholder、disabled、variant="ghost"、block 类，以及 multiple（值为数组，可多选）。
 */
customElements.define("ui-select", class extends HTMLElement {
  static observedAttributes = ["disabled", "placeholder"];
  #value = "";

  connectedCallback() {
    if (this.button) return;
    this.button = Object.assign(document.createElement("button"), { type: "button" });
    this.label = document.createElement("span");
    this.label.className = "truncate";
    this.button.append(this.label, Object.assign(document.createElement("ui-icon"), { className: "icon-sm text-subtle" }));
    this.button.lastChild.setAttribute("name", "chevron-down");
    this.panel = Object.assign(document.createElement("div"), { className: "dropdown-popover" });
    bindPopover(this.panel, this.button, this, 320);
    this.append(this.button, this.panel);
    let wasOpenOnPointerDown = false;
    this.button.addEventListener("pointerdown", () => {
      wasOpenOnPointerDown = isPopoverOpen(this.panel);
    });
    this.button.addEventListener("click", () => {
      const skipReopen = wasOpenOnPointerDown;
      wasOpenOnPointerDown = false;
      if (skipReopen) {
        if (isPopoverOpen(this.panel)) this.panel.hidePopover();
        return;
      }
      if (this.panel.togglePopover()) anchor(this.button, this.panel, 320);
    });
    new MutationObserver((records) => records.some((record) => {
      if (this.button.contains(record.target) || this.panel.contains(record.target)) return false;
      if (record.type === "childList" && [...record.addedNodes, ...record.removedNodes].every((node) => node === this.panel)) return false;
      return true;
    }) && this.render()).observe(this, { childList: true, subtree: true, characterData: true, attributeFilter: ["value", "title", "data-meta"] });
    this.render();
  }

  disconnectedCallback() {
    cleanupPopover(this.panel);
  }

  attributeChangedCallback() {
    if (this.button) this.render();
  }

  get value() {
    return this.#value;
  }

  set value(value) {
    this.#value = value;
    if (this.button) this.render();
  }

  get options() {
    return [...this.querySelectorAll(":scope > option")];
  }

  icon() {
    const icon = Object.assign(document.createElement("ui-icon"), { className: "icon-sm" });
    icon.setAttribute("name", this.getAttribute("icon"));
    return icon;
  }

  render() {
    const multiple = this.hasAttribute("multiple");
    const values = Array.isArray(this.#value) ? this.#value : [];
    const selected = (option) => multiple ? values.includes(option.value) : option.value === String(this.#value);
    const current = this.options.find(selected);
    const summary = multiple ? this.options.filter(selected).map((option) => option.textContent).join(" · ") : current ? current.textContent : "";
    this.label.textContent = summary || this.getAttribute("placeholder") || "";
    this.button.title = summary || "";
    if (current && this.hasAttribute("icon")) this.label.prepend(this.icon());
    this.label.classList.toggle("text-subtle", !current);
    this.button.disabled = this.hasAttribute("disabled");
    this.panel.replaceChildren(...this.options.map((option) => {
      const item = Object.assign(document.createElement("button"), { type: "button", className: "dropdown-option" });
      if (option.title) item.title = option.title;
      if (this.hasAttribute("icon")) item.append(this.icon());
      if (multiple) {
        const check = Object.assign(document.createElement("ui-icon"), { className: "icon-sm dropdown-check" });
        check.setAttribute("name", "check");
        item.append(check);
      }
      item.append(Object.assign(document.createElement("span"), { className: "dropdown-option-label", textContent: option.textContent }));
      if (option.dataset.meta) {
        item.append(Object.assign(document.createElement("span"), { className: "dropdown-option-meta", textContent: option.dataset.meta }));
      }
      item.setAttribute("aria-selected", selected(option));
      item.addEventListener("click", () => {
        if (multiple) {
          const next = values.includes(option.value) ? values.filter((value) => value !== option.value) : this.options.map((item) => item.value).filter((value) => value === option.value || values.includes(value));
          if (!next.length) return;
          this.#value = next;
        } else {
          this.#value = option.value;
          this.panel.hidePopover();
        }
        this.render();
        const detail = this.#value;
        this.dispatchEvent(new CustomEvent("input", { detail, bubbles: true }));
        this.dispatchEvent(new CustomEvent("change", { detail, bubbles: true }));
      });
      return item;
    }));
  }
});

/**
 * 分页：<ui-pager :page="page" :size="size" :total="total" @change="...">，
 * 居中显示总条数、当前页 / 总页数与每页数量，change 事件 detail 为 { page, size }。
 */
customElements.define("ui-pager", class extends HTMLElement {
  static observedAttributes = ["page", "size", "total", "sizes"];

  attributeChangedCallback() {
    const page = Number(this.getAttribute("page"));
    const size = Number(this.getAttribute("size"));
    const total = Number(this.getAttribute("total"));
    const pages = Math.max(1, Math.ceil(total / size));
    const sizes = (this.getAttribute("sizes") || "10,20,50,100").split(",");
    this.innerHTML = `
      <span>共 ${fmtNumber(total)} 条</span>
      <button type="button" class="btn btn-ghost btn-xs btn-square" data-page="${page - 1}" ${page <= 1 ? "disabled" : ""} aria-label="上一页"><ui-icon name="chevron-left" class="icon-sm"></ui-icon></button>
      <span class="num">${page} / ${pages}</span>
      <button type="button" class="btn btn-ghost btn-xs btn-square" data-page="${page + 1}" ${page >= pages ? "disabled" : ""} aria-label="下一页"><ui-icon name="chevron-right" class="icon-sm"></ui-icon></button>
      <ui-select variant="ghost">${sizes.map((item) => `<option value="${item}">${item} 条/页</option>`).join("")}</ui-select>`;
    const select = this.querySelector("ui-select");
    select.value = String(size);
    select.addEventListener("change", (event) => {
      event.stopPropagation();
      this.emit(1, Number(event.detail));
    });
    this.querySelectorAll("[data-page]").forEach((button) => button.addEventListener("click", () => this.emit(Number(button.dataset.page), size)));
  }

  emit(page, size) {
    this.dispatchEvent(new CustomEvent("change", { detail: { page, size } }));
  }
});

/**
 * 日期选择：原生实现的日历浮层，周一开始。mode="range" 时 x-model 值为 [开始, 结束]，否则为单个日期（YYYY-MM-DD）；未选择时为空。
 */
customElements.define("ui-date", class extends HTMLElement {
  #value = "";

  connectedCallback() {
    if (this.button) return;
    this.range = this.getAttribute("mode") === "range";
    this.button = Object.assign(document.createElement("button"), { type: "button" });
    this.panel = Object.assign(document.createElement("div"), { className: "dropdown-popover date-panel" });
    bindPopover(this.panel, this.button, this, 320);
    this.append(this.button, this.panel);
    this.button.addEventListener("click", (event) => event.target.closest("[data-clear]") ? this.pick(this.range ? [] : "") : this.panel.togglePopover() && anchor(this.button, this.panel, 320));
    this.panel.addEventListener("beforetoggle", (event) => {
      if (event.newState !== "open") return;
      const first = [this.#value].flat()[0];
      this.month = (first ? dayjs(first) : dayjs()).startOf("month");
      this.start = "";
      this.renderPanel();
    });
    this.panel.addEventListener("click", (event) => {
      const step = event.target.closest("[data-step]");
      const day = event.target.closest("[data-day]")?.dataset.day;
      if (step) {
        this.month = this.month.add(Number(step.dataset.step), "month");
        this.renderPanel();
      } else if (day && this.range && !this.start) {
        this.start = this.hover = day;
        this.renderPanel();
      } else if (day) {
        this.pick(this.range ? [this.start, day].sort() : day);
      }
    });
    this.panel.addEventListener("mouseover", (event) => {
      const day = event.target.closest("[data-day]")?.dataset.day;
      if (!this.start || !day || day === this.hover) return;
      this.hover = day;
      this.renderPanel();
    });
    this.render();
  }

  disconnectedCallback() {
    cleanupPopover(this.panel);
  }

  get value() {
    return this.#value;
  }

  set value(value) {
    this.#value = value;
    if (this.button) this.render();
  }

  pick(value) {
    this.#value = value;
    this.render();
    this.panel.hidePopover();
    this.dispatchEvent(new CustomEvent("input", { detail: value, bubbles: true }));
  }

  render() {
    const text = [this.#value].flat().join(" 至 ");
    this.button.innerHTML = `<ui-icon name="calendar-days" class="icon-sm text-subtle"></ui-icon><span class="grow truncate${text ? "" : " text-subtle"}">${text || this.getAttribute("placeholder")}</span>${text ? `<span class="date-clear" data-clear role="button" aria-label="清除日期"><ui-icon name="x" class="icon-sm"></ui-icon></span>` : ""}`;
  }

  renderPanel() {
    const picked = [this.#value].flat();
    const [from, to] = this.start ? [this.start, this.hover].sort() : [picked[0], picked.at(-1)];
    const today = dayjs().format("YYYY-MM-DD");
    const begin = this.month.subtract((this.month.day() + 6) % 7, "day");
    const days = Array.from({ length: 42 }, (_, index) => begin.add(index, "day")).map((day) => {
      const key = day.format("YYYY-MM-DD");
      const classes = [day.month() !== this.month.month() && "outside", key === today && "today", from && key >= from && key <= to && "in-range", (key === from || key === to) && "edge"].filter(Boolean).join(" ");
      return `<button type="button" class="date-day ${classes}" data-day="${key}">${day.date()}</button>`;
    });
    this.panel.innerHTML = `
      <div class="date-head">
        <button type="button" class="btn btn-ghost btn-xs btn-square" data-step="-1" aria-label="上个月"><ui-icon name="chevron-left" class="icon-sm"></ui-icon></button>
        <span class="num">${this.month.format("YYYY 年 M 月")}</span>
        <button type="button" class="btn btn-ghost btn-xs btn-square" data-step="1" aria-label="下个月"><ui-icon name="chevron-right" class="icon-sm"></ui-icon></button>
      </div>
      <div class="date-grid">${["一", "二", "三", "四", "五", "六", "日"].map((name) => `<span class="date-week">${name}</span>`).join("")}${days.join("")}</div>`;
  }
});

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/* ---------- 页面：login ---------- */
Alpine.data("login", () => ({
  key: "",
  visible: false,
  loading: false,
  error: "",

  async submit() {
    this.loading = true;
    try {
      const data = await api("/auth/login", { method: "POST", body: {}, key: this.key });
      session.set({ key: this.key, role: data.role, name: data.name });
      this.$go("/");
    } catch (error) {
      this.error = error.message;
    } finally {
      this.loading = false;
    }
  },
}));

// 更新已有图表的文字和网格，不重新请求数据或重置图例选择。
function refreshChartTheme(chart) {
  if (!chart) return;
  const style = getComputedStyle(document.documentElement);
  const text = style.getPropertyValue("--color-text-muted").trim();
  for (const series of chart.data.datasets) {
    if (!series.colorToken) continue;
    series.backgroundColor = style.getPropertyValue(series.colorToken).trim();
    if (series.borderColor) series.borderColor = series.backgroundColor;
  }
  chart.options.plugins.legend.labels.color = text;
  chart.options.scales.x.ticks.color = text;
  chart.options.scales.y.ticks.color = text;
  chart.options.scales.y.grid.color = style.getPropertyValue("--chart-grid").trim();
  chart.update("none");
}

/* ---------- 页面：overview ---------- */
Alpine.data("overview", () => {
  let chart, disposed;
  const timers = {};
  const pending = {};
  const chartTime = (period) => new Intl.DateTimeFormat("sv-SE", {
    timeZone: "Asia/Shanghai", hour: "2-digit", minute: "2-digit",
    ...(period === "7d" ? { month: "2-digit", day: "2-digit" } : {}),
  });

  return {
    period: "24h",
    calls: null,
    system: null,
    callsError: "",
    systemError: "",
    loading: false,
    modelPage: 1,
    modelSize: 8,

    init() {
      this.$watch("$store.app.appearance", () => refreshChartTheme(chart));
      this.$watch("$store.theme.resolved", () => refreshChartTheme(chart));
      this.poll("calls", 30000);
      this.poll("system", 5000);
      this.$watch("period", () => {
        chart?.destroy();
        chart = undefined;
        this.calls = null;
        this.callsError = "";
        this.modelPage = 1;
        this.load("calls");
      });
    },

    destroy() {
      disposed = true;
      Object.values(pending).forEach((controller) => controller.abort());
      Object.values(timers).forEach(clearTimeout);
      chart?.destroy();
    },

    poll(kind, interval) {
      const tick = async () => {
        if (!document.hidden && !pending[kind]) await this.load(kind);
        if (!disposed) timers[kind] = setTimeout(tick, interval);
      };
      tick();
    },

    async load(kind, refresh = false) {
      const period = this.period;
      pending[kind]?.abort();
      const controller = new AbortController();
      pending[kind] = controller;
      const params = new URLSearchParams();
      if (kind === "calls") params.set("period", period);
      if (refresh) params.set("refresh", "1");
      const path = `/api/overview/${kind}${params.size ? "?" + params : ""}`;
      try {
        const data = await api(path, { signal: controller.signal });
        if (controller.signal.aborted || (kind === "calls" && period !== this.period)) return;
        this[kind] = data;
        this[`${kind}Error`] = "";
        if (kind === "calls") {
          this.modelPage = Math.min(this.modelPage, Math.max(1, Math.ceil(data.models.length / this.modelSize)));
          await this.drawChart(data, period);
        }
      } catch (error) {
        if (!controller.signal.aborted) this[`${kind}Error`] = error.message;
      } finally {
        if (pending[kind] === controller) delete pending[kind];
      }
    },

    async refresh() {
      this.loading = true;
      await Promise.all([this.load("calls", true), this.load("system")]);
      this.loading = false;
    },

    rate: (value) => value == null ? "—" : `${value.toFixed(1)}%`,

    openLogs(status) {
      if (!status) return;
      this.$store.app.logFilter = { status, start: this.calls.start, end: this.calls.end };
      this.$go("/logs");
    },

    get metrics() {
      const { summary } = this.calls;
      const completed = summary.total - summary.running;
      return [
        { label: "调用总量", icon: "activity", value: fmtNumber(summary.total), meta: "已结束 " + fmtNumber(completed) + " 次" },
        { label: "技术成功率", icon: "circle-check", value: this.rate(summary.success_rate), meta: "技术失败率 " + this.rate(summary.failure_rate), tip: "完全成功 ÷（完全成功 + 项目故障）。不含上游异常、安全拦截、输入无效、中断等。" },
        { label: "进行中", icon: "layers", value: fmtNumber(summary.running), meta: "所选时段内的请求", logStatus: "running" },
        { label: "平均耗时", icon: "clock-3", value: summary.average_duration_ms == null ? "—" : (summary.average_duration_ms / 1000).toFixed(1) + " 秒", meta: "已结束且有耗时记录" },
      ];
    },

    get outcomes() {
      const s = this.calls.summary;
      const completed = s.total - s.running;
      return [
        ["success", "完全成功", "--chart-1"], ["partial", "部分成功", "--chart-4"],
        ["failed", "调用失败", "--chart-2"], ["blocked", "安全拦截", "--chart-blocked"],
        ["invalid", "输入无效", "--chart-invalid"], ["interrupted", "调用中断", "--chart-interrupted"],
      ].map(([key, label, token]) => ({
        key, label, tone: "var(" + token + ")", count: s[key] || 0,
        share: completed ? (s[key] || 0) * 100 / completed : null,
      }));
    },

    get pagedModels() {
      return this.calls.models.slice((this.modelPage - 1) * this.modelSize, this.modelPage * this.modelSize);
    },

    get resources() {
      const { memory, disk, errors } = this.system ?? {};
      const processPercent = errors?.process ? null : memory?.process_percent;
      return [
        { label: "本进程内存", icon: "memory-stick", tip: memory ? `本服务进程占用内存占系统总内存的比例；系统可用 ${fmtBytes(memory.available)}` : "本服务进程占用内存占系统总内存的比例", percent: processPercent, meta: memory ? `${processPercent == null ? "本进程数据不可用" : fmtBytes(memory.process)} · 系统整体 ${memory.percent.toFixed(1)}%（${fmtBytes(memory.used)} / ${fmtBytes(memory.total)}）` : "—" },
        { label: "磁盘", icon: "hard-drive", tip: disk ? `运行目录所在磁盘：${disk.path}` : "运行目录所在磁盘", percent: disk?.percent, meta: disk ? `${fmtBytes(disk.used)} / ${fmtBytes(disk.total)} · 剩余 ${fmtBytes(disk.free)}` : "—" },
      ];
    },

    async drawChart(calls, period) {
      const { default: Chart } = await import("chart.js/auto");
      await this.$nextTick();
      if (disposed || !this.$refs.trend || this.calls?.sampled_at !== calls.sampled_at || this.period !== period) return;
      const style = getComputedStyle(document.documentElement);
      const token = (name) => style.getPropertyValue(name).trim();
      const textMuted = token("--color-text-muted");
      const gridColor = token("--chart-grid");
      const formatter = chartTime(period);
      const labels = calls.trend.map((item) => formatter.format(new Date(item.time)));
      const datasets = [
        ["success", "成功", "--chart-1"], ["failed", "调用失败", "--chart-2"], ["partial", "部分成功", "--chart-4"],
        ["blocked", "安全拦截", "--chart-blocked"], ["invalid", "输入无效", "--chart-invalid"],
        ["interrupted", "中断", "--chart-interrupted"], ["running", "进行中", "--chart-3"],
      ].map(([key, label, color]) => ({
        label,
        data: calls.trend.map((item) => item[key] || 0),
        colorToken: color, backgroundColor: token(color),
        borderRadius: 4,
        maxBarThickness: 24,
        stack: "calls",
      })).filter(series => series.data.some(Boolean));
      Chart.defaults.font.family = token("--font-sans");
      Chart.defaults.font.size = 12;
      Chart.defaults.color = textMuted;
      if (chart) {
        Object.assign(chart.data, { labels, datasets });
        chart.options.color = textMuted;
        chart.options.plugins.legend.labels.color = textMuted;
        chart.options.scales.x.ticks.color = textMuted;
        chart.options.scales.y.ticks.color = textMuted;
        chart.options.scales.y.grid.color = gridColor;
        chart.update("none");
        return;
      }
      chart = new Chart(this.$refs.trend, {
        type: "bar",
        data: { labels, datasets },
        options: {
          maintainAspectRatio: false,
          animation: false,
          color: textMuted,
          interaction: { mode: "index", intersect: false },
          plugins: { legend: { position: "bottom", labels: { color: textMuted, boxWidth: 8, boxHeight: 8, usePointStyle: true, pointStyle: "rectRounded" } } },
          scales: {
            x: { stacked: true, grid: { display: false }, border: { display: false }, ticks: { color: textMuted, maxTicksLimit: 8, maxRotation: 0 } },
            y: { stacked: true, beginAtZero: true, border: { display: false }, grid: { color: gridColor }, ticks: { color: textMuted, precision: 0 } },
          },
        },
      });
      refreshChartTheme(chart);
    },
  };
});

/* ---------- 页面：quota ---------- */
Alpine.data("quota", () => {
  let timer, request, disposed = false;
  const n = fmtNumber;
  const images = (value) => n(value) + " 张";
  const estimate = (value) => value == null ? "—" : "≈ " + images(value);
  const duration = (count, speed) => {
    if (count == null || !speed) return "—";
    const minutes = Math.round(count * 60 / speed);
    if (!minutes && count > 0) return "不足 1 分钟";
    if (minutes < 60) return minutes + " 分钟";
    return Math.floor(minutes / 60) + " 小时" + (minutes % 60 ? " " + minutes % 60 + " 分" : "");
  };

  return {
    report: null,
    quotaTab: "usage",
    error: "",
    loading: false,

    init() {
      this.load();
    },

    destroy() {
      disposed = true;
      clearTimeout(timer);
      request?.abort();
    },

    async load(refresh = false) {
      if (disposed || this.loading) return;
      clearTimeout(timer);
      if (refresh || !document.hidden) {
        this.loading = true;
        request = new AbortController();
        try {
          const data = await api("/api/overview/quota" + (refresh ? "?refresh=1" : ""), { signal: request.signal });
          if (disposed) return;
          if (!Array.isArray(data?.plans)) throw new Error("后端版本不匹配，请重新编译并重启服务");
          this.report = data;
          this.error = "";
        } catch (error) {
          if (!disposed) this.error = error.message;
        } finally {
          this.loading = false;
          request = null;
        }
      }
      if (!disposed) timer = setTimeout(() => this.load(), 30000);
    },

    rate: (value) => value == null ? "—" : value.toFixed(1) + "%",
    source(plan) {
      const history = { first: "首轮实测", daily: "历史日均", insufficient: "样本不足" }[plan.source];
      if (!plan.trusted) return history;
      return plan.trusted === plan.covered ? "可信余额" : "可信余额 + " + history;
    },

    get quotaMetrics() {
      const q = this.report;
      if (!q) return [];
      const covered = q.covered + q.potential_covered;
      const coverage = (part, total) => `覆盖 ${n(part)} / ${n(total)} 个账号`;
      const scope = !q.eligible ? "暂无可统计账号" : !covered ? "样本积累中" : covered < q.eligible ? "部分覆盖" : "全部覆盖";
      const estimates = [
        { label: "综合剩余估算", value: estimate(q.combined), meta: `${scope} · ${n(covered)} / ${n(q.eligible)} 个账号`,
          tip: "已验证剩余与未使用潜力之和。只汇总样本足够的账号，未覆盖不等于额度为零。估算不代表上游实际余额。" },
        { label: "已验证剩余估算", value: estimate(q.estimate), meta: coverage(q.covered, q.eligible - q.unverified),
          tip: "近 24 小时成功且未受限的账号。优先用可信余额，否则按同套餐首轮容量或历史日均扣除消耗，不超过今日软上限余量。" },
        { label: "未使用账号潜力", value: estimate(q.potential), meta: coverage(q.potential_covered, q.unused),
          tip: "无已知生图成功或明确耗尽记录的账号，按同套餐首轮均值（受每日软上限约束）乘以首轮有效率估算。不会主动发起生图验证。" },
        { label: "预计可支撑时长", value: duration(q.combined, q.hour_images),
          meta: `近 1 小时保存 ${images(q.hour_images)}` + (covered && covered < q.eligible ? " · 仅覆盖部分" : ""),
          tip: "已覆盖的综合剩余估算 ÷ 近 1 小时已结束请求保存的图片张数。无产出时不估算，不预判后续导入、额度恢复和流量变化。" },
      ];
      const checks = [
        { label: "近期有效读数", value: n(q.fresh_accounts), meta: coverage(q.fresh_accounts, q.eligible),
          tip: "未受限账号中，近 15 分钟获取到明确余额且未到重置时间的账号。查到数字不代表数字可信。" },
        { label: "采纳的可信余额", value: q.trusted_accounts ? images(q.trusted_remaining) : "—", meta: `已计入估算 · ${n(q.trusted_accounts)} 个账号`,
          tip: "连续两轮上游降幅与本地实际消耗一致，按扣减后的余额计入，替代该账号的历史估算。余额本地扣至零后需复核。" },
        { label: "读数异常", value: n(q.suspect_accounts), meta: "连续两轮消耗不符",
          tip: "近期读数连续两轮与本地消耗不符，例如生图后余额始终为 120。改用历史样本，不据此禁用账号。" },
        { label: "待复核账号", value: n(q.pending_checks), meta: `今日生成未交付 ${images(q.today_undelivered)}`,
          tip: "未受限账号中已安排后台查询的数量。确认已生成但下载或保存失败的图片也扣减余额，不计入成功张数。" },
      ];
      const status = [
        { label: "当前未受限账号", value: n(q.eligible), meta: `已验证 ${n(q.eligible - q.unverified)} · 待验证 ${n(q.unverified)}`,
          tip: "正常且不在生图、上传冷却中，未达每日软上限。待验证指近 24 小时未查到生图成功，包含曾使用过的账号。" },
        { label: "本地软上限剩余", value: q.local_remaining == null ? "未设置" : images(q.local_remaining),
          meta: q.daily_limit ? `单号每天 ${images(q.daily_limit)}` : "未设置每日上限",
          tip: "按北京时间每天零点重置。仅汇总正常、未处于生图或上传冷却的账号，不扣除进行中的请求。" },
        { label: "本地余额合计", value: n(q.snapshot_remaining), meta: "含未验证及过期读数",
          tip: "未受限账号的本地余额之和，已扣减已知消耗。包含旧数据和手动值，不能直接作为可出图张数。" },
        { label: "今日成功生图", value: images(q.today_images), meta: `近 24 小时成功账号 ${n(q.recent_success)}`,
          tip: "正常账号的北京时间今日生图计数。近 24 小时成功账号按成功记录与保留日志去重，旧日志缺失可能少计。" },
        { label: "未处于生图冷却", value: n(q.normal - q.cooling), meta: `正常 ${n(q.normal)} · 冷却 ${n(q.cooling)}`,
          tip: "仅排除生图冷却，可能包含上传冷却或达到每日软上限的账号。" },
        { label: "生图冷却中", value: n(q.cooling), meta: `额度不足 ${n(q.exhausted)} · 限流 ${n(q.rate_limited)} · 其他 ${n(q.cooling - q.exhausted - q.rate_limited)}`,
          tip: "仅按当前记录的生图冷却原因分类。原因不明或被上传冷却覆盖时归为其他，不将所有冷却视为额度耗尽。" },
        { label: "1 小时内预计解除冷却", value: n(q.recover_1h), meta: `6 小时内累计 ${n(q.recover_6h)}`,
          tip: "仅按生图冷却截止时间统计，6 小时包含前 1 小时。冷却到期仍需实际请求确认，不代表额度已恢复。" },
        { label: "近 1 小时额度错误率", value: this.rate(q.hour_requests ? 100 * q.hour_errors / q.hour_requests : null),
          meta: `额度错误 ${n(q.hour_errors)} / 已结束 ${n(q.hour_requests)}`,
          tip: "失败或部分成功且统计错误码为 insufficient_quota 的请求占已结束生图请求的比例。可能包含上传受限或无可用账号，不统计中间重试。" },
      ];
      return { estimates, checks, usage: status };
    },
  };
});

/* ---------- 页面：A6 商户 ---------- */
Alpine.data("a6", () => {
  let timer, disposed = false, polling = false;
  const controller = new AbortController();
  const request = (path = "", options = {}) => api("/api/a6" + path, { ...options, signal: controller.signal });
  return {
    report: null, config: null, original: null, revision: 0,
    key: "", channels: [], busy: "", error: "", tab: "connection",
    secure: window.isSecureContext, httpConfirmed: false,
    tabs: [
      { id: "connection", label: "商户连接", fields: ["channel_id"] },
      { id: "rules", label: "自动管理", fields: ["auto_offline", "auto_restore", "low_images", "high_images", "low_accounts", "high_accounts", "low_checks", "high_checks"] },
      { id: "intervals", label: "检查与保护", fields: ["interval", "cooldown"] },
    ],
    switches: [
      ["auto_offline", "自动下架", "满足任一下架条件并连续确认后，停止整个渠道接收新流量。"],
      ["auto_restore", "自动恢复", "仅恢复本项目已确认下架的渠道；需两项恢复条件同时满足，且报价与分成未变。"],
    ],
    numbers: [
      ["low_images", "下架剩余张数", "综合估算不高于此值，且覆盖至少 80% 未受限账号。", "张", 0, 99999999],
      ["high_images", "恢复剩余张数", "综合估算至少达到此值。", "张", 1, 100000000],
      ["low_accounts", "下架账号数", "未受限账号数不高于此值时独立判断，不要求张数样本。空号池或读取失败时不操作。", "个", 0, 9999999],
      ["high_accounts", "恢复账号数", "仅计算额度估算已覆盖的未受限账号。", "个", 1, 10000000],
      ["low_checks", "下架连续确认", "不满足条件或读取失败时重新计数。", "次", 1, 100],
      ["high_checks", "恢复连续确认", "不满足条件或读取失败时重新计数。", "次", 1, 100],
      ["interval", "检查间隔", "由服务端定时执行，关闭页面后仍然生效。", "秒", 30, 3600],
      ["cooldown", "操作保护间隔", "两次变更至少间隔 10 分钟，重启后仍生效。", "分钟", 10, 1440],
    ],
    init() {
      this.refresh();
      timer = setInterval(() => { if (!document.hidden) this.refresh(); }, 15000);
    },
    destroy() {
      disposed = true;
      clearInterval(timer);
      controller.abort();
      this.key = "";
    },
    changed(tab) {
      return !!this.config && ((tab.id === "connection" && !!this.key) || tab.fields.some(k => this.config[k] !== this.original[k]));
    },
    get dirty() { return this.tabs.some(t => this.changed(t)); },
    get channel() { return String(this.config.channel_id); },
    set channel(value) { this.config.channel_id = Number(value); },
    get metrics() {
      const r = this.report;
      if (!r) return [];
      const state = { online: "在线", offline: "已下架", blocked: "平台停用" }[r.state] || "未确认";
      return [
        ["渠道状态", state, r.config.channel_id ? "渠道 #" + r.config.channel_id : "未选择渠道"],
        ["自动下架", r.config.auto_offline ? "开启" : "关闭", "剩余 ≤ " + fmtNumber(r.config.low_images) + " 张或账号 ≤ " + fmtNumber(r.config.low_accounts)],
        ["自动恢复", r.restore_paused ? "已暂停" : r.config.auto_restore ? "开启" : "关闭", r.restore_paused ? "请核对报价后重新开启" : r.owned ? "已记录本项目下架" : "仅恢复本项目下架的渠道"],
        ["综合剩余估算", r.images == null ? "—" : "≈ " + fmtNumber(r.images) + " 张", r.images == null ? "暂无检查样本" : "覆盖 " + fmtNumber(r.covered) + " / " + fmtNumber(r.eligible) + " 个账号"],
      ];
    },
    reset(data) {
      this.report = data;
      this.original = { ...data.config };
      this.config = { ...data.config };
      this.revision = data.revision;
      this.key = this.error = "";
      this.httpConfirmed = false;
      this.channels = [];
    },
    async refresh() {
      if (polling || this.busy || disposed) return;
      polling = true;
      try {
        const data = await request();
        if (disposed || this.busy || data.revision < this.revision) return;
        if (!this.report || (data.revision !== this.revision && !this.dirty)) this.reset(data);
        else this.report = data;
        this.error = this.revision !== data.revision ? "配置已在其他页面修改，请撤销本页修改后重试" : "";
      } catch (e) {
        if (!disposed) this.error = e.message;
      } finally { polling = false; }
    },
    async confirmKeyTransfer(key) {
      if (!key || this.secure || this.httpConfirmed) return true;
      const accepted = await confirmDialog({
        title: "通过 HTTP 发送管理密钥？",
        text: "密钥将明文发送到 " + location.host + "。如果被截获，他人可能使用它管理你的 A6 渠道。",
        ok: "继续发送",
      });
      if (!accepted || disposed || this.key.trim() !== key) return false;
      this.httpConfirmed = true;
      return true;
    },
    async listChannels() {
      if (this.busy) return;
      const key = this.key.trim();
      if (!await this.confirmKeyTransfer(key) || disposed) return;
      this.busy = "list";
      try {
        const { items } = await request("/channels", { method: "POST", body: { key } });
        this.channels = items;
        toast(items.length ? "已读取 " + items.length + " 个渠道" : "未找到普通渠道", items.length ? "success" : "info");
      } catch (e) {
        if (!disposed) toast(e.message);
      } finally { this.busy = ""; }
    },
    async save(clear = false) {
      if (this.busy || !this.config) return;
      const config = { ...this.config };
      const key = clear ? "" : this.key.trim();
      const changed = !!key || config.channel_id !== this.original.channel_id;
      const approve = !clear && config.auto_restore && (changed || !this.original.auto_restore);
      if (!clear) {
        if (this.numbers.some(([k, , , , min, max]) => !Number.isInteger(config[k]) || config[k] < min || config[k] > max)) return toast("请检查阈值、确认次数和间隔，填写范围内的整数");
        if ((config.auto_offline || config.auto_restore) && !config.channel_id) return toast("请先读取并选择渠道");
      }
      if (clear) {
        if (!await confirmDialog({ title: "解除托管", text: "清除本地管理密钥、渠道关联与恢复资格。不会改变 A6 当前渠道状态，请先核对平台操作结果。", ok: "解除托管" })) return;
      } else if (config.auto_offline || config.auto_restore || (changed && this.report.owned)) {
        const actions = [
          config.auto_offline && "允许低额度时下架整个渠道",
          config.auto_restore && "仅自动恢复本项目下架的渠道",
          approve && "请先在 A6 核对报价。确认后以当前挂牌价格与分成为恢复依据，变更时暂停恢复",
          changed && this.report.owned && "更换密钥或渠道将取消原渠道恢复资格",
        ].filter(Boolean);
        if (!await confirmDialog({ title: "确认渠道 #" + config.channel_id + " 的自动管理", text: actions.join("。") + "。", ok: "确认保存", danger: false })) return;
      }
      if (!await this.confirmKeyTransfer(key) || disposed) return;
      this.busy = "save";
      try {
        const data = await request("", { method: "PUT", body: { revision: this.revision, config, key, clear, approve } });
        if (disposed) return;
        this.reset(data);
        toast(clear ? "已解除托管" : "A6 商户设置已保存", "success");
      } catch (e) {
        if (!disposed) toast(e.message);
      } finally { this.busy = ""; }
    },
  };
});

/* ---------- 页面：chat ---------- */
const progressLabels = { getting_account: "确认可用账号", uploading: "上传图片", bootstrapping: "预热首页", getting_token: "获取凭证", preparing_conversation: "准备会话", starting_generation: "启动生成", generating: "生成中", receiving_image: "接收图片", resume_poll: "继续查询原任务" };
const ratios = [["1:1", 1024, 1024, "square"], ["2:3", 1024, 1536, "rectangle-vertical"], ["3:2", 1536, 1024, "rectangle-horizontal"], ["3:4", 1024, 1365, "rectangle-vertical"], ["4:3", 1365, 1024, "rectangle-horizontal"], ["9:16", 1088, 1920, "rectangle-vertical"], ["16:9", 1920, 1088, "rectangle-horizontal"], ["auto", 1024, 1024, "image"]];
const running = (part) => part.status === "queued" || part.status === "running";
const imagePart = (task, index, total, ratio) => ({ type: "image_task", task_id: String(task.id), index, total, ratio, status: task.status, progress: task.progress, elapsed_seconds: task.elapsed_seconds, duration_ms: task.duration_ms, url: task.results[0]?.url, error: task.error, can_resume_poll: task.can_resume_poll, resume_until: task.resume_until });
const userContent = (text, images) => images.length ? [...(text ? [{ type: "text", text }] : []), ...images.map((image) => ({ type: "image_url", image_url: { url: image.url } }))] : text;
const sizeOf = (settings) => settings.ratio === "auto" ? "auto" : ratios.find(([value]) => value === settings.ratio).slice(1, 3).join("x");

/** 创作模式：每个模式对应的记录类型，第一个为默认类型。 */
const creationModes = [
  { value: "chat", label: "聊天", icon: "message-circle", types: ["chat"] },
  { value: "image", label: "生图", icon: "image", types: ["image"] },
  { value: "voice", label: "语音", icon: "audio-lines", types: ["speech", "transcription"] },
];
const recordIcons = { chat: "message-circle", image: "image", speech: "audio-lines", transcription: "mic" };

Alpine.data("chat", () => {
  const retrying = new Set();
  const pendingPreviews = new Map();
  let followed, recorder, resumeTimer, selectionSeq = 0, pendingOps = 0;

  return {
    modes: creationModes,
    recordIcons,
    efforts: [["", "默认思考"], ["low", "低思考"], ["medium", "中思考"], ["high", "高思考"], ["xhigh", "超高思考"]],
    voices: [
      ["juniper", "Juniper · 开朗轻快"],
      ["maple", "Maple · 欢快直率"],
      ["cove", "Cove · 沉稳直接"],
      ["breeze", "Breeze · 生动真诚"],
      ["orbit", "Spruce · 平静笃定"],
      ["glimmer", "Sol · 机敏松弛"],
      ["ember", "Ember · 自信乐观"],
      ["fathom", "Arbor · 随和百搭"],
      ["vale", "Vale · 明亮好奇"],
    ],
    formats: [["mp3", "MP3"], ["opus", "Opus"], ["aac", "AAC"], ["flac", "FLAC"], ["wav", "WAV"]],
    ratios,
    progressLabels,
    mode: "chat",
    type: "chat",
    list: [],
    loaded: {},
    activeId: null,
    models: ["auto"],
    model: "auto",
    imageModels: [],
    effort: "",
    webSearch: false,
    voice: "cove",
    format: "mp3",
    audio: null,
    recording: false,
    quota: null,
    todayImages: null,
    dailyLimit: 0,
    settings: { ratio: "1:1", count: 1 },
    input: "",
    images: [],
    uploading: 0,
    previews: {},
    missingImages: {},
    loading: false,
    busyMap: {},
    error: "",
    sideOpen: false,
    gone: false,
    polling: new Set(),
    resumeNow: Date.now(),

    init() {
      resumeTimer = setInterval(() => this.resumeNow = Date.now(), 5000);
      api("/v1/models").then((result) => {
        const ids = [...new Set(result.data.map((item) => item.id))];
        this.models = [...new Set(["auto", ...result.data.filter((item) => item.type !== "image").map((item) => item.id)])];
        this.imageModels = result.data.filter((item) => item.type === "image").map((item) => item.id);
      }).catch((error) => this.error = error.message);
      api("/api/conversations").then((result) => this.list = result).catch((error) => this.error = error.message);
      this.loadQuota();
    },

    destroy() {
      this.gone = true;
      clearInterval(resumeTimer);
      recorder?.stream.getTracks().forEach((track) => track.stop());
      Object.values(this.previews).forEach((url) => URL.revokeObjectURL(url));
    },

    get quotaLabel() {
      if (this.todayImages === null) return "今日生图 —";
      if (this.dailyLimit > 0 && this.quota !== null) return `今日 ${fmtNumber(this.todayImages)} · 剩 ${fmtNumber(this.quota)}`;
      return `今日生图 ${fmtNumber(this.todayImages)}`;
    },

    async loadQuota() {
      if (session.get().role !== "admin") return;
      try {
        const s = await api("/api/accounts/summary");
        this.quota = s.quota;
        this.todayImages = s.today_images ?? 0;
        this.dailyLimit = s.daily_limit ?? 0;
      } catch (error) {
        toast(error.message);
      }
    },

    get active() {
      return this.loaded[this.activeId];
    },

    get messages() {
      return this.active ? this.active.messages : [];
    },

    beginOp() {
      pendingOps++;
      this.loading = true;
    },

    endOp() {
      pendingOps = Math.max(0, pendingOps - 1);
      this.loading = pendingOps > 0;
    },

    markBusy(id, delta) {
      if (id == null) return;
      const next = (this.busyMap[id] || 0) + delta;
      if (next > 0) {
        this.busyMap = { ...this.busyMap, [id]: next };
      } else {
        const { [id]: _, ...rest } = this.busyMap;
        this.busyMap = rest;
      }
    },

    isBusy(id) {
      return id != null && (Boolean(this.busyMap[id]) || this.polling.has(id));
    },

    get hasBusy() {
      return this.loading || Object.keys(this.busyMap).length > 0 || this.polling.size > 0;
    },

    get waiting() {
      const busy = this.activeId != null ? this.isBusy(this.activeId) : this.loading;
      return busy && this.messages.at(-1)?.role === "user";
    },

    get canSend() {
      if (this.loading || this.uploading > 0) return false;
      if (this.mode === "chat") return this.input || this.images.length;
      if (this.type === "transcription") return Boolean(this.audio);
      return this.input;
    },

    get placeholder() {
      return { chat: this.webSearch ? "搜索网络并提问" : "输入问题", image: this.images.length ? "描述如何修改参考图" : "描述想要生成的画面", speech: "输入要合成的文本" }[this.type];
    },

    get settingsLabel() {
      return `${this.settings.ratio} · ${this.settings.count} 张`;
    },

    setMode(mode) {
      this.mode = mode;
      this.setType(creationModes.find((item) => item.value === mode).types[0]);
    },

    setType(type) {
      this.type = type;
      this.model = type === "image" ? this.imageModels[0] : "auto";
      this.webSearch = false;
      this.error = "";
      if (this.mode === "voice") this.images = [];
    },

    async select(id) {
      const seq = ++selectionSeq;
      try {
        const conversation = await api(`/api/conversations/${id}`);
        if (this.gone || seq !== selectionSeq || !this.list.some((entry) => entry.id === id)) return;
        this.loaded[id] = conversation;
        this.activeId = id;
        this.error = "";
        this.sideOpen = false;
        this.poll(id);
      } catch (error) {
        if (seq !== selectionSeq) return;
        this.error = error.message;
      }
    },

    newRecord() {
      selectionSeq++;
      this.activeId = null;
      this.error = "";
      this.sideOpen = false;
    },

    async remove(item) {
      if (this.isBusy(item.id)) {
        toast("该记录正在生成中，请稍后再删除", "warning");
        return;
      }
      if (!await confirmDialog({ title: "删除记录", text: `确定删除「${item.title}」吗？`, ok: "删除" })) return;
      if (this.isBusy(item.id)) {
        toast("该记录正在生成中，请稍后再删除", "warning");
        return;
      }
      try {
        await api(`/api/conversations/${item.id}`, { method: "DELETE" });
        this.list = this.list.filter((entry) => entry.id !== item.id);
        delete this.loaded[item.id];
        if (this.activeId === item.id) {
          selectionSeq++;
          this.activeId = null;
        }
      } catch (error) {
        toast(error.message);
      }
    },

    async clearAll() {
      if (this.hasBusy) {
        toast("当前有正在进行的生成任务，请等待完成后再清空", "warning");
        return;
      }
      if (!await confirmDialog({ title: "清空记录", text: "删除全部创作记录，此操作无法撤销。", ok: "全部删除" })) return;
      if (this.hasBusy) return;
      try {
        await api("/api/conversations", { method: "DELETE" });
        selectionSeq++;
        this.list = [];
        this.loaded = {};
        this.activeId = null;
        this.sideOpen = false;
      } catch (error) {
        toast(error.message);
      }
    },

    /** 更新本地记录并同步保存。 */
    async save(id, changes) {
      if (!this.loaded[id]) return;
      Object.assign(this.loaded[id], changes);
      await api(`/api/conversations/${id}`, { method: "PATCH", body: changes });
    },

    /** 有当前记录就一直追加一轮，只有用户点「新建」后（无当前记录）的第一次提交才创建记录；turn 只含本轮用户消息，不带上下文。 */
    async begin(type, model, title, content, extra) {
      const turn = [{ role: "user", content }];
      if (this.active) {
        const messages = [...this.active.messages, ...turn];
        await this.save(this.activeId, { messages });
        return { id: this.activeId, messages, turn };
      }
      const created = await api("/api/conversations", { method: "POST", body: { title: title.slice(0, 30), type, model, messages: turn, extra } });
      selectionSeq++;
      this.loaded[created.id] = created;
      this.list.unshift({ id: created.id, title: created.title, type });
      this.activeId = created.id;
      return { id: created.id, messages: turn, turn };
    },

    rememberPreview(url, blob) {
      if (!isUploadUrl(url)) return url;
      if (this.previews[url]) return this.previews[url];
      const objectUrl = URL.createObjectURL(blob);
      this.previews[url] = objectUrl;
      delete this.missingImages[url];
      return objectUrl;
    },

    loadPreview(url) {
      if (!isUploadUrl(url)) return Promise.resolve(url);
      if (this.previews[url]) return Promise.resolve(this.previews[url]);
      if (this.missingImages[url]) return Promise.resolve("");
      if (pendingPreviews.has(url)) return pendingPreviews.get(url);
      const task = api.blob(url)
        .then((blob) => this.gone ? "" : this.rememberPreview(url, blob))
        .catch(() => {
          if (!this.gone) this.missingImages[url] = true;
          return "";
        })
        .finally(() => pendingPreviews.delete(url));
      pendingPreviews.set(url, task);
      return task;
    },

    imageSrc(url) {
      if (!url) return "";
      if (!isUploadUrl(url)) return url;
      if (this.previews[url]) return this.previews[url];
      if (!this.missingImages[url]) this.loadPreview(url);
      return "";
    },

    imageMissing(url) {
      return Boolean(url && this.missingImages[url]);
    },

    markImageMissing(url) {
      if (url) this.missingImages[url] = true;
    },

    async normalizeReference(url, name) {
      const filename = name || "image.png";
      if (!url) throw new Error("参考图地址为空");
      if (url.startsWith("data:")) {
        const file = await urlToFile(url, filename);
        const uploaded = await uploadImage(file);
        this.rememberPreview(uploaded.url, file);
        return { id: uid(), name: filename, url: uploaded.url };
      }
      if (isUploadUrl(url)) {
        const preview = await this.loadPreview(url);
        if (!preview) throw new Error("参考图已过期或不存在");
        return { id: uid(), name: filename, url };
      }
      return { id: uid(), name: filename, url };
    },

    async addImages(files) {
      const picked = [...files];
      if (!picked.length) return;
      this.error = "";
      this.uploading++;
      try {
        const images = await Promise.all(picked.map(async (file) => {
          const filename = file.name || "image.png";
          if (!file.type.startsWith("image/")) throw new Error(`${filename} 不是图片文件`);
          if (file.size > 10 * 1024 * 1024) throw new Error(`${filename} 超过 10MB`);
          const uploaded = await uploadImage(file);
          this.rememberPreview(uploaded.url, file);
          return { id: uid(), name: filename, url: uploaded.url };
        }));
        this.images.push(...images);
      } catch (error) {
        this.error = error.message;
      } finally {
        this.uploading--;
      }
    },

    paste(event) {
      if (this.mode === "voice" || !event.clipboardData.files.length) return;
      event.preventDefault();
      this.addImages(event.clipboardData.files);
    },

    send() {
      if (!this.canSend) return;
      if (this.mode === "image") return this.runImageTurn(this.input, this.model, this.settings, this.images);
      if (this.type === "speech") return this.sendSpeech();
      if (this.type === "transcription") return this.sendTranscription();
      return this.sendChat();
    },

    async sendChat() {
      const extra = { web_search: this.webSearch, reasoning_effort: this.effort };
      const body = { model: this.model, stream: true, ...(this.effort && { reasoning: { effort: this.effort } }), ...(this.webSearch && { tools: [{ type: "web_search" }] }) };
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base, turn, output = "";
      try {
        ({ id, messages: base, turn } = await this.begin("chat", this.model, this.input || "图片提问", userContent(this.input, this.images), extra));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.input = "";
        this.images = [];
        await api.stream("/v1/responses", { ...body, input: turn }, (event) => {
          if (event.type !== "response.output_text.delta") return;
          output += event.delta;
          if (this.loaded[id]) this.loaded[id].messages = [...base, { role: "assistant", content: output }];
        });
        await this.save(id, { messages: [...base, { role: "assistant", content: output }] });
      } catch (error) {
        this.error = error.message;
        if (id && !output) await this.save(id, { messages: [...base, { role: "assistant", content: error.message }] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    async sendSpeech() {
      const { input, voice, format } = this;
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base;
      try {
        ({ id, messages: base } = await this.begin("speech", voice, input, input, { voice, format }));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.input = "";
        const blob = await api.blob("/v1/audio/speech", { method: "POST", body: { input, voice, response_format: format } });
        await this.save(id, { messages: [...base, { role: "assistant", content: [{ type: "audio", url: await readDataUrl(blob), format }] }] });
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, { role: "assistant", content: `合成失败：${error.message}` }] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    async sendTranscription() {
      const file = this.audio;
      const form = new FormData();
      form.append("file", file);
      form.append("model", "gpt-transcribe");
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base;
      try {
        ({ id, messages: base } = await this.begin("transcription", "gpt-transcribe", file.name, [{ type: "audio_file", name: file.name, size: file.size }], {}));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.audio = null;
        const { text } = await api("/v1/audio/transcriptions", { method: "POST", body: form });
        await this.save(id, { messages: [...base, { role: "assistant", content: text }] });
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, { role: "assistant", content: `转写失败：${error.message}` }] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    pickAudio(event) {
      this.audio = event.target.files[0];
      this.error = "";
      event.target.value = "";
    },

    async startRecording() {
      this.error = "";
      try {
        const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
        const chunks = [];
        recorder = new MediaRecorder(stream);
        recorder.ondataavailable = (event) => chunks.push(event.data);
        recorder.onstop = () => {
          stream.getTracks().forEach((track) => track.stop());
          const blob = new Blob(chunks, { type: recorder.mimeType });
          this.audio = new File([blob], `录音-${dayjs().format("MMDD-HHmmss")}.webm`, { type: blob.type });
          this.recording = false;
        };
        recorder.start();
        this.recording = true;
      } catch (error) {
        this.error = error.message;
      }
    },

    stopRecording() {
      recorder.stop();
    },

    async submitImage(prompt, model, settings, refs, historyId, turnId) {
      if (!refs.length) return api("/api/tasks/image-generation", { method: "POST", body: { prompt, history_id: historyId, turn_id: turnId, model, size: sizeOf(settings), n: 1 } });
      return api("/api/tasks/image-edit", {
        method: "POST",
        body: {
          prompt,
          ...(historyId && { history_id: historyId }),
          ...(turnId && { turn_id: turnId }),
          model,
          size: sizeOf(settings),
          n: 1,
          images: refs.map((image) => ({ url: image.url, filename: image.name })),
        },
      });
    },

    async runImageTurn(prompt, model, settings, refs) {
      const turn = { prompt, model, settings: { ...settings }, references: refs.map(({ id, name, url }) => ({ id, name, url })) };
      const extra = { image_settings: turn.settings };
      let busyId = this.active ? this.activeId : null;
      this.beginOp();
      this.markBusy(busyId, 1);
      this.error = "";
      let id, base, parts = [];
      const assistant = (content) => ({ role: "assistant", content, image_turn: turn });
      try {
        ({ id, messages: base } = await this.begin("image", model, prompt, userContent(prompt, refs), extra));
        if (busyId == null) {
          busyId = id;
          this.markBusy(busyId, 1);
        }
        this.input = "";
        this.images = [];
        const first = await this.submitImage(prompt, model, settings, refs);
        const tasks = [first, ...await Promise.all(Array.from({ length: settings.count - 1 }, () => this.submitImage(prompt, model, settings, refs, first.history_id || first.id, first.turn_id || first.id)))];
        const ids = tasks.map((task) => String(task.id));
        parts = tasks.map((task, index) => imagePart(task, index + 1, tasks.length, settings.ratio));
        await this.save(id, { messages: [...base, assistant(parts)], extra: { ...extra, image_task_ids: ids } });
        await this.poll(id);
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, assistant(parts.length ? parts.map((part) => running(part) ? { ...part, status: "error", error: error.message } : part) : `生成失败：${error.message}`)] }).catch(() => {});
      } finally {
        this.markBusy(busyId, -1);
        this.endOp();
      }
    },

    /** 轮询会话里未结束的生图任务直到全部结束；离开页面时停止，回到会话后由 select 接着轮询。 */
    async poll(id) {
      if (this.polling.has(id)) return;
      this.polling.add(id);
      this.markBusy(id, 1);
      try {
        while (!this.gone) {
          const current = this.loaded[id];
          if (!current) break;
          const ids = current.messages.flatMap((message) => this.parts(message, "image_task")).filter(running).map((part) => part.task_id);
          if (!ids.length) break;
          await sleep(2000);
          if (this.gone || !this.loaded[id]) break;
          const found = new Map((await api(`/api/tasks?ids=${ids}`)).items.map((task) => [String(task.id), task]));
          const latest = this.loaded[id];
          if (this.gone || !latest) break;
          const messages = latest.messages.map((message) => this.parts(message, "image_task").some((part) => found.has(part.task_id)) ? { ...message, content: message.content.map((part) => found.has(part.task_id) ? imagePart(found.get(part.task_id), part.index, part.total, part.ratio) : part) } : message);
          await this.save(id, { messages });
        }
        this.loadQuota();
      } catch (error) {
        this.error = error.message;
      } finally {
        this.polling.delete(id);
        this.markBusy(id, -1);
      }
    },

    async retryTask(messageIndex, failed, turn, resume = false) {
      const id = this.activeId;
      if (id == null || !this.loaded[id] || retrying.has(failed.task_id)) return;
      retrying.add(failed.task_id);
      this.beginOp();
      this.markBusy(id, 1);
      this.error = "";
      const replace = (taskId, part) => {
        const record = this.loaded[id];
        if (!record) return Promise.resolve();
        return this.save(id, { messages: record.messages.map((message, index) => index === messageIndex ? { ...message, content: message.content.map((item) => item.task_id === taskId ? part : item) } : message) });
      };
      try {
        let task;
        if (resume) {
          try {
            task = await api(`/api/tasks/${encodeURIComponent(failed.task_id)}/resume-poll`, { method: "POST" });
          } catch (error) {
            // Another tab may have claimed or completed the same task.
            this.error = error.message;
            task = (await api(`/api/tasks?ids=${failed.task_id}`)).items[0];
            if (!task) return;
          }
        } else {
          const previous = (await api(`/api/tasks?ids=${failed.task_id}`)).items[0];
          task = await this.submitImage(turn.prompt, turn.model, turn.settings, turn.references || [], previous?.history_id || previous?.id, previous?.turn_id || previous?.id);
        }
        await replace(failed.task_id, imagePart(task, failed.index, failed.total, failed.ratio));
        await this.poll(id);
      } catch (error) {
        this.error = error.message;
      } finally {
        retrying.delete(failed.task_id);
        this.markBusy(id, -1);
        this.endOp();
      }
    },

    /** 把图片记录的提示词、参考图和设置放回输入框。 */
    async reuseTurn(turn) {
      this.error = "";
      this.setMode("image");
      this.input = turn.prompt;
      this.model = turn.model;
      this.settings = { ...turn.settings };
      const refs = turn.references || [];
      if (!refs.length) {
        this.images = [];
        return;
      }
      this.uploading++;
      try {
        const results = await Promise.allSettled(refs.map((ref) => this.normalizeReference(ref.url, ref.name)));
        this.images = results.filter((item) => item.status === "fulfilled").map((item) => item.value);
        const failed = results.filter((item) => item.status === "rejected");
        if (failed.length) {
          this.error = failed.length === refs.length ? failed[0].reason.message : "部分参考图已过期或无法读取，已跳过";
        }
      } finally {
        this.uploading--;
      }
    },

    async addToEdit(url, name, turn) {
      this.error = "";
      if (this.mode === "voice" || turn) this.setMode("image");
      if (turn) {
        this.model = turn.model;
        this.settings = { ...turn.settings };
      }
      this.uploading++;
      try {
        this.images.push(await this.normalizeReference(url, name));
      } catch (error) {
        this.error = error.message;
      } finally {
        this.uploading--;
      }
    },

    openMessageImages(message, imageIndex) {
      const parts = this.parts(message, "image_url");
      const target = parts[imageIndex]?.image_url?.url;
      const items = parts
        .map((item) => item.image_url?.url)
        .filter((url) => url && !this.imageMissing(url))
        .map((url) => ({ url, src: this.imageSrc(url) }))
        .filter((item) => item.src);
      if (!items.length) return;
      const targetIndex = Math.max(0, items.findIndex((item) => item.url === target));
      lightbox(items.map(({ src }) => ({ src })), targetIndex);
    },

    setRatio(ratio) {
      this.settings.ratio = ratio;
    },

    text: (message) => typeof message.content === "string" ? message.content : message.content.filter((part) => part.type === "text").map((part) => part.text).join(""),
    parts: (message, type) => Array.isArray(message.content) ? message.content.filter((part) => part.type === type) : [],

    openImage(message, part) {
      const done = this.parts(message, "image_task").filter((item) => item.url);
      const prompt = message.image_turn?.prompt || "";
      lightbox(done.map((item) => ({ src: item.url, prompt })), done.indexOf(part));
    },

    turnMeta(turn) {
      const { ratio, count } = turn.settings;
      return `${turn.model} · ${ratio} · ${count} 张`;
    },

    taskMeta(part) {
      if (part.status === "partial") return "部分成功";
      if (part.status === "success") return `${(part.duration_ms / 1000).toFixed(1)}s`;
      if (part.status === "running") return `${part.elapsed_seconds.toFixed(1)}s`;
      return part.status === "error" ? "生成失败" : "等待中";
    },

    lightbox,

    /** 停留在底部时跟随新内容滚动，切换记录后直接定位到底部。 */
    follow(el) {
      const changed = this.activeId !== followed;
      followed = this.activeId;
      if (!this.messages.length) return;
      if (changed || el.scrollHeight - el.scrollTop - el.clientHeight < 120) this.$nextTick(() => el.scrollTop = el.scrollHeight);
    },
  };
});

/* ---------- 页面：accounts ---------- */
/** 远程来源：key 为列表字段，items 为远程账号路径与字段，body 为导入时的请求字段。 */
const SOURCES = {
  cpa: { key: "pools", path: "/api/cpa/pools", items: "files", body: "names" },
  sub2api: { key: "servers", path: "/api/sub2api/servers", items: "accounts", body: "account_ids" },
};

const JOB_STATUS = { pending: ["排队中", "badge-info"], running: ["导入中", "badge-info"], completed: ["已完成", "badge-success"], failed: ["失败", "badge-error"] };

const importText = (data) => `新增 ${data.added} 个，跳过 ${data.skipped} 个${data.errors.length ? `，失败 ${data.errors.length} 个：${data.errors[0].error}` : ""}`;

const accountOf = (raw) => raw.access_token || raw.accessToken ? { ...raw, access_token: raw.access_token || raw.accessToken, accessToken: undefined } : null;

const isAccountNotFoundError = (error) => error?.status === 404 || /账号不存在/.test(error?.message || "");

Alpine.data("accounts", () => {
  const timers = {};
  let loadSeq = 0;
  let accountRefreshTimer, accountsLoading = false;
  let gone = false;
  let lastLoadedAt = 0;
  let lastAutoRefreshAt = 0;
  let onVisibilityChange = null;
  let onWindowFocus = null;
  let actionMenuEl = null;
  let actionMenuTrigger = null;
  let onActionMenuViewportChange = null;
  let skipActionMenuToggleKey = "";
  let skipActionMenuToggleAt = 0;

  return {
    tab: "accounts",
    statuses: { 正常: "badge-success", 限流: "badge-warning", 生图冷却: "badge-warning", 上传冷却: "badge-warning", 达日上限: "badge-warning", 异常: "badge-error", 禁用: "badge-neutral" },
    filterStatuses: ["正常", "限流", "生图冷却", "上传冷却", "达日上限", "异常", "禁用"],
    editStatuses: ["正常", "异常", "禁用"],
    jobStatus: JOB_STATUS,

    summary: null,
    items: [],
    types: [],
    total: 0,
    page: 1,
    size: 10,
    query: "",
    type: "",
    status: "",
    loading: true,
    selected: [],
    busy: "",
    models: { open: false, loading: false, items: [] },
    detail: null,
    detailTab: "info",
    actionMenuKey: "",
    actionMenuFallback: null,
    rowActionBusy: {},
    memoryStates: {},
    batch: { open: false, action: "", title: "", running: false, total: 0, done: 0, succeeded: 0, failed: 0, rows: [] },
    edit: { open: false, account: null, status: "", proxy: "", saving: false, testing: false },
    imp: { open: false, method: "menu", tokens: "", session: "", codex: "", email: "", oauth: null, callback: "", starting: false, submitting: false },

    pools: null,
    servers: null,
    syncing: "",
    poolForm: { open: false },
    serverForm: { open: false },
    browser: { open: false, kind: "cpa", source: null, rows: [], selected: [], query: "", page: 1, size: 50, starting: false },

    init() {
      this.loadAccounts();
      accountRefreshTimer = setInterval(() => this.triggerForegroundRefresh("timer"), 15000);
      this.$watch("tab", (tab) => {
        this.closeActionMenu();
        tab === "accounts" ? this.loadAccounts() : this.loadSources(tab);
      });
      this.$watch("query", () => this.reload());
      this.$watch("type", () => this.reload());
      this.$watch("status", () => this.reload());

      onVisibilityChange = () => {
        if (document.hidden) return;
        this.triggerForegroundRefresh("visibility");
      };
      onWindowFocus = () => {
        this.triggerForegroundRefresh("focus");
      };
      onActionMenuViewportChange = (event) => {
        if (!actionMenuEl || !isPopoverOpen(actionMenuEl)) return;
        const scrollTarget = event?.type === "scroll" ? event.target : null;
        if (scrollTarget && (scrollTarget === actionMenuEl || (scrollTarget instanceof Node && actionMenuEl.contains(scrollTarget)))) return;
        if (!actionMenuTrigger || !actionMenuTrigger.isConnected) {
          this.closeActionMenu();
          return;
        }
        const rect = actionMenuTrigger.getBoundingClientRect();
        const clip = actionMenuTrigger.closest(".table-wrap") || actionMenuTrigger.closest(".main");
        const clipRect = clip ? clip.getBoundingClientRect() : null;
        const topBound = Math.max(0, clipRect ? clipRect.top : 0);
        const bottomBound = Math.min(innerHeight, clipRect ? clipRect.bottom : innerHeight);
        const leftBound = Math.max(0, clipRect ? clipRect.left : 0);
        const rightBound = Math.min(innerWidth, clipRect ? clipRect.right : innerWidth);
        const visible = (rect.width > 0 || rect.height > 0)
          && rect.bottom > topBound && rect.top < bottomBound
          && rect.right > leftBound && rect.left < rightBound;
        if (!visible) this.closeActionMenu();
        else this.positionActionMenu();
      };
      document.addEventListener("visibilitychange", onVisibilityChange);
      window.addEventListener("focus", onWindowFocus);
      document.addEventListener("scroll", onActionMenuViewportChange, true);
      window.addEventListener("resize", onActionMenuViewportChange);
    },

    destroy() {
      gone = true;
      clearInterval(accountRefreshTimer);
      this.closeActionMenu();
      Object.values(timers).forEach(clearTimeout);
      if (onVisibilityChange) {
        document.removeEventListener("visibilitychange", onVisibilityChange);
        onVisibilityChange = null;
      }
      if (onWindowFocus) {
        window.removeEventListener("focus", onWindowFocus);
        onWindowFocus = null;
      }
      if (onActionMenuViewportChange) {
        document.removeEventListener("scroll", onActionMenuViewportChange, true);
        window.removeEventListener("resize", onActionMenuViewportChange);
        onActionMenuViewportChange = null;
      }
      actionMenuEl = null;
    },

    canAutoRefresh() {
      return !gone
        && !accountsLoading
        && !document.hidden
        && this.tab === "accounts"
        && !this.loading
        && !this.busy
        && !this.hasRowActionBusy
        && !this.actionMenuKey
        && !this.batch.running
        && !this.edit.open
        && !this.edit.saving
        && !this.imp.open
        && !this.imp.submitting
        && !this.poolForm.open
        && !this.serverForm.open
        && !this.browser.open
        && !Alpine.store("confirm").open;
    },

    triggerForegroundRefresh(source) {
      if (!this.canAutoRefresh()) return;
      const now = Date.now();
      if (source === "focus") {
        if (now - lastAutoRefreshAt < 2000 || now - lastLoadedAt < 2000) return;
      } else if (now - lastAutoRefreshAt < 500) {
        return;
      }
      lastAutoRefreshAt = now;
      this.loadAccounts({ silent: true, keepSelection: true });
    },

    sameAccount(a, b) {
      if (!a || !b) return false;
      if (a.access_token && b.access_token && a.access_token === b.access_token) return true;
      if (a.email && b.email && a.email === b.email) return true;
      return false;
    },

    findAccount(items, target) {
      if (!Array.isArray(items) || !target) return null;
      return items.find((item) => this.sameAccount(item, target)) || null;
    },

    closeModalsForAccount(account) {
      if (!account) return;
      if (this.actionMenuAccount && this.sameAccount(this.actionMenuAccount, account)) {
        this.closeActionMenu();
      }
      if (this.detail && this.sameAccount(this.detail, account)) {
        this.detail = null;
      }
      if (this.edit.open && this.edit.account && this.sameAccount(this.edit.account, account)) {
        this.edit.open = false;
        this.edit.account = null;
      }
    },

    /* ---------- 账号 ---------- */
    async loadAccounts({ silent = false, keepSelection = false } = {}) {
      const seq = ++loadSeq;
      accountsLoading = true;
      if (!silent) this.loading = true;
      const params = new URLSearchParams({ page: this.page, page_size: this.size, query: this.query, type: this.type, status: this.status });
      try {
        let [summary, data] = await Promise.all([api("/api/accounts/summary"), api(`/api/accounts?${params}`)]);
        if (gone || seq !== loadSeq) return;

        if (data.total === 0 && this.page > 1) {
          this.page = 1;
        } else if (this.page > 1 && data.items.length === 0 && data.total > 0) {
          this.page = Math.max(1, Math.ceil(data.total / this.size));
          const fallbackParams = new URLSearchParams({ page: this.page, page_size: this.size, query: this.query, type: this.type, status: this.status });
          data = await api(`/api/accounts?${fallbackParams}`);
          if (gone || seq !== loadSeq) return;
        }

        let nextSelected = [];
        if (keepSelection && this.selected.length) {
          const prevByToken = new Map(this.items.map((item) => [item.access_token, item]));
          const currentTokens = new Set(data.items.map((item) => item.access_token));
          const currentByEmail = new Map(data.items.filter((item) => item.email).map((item) => [item.email, item]));
          for (const token of this.selected) {
            if (currentTokens.has(token)) {
              if (!nextSelected.includes(token)) nextSelected.push(token);
            } else {
              const prev = prevByToken.get(token);
              const rotated = prev?.email ? currentByEmail.get(prev.email) : null;
              if (rotated && !nextSelected.includes(rotated.access_token)) {
                nextSelected.push(rotated.access_token);
              }
            }
          }
        }

        Object.assign(this, { summary, items: data.items, types: data.types, total: data.total, selected: nextSelected });
        lastLoadedAt = Date.now();

        if (this.batch.rows.length) {
          for (const row of this.batch.rows) {
            const matched = this.findAccount(data.items, row.account);
            if (matched) row.account = matched;
          }
        }

        const openTargets = [];
        if (this.detail) openTargets.push({ kind: "detail", account: this.detail });
        if (this.edit.open && this.edit.account) openTargets.push({ kind: "edit", account: this.edit.account });

        const missingTargets = [];
        for (const target of openTargets) {
          const matched = this.findAccount(data.items, target.account);
          if (matched) {
            if (target.kind === "detail") this.detail = matched;
            else if (this.edit.open) this.edit.account = matched;
          } else {
            missingTargets.push(target);
          }
        }

        if (missingTargets.length) {
          const noFilter = !this.query && !this.type && !this.status;
          const hasCompletePool = summary.total === 0 || (noFilter && data.items.length >= data.total);
          if (hasCompletePool) {
            for (const target of missingTargets) this.closeModalsForAccount(target.account);
          } else {
            const verifiedByEmail = new Map();
            for (const target of missingTargets) {
              const email = target.account?.email;
              if (!email) continue;
              if (!verifiedByEmail.has(email)) {
                try {
                  const lookupParams = new URLSearchParams({ page: 1, page_size: 20, query: email, type: "", status: "" });
                  const lookup = await api(`/api/accounts?${lookupParams}`);
                  if (gone || seq !== loadSeq) return;
                  verifiedByEmail.set(email, lookup);
                } catch {
                  verifiedByEmail.set(email, null);
                }
              }
              const lookup = verifiedByEmail.get(email);
              if (!lookup) continue;
              const matched = this.findAccount(lookup.items, target.account);
              if (matched) {
                if (target.kind === "detail" && this.detail && this.sameAccount(this.detail, target.account)) {
                  this.detail = matched;
                } else if (target.kind === "edit" && this.edit.open && this.edit.account && this.sameAccount(this.edit.account, target.account)) {
                  this.edit.account = matched;
                }
              } else if (lookup.total <= lookup.items.length) {
                this.closeModalsForAccount(target.account);
              }
            }
          }
        }
      } catch (error) {
        if (!gone && seq === loadSeq && !silent) toast(error.message);
      } finally {
        if (!gone && seq === loadSeq) {
          accountsLoading = false;
          this.loading = false;
        }
      }
    },

    reload() {
      this.closeActionMenu();
      this.page = 1;
      this.loadAccounts();
    },

    get metrics() {
      const { total, active, limited, abnormal, disabled, inflight, today_images = 0, daily_limit = 0 } = this.summary;
      return [
        { label: "账号总数", icon: "users-round", value: total, meta: `禁用 ${disabled}` },
        { label: "可用账号", icon: "circle-check", value: active, meta: `冷却/受限 ${limited} · 异常 ${abnormal}` },
        { label: "今日生图", icon: "coins", value: today_images, meta: daily_limit > 0 ? `单号软上限 ${daily_limit} 张/日` : "不限张数 · 动态冷却" },
        { label: "进行中", icon: "activity", value: inflight, meta: "正在生成的图片" },
      ];
    },

    get allSelected() {
      return this.items.length > 0 && this.selected.length === this.items.length;
    },

    resetText(value) {
      if (!value) return "—";
      const seconds = dayjs(value).diff(dayjs(), "second");
      if (seconds <= 0) return "已恢复";
      const pad = (number) => String(number).padStart(2, "0");
      return `${Math.floor(seconds / 3600)}h:${pad(Math.floor(seconds % 3600 / 60))}m`;
    },

    mask: (value) => `${value.slice(0, 28)}…${value.slice(-14)}`,

    async remove(tokens, title) {
      const targetTokens = [...tokens];
      if (!targetTokens.length) return;
      if (!await confirmDialog({ title, text: "删除后无法恢复。", ok: "删除" })) return;
      const targetAccounts = targetTokens.map((token) => this.items.find((item) => item.access_token === token) || { access_token: token });
      this.busy = "delete";
      try {
        await api("/api/accounts", { method: "DELETE", body: { tokens: targetTokens } });
        targetAccounts.forEach((account) => this.closeModalsForAccount(account));
      } catch (error) {
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true });
        } finally {
          this.busy = "";
        }
      }
    },

    async removeAbnormal() {
      if (this.busy || !this.summary?.abnormal) return;
      if (!await confirmDialog({ title: "移除异常账号", text: `将移除整个号池中状态为异常的账号（当前 ${this.summary.abnormal} 个），此操作无法撤销。`, ok: "移除" })) return;
      this.busy = "delete";
      try {
        const { removed } = await api("/api/accounts/abnormal", { method: "DELETE" });
        this.page = 1;
        await this.loadAccounts();
        toast(`已移除 ${removed} 个异常账号`, "info");
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    async queryAll() {
      this.busy = "quota";
      try {
        const data = await api("/api/accounts/quota", { method: "POST" });
        if (data.errors?.length) {
          toast(`${data.queried} 个账号已更新，${data.errors.length} 个失败：${data.errors[0].error}`);
        } else {
          toast(data.queried ? `已刷新全部 ${data.queried} 个账号` : "没有可刷新的账号", data.queried ? "success" : "info");
        }
      } catch (error) {
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true });
        } finally {
          this.busy = "";
        }
      }
    },

    hasCooldown(account) {
      return Boolean(account && (account.image_cooldown_until || account.upload_cooldown_until));
    },

    dailyText(account) {
      if (!account) return "—";
      const used = Math.max(0, account.daily_image_count || 0);
      return account.daily_image_limit > 0 ? `${used} / ${account.daily_image_limit}` : `${used} 张`;
    },

    balanceText(account) {
      if (!account?.quota_checked_at) return "额度未知";
      return `${account.quota_state} · 上游 ${fmtNumber(account.quota)} · 本地剩余 ${fmtNumber(account.remaining)}`;
    },

    cooldownText(account) {
      if (!account) return "";
      const parts = [];
      if (account.image_cooldown_until) parts.push(`生图 ${this.resetText(account.image_cooldown_until)}`);
      if (account.upload_cooldown_until) parts.push(`上传 ${this.resetText(account.upload_cooldown_until)}`);
      return parts.join(" · ");
    },

    cooldownTip(account) {
      if (!account) return "";
      const lines = [];
      if (account.image_cooldown_until) lines.push(`生图冷却至 ${fmtTime(account.image_cooldown_until)}`);
      if (account.upload_cooldown_until) lines.push(`上传冷却至 ${fmtTime(account.upload_cooldown_until)}`);
      if (account.cooldown_reason) lines.push(account.cooldown_reason);
      return lines.join("；");
    },

    async clearCooldown(account) {
      if (!account) return;
      this.busy = account.access_token;
      try {
        const data = await api("/api/accounts/cooldown/clear", { method: "POST", body: { access_token: account.access_token } });
        this.syncAccountItem(account.access_token, data.item);
        toast("已解除该账号冷却", "info");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.busy = "";
        }
      }
    },

    async refreshQuota(account) {
      if (!account) return;
      this.busy = account.access_token;
      try {
        const data = await api("/api/accounts/quota/refresh", { method: "POST", body: { access_token: account.access_token } });
        const item = data.item || account;
        this.syncAccountItem(account.access_token, data.item);
        const status = item.effective_status || item.status || "";
        const summary = [status, item.type, this.balanceText(item)].filter(Boolean).join(" · ");
        toast(summary ? `已刷新：${summary}` : "已刷新账号状态与套餐", "success");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.busy = "";
        }
      }
    },

    accountKey(account) {
      return account?.email || account?.access_token || "";
    },

    get actionMenuAccount() {
      if (!this.actionMenuKey) return null;
      return this.items.find((item) => this.accountKey(item) === this.actionMenuKey) || this.actionMenuFallback;
    },

    get hasRowActionBusy() {
      return Object.keys(this.rowActionBusy).length > 0;
    },

    isActionMenuOpen(account) {
      const key = this.accountKey(account);
      return Boolean(key && this.actionMenuKey === key);
    },

    isRowActionBusy(account) {
      const key = this.accountKey(account);
      return Boolean(key && this.rowActionBusy[key]);
    },

    rowActionBusyText(account) {
      const action = this.rowActionBusy[this.accountKey(account)];
      return {
        "memory-query": "正在查询记忆…",
        "memory-on": "正在开启记忆…",
        "memory-off": "正在关闭记忆…",
        "clear-conversations": "正在清空聊天记录…",
      }[action] || "正在执行…";
    },

    setRowActionBusy(key, action) {
      if (!key) return;
      this.rowActionBusy = { ...this.rowActionBusy, [key]: action };
    },

    clearRowActionBusy(key) {
      if (!key || !this.rowActionBusy[key]) return;
      const next = { ...this.rowActionBusy };
      delete next[key];
      this.rowActionBusy = next;
    },

    registerActionMenu(el) {
      if (!el || actionMenuEl === el) return;
      actionMenuEl = el;
      bindPopover(el, null, null, 220, { align: "right", minWidth: false });
      el.addEventListener("toggle", (event) => {
        if (event.newState === "closed" && !isPopoverOpen(el)) {
          this.actionMenuKey = "";
          this.actionMenuFallback = null;
          actionMenuTrigger = null;
        }
      });
    },

    positionActionMenu() {
      if (!actionMenuEl || !actionMenuTrigger || !isPopoverOpen(actionMenuEl)) return;
      anchor(actionMenuTrigger, actionMenuEl, 220, { align: "right", minWidth: false });
    },

    closeActionMenu() {
      if (actionMenuEl && isPopoverOpen(actionMenuEl)) {
        try {
          actionMenuEl.hidePopover();
        } catch {}
      }
      this.actionMenuKey = "";
      this.actionMenuFallback = null;
      actionMenuTrigger = null;
    },

    prepareActionMenuToggle(account) {
      const key = this.accountKey(account);
      if (key && this.isActionMenuOpen(account)) {
        skipActionMenuToggleKey = key;
        skipActionMenuToggleAt = Date.now();
      } else {
        skipActionMenuToggleKey = "";
        skipActionMenuToggleAt = 0;
      }
    },

    toggleActionMenu(account, trigger) {
      const key = this.accountKey(account);
      if (!key || !actionMenuEl || !trigger) return;
      if (skipActionMenuToggleKey === key && Date.now() - skipActionMenuToggleAt < 500) {
        skipActionMenuToggleKey = "";
        skipActionMenuToggleAt = 0;
        this.closeActionMenu();
        return;
      }
      skipActionMenuToggleKey = "";
      skipActionMenuToggleAt = 0;
      if (this.isActionMenuOpen(account) && isPopoverOpen(actionMenuEl)) {
        this.closeActionMenu();
        return;
      }
      this.actionMenuKey = key;
      this.actionMenuFallback = account;
      actionMenuTrigger = trigger;
      updatePopoverTrigger(actionMenuEl, trigger);
      if (!isPopoverOpen(actionMenuEl)) {
        actionMenuEl.showPopover();
      }
      this.positionActionMenu();
      this.$nextTick(() => this.positionActionMenu());
    },

    async runRowAction(action) {
      const account = this.actionMenuAccount;
      this.closeActionMenu();
      if (!account) return;
      if (action === "memory-query") return this.queryAccountMemory(account);
      if (action === "memory-on") return this.toggleAccountMemory(account, true);
      if (action === "memory-off") return this.toggleAccountMemory(account, false);
      if (action === "clear-conversations") return this.clearAccountConversations(account);
    },

    memoryState(account) {
      return this.memoryStates[this.accountKey(account)] || null;
    },

    setMemoryState(account, patch) {
      const key = this.accountKey(account);
      if (!key) return;
      const prev = this.memoryStates[key] || { enabled: null, optedOut: null, checkedAt: "", error: "" };
      this.memoryStates = { ...this.memoryStates, [key]: { ...prev, ...patch } };
    },

    memoryBadgeText(account) {
      const state = this.memoryState(account);
      if (!state || state.enabled == null) return "未查询";
      return state.enabled ? "已开启" : "已关闭";
    },

    memoryBadgeClass(account) {
      const state = this.memoryState(account);
      if (!state || state.enabled == null) return "badge-neutral";
      return state.enabled ? "badge-success" : "badge-neutral";
    },

    syncAccountItem(oldToken, nextItem) {
      if (!nextItem) return;
      const idx = this.items.findIndex((item) => item.access_token === oldToken || (nextItem.email && item.email === nextItem.email));
      if (idx >= 0) this.items.splice(idx, 1, nextItem);
      if (this.detail && (this.detail.access_token === oldToken || (nextItem.email && this.detail.email === nextItem.email))) this.detail = nextItem;
      if (this.edit.open && this.edit.account && (this.edit.account.access_token === oldToken || (nextItem.email && this.edit.account.email === nextItem.email))) this.edit.account = nextItem;
      if (oldToken && nextItem.access_token && oldToken !== nextItem.access_token) {
        this.selected = this.selected.map((token) => token === oldToken ? nextItem.access_token : token);
      }
    },

    async queryAccountMemory(account) {
      if (!account || this.isRowActionBusy(account)) return;
      const busyKey = this.accountKey(account);
      this.setRowActionBusy(busyKey, "memory-query");
      try {
        const data = await api("/api/accounts/memory/query", { method: "POST", body: { access_token: account.access_token } });
        this.syncAccountItem(account.access_token, data.item);
        this.setMemoryState(data.item || account, {
          enabled: Boolean(data.memory_enabled),
          optedOut: typeof data.memory_opted_out === "boolean" ? data.memory_opted_out : null,
          checkedAt: new Date().toISOString(),
          error: "",
        });
        toast(data.memory_enabled ? "记忆状态：已开启" : "记忆状态：已关闭", "info");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        else this.setMemoryState(account, { error: error.message });
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.clearRowActionBusy(busyKey);
        }
      }
    },

    async toggleAccountMemory(account, enabled) {
      if (!account || this.isRowActionBusy(account)) return;
      const busyKey = this.accountKey(account);
      this.setRowActionBusy(busyKey, enabled ? "memory-on" : "memory-off");
      try {
        const data = await api("/api/accounts/memory/update", { method: "POST", body: { access_token: account.access_token, enabled } });
        this.syncAccountItem(account.access_token, data.item);
        this.setMemoryState(data.item || account, {
          enabled: Boolean(data.memory_enabled),
          optedOut: typeof data.memory_opted_out === "boolean" ? data.memory_opted_out : null,
          checkedAt: new Date().toISOString(),
          error: "",
        });
        toast(data.memory_enabled ? "已开启该账号的记忆功能" : "已关闭该账号的记忆功能", "success");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        else this.setMemoryState(account, { error: error.message });
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.clearRowActionBusy(busyKey);
        }
      }
    },

    async clearAccountConversations(account) {
      if (!account || this.isRowActionBusy(account)) return;
      const name = account.email || "当前账号";
      if (!await confirmDialog({ title: "清空聊天记录", text: `将清空「${name}」在官网的全部历史聊天记录，清空后无法恢复。`, ok: "确认清空" })) return;
      const busyKey = this.accountKey(account);
      this.setRowActionBusy(busyKey, "clear-conversations");
      try {
        const data = await api("/api/accounts/conversations/clear", { method: "POST", body: { access_token: account.access_token } });
        this.syncAccountItem(account.access_token, data.item);
        toast("已清空该账号的全部聊天记录", "success");
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.clearRowActionBusy(busyKey);
        }
      }
    },

    get batchProgress() {
      return this.batch.total ? Math.round(this.batch.done / this.batch.total * 100) : 0;
    },

    get batchStatusText() {
      if (this.batch.running) return "执行中";
      if (!this.batch.failed) return "已完成";
      return this.batch.succeeded ? "部分失败" : "全部失败";
    },

    get batchStatusClass() {
      if (this.batch.running) return "badge-info";
      if (!this.batch.failed) return "badge-success";
      return this.batch.succeeded ? "badge-warning" : "badge-error";
    },

    get batchProgressClass() {
      if (!this.batch.failed) return "progress-neutral";
      return this.batch.succeeded ? "progress-warning" : "progress-error";
    },

    batchRowStatusText(status) {
      return { pending: "等待中", running: "处理中", success: "成功", error: "失败" }[status] || "等待中";
    },

    batchRowBadgeClass(status) {
      return { pending: "badge-neutral", running: "badge-info", success: "badge-success", error: "badge-error" }[status] || "badge-neutral";
    },

    selectedAccounts() {
      const byToken = new Map(this.items.map((item) => [item.access_token, item]));
      return this.selected.map((token) => byToken.get(token) || { access_token: token, email: "" });
    },

    async runBatchMemory(enabled) {
      const accounts = this.selectedAccounts();
      if (!accounts.length) return;
      await this.executeBatchRows(enabled ? "memory_on" : "memory_off", enabled ? "批量开启记忆" : "批量关闭记忆", accounts);
    },

    async runBatchClearConversations() {
      const accounts = this.selectedAccounts();
      if (!accounts.length) return;
      if (!await confirmDialog({ title: "批量清空聊天记录", text: `将清空所选 ${accounts.length} 个账号在官网的全部历史聊天记录，清空后无法恢复。`, ok: "确认清空" })) return;
      await this.executeBatchRows("clear_conversations", "批量清空聊天记录", accounts);
    },

    async retryBatchFailed() {
      if (this.batch.running) return;
      const failedAccounts = this.batch.rows.filter((row) => row.status === "error").map((row) => row.account);
      if (!failedAccounts.length) return;
      await this.executeBatchRows(this.batch.action, this.batch.title, failedAccounts);
    },

    async executeBatchRows(action, title, accounts) {
      const rows = accounts.map((account, index) => ({
        key: `${this.accountKey(account)}-${index}`,
        account,
        label: account.email || `账号 ${index + 1}`,
        status: "pending",
        message: "",
      }));
      this.batch = { open: true, action, title, running: true, total: rows.length, done: 0, succeeded: 0, failed: 0, rows };

      const concurrency = Math.min(3, rows.length);
      let cursor = 0;
      const worker = async () => {
        while (cursor < rows.length) {
          const idx = cursor++;
          const row = this.batch.rows[idx];
          const account = row.account;
          row.status = "running";
          row.message = "";
          try {
            if (action === "memory_on" || action === "memory_off") {
              const enabled = action === "memory_on";
              const data = await api("/api/accounts/memory/update", { method: "POST", body: { access_token: account.access_token, enabled } });
              const nextAccount = data.item || account;
              row.account = nextAccount;
              this.syncAccountItem(account.access_token, data.item);
              this.setMemoryState(nextAccount, {
                enabled: Boolean(data.memory_enabled),
                optedOut: typeof data.memory_opted_out === "boolean" ? data.memory_opted_out : null,
                checkedAt: new Date().toISOString(),
                error: "",
              });
              row.message = data.memory_enabled ? "记忆已开启" : "记忆已关闭";
            } else {
              const data = await api("/api/accounts/conversations/clear", { method: "POST", body: { access_token: account.access_token } });
              row.account = data.item || account;
              this.syncAccountItem(account.access_token, data.item);
              row.message = "聊天记录已清空";
            }
            row.status = "success";
            this.batch.succeeded++;
          } catch (error) {
            row.status = "error";
            row.message = error.message || "执行失败";
            this.batch.failed++;
            if (isAccountNotFoundError(error)) this.closeModalsForAccount(account);
          } finally {
            this.batch.done++;
          }
        }
      };

      await Promise.all(Array.from({ length: concurrency }, () => worker()));
      this.batch.running = false;
      await this.loadAccounts({ silent: true, keepSelection: true });
    },

    async loadModels(refresh) {
      this.models.open = true;
      this.models.loading = true;
      try {
        this.models.items = (await api(`/v1/models${refresh ? "?refresh=true" : ""}`)).data;
      } catch (error) {
        toast(error.message);
      } finally {
        this.models.loading = false;
      }
    },

    openEdit(account) {
      const editableStatus = this.editStatuses.includes(account.status) ? account.status : "正常";
      this.edit = { open: true, account, status: editableStatus, proxy: account.proxy, saving: false, testing: false };
    },

    async testProxy() {
      this.edit.testing = true;
      try {
        const { result } = await api("/api/proxy/test", { method: "POST", body: { url: this.edit.proxy } });
        result.ok ? toast(`代理可用，耗时 ${result.latency_ms} ms，状态码 ${result.status}`, "info") : toast(`代理不可用：${result.error}`);
      } catch (error) {
        toast(error.message);
      } finally {
        this.edit.testing = false;
      }
    },

    async saveEdit() {
      const target = this.edit.account;
      if (!target) return;
      this.edit.saving = true;
      try {
        const data = await api("/api/accounts/update", { method: "POST", body: { access_token: target.access_token, status: this.edit.status, proxy: this.edit.proxy } });
        this.syncAccountItem(target.access_token, data.item);
        this.edit.open = false;
      } catch (error) {
        if (isAccountNotFoundError(error)) this.closeModalsForAccount(target);
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true, keepSelection: true });
        } finally {
          this.edit.saving = false;
        }
      }
    },

    /* ---------- 导入 ---------- */
    get importTitle() {
      return { menu: "导入账号", oauth: "登录已有账号", token: "导入 Access Token", session: "导入 Session JSON", codex: "导入 Codex 认证 JSON", files: "导入账号 JSON 文件" }[this.imp.method];
    },

    get tokenList() {
      return this.imp.tokens.split(/\r?\n/).filter(Boolean);
    },

    openImport() {
      this.imp = { open: true, method: "menu", tokens: "", session: "", codex: "", email: "", oauth: null, callback: "", starting: false, submitting: false };
    },

    gotoSource(tab) {
      this.imp.open = false;
      this.tab = tab;
    },

    async submitImport(path, body) {
      this.imp.submitting = true;
      try {
        const data = await api(path, { method: "POST", body });
        this.imp.open = false;
        toast(importText(data), data.errors.length ? "error" : "info");
      } catch (error) {
        toast(error.message);
      } finally {
        try {
          await this.loadAccounts({ silent: true });
        } finally {
          this.imp.submitting = false;
        }
      }
    },

    importTyped() {
      try {
        const { method, session, codex } = this.imp;
        if (method === "token") return this.submitImport("/api/accounts", this.tokenList.map((access_token) => ({ access_token })));
        if (method === "session") return this.submitImport("/api/accounts", [{ access_token: JSON.parse(session).accessToken }]);
        if (method === "codex") return this.submitImport("/api/accounts", [accountOf(JSON.parse(codex))]);
        return this.submitImport("/api/accounts/oauth/finish", { session_id: this.imp.oauth.session_id, callback: this.imp.callback });
      } catch (error) {
        toast(`内容格式不正确：${error.message}`);
      }
    },

    async readTxt(event) {
      const file = event.target.files[0];
      event.target.value = "";
      this.imp.tokens = [...this.tokenList, ...(await file.text()).split(/\r?\n/).filter(Boolean)].join("\n");
    },

    async readJsonFiles(event) {
      const files = [...event.target.files];
      event.target.value = "";
      try {
        const results = await Promise.all(files.map(async (file) => {
          const value = JSON.parse(await file.text());
          const list = Array.isArray(value) ? value : accountOf(value) ? [value] : value.accounts ?? value.items ?? [];
          return list.map(accountOf).filter(Boolean);
        }));
        const accounts = results.flat();
        const failed = results.filter((list) => !list.length).length;
        if (!accounts.length) return toast("所选文件中没有可导入的账号");
        if (await confirmDialog({ title: "确认导入", text: `识别到 ${accounts.length} 个账号${failed ? `，${failed} 个文件未识别` : ""}。`, ok: "导入", danger: false })) await this.submitImport("/api/accounts", accounts);
      } catch (error) {
        toast(`读取文件失败：${error.message}`);
      }
    },

    async startOAuth() {
      this.imp.starting = true;
      try {
        this.imp.oauth = await api("/api/accounts/oauth/start", { method: "POST", body: { email_hint: this.imp.email } });
        this.imp.callback = "";
        open(this.imp.oauth.authorize_url, "_blank", "noopener,noreferrer");
      } catch (error) {
        toast(error.message);
      } finally {
        this.imp.starting = false;
      }
    },

    /* ---------- 远程来源 ---------- */
    get sources() {
      return this[SOURCES[this.tab].key];
    },

    async loadSources(tab) {
      const { key, path } = SOURCES[tab];
      const hadRunning = Array.isArray(this[key]) && this[key].some((item) => ["pending", "running"].includes(item.import_job?.status));
      try {
        const nextItems = (await api(path))[key];
        if (gone) return;
        this[key] = nextItems;
        const stillRunning = nextItems.some((item) => ["pending", "running"].includes(item.import_job?.status));
        this.watchJobs(tab);
        if (hadRunning && !stillRunning && this.tab === "accounts") {
          await this.loadAccounts({ silent: true, keepSelection: true });
        }
      } catch (error) {
        if (!gone && this.tab === tab) toast(error.message);
      }
    },

    watchJobs(tab) {
      clearTimeout(timers[tab]);
      if (gone) return;
      if (Array.isArray(this[SOURCES[tab].key]) && this[SOURCES[tab].key].some((item) => ["pending", "running"].includes(item.import_job?.status))) {
        timers[tab] = setTimeout(() => this.loadSources(tab), 1500);
      }
    },

    progress: (job) => job.total ? Math.round(job.completed / job.total * 100) : 0,

    openSourceForm(item) {
      if (this.tab === "cpa") {
        this.poolForm = { open: true, id: item?.id ?? "", name: item?.name ?? "", base_url: item?.base_url ?? "", secret: "", show: false, saving: false };
        return;
      }
      this.serverForm = { open: true, id: item?.id ?? "", name: item?.name ?? "", base_url: item?.base_url ?? "", auth: item?.has_api_key ? "api_key" : "password", email: item?.email ?? "", password: "", api_key: "", group_id: item?.group_id ?? "", show: false, groups: null, loadingGroups: false, saving: false };
    },

    async savePool() {
      const form = this.poolForm;
      form.saving = true;
      try {
        const body = { name: form.name, base_url: form.base_url, ...(form.secret && { secret_key: form.secret }) };
        this.pools = (await api(form.id ? `/api/cpa/pools/${form.id}` : "/api/cpa/pools", { method: "POST", body })).pools;
        form.open = false;
      } catch (error) {
        toast(error.message);
      } finally {
        form.saving = false;
      }
    },

    async saveServer() {
      const form = this.serverForm;
      const password = form.auth === "password";
      form.saving = true;
      try {
        const body = form.id
          ? { name: form.name, base_url: form.base_url, group_id: form.group_id, ...(password ? { email: form.email, api_key: "", ...(form.password && { password: form.password }) } : { email: "", password: "", ...(form.api_key && { api_key: form.api_key }) }) }
          : { name: form.name, base_url: form.base_url, group_id: form.group_id, email: password ? form.email : "", password: password ? form.password : "", api_key: password ? "" : form.api_key };
        this.servers = (await api(form.id ? `/api/sub2api/servers/${form.id}` : "/api/sub2api/servers", { method: "POST", body })).servers;
        form.open = false;
      } catch (error) {
        toast(error.message);
      } finally {
        form.saving = false;
      }
    },

    async loadGroups() {
      const form = this.serverForm;
      form.loadingGroups = true;
      try {
        const { groups } = await api(`/api/sub2api/servers/${form.id}/groups`);
        if (!groups.length) toast("对方服务没有配置分组", "info");
        form.groups = groups.length ? groups : null;
      } catch (error) {
        toast(error.message);
      } finally {
        form.loadingGroups = false;
      }
    },

    groupLabel: (group) => `${group.name || `分组 ${group.id}`}${group.platform ? `（${group.platform}）` : ""}${group.account_count ? ` · ${group.active_account_count}/${group.account_count}` : ""}`,

    async removeSource(item) {
      if (!await confirmDialog({ title: "删除连接", text: `删除「${item.name || item.base_url}」后，已导入的账号不受影响。`, ok: "删除" })) return;
      const { key, path } = SOURCES[this.tab];
      try {
        this[key] = (await api(`${path}/${item.id}`, { method: "DELETE" }))[key];
      } catch (error) {
        toast(error.message);
      }
    },

    async browse(item) {
      this.syncing = item.id;
      try {
        this.browser = { open: false, kind: this.tab, source: item, rows: [], total: 0, selected: [], query: "", page: 1, size: 50, starting: false };
        if (this.tab === "cpa") this.browser.rows = (await api(`/api/cpa/pools/${item.id}/files`)).files.map((file) => ({ key: file.name, title: file.email || file.name, meta: file.name }));
        else await this.loadBrowser();
        this.browser.open = true;
      } catch (error) {
        toast(error.message);
      } finally {
        this.syncing = "";
      }
    },

    /** Sub2API 账号太多，按页向对方服务读取；CPA 文件少，一次读完后本地筛选。 */
    async loadBrowser() {
      const { source, page, size, query } = this.browser;
      const { accounts, total } = await api(`/api/sub2api/servers/${source.id}/accounts?page=${page}&size=${size}&search=${encodeURIComponent(query)}`);
      const rows = accounts.map((account) => ({ key: String(account.id), title: account.email || account.name || account.id, meta: `ID ${account.id}${account.expires_at ? ` · ${dayjs(account.expires_at).format("YYYY-MM-DD HH:mm")} 过期` : ""}`, plan: account.plan_type, status: account.status }));
      Object.assign(this.browser, { rows, total });
    },

    async reloadBrowser() {
      if (this.browser.kind === "cpa") return;
      try {
        await this.loadBrowser();
      } catch (error) {
        toast(error.message);
      }
    },

    get browserTotal() {
      return this.browser.kind === "cpa" ? this.browserRows.length : this.browser.total;
    },

    get browserRows() {
      if (this.browser.kind !== "cpa") return this.browser.rows;
      const query = this.browser.query.toLowerCase();
      return this.browser.rows.filter((row) => `${row.title} ${row.meta} ${row.plan ?? ""}`.toLowerCase().includes(query));
    },

    get browserPage() {
      if (this.browser.kind !== "cpa") return this.browser.rows;
      const { page, size } = this.browser;
      return this.browserRows.slice((page - 1) * size, page * size);
    },

    get browserAll() {
      return this.browserRows.length > 0 && this.browserRows.every((row) => this.browser.selected.includes(row.key));
    },

    toggleBrowserAll() {
      const keys = this.browserRows.map((row) => row.key);
      this.browser.selected = this.browserAll ? this.browser.selected.filter((key) => !keys.includes(key)) : [...new Set([...this.browser.selected, ...keys])];
    },

    async startSourceImport(all) {
      const { kind, source, selected, query } = this.browser;
      const { key, path, body } = SOURCES[kind];
      this.browser.starting = true;
      try {
        const { import_job } = await api(`${path}/${source.id}/import`, { method: "POST", body: all ? { all: true, search: query } : { [body]: selected } });
        this[key] = this[key].map((item) => item.id === source.id ? { ...item, import_job } : item);
        this.browser.open = false;
        this.watchJobs(kind);
      } catch (error) {
        toast(error.message);
      } finally {
        this.browser.starting = false;
      }
    },
  };
});

/* ---------- 页面：keys ---------- */
const DEFAULT_KEY_PLANS = ["free", "plus", "team", "pro", "self_serve_business_prolite"];
const PLAN_LABELS = {
  free: "Free",
  plus: "Plus",
  team: "Team",
  pro: "Pro",
  go: "Go",
  edu: "Edu",
  enterprise: "Enterprise",
  self_serve_business_prolite: "Business Pro Lite",
};

function formatPlanLabel(value) {
  const key = String(value ?? "").trim().toLowerCase();
  if (!key) return "—";
  if (PLAN_LABELS[key]) return PLAN_LABELS[key];
  return key
    .split(/[_-]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");
}

function formatPlanMeta(value) {
  const key = String(value ?? "").trim().toLowerCase();
  return key.includes("_") || key.includes("-") ? key : "";
}

function uniquePlans(list) {
  const result = [];
  const seen = new Set();
  for (const raw of list) {
    const value = String(raw ?? "").trim().toLowerCase();
    if (!value || seen.has(value)) continue;
    seen.add(value);
    result.push(value);
  }
  return result;
}

Alpine.data("keys", () => ({
  items: [],
  plans: [...DEFAULT_KEY_PLANS],
  loading: true,
  query: "",
  page: 1,
  size: 20,
  form: { open: false, visible: false, id: "", name: "", key: "", plan: ["free"], route: ["web"], error: "", saving: false },

  async init() {
    await this.load();
  },

  applyResponse(data) {
    this.items = Array.isArray(data?.items) ? data.items : [];
    if (Array.isArray(data?.plans) && data.plans.length) {
      this.plans = uniquePlans([...DEFAULT_KEY_PLANS, ...data.plans]);
    }
  },

  async load() {
    try {
      this.applyResponse(await api("/api/auth/users"));
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  get planOptions() {
    return uniquePlans([
      ...DEFAULT_KEY_PLANS,
      ...(this.plans ?? []),
      ...(Array.isArray(this.form.plan) ? this.form.plan : []),
    ]);
  },

  planLabel(value) {
    return formatPlanLabel(value);
  },

  planMeta(value) {
    return formatPlanMeta(value);
  },

  get filtered() {
    return this.items.filter((item) => item.name.includes(this.query) || item.key.includes(this.query));
  },

  get paged() {
    return this.filtered.slice((this.page - 1) * this.size, this.page * this.size);
  },

  openForm(item) {
    const plan = Array.isArray(item?.plan) && item.plan.length ? [...item.plan] : ["free"];
    const route = Array.isArray(item?.route) && item.route.length ? [...item.route] : ["web"];
    this.form = { open: true, visible: false, id: item?.id ?? "", name: item?.name ?? "", key: item?.key ?? "", plan, route, error: "", saving: false };
  },

  async save() {
    this.form.saving = true;
    try {
      const body = { name: this.form.name, key: this.form.key, plan: this.form.plan, route: this.form.route };
      this.applyResponse(await api(this.form.id ? `/api/auth/users/${this.form.id}` : "/api/auth/users", { method: "POST", body }));
      this.form.open = false;
    } catch (error) {
      this.form.error = error.message;
    } finally {
      this.form.saving = false;
    }
  },

  async toggle(item, enabled) {
    try {
      this.applyResponse(await api(`/api/auth/users/${item.id}`, { method: "POST", body: { enabled } }));
    } catch (error) {
      toast(error.message);
      await this.load();
    }
  },

  async remove(item) {
    if (!await confirmDialog({ title: "删除密钥", text: `删除「${item.name || item.key}」后，使用它的调用会立即失效。`, ok: "删除" })) return;
    try {
      this.applyResponse(await api(`/api/auth/users/${item.id}`, { method: "DELETE" }));
    } catch (error) {
      toast(error.message);
    }
  },
}));

/* ---------- 页面：gallery ---------- */
Alpine.data("gallery", () => ({
  storageOpen: false,
  items: [],
  storage: null,
  loading: true,
  busy: null,
  query: "",
  range: [],
  view: "card",
  page: 1,
  size: 12,
  selected: [],
  byDate: { open: false, date: "" },
  cleanup: { open: false, amount: "", preview: null },

  init() {
    this.load();
  },

  get filters() {
    const [start_date, end_date] = this.range;
    const query = this.query.trim();
    return { query, start_date, end_date };
  },

  get filtered() {
    return Boolean(this.query.trim() || this.range.length);
  },

  get paged() {
    return this.items.slice((this.page - 1) * this.size, this.page * this.size);
  },

  get pageSelected() {
    return this.paged.length > 0 && this.paged.every((item) => this.selected.includes(item.rel));
  },

  get allSelected() {
    return this.items.length > 0 && this.items.every((item) => this.selected.includes(item.rel));
  },

  imageMeta(item) {
    return [fmtBytes(item.size), item.width && item.height ? `${item.width} × ${item.height}` : ""].filter(Boolean).join(" · ");
  },

  async load(resetPage = false) {
    this.loading = true;
    try {
      const [list, storage] = await Promise.all([api(`/api/images?${new URLSearchParams(Object.entries(this.filters).filter(([, value]) => value))}`), api("/api/images/storage")]);
      this.items = list.items;
      this.storage = storage;
      this.selected = this.selected.filter((rel) => list.items.some((item) => item.rel === rel));
      const maxPage = Math.max(1, Math.ceil(this.items.length / this.size));
      this.page = resetPage ? 1 : Math.min(this.page, maxPage);
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  async run(name, task) {
    this.busy = name;
    try {
      await task();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = null;
    }
  },

  toggle(rels, checked) {
    this.selected = checked ? [...new Set([...this.selected, ...rels])] : this.selected.filter((rel) => !rels.includes(rel));
  },

  preview(item) {
    lightbox(this.items.map((row) => ({ src: row.url, meta: this.imageMeta(row), prompt: row.prompt || "" })), this.items.indexOf(item));
  },

  download(item) {
    this.run(`download:${item.rel}`, async () => saveBlob(await api.blob(`/api/images/download/${item.rel}`), item.name));
  },

  downloadSelected() {
    const paths = [...this.selected];
    if (!paths.length) return;
    this.run("download", async () => saveBlob(await api.blob("/api/images/download", { method: "POST", body: { paths } }), "images.zip"));
  },

  async remove(body, title, text) {
    if (!await confirmDialog({ title, text, ok: "删除" })) return;
    const payload = body.paths ? { ...body, paths: [...body.paths] } : body;
    await this.run("delete", async () => {
      await api("/api/images/delete", { method: "POST", body: payload });
      await this.load();
    });
  },

  async removeByDate() {
    await this.run("delete", async () => {
      await api("/api/images/delete", { method: "POST", body: { end_date: this.byDate.date, all_matching: true } });
      this.byDate.open = false;
      await this.load();
    });
  },

  compress() {
    this.run("compress", async () => {
      const result = await api("/api/images/storage/compress", { method: "POST" });
      toast(`已压缩 ${result.compressed} 张图片，节省 ${fmtBytes(result.saved_bytes)}`, "info");
      await this.load();
    });
  },

  openCleanup() {
    this.cleanup = { open: true, amount: "", preview: null };
  },

  async previewCleanup() {
    const amount = this.cleanup.amount;
    if (this.busy || !Number.isSafeInteger(amount) || amount <= 0) return;
    this.cleanup.preview = null;
    await this.run("cleanup-preview", async () => {
      this.storage = await api("/api/images/storage");
      const target = this.storage.disk_free_mb + amount;
      if (!Number.isSafeInteger(target) || target > this.storage.disk_total_mb) throw new Error("要释放的空间超过当前已用磁盘空间");
      const preview = await api(`/api/images/storage/cleanup-to-target?target_free_mb=${target}&dry_run=true`, { method: "POST" });
      if (this.cleanup.open && this.cleanup.amount === amount) this.cleanup.preview = preview;
    });
  },

  async cleanupSpace() {
    const preview = this.cleanup.preview;
    if (this.busy || !preview?.removed) return;
    await this.run("cleanup", async () => {
      const result = await api(`/api/images/storage/cleanup-to-target?target_free_mb=${preview.target_free_mb}&dry_run=false`, { method: "POST" });
      this.cleanup.open = false;
      toast(`已删除 ${result.removed} 张图片，释放 ${result.freed_mb} MB${result.done ? "" : "，未达到目标"}`, "info");
      await this.load();
    });
  },
}));

/* ---------- 页面：logs ---------- */
const LOG_STATUS = {
  blocked: { label: "安全拦截", title: "安全拦截", icon: "triangle-alert", tone: "text-warning", badge: "badge-warning", bar: "progress-warning" },
  invalid: { label: "输入无效", title: "输入无效", icon: "info", tone: "text-info", badge: "badge-info", bar: "progress-info" },
  running: { label: "调用中", title: "调用中", icon: "loader-circle", tone: "text-info", badge: "badge-info", bar: "progress-info" },
  failed: { label: "失败", title: "调用失败", icon: "circle-x", tone: "text-danger", badge: "badge-error", bar: "progress-error" },
  partial: { label: "部分成功", title: "部分成功", icon: "circle-check", tone: "text-warning", badge: "badge-warning", bar: "progress-warning" },
  interrupted: { label: "中断", title: "调用中断", icon: "circle-x", tone: "text-warning", badge: "badge-warning", bar: "progress-warning" },
  success: { label: "完成", title: "调用完成", icon: "circle-check", tone: "text-success", badge: "badge-success", bar: "progress-success" },
};

function imageEventTitle(event) {
  const d = event.detail;
  const prefix = d?.position != null ? `图片 ${d.position + 1} · ` : "";
  if (d?.poll_diagnosis) return prefix + "轮询超时 · " + d.poll_diagnosis;
  if (d?.reply_rule_original) return prefix + "第 " + d.reply_rule_index + " 条规则直接拦截";
  if (event.message === "上游对话失败" && d?.error_code === "image_upload_rate_limited") return prefix + "参考图上传限流（HTTP 429）";
  if (event.message === "单图失败" && d?.error_code === "content_policy_violation") return prefix + "安全拦截";
  if (event.message === "图片查询结束" && d?.async_4_signal && d.error_code && d.async_value === "4" && d.async_type === "number") {
    return `${prefix}状态 4 · ${d.async_4_signal} · ${imageReasons[d.error_code] || d.lookup_state}`;
  }
  if (d?.lookup_source === "延长轮询") {
    const result = d.error_code ? (imageReasons[d.error_code] || d.lookup_state) : "已获取图片";
    return `${prefix}延长轮询 · ${result} · ${monitorSeconds(d.extension_ms)}`;
  }
  if (event.message === "图片查询结束" && d?.error_code === "image_poll_timeout") {
    if (d.lookup_source === "状态 4 快速确认") return `${prefix}状态 4 快速确认 · 仍未出图，提前结束本轮`;
    if (d.async_4_decision) return `${prefix}轮询超时 · 状态 4：${d.async_4_decision}`;
    return `${prefix}轮询超时 · ${d.lookup_state || "未获取图片"}`;
  }
  return prefix + event.message;
}

const LOG_FIELDS = {
  blocked_images: "安全拦截张数", invalid_images: "输入无效张数", failed_images: "失败张数", project_failed_images: "项目故障张数", technical_error_code: "其他失败代码",
  upstream_phase: "上游最后阶段", upstream_phase_ms: "最后阶段耗时（毫秒）", upstream_first_data_ms: "对话开始至首包（毫秒）",
  upstream_last_data_at: "最近收数时间（毫秒时间戳）", upstream_idle_ms: "最后收数至结束（毫秒）",
  async_4_decision: "状态 4 快速确认判断",
  async_4_signal: "状态 4 异常来源", async_4_confirmed: "状态 4 无图确认", reference_index: "参考图序号",
  retry_reason: "重试判断依据", retry_stop: "停止重试", retry_after_secs: "建议等待（秒）", poll_diagnosis: "轮询结果说明",
  retry_remaining_ms: "剩余生成预算（毫秒）",
  result_remaining_ms: "中断时距请求截止（毫秒）",
  generation_remaining_ms: "中断时距生成截止（毫秒）", interrupted_at_ms: "中断记录时间（毫秒时间戳）", interruption_cause: "中断原因",
  network_error: "网络异常", connection_resets: "上游连接重置次数", text_refusals: "原因未明的文字拒绝次数",
  capability_failures: "连续生图能力异常次数", recovered_from: "补试成功前的错误代码",
  timeout_state: "正常轮询截止状态", timeout_active: "截止时有活动", timeout_processing: "截止时确认生图中", extension_decision: "延长判断",
  edit_confirmation: "图生图补查原因",
  text_wait_reads: "最长纯文字等待段读取次数", text_wait_ms: "连续相同纯文字最长跨度（毫秒）", text_wait_result: "纯文字等待后结果",
  async_path: "异步状态轨迹", async_4_reads: "数字 4 观测次数", async_4_first_ms: "首次查询至出现 4（毫秒）",
  async_4_span_ms: "连续观测到 4 的最长跨度（毫秒）", async_4_result: "出现 4 后的图片结果", async_4_to_image_ms: "首次出现 4 至发现图片（毫秒）",
  async_type: "异步状态类型", async_value: "最后有效异步状态", async_first_unknown: "首次未知状态", async_changes: "异步状态变化次数",
  last_message_role: "本轮末条消息角色", tool_status: "最近工具状态", image_pointer_seen: "存在图片指针", image_generation_marker: "存在生成标记",
  extension_limit_ms: "延长上限（毫秒）", extension_ms: "实际延长（毫秒）", extension_check: "延长查询序号", extension_checks: "延长查询次数", retry_eligible: "具备重试预算",
  generation_round: "生成轮次", lookup_count: "会话查询次数", lookup_state: "最后查询状态", lookup_source: "查询阶段", lookup_ms: "查询总耗时（毫秒）",
  upstream_ms: "上游对话耗时（毫秒）", download_ms: "下载耗时（毫秒）", save_ms: "保存耗时（毫秒）", recheck_wait_secs: "复查等待（秒）",
  request_id: "请求 ID", queue_ms: "排队（毫秒）", total_ms: "总耗时（毫秒）", budget_until: "截止时间（毫秒时间戳）",
  retry_count: "普通重试合计", requested_count: "请求张数", saved_count: "保存张数", poll_timeouts: "轮询超时次数", failed_http_status: "失败项状态码",
  account_count: "使用账号数", account_switch: "限流或失效换号", account_switches: "限流或失效换号次数",
  generation_attempts: "上游生成尝试", generation_retries: "重新生成次数", transfer_retries: "下载及保存重试", rechecks: "原会话复查次数",
  account_email: "上游账号",
  duration_ms: "耗时（毫秒）", http_status: "响应状态码",
  input_tokens: "输入 Token", output_tokens: "输出 Token", total_tokens: "总 Token",
  endpoint: "调用地址",
  error: "失败原因",
  image_route: "生图线路", upstream_image_model: "上游生图模型", reference_count: "请求参考图数",
  error_code: "错误代码",
  error_param: "错误参数", public_message: "调用者提示", message_source: "提示来源", policy_source: "拦截依据", reply_logging_disabled: "未记录模型回复",
  classification_source: "分类依据", reply_rule: "命中分类规则", refusal_category: "拒绝类别", matched_policy_rule: "同时命中规则", ignored_policy_signal: "已忽略的弱信号",
  reply_rule_version: "回复规则版本", reply_rule_index: "采用规则序号", reply_rule_reason: "未采用规则的原因", reply_rule_candidate: "候选规则序号",
  reply_rule_original: "原始分类", reply_rule_original_code: "原分类错误码", upstream_error_code: "上游原始错误码",
  previous_account_email: "前一次上游账号",
  attempt: "重试序号",
  max_retries: "单图重试总上限",
  retry_at: "预计恢复",
  key_id: "令牌 ID",
  key_name: "令牌名称",
  model: "模型",
  request_text: "请求内容",
  role: "角色",
  stage: "当前阶段",
  started_at: "开始时间",
  status: "状态",
  updated_at: "更新时间",
};

/* ---------- 页面：请求监控 ---------- */
const imageReasons = {
  image_upload_rate_limited: "参考图上传限流",
  internal_call_unfinished: "调用未正常结束",
  image_temp_storage_full: "上传临时空间不足", image_temp_storage_error: "临时文件读写失败", image_upload_too_large: "上传内容过大",
  image_generation_unavailable: "当前会话无法生图", image_reference_unavailable: "模型未能使用参考图",
  invalid_image_reference: "参考图片无效", invalid_image_prompt: "提示词无效", image_capability_mismatch: "模型不支持该图片能力",
  no_authorized_image_account: "无符合授权的账号", rate_limit_exceeded: "请求受限", image_rate_limited: "上游图片限流", invalid_image_request: "图片参数错误", image_not_generated: "仅返回文字，未生成图片", image_stream_error: "上游图片任务异常", upstream_image_poll_rate_limited: "查询图片限流",
  admin_cancelled: "管理员取消", request_context_cancelled: "连接或上下文取消", request_deadline_exceeded: "调用方截止时间已到",
  request_budget_exceeded: "图片预算耗尽", insufficient_retry_budget: "重试时间不足", image_poll_timeout: "轮询超时",
  upstream_timeout: "上游超时", upstream_error: "上游错误", upstream_auth_failed: "上游认证失败", image_file_limit_mismatch: "上游文件计数不一致", image_download_failed: "下载失败", image_save_failed: "保存失败",
  content_policy_violation: "内容策略拒绝", insufficient_quota: "额度不足", upstream_prepare_rejected: "请求被拒绝",
};
const monitorKinds = {
  image_resume_poll: "继续轮询", "/api/tasks/:id/resume-poll": "继续轮询",
  "/api/tasks/image-generation": "图片生成", "/api/tasks/image-edit": "图片编辑",
  "/v1/images/generations": "图片生成", "/v1/images/edits": "图片编辑", image_generation: "图片生成", image_edit: "图片编辑",
  "/v1/chat/completions": "聊天请求", "/v1/responses": "Responses", "/v1/messages": "Messages",
  "/v1/audio/speech": "语音合成", "/v1/audio/transcriptions": "语音转写",
};
const queueResults = { granted: "已获得名额", timeout: "排队超时", full: "队列已满", limited: "并发受限", cancelled: "已取消" };
const monitorTime = new Intl.DateTimeFormat("sv-SE", { timeZone: "Asia/Shanghai", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit" });
const monitorSeconds = (ms) => `${(Math.max(0, ms) / 1000).toFixed(1)} 秒`;
const slowConversationMS = 45000;

const selectionReasons = {
  selected: "已选中", account_wait_timeout: "等待空闲超时", account_check_timeout: "账号检查超时",
  account_select_timeout: "选择超时", account_select_failed: "选择异常", account_check_failed: "账号检查异常",
  no_eligible_account: "暂无符合条件的账号", candidate_limit: "达到候选检查上限", image_upload_rate_limited: "参考图上传限流",
};

function selectionLevel(ms) {
  if (ms > 30000) return ["严重", "text-danger text-strong"];
  if (ms > 15000) return ["异常", "text-danger"];
  if (ms > 5000) return ["较慢", "text-warning"];
  if (ms > 2000) return ["稍慢", "text-info"];
  return ["正常", "text-success"];
}

function selectionStage(data, now = data?.selection_now) {
  const active = data?.live_selections?.reduce((a, b) => a && a.started <= b.started ? a : b, null);
  if (!active || data.ended) return "";
  const prefix = (data.total || data.requested_count) > 1 || active.position ? `图 ${active.position + 1} · ` : "";
  return `${prefix}${active.phase} · 选择用时 ${monitorSeconds(now - active.started)}`;
}

function selectionRows(data, now = data?.selection_now) {
  const rows = [...(data?.account_selections || []), ...(data?.live_selections || [])];
  return rows.sort((a, b) => a.position - b.position || a.generation_round - b.generation_round).map(s => {
    const ms = s.account_select_ms ?? Math.max(0, now - s.started);
    const [level, tone] = selectionLevel(ms);
    const reason = s.account_select_reason;
    return {
      id: s.position + ":" + s.generation_round, ms, level, tone,
      label: `图 ${s.position + 1} · 第 ${s.generation_round} 轮`,
      result: s.phase || selectionReasons[reason] || imageReasons[reason] || reason,
      fields: s.phase ? [["当前阶段", fmtDuration(Math.max(0, now - s.phase_started))]] : [
        ["候选查库", fmtDuration(s.account_db_ms)], ["等待空闲", fmtDuration(s.account_wait_ms)],
        ["账号检查", fmtDuration(s.account_check_ms)], ["额度查询", fmtDuration(s.account_quota_ms)],
        ["检查候选", s.account_check_count + " 次"], ["等待次数", s.account_busy_count + " 次"],
        ["额度为零", s.account_quota_empty_count + " 次"], ["检查异常", `${s.account_check_error_count} 次（超时 ${s.account_check_timeout_count} 次）`],
      ],
    };
  });
}

// On the monitor page the live snapshot already includes the sidebar count.
Alpine.data("queueBadge", () => {
  let timer, request;
  return {
    init() {
      this.$watch("$store.app.path", () => this.update());
      this.update();
      timer = setInterval(() => this.update(), 5000);
    },
    destroy() { clearInterval(timer); request?.abort(); },
    async update() {
      const app = this.$store.app;
      if (!app.nav || (app.path === "/monitor" && app.monitorAuto)) {
        request?.abort();
        if (!app.nav) app.queueCount = 0;
        return;
      }
      if (document.hidden || request) return;
      request = new AbortController();
      try {
        const data = await api("/api/monitor/count", { signal: request.signal });
        if (!request.signal.aborted) app.setQueueCount(data.waiting, data.capacity);
      } catch (error) {
        if (!request.signal.aborted) app.queueCount = 0;
      } finally { request = null; }
    },
  };
});

Alpine.data("monitor", () => {
  let poll, clock, trendTimer, chart, disposed, received;
  const requests = {};
  return {
    section: "queue", quality: null, qualityError: "", qualityPeriod: "1h", group: "",
    selected: null, entry: null, entryError: "", detailTab: "info", cancelling: "",
    live: null, now: 0, liveError: "", auto: true, interval: "3", loading: false,
    tab: "running", period: "1h", trendError: "", trendReady: false,
    range: [], result: "", results: queueResults, page: 1, size: 20,
    records: null, recordError: "", deleting: false, recordsLoading: false,
    init() {
      this.refresh();
      this.schedule();
      this.$watch("auto", (on) => { this.schedule(); this.$store.app.monitorAuto = on; if (on) this.refresh(); });
      this.$watch("interval", () => this.schedule());
      this.$watch("$store.app.appearance", () => refreshChartTheme(chart));
      this.$watch("$store.theme.resolved", () => refreshChartTheme(chart));
      this.$watch("period", () => this.trend());
      this.$watch("section", () => {
        if (this.section === "trend") this.$nextTick(() => this.trend());
        else requests.trend?.abort();
        if (this.analytics) this.loadQuality();
        else requests.quality?.abort();
        if (this.section === "queue" && this.tab === "records") this.history();
        else requests.record?.abort();
      });
      this.$watch("qualityPeriod", () => { this.quality = null; this.loadQuality(); });
      this.$watch("tab", () => { if (this.tab === "records") this.history(); });
      this.$watch("filter", () => this.history(1));
      clock = setInterval(() => {
        if (this.live && this.auto && !document.hidden && !this.liveError) this.now = this.live.now + performance.now() - received;
      }, 1000);
      trendTimer = setInterval(() => { if (this.auto && !document.hidden && !requests.trend) { this.trend(); this.loadQuality(); } }, 60000);
    },
    destroy() {
      disposed = true;
      this.$store.app.monitorAuto = true;
      [poll, clock, trendTimer].forEach(clearInterval);
      Object.values(requests).forEach((request) => request.abort());
      chart?.destroy();
    },
    schedule() {
      clearInterval(poll);
      if (!this.auto) return;
      poll = setInterval(() => {
        if (document.hidden) return;
        if (!requests.live) this.snapshot();
        if (this.tab === "records" && !requests.record && !this.deleting) this.history();
      }, Number(this.interval) * 1000);
    },
    async refresh() {
      this.loading = true;
      await Promise.all([this.snapshot(), this.trend(), this.loadQuality(), this.tab === "records" && this.history()]);
      this.loading = false;
    },
    async load(key, url, apply) {
      requests[key]?.abort();
      const request = requests[key] = new AbortController();
      try {
        const data = await api(url, { signal: request.signal });
        if (request.signal.aborted) return;
        this[`${key}Error`] = "";
        await apply(data, request.signal);
      } catch (error) {
        if (!request.signal.aborted) {
          this[`${key}Error`] = error.message;
          if (key === "live") this.$store.app.queueCount = 0;
        }
      } finally {
        if (request === requests[key]) {
          delete requests[key];
          if (key === "record") this.recordsLoading = false;
        }
      }
    },
    snapshot() {
      return this.load("live", "/api/monitor/live", (data) => {
        received = performance.now();
        this.now = data.now;
        this.live = data;
        if (this.selected && !this.selected.result) {
          const next = [...data.running, ...data.waiting].find((r) => r.request_id === this.selected.request_id);
          const ended = !next && !this.selected.ended;
          if (next) this.selected = next;
          else this.selected.ended = true;
          if (ended || (next && !requests.entry)) this.loadEntry();
        }
        this.$store.app.setQueueCount(data.waiting.length, data.request_queue_size);
      });
    },
    get analytics() { return ["quality", "retry", "polling"].includes(this.section); },
    get analysisTitle() {
      return { quality: "请求与出图", retry: "重试与恢复", polling: "轮询与延长" }[this.section];
    },
    loadQuality() {
      if (!this.analytics || disposed) return;
      return this.load("quality", `/api/monitor/quality?period=${this.qualityPeriod}`, (data) => { this.quality = data; });
    },
    get qualityMetrics() {
      const q = this.quality;
      if (!q) return [];
      const rate = (n, d) => d && Number.isFinite(n) ? (n * 100 / d).toFixed(1) + "%" : "—";
      if (this.section === "polling" && q.extensions == null) return [["智能轮询", "需升级后端"]];
      if (this.section === "polling") return [
        ["提前获取图片", q.direct_hits], ["正常轮询获取", q.normal_hits], ["超时仍在处理", q.active_timeouts], ["单次复查获取", q.recheck_hits],
        ["延长轮询", q.extensions], ["延长后获取", q.extension_hits], ["延长命中率", rate(q.extension_hits, q.extensions)],
        ["平均延长耗时", q.extensions && q.extension_ms != null ? monitorSeconds(q.extension_ms / q.extensions) : "—"],
        ["延长后仍超时", q.extension_timeouts], ["延长中明确拒绝或无图", q.extension_refusals], ["预计避免重试", q.avoided_retries],
        ["超时换号后保存率", rate(q.poll_retry_saved, q.poll_retry_images)],
        ["上游生成尝试", q.generation_attempts], ["已保存图片", q.stored_images],
        ["每张保存图生成尝试", q.stored_images ? (q.generation_attempts / q.stored_images).toFixed(2) : "—"],
        ["超时换号后保存", `${q.poll_retry_saved ?? "—"} / ${q.poll_retry_images ?? "—"}`],
      ];
      if (this.section === "retry") return [
        ["上游连接重置次数", q.connection_resets ?? "—"], ["原因未明的文字拒绝次数", q.text_refusals ?? "—"],
        ["发生排队的请求", q.queued_requests ?? "—"], ["平均排队耗时", q.queued_requests ? monitorSeconds(q.queue_wait_ms / q.queued_requests) : "—"],
        ["上游生成尝试", q.generation_attempts ?? "—"], ["限流或失效换号", q.account_switches ?? "—"], ["重新生成次数", q.generation_retries ?? "—"],
        ["提前获取图片", q.direct_hits], ["原会话复查", q.rechecks], ["复查获取图片", q.recheck_hits], ["复查命中率", rate(q.recheck_hits, q.rechecks)],
        ["共享额度拦截", q.shared_stops], ["发生重试", q.retried], ["重试后成功", q.recovered], ["重试后部分成功", q.retry_partial], ["重试后失败", q.retry_failed],
        ["重试技术成功率", rate(q.recovered, q.recovered + q.retry_technical_failed)], ["重试后排除", q.retry_excluded || 0],
        ["单图轮询超时", q.poll_timeouts], ["重试时间不足", q.reasons.insufficient_retry_budget || 0], ["部分成功保留图片", q.saved],
      ];
      const technical = q.success + q.technical_failed;
      const measured = q.generated_images + q.technical_failed_images;
      return [
        ["技术成功率", rate(q.success, technical)], ["技术失败率", rate(q.technical_failed, technical)],
        ["实际出图率", rate(q.success + q.partial, q.total)], ["安全拦截率", rate(q.blocked || 0, q.total)],
        ["完全成功", q.success], ["部分成功", q.partial], ["调用失败", q.failed], ["安全拦截", q.blocked || 0],
        ["输入无效", q.invalid || 0], ["中断", q.interrupted || 0], ["项目故障", q.technical_failed], ["技术统计已排除", q.total - technical],
        ["按图技术成功率", rate(q.generated_images, measured)], ["按图技术失败率", rate(q.technical_failed_images, measured)], ["已生成（张）", q.generated_images], ["项目故障（张）", q.technical_failed_images],
        ["请求（张）", q.requested_images], ["失败（张）", q.failed_images], ["安全拦截（张）", q.blocked_images || 0], ["输入无效（张）", q.invalid_images || 0],
        ["成功平均耗时", q.success ? monitorSeconds(q.average) : "—"], ...[50,95,99].map((p,i) => [`P${p} 总耗时`, q.total ? monitorSeconds(q.percentiles[i]) : "—"])];
    },
    reason: (code) => imageReasons[code] || code,
    seconds: monitorSeconds,
    selectionStage,
    selectionLevel,
    eventTitle: imageEventTitle,
    percent(item) { return item.until ? Math.min(100, Math.max(0, (this.now - item.arrived) * 100 / Math.max(1, item.until - item.arrived))) : 0; },
    oldestConversation(item) {
      if (item.ended) return null;
      return item.conversations?.reduce((oldest, c) => !oldest || c.started < oldest.started ? c : oldest, null);
    },
    progressNote(item) {
      const notes = [];
      if (item.total && (item.total > 1 || item.saved)) notes.push("已保存 " + (item.saved || 0) + "/" + item.total);
      if (item.generation_attempts > 1) notes.push("尝试 " + item.generation_attempts);
      if (item.account_switches) notes.push("换号 " + item.account_switches);
      if (item.retries) notes.push("重试 " + item.retries);
      return notes.join(" · ");
    },
    conversationLabel(item, c = this.oldestConversation(item)) {
      if (!c) return "";
      const prefix = item.total > 1 ? `图 ${c.position + 1} · ` : "";
      return `${prefix}${c.phase} · ${monitorSeconds(this.now - c.started)}`;
    },
    activityLabel(c) {
      if (!c) return "";
      if (!c.last_data) return "尚未收到对话数据";
      const idle = this.now - c.last_data;
      return idle >= slowConversationMS ? `${monitorSeconds(idle)}未收到新数据` : `最近收数：${monitorSeconds(idle)}前`;
    },
    category(item) {
      if (this.percent(item) >= 90) return "即将超时";
      const c = this.oldestConversation(item);
      if (c && this.now - c.started >= slowConversationMS) return "上游响应较慢";
      if (this.percent(item) >= 80 || (!item.until && this.now - item.started >= 180000)) return "执行较久";
      return item.retries ? "已重试" : item.account_switches ? "已换号" : "正常执行";
    },
    get groups() {
      return ["正常执行", "已换号", "已重试", "上游响应较慢", "执行较久", "即将超时"].map((key) => [key, this.live?.running.filter((r) => this.category(r) === key).length || 0]).filter(([label, n]) => n || label === this.group);
    },
    showRequest(item) {
      this.entry = null; this.entryError = ""; this.selected = item; this.detailTab = "info"; this.loadEntry();
    },
    loadEntry() {
      const item = this.selected;
      const id = item?.log_id || (item?.result === "granted" && item.request_id);
      if (!id) return;
      return this.load("entry", `/api/monitor/logs/${id}`, (data) => { if (this.selected?.request_id === item.request_id) this.entry = data; });
    },
    lightbox,
    get pictures() {
      const total = this.selected?.total || this.entry?.detail.requested_count || 0;
      return Array.from({ length: total }, (_, position) => {
        const events = (this.entry?.detail.events || []).filter((e) => e.detail?.position === position);
        const last = events.at(-1);
        const active = !this.selected?.ended && this.selected?.live_selections?.find(s => s.position === position);
        const stage = active ? active.phase + " · " + monitorSeconds(this.now - active.phase_started) : last?.message || "准备中";
        return { position, stage, url: last?.detail?.url, code: active ? null : last?.detail?.error_code, retries: events.filter((e) => e.detail.attempt).length };
      });
    },
    async cancelRequest(item) {
      if (!item?.request_id || this.cancelling || item.cancelling) return;
      const id = item.request_id;
      if (!await confirmDialog({ title: item.deadline ? "取消排队" : "取消请求", text: `${this.kind(item)} · ${item.model || item.source}，已用 ${this.elapsed(item)}。将停止本地等待和后续处理，保留已保存图片。`, ok: "确认取消" }) || disposed) return;
      this.cancelling = id;
      try {
        await api(`/api/monitor/requests/${id}/cancel`, { method: "POST" });
        toast("已发出取消请求", "success");
      } catch (error) { toast(error.message); }
      finally { this.cancelling = ""; if (!disposed) this.snapshot(); }
    },
    openLog() {
      this.$store.app.openLog = this.entry;
      this.selected = null;
      this.$go("/logs");
    },
    get meters() {
      if (!this.live) return [];
      const { running, waiting, request_concurrency: limit, request_queue_size: capacity } = this.live;
      return [["执行并发", running.length, limit, "不限"], ["排队数量", waiting.length, capacity, "已关闭"]].map(([label, value, max, off], i) => {
        const percent = max ? Math.round(value * 1000 / max) / 10 : null;
        const tone = !max ? "neutral" : value >= max ? "error" : percent >= 80 ? "warning" : i && value ? "info" : "success";
        const note = !max ? (i ? (value ? "仅处理已有队列" : "不接受新排队") : "未限制总并发") : value > max ? `超出上限 ${value - max} 个` : `剩余 ${max - value} 个名额`;
        return { label, value, max: max || off, percent, tone, note };
      });
    },
    get status() {
      if (this.liveError || !this.live) return ["数据未更新", "badge-warning"];
      const [run, queue] = this.meters;
      if (queue.tone === "error") return ["队列已满", "badge-error"];
      if (this.live.waiting.some((r) => this.urgent(r))) return ["即将超时", "badge-error"];
      if (queue.tone === "warning") return ["排队拥堵", "badge-warning"];
      if (queue.value) return ["正在排队", "badge-info"];
      if (run.tone === "error") return ["并发已满", "badge-warning"];
      if (run.tone === "warning") return ["负载较高", "badge-warning"];
      return ["运行正常", "badge-success"];
    },
    get queueCounters() {
      if (!this.live) return [];
      const { waiting, today } = this.live;
      const avg = waiting.length ? waiting.reduce((sum, r) => sum + this.now - r.started, 0) / waiting.length : 0;
      return [
        ...(waiting.length ? [["最长等待", monitorSeconds(this.now - waiting[0].started)], ["平均等待", monitorSeconds(avg)]] : []),
        ["今日最高并发", fmtNumber(today.active)], ["排队峰值", fmtNumber(today.waiting)],
        ["今日排队", fmtNumber(today.queued)], ["获得名额", fmtNumber(today.granted)],
        ["排队超时", fmtNumber(today.timeout)], ["满队拒绝", fmtNumber(today.full)],
        ...(today.cancelled ? [["取消排队", fmtNumber(today.cancelled)]] : []),
        ...(today.limited ? [["并发受限", fmtNumber(today.limited)]] : []),
      ];
    },
    get rows() {
      if (this.tab === "records") return this.records?.items ?? [];
      const rows = this.live?.[this.tab] ?? [];
      return this.tab === "running" && this.group ? rows.filter((item) => this.category(item) === this.group) : rows;
    },
    time: (value) => monitorTime.format(value),
    kind: (item) => monitorKinds[item.kind] || item.kind || "—",
    urgent(item) { return item.deadline - this.now <= (item.deadline - item.started) * 0.2; },
    elapsed(item) {
      if (item.result) return ["limited", "full"].includes(item.result) ? "—" : monitorSeconds(item.wait_ms);
      return monitorSeconds(this.now - item.started);
    },
    remaining(item) { return monitorSeconds(item.deadline - this.now); },
    state(item) {
      if (item.result) return [queueResults[item.result], { granted: "badge-success", timeout: "badge-error", full: "badge-error", limited: "badge-warning" }[item.result] || ""];
      if (item.cancelling) return ["取消中", "badge-warning"];
      if (!item.deadline) {
        const label = this.category(item);
        return [label, { "即将超时": "badge-error", "上游响应较慢": "badge-warning", "执行较久": "badge-warning", "已重试": "badge-info", "已换号": "badge-info" }[label] || "badge-success"];
      }
      return this.urgent(item) ? ["即将超时", "badge-error"] : ["排队中", "badge-info"];
    },
    get filter() {
      const params = new URLSearchParams();
      if (this.result) params.set("result", this.result);
      if (this.range.length === 2) { params.set("start", this.range[0]); params.set("end", this.range[1]); }
      return params.toString();
    },
    history(page = this.page, size = this.size) {
      if (this.deleting || this.section !== "queue" || this.tab !== "records" || disposed) return;
      const filter = this.filter;
      if (filter !== this.records?.filter || this.page !== page || this.size !== size) this.records = null;
      Object.assign(this, { page, size, recordsLoading: true });
      return this.load("record", `/api/monitor/records?page=${page}&size=${size}&${filter}`, (data) => {
        if (page > 1 && !data.items.length) return this.history(1);
        this.records = { ...data, filter };
      });
    },
    get canClear() {
      return this.records?.total > 0 && this.records.filter === this.filter && this.range.length !== 1 && !this.recordError && !this.recordsLoading && !this.deleting;
    },
    async clearHistory() {
      if (!this.canClear) return;
      const { filter, through, total } = this.records;
      const scope = [this.range.join(" 至 "), queueResults[this.result]].filter(Boolean).join(" · ") || "全部";
      this.deleting = true;
      try {
        const ok = await confirmDialog({ title: "清除排队记录", text: `清除「${scope}」的 ${fmtNumber(total)} 条排队记录（含所有分页）？仅删除已结束的明细，不影响正在处理的请求、统计、趋势和调用日志。此操作不可恢复。`, ok: "清除记录" });
        if (!ok || disposed) return;
        const { removed } = await api(`/api/monitor/records?scope=${filter ? "filtered" : "all"}&through=${through}&${filter}`, { method: "DELETE" });
        toast(`已清除 ${fmtNumber(removed)} 条排队记录`, "success");
        this.records = null;
        this.page = 1;
      } catch (error) { toast(error.message); }
      finally { this.deleting = false; this.history(); }
    },
    trend() {
      if (this.section !== "trend" || disposed) return;
      chart?.resize();
      const period = this.period;
      return this.load("trend", `/api/monitor/trend?period=${period}`, async (points, signal) => {
        const { default: Chart } = await import("chart.js/auto");
        if (disposed || signal.aborted) return;
        const token = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();
        const labels = points.map((p) => this.time(p.minute * 1000).slice(period === "7d" ? 0 : 6, -3));
        const datasets = [["active", "执行并发", "--color-info"], ["waiting", "排队数量", "--color-warning"]].map(([key, label, color]) => ({
          label, data: points.map((p) => p.observed ? p[key] : null), borderColor: token(color), colorToken: color, backgroundColor: token(color), pointRadius: points.filter((p) => p.observed).length < 3 ? 2 : 0, pointHoverRadius: 3, borderWidth: 2,
        }));
        this.trendReady = true;
        if (chart) {
          chart.data = { labels, datasets };
          chart.update("none");
          return;
        }
        chart = new Chart(this.$refs.trend, {
          type: "line", data: { labels, datasets }, options: {
            maintainAspectRatio: false, animation: false, interaction: { mode: "index", intersect: false },
            plugins: { legend: { position: "bottom", labels: { usePointStyle: true } } },
            scales: {
              x: { grid: { display: false }, ticks: { maxTicksLimit: 8, maxRotation: 0 } },
              y: { beginAtZero: true, suggestedMax: 1, grid: { color: token("--chart-grid") }, ticks: { precision: 0 } },
            },
          },
        });
        refreshChartTheme(chart);
      });
    },
  };
});

// Keep observations in submission order. A cooldown switch can reuse a round number.
function imageFailureHistory(events) {
  const rounds = [];
  let retries = 0, switches = 0, stop = "", upload = false, attempt;
  for (const { message, detail: d } of events) {
    if (d.attempt != null && d.max_retries != null) retries++;
    if (d.account_switch) switches++;
    if (d.retry_stop || ["单次分类重试已用完", "图片重试已跳过", "已达重试上限", "剩余重试时间不足",
      "相同请求错误停止重试", "多图共享重试额度不足"].includes(message)) stop = d.retry_reason || message;
    const outcome = ["图片查询结束", "上游对话失败", "Codex 图片生成失败", "图片下载失败", "图片保存失败"].includes(message);
    if (outcome || "upstream_replies" in d || d.reply_logging_disabled) attempt = d;
    if (!outcome) continue;
    // Old records used a generic code, but still recorded the failed HTTP phase.
    upload = message === "上游对话失败" && (d.error_code === "image_upload_rate_limited" ||
      (d.http_status === 429 && d.upstream_phase === "上传参考图"));
    if (!d.error_code) continue;
    const reason = upload ? "参考图上传限流（HTTP 429）" : d.reply_rule_original ? d.classification_source : d.poll_diagnosis || imageReasons[d.error_code] || d.error_code;
    const round = d.generation_round ?? retries + 1;
    rounds.push(`第 ${round} 轮 · ${reason}`);
  }
  return { rounds, retries, switches, stop, upload, attempt };
}

Alpine.data("replyReplay", () => ({
  expanded: false, replay: "", pending: false,
  async runReplay(reply, event) {
    this.pending = true;
    this.replay = "";
    try {
      this.replay = await this.replayReply(reply, event);
    } catch (error) {
      toast(error.message, "error");
    } finally {
      this.pending = false;
    }
  },
}));

Alpine.data("logs", () => {
  let timer, clock, received;
  let loadVersion = 0;
  let replyVersion = 0;

  return {
    items: [],
    total: 0,
    page: 1,
    size: 10,
    range: [],
    selected: [],
    loading: true,
    error: "",
    auto: true,
    interval: "5",
    detail: null,
    detailTab: "overview",
    detailError: "",
    selectionTick: 0,
    selectionNow(data) { return data?.selection_now ? data.selection_now + this.selectionTick : undefined; },
    selectionStage(data) { return selectionStage(data, this.selectionNow(data)); },
    get selections() { return selectionRows(this.detail?.detail, this.selectionNow(this.detail?.detail)); },
    replyError: "",
    repliesLoading: false,
    eventFields: (event) => Object.entries(event.detail ?? {}).filter(([key]) => key !== "position" && key !== "upstream_replies" && !(key === "public_message" && event.detail.public_message === null)),
    longReply: (text) => text.length > 360 || text.split("\n").length > 6,
    canReplay(reply) {
      return reply?.role === "assistant" && !reply.partial && !reply.is_error && !reply.truncated &&
        reply.status === "finished_successfully" && reply.finish === "stop" && !!reply.text?.trim();
    },
    async replayReply(reply, event) {
      const log = this.detail;
      const result = await api("/api/settings/policy/preview", { method: "POST", body: {
        text: reply.text, use_saved_rules: true, reference_count: log.detail.reference_count ?? 0,
      } });
      const original = event?.reply_rule_index ? "第 " + event.reply_rule_index + " 条" :
        event?.reply_rule_reason || event?.classification_source || "未记录";
      const chosen = result.selected ? "第 " + result.selected + " 条 · " + result.source : result.rule_reason || "内置判断";
      return [
        "原判定 · " + original + " · " + (event?.error_code || log.detail.error_code || "未知"),
        "当前规则 · " + chosen,
        (result.original_classification ? result.original_classification + " → " : "") + result.classification + " · HTTP " + result.status + " · " + result.code,
        "版本 " + (log.detail.reply_rule_version || "未记录") + " → " + result.version,
        "仅按" + (reply.redacted ? "脱敏后的" : "") + "回复文字和参考图数量试匹配" +
          (log.detail.reference_count == null ? "，旧日志按无参考图处理" : "") + "，不重新生图",
      ].join("\n");
    },
    async loadReplies() {
      const log = this.detail;
      if (!log || this.repliesLoading) return;
      if (log.detail.public_message !== null && !log.detail.events.some((e) => e.detail?.upstream_replies === null || e.detail?.public_message === null)) return;
      const version = ++replyVersion;
      this.repliesLoading = true;
      this.replyError = "";
      try {
        const data = await api(`/api/monitor/logs/${encodeURIComponent(log.id)}`);
        if (version !== replyVersion || data.id !== this.detail?.id) return;
        // Events are append-only. A live refresh may already have added later
        // events, so merge only bodies and never replace the newer snapshot.
        this.mergeReplies(this.detail, data);
      } catch (error) {
        if (version === replyVersion) this.replyError = error.message;
      } finally {
        if (version === replyVersion) this.repliesLoading = false;
      }
    },
    mergeReplies(log, source) {
      if (source?.id !== log.id) return;
      if (log.detail.public_message === null && typeof source.detail.public_message === "string") log.detail.public_message = source.detail.public_message;
      log.detail.events.forEach((event, i) => {
        const message = source.detail.events[i]?.detail?.public_message;
        if (event.detail?.public_message === null && typeof message === "string") event.detail.public_message = message;
        const replies = source.detail.events[i]?.detail?.upstream_replies;
        if (event.detail?.upstream_replies === null && Array.isArray(replies)) event.detail.upstream_replies = replies;
      });
    },
    showLog(log) {
      replyVersion++;
      this.detailError = "";
      this.repliesLoading = false;
      this.replyError = "";
      this.detail = log;
      this.detailTab = "overview";
      this.loadReplies();
    },
    refreshedAt: "",
    filters: ["", "success", "failed", "blocked", "invalid", "partial", "running", "interrupted"],
    previews: false,
    get showImages() { return this.previews && this.items.some(log => this.urls(log).length); },
    requestKind: (endpoint) => monitorKinds[endpoint] || endpoint || "—",
    rowNote(log) {
      const d = log.detail;
      if (d.status === "running") return this.selectionStage(d) || d.stage;
      if (d.status === "success") return d.saved_count ? "已保存 " + d.saved_count + " 张" : "";
      return imageReasons[d.error_code] || d.error || d.error_code || "";
    },
    filterStatus: "",
    counts: {},
    windowRange: null,
    busy: false,
    selection: "",
    snapshotSize: 0,
    snapshotPage: [],
    excluded: [],
    filterTone: (key) => LOG_STATUS[key]?.tone,
    filterLabel: (key) => key === "success" ? "成功" : key === "interrupted" ? "调用中断" : LOG_STATUS[key]?.label ?? "全部",
    get filter() {
      const [start_date, end_date] = this.range;
      return { status: this.filterStatus, ...(this.windowRange || { start_date, end_date }) };
    },
    get periodLabel() {
      if (this.windowRange) return fmtRetryTime(this.windowRange.start) + " 至 " + fmtRetryTime(this.windowRange.end);
      return this.range.length ? this.range.join(" 至 ") : "全部日期";
    },
    eventTitle: imageEventTitle,
    label: (key) => LOG_FIELDS[key] ?? key,
    status: (log) => LOG_STATUS[log.detail.status],
    cooldownLabel(log) {
      if (log.detail.error_code === "image_upload_rate_limited") return "参考图上传限流";
      return log.detail.error_code === "insufficient_quota" && this.retryAt(log) ? "生图额度不足" : "";
    },
    retryAt(log) {
      const value = log.detail.retry_at;
      return Number.isFinite(Date.parse(value)) ? value : "";
    },
    urls: (log) => log.detail.urls ?? [],
    thumb: (url) => url.replace("/images/", "/image-thumbnails/"),
    duration(log) {
      if (log.detail.status === "interrupted") return null;
      return log.detail.status === "running" ? Date.now() - dayjs(log.detail.started_at).valueOf() : log.detail.duration_ms;
    },

    init() {
      if (this.$store.app.logFilter) {
        const { status, start, end } = this.$store.app.logFilter;
        this.filterStatus = status;
        this.windowRange = { start, end };
        this.$store.app.logFilter = null;
      }
      if (this.$store.app.openLog) { this.showLog(this.$store.app.openLog); this.$store.app.openLog = null; }
      clock = setInterval(() => {
        if (this.auto && received && !document.hidden && !this.error) this.selectionTick = Math.floor(performance.now() - received);
      }, 1000);
      this.load();
      this.schedule();
      this.$watch("auto", () => this.schedule());
      this.$watch("interval", () => this.schedule());
    },

    destroy() {
      this.clearSelection();
      clearInterval(timer);
      clearInterval(clock);
      loadVersion++;
      replyVersion++;
    },

    schedule() {
      clearInterval(timer);
      if (this.auto) timer = setInterval(() => document.hidden || this.busy || this.loading || this.load(), this.interval * 1000);
    },

    async load() {
      const version = ++loadVersion;
      const params = { ...this.filter, page: this.page, page_size: this.size, selection: this.selection };
      try {
        const data = await api("/api/logs?" + new URLSearchParams(Object.entries(params).filter(([, value]) => value)));
        if (version !== loadVersion) return;
        this.counts = data.counts;
        this.total = data.total;
        if (this.selection && !data.selection_valid) {
          this.clearSelection();
          toast("跨页选择已失效，请重新选择");
        }
        const last = Math.max(1, Math.ceil(data.total / this.size));
        if (this.page > last) return this.go(last, this.size);
        // A running entry can leave the first page before selection finishes.
        const open = this.detail;
        let next = open && data.items.find(log => log.id === open.id);
        if (!next && open?.detail.status === "running") {
          try {
            next = await api("/api/monitor/logs/" + encodeURIComponent(open.id));
          } catch (error) {
            if (version === loadVersion && this.detail?.id === open.id) this.detailError = "详情未更新：" + error.message;
          }
          if (version !== loadVersion) return;
        }
        received = performance.now();
        this.selectionTick = 0;
        this.items = data.items;
        this.snapshotPage = data.selected_ids ?? [];
        if (next && this.detail?.id === next.id) {
          this.detailError = "";
          this.mergeReplies(next, this.detail);
          this.detail = next;
          if (!this.replyError) this.loadReplies();
        }
        this.error = "";
        this.refreshedAt = dayjs().format("HH:mm:ss");
      } catch (error) {
        if (version === loadVersion) this.error = error.message;
      } finally {
        if (version === loadVersion) this.loading = false;
      }
    },

    changeFilter(status, range = null) {
      if (this.busy) return;
      this.clearSelection();
      if (range !== null) {
        this.windowRange = null;
        this.range = range;
      }
      this.filterStatus = status;
      this.go(1, this.size);
    },

    go(page, size) {
      Object.assign(this, { page, size, items: [], loading: true });
      return this.load();
    },

    get available() {
      return this.total - (this.filterStatus === "running" ? this.total : this.filterStatus ? 0 : this.counts.running || 0);
    },
    get selectedCount() {
      return this.selection ? this.snapshotSize - this.excluded.length : this.selected.length;
    },
    selectable(log) {
      return log.detail.status !== "running" && (!this.selection || this.snapshotPage.includes(log.id));
    },
    checked(log) {
      return this.selectable(log) && (this.selection ? !this.excluded.includes(log.id) : this.selected.includes(log.id));
    },
    get eligible() {
      return this.items.filter((log) => this.selectable(log));
    },
    get pageSelected() {
      return this.eligible.length > 0 && this.eligible.every((log) => this.checked(log));
    },
    toggleRows(rows, checked) {
      const key = this.selection ? "excluded" : "selected";
      const ids = new Set(this[key]);
      for (const log of rows) {
        if (!this.selectable(log)) continue;
        if (this.selection ? !checked : checked) ids.add(log.id);
        else ids.delete(log.id);
      }
      this[key] = [...ids];
      if (!this.selectedCount) this.clearSelection();
    },
    clearSelection() {
      if (this.selection) api("/api/logs/selections/" + this.selection, { method: "DELETE" }).catch(() => {});
      Object.assign(this, { selected: [], selection: "", snapshotSize: 0, snapshotPage: [], excluded: [] });
    },

    async selectAll() {
      if (this.busy || this.loading || this.error || !this.available) return;
      this.busy = true;
      const version = ++loadVersion;
      try {
        const data = await api("/api/logs/select", { method: "POST", body: this.filter });
        if (version !== loadVersion) return;
        this.clearSelection();
        if (data.count) {
          this.selection = data.selection;
          this.snapshotSize = data.count;
        } else toast("没有可删除的日志", "info");
        await this.go(this.page, this.size);
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = false;
      }
    },

    async remove(log = null) {
      if (this.busy || this.loading || this.error || log?.detail.status === "running") return;
      const count = log ? 1 : this.selectedCount;
      if (!count) return;
      const all = !log && this.selection;
      const body = all
        ? { filter: this.filter, selection: this.selection, excluded: [...this.excluded], count }
        : { filter: this.filter, ids: log ? [log.id] : [...this.selected] };
      const scope = this.periodLabel + " · " + this.filterLabel(log?.detail.status ?? this.filterStatus);
      this.busy = true;
      ++loadVersion;
      try {
        if (!await confirmDialog({
          title: log ? "删除日志" : "删除所选日志",
          text: scope + "。将删除" + (all ? "跨页选中的 " : " ") + fmtNumber(count) + " 条日志，无法恢复。图库图片会保留。",
          ok: "删除",
        })) return;
        const { removed } = await api("/api/logs/delete", { method: "POST", body });
        if (all) this.selection = "";
        this.clearSelection();
        this.detail = null;
        await this.load();
        toast("已删除 " + fmtNumber(removed) + " 条日志", "info");
      } catch (error) {
        toast(error.message);
        await this.load();
      } finally {
        this.busy = false;
      }
    },

    preview(log, index) {
      lightbox(this.urls(log).map((src) => ({ src })), index);
    },

    get imageFailures() {
      const d = this.detail?.detail;
      if (!(d?.requested_count > 1)) return [];
      const events = d.events || [];
      return events.filter(e => e.message === "单图失败" && Number.isInteger(e.detail?.position))
        .sort((a, b) => a.detail.position - b.detail.position)
        .map(({ detail: { position, error_code } }) => {
          const history = imageFailureHistory(events.filter(e => e.detail?.position === position));
          const attempt = history.attempt;
          const reason = attempt?.reply_rule_original && attempt.error_code === error_code
            ? attempt.classification_source : imageReasons[error_code] || error_code || "未知错误";
          const rule = attempt?.error_code === error_code && attempt?.reply_rule_index
            ? "第 " + attempt.reply_rule_index + " 条规则" : "";
          return { position, summary: [reason, rule, "生成重试 " + history.retries + " 次", history.stop].filter(Boolean).join(" · ") };
        });
    },

    get failureComparison() {
      const d = this.detail?.detail;
      if (!d?.error_code || !("public_message" in d)) return null;
      // The API selects the first failed slot in request order, not completion order.
      const events = d.events || [];
      const failed = events.filter(e => e.message === "单图失败" && Number.isInteger(e.detail?.position))
        .sort((a, b) => a.detail.position - b.detail.position)[0]?.detail;
      const position = failed?.position ?? 0;
      const slotEvents = events.filter(e => e.detail?.position === position);
      const history = imageFailureHistory(slotEvents);
      const { attempt } = history;
      const upload = d.error_code === "image_upload_rate_limited" || (history.upload && d.error_code === "insufficient_quota");
      const sameFailure = (!failed || (failed.error_code === d.error_code && failed.public_message === d.public_message)) &&
        attempt?.error_code === d.error_code;
      const replies = sameFailure && !upload ? attempt.upstream_replies || [] : [];
      const model = replies.find(r => r.role === "assistant" && !r.partial && r.status === "finished_successfully" &&
        (!r.finish || ["stop", "content_filter"].includes(r.finish)) &&
        (!d.message_source?.startsWith("AI 流式回复") || r.source === "流式回复"));
      const rule = attempt?.reply_rule_index
        ? "采用第 " + attempt.reply_rule_index + " 条 · " + (attempt.reply_rule || attempt.policy_source)
        : attempt?.reply_rule_reason;
      return {
        reason: upload ? "参考图上传限流（HTTP 429）" : d.error || imageReasons[d.error_code] || d.error_code,
        rule, original: attempt?.reply_rule_original,
        history, upload,
        source: d.message_source, message: d.public_message, loggingDisabled: sameFailure && attempt.reply_logging_disabled,
        model, slot: failed && d.requested_count > 1 ? position + 1 : null,
      };
    },

    logFields(extra = false) {
      const comparing = this.failureComparison !== null;
      const primary = ["endpoint", "model", "key_name", "http_status", "error_code", "error", "public_message",
        "requested_count", "saved_count", "failed_images", "blocked_images", "invalid_images", "technical_error_code", "generation_attempts", "generation_retries", "account_switches", "retry_count", "retry_after_secs",
        "poll_timeouts", "input_tokens", "output_tokens", "total_tokens", "queue_ms", "retry_at", "reply_rule_version",
        "connection_resets", "text_refusals", "interruption_cause", "generation_remaining_ms", "result_remaining_ms"];
      return Object.entries(this.detail.detail).filter(([key, value]) =>
        !["urls", "events", "selection_now", "stage", "status", "duration_ms"].includes(key) &&
        !(comparing && ["error", "public_message", "message_source"].includes(key)) &&
        primary.includes(key) !== extra && value != null && value !== "" && typeof value !== "object" &&
        (key !== "retry_at" || !this.retryAt(this.detail)));
    },

    get json() {
      return JSON.stringify(this.detail.detail, null, 2);
    },

    format: (value) => typeof value === "object" ? JSON.stringify(value) : String(value),
  };
});

/* ---------- 页面：settings ---------- */
/** 左侧分组：保存时只提交改动字段，服务端按字段合并。 */
const REPLY_KINDS = {
  unavailable: "生图能力不可用", policy: "安全策略拦截", technical: "生图服务异常",
  reference: "参考图片无效", missing_image: "缺少参考图片", missing_document: "缺少参考文档",
  prompt: "提示词不完整", question: "模型追问", text: "仅返回文字",
};
const REPLY_LIMIT = 600;

// Merge on read only. The first list edit saves the new list and clears
// both old fields atomically. Saving unrelated settings never migrates data.
function readReplyRules(config) {
  const rows = [];
  for (const line of (config.image_reply_rules || "").split("\n").filter(Boolean)) {
    const split = line.indexOf(":");
    const enabled = !line.startsWith("!");
    rows.push({ kind: line.slice(enabled ? 0 : 1, split), pattern: line.slice(split + 1), enabled });
  }
  for (const [kind, raw] of [["legacy_word", config.image_policy_keywords], ["legacy_group", config.image_policy_groups]]) {
    for (const pattern of (raw || "").split("\n").filter(Boolean)) rows.push({ kind, pattern, enabled: true });
  }
  return rows;
}

function writeReplyRules(rows) {
  return rows.map(row => (row.enabled ? "" : "!") + row.kind + ":" + row.pattern).join("\n");
}

function replyTerms(rule) {
  const text = rule.pattern.trim();
  return rule.kind === "legacy_word" ? [text] : text.split(/[+＋]/).map(word => word.trim());
}

function replyRuleProblem(rows) {
  if (rows.length > REPLY_LIMIT) return "分类规则最多保存 " + REPLY_LIMIT + " 条";
  const seen = new Map();
  for (const [index, rule] of rows.entries()) {
    const terms = replyTerms(rule);
    const size = [...terms.join("+")].length;
    const where = "第 " + (index + 1) + " 条命中词";
    if (rule.kind === "legacy_group" && terms.length < 2) return where + "须用 + 连接至少两个词";
    const folded = terms.map(term => term.toLowerCase());
    if (terms.includes("") || new Set(folded).size !== terms.length) return where + "不能留空或含重复词";
    if (size < 2 || size > 128 || /[\r\n\0]/.test(rule.pattern)) return where + "须为 2 至 128 个字符";
    if (rule.kind.startsWith("legacy_")) continue;
    const key = folded.sort().join("+");
    if (seen.has(key)) return where + "与第 " + seen.get(key) + " 条重复，请合并或删除";
    seen.set(key, index + 1);
  }
  return "";
}

function replyExclusions(raw) {
  const words = new Set();
  for (const line of (raw || "").split("\n")) {
    const word = line.trim();
    if (!word) continue;
    if ([...word].length < 2 || [...word].length > 128 || /[\r\0]/.test(word)) return { problem: "排除词须为 2 至 128 个字符" };
    words.add(word.toLowerCase());
  }
  return { count: words.size, problem: words.size > 200 ? "排除规则最多保存 200 条" : "" };
}

// Every term of the earlier rule must be implied by a term of the later
// rule. Sharing a single word is not enough to prove shadowing.
function replyRuleWarnings(rows, exclusions = "") {
  // Keep overlap warnings consistent with explicit rules and exclusions.
  const fold = value => value.toLowerCase().replace(/[’‘]/g, "'").replace(/[\u200b\ufeff]/g, "")
    .replace(/[\s\u0085]+/gu, " ").trim().replace(/(\p{Script=Han}) (?=\p{Script=Han})/gu, "$1");
  const terms = rows.map(row => replyTerms(row).map(fold));
  const excluded = exclusions.split("\n").map(x => fold(x.trim())).filter(Boolean);
  const active = [];
  return rows.map((rule, index) => {
    const words = terms[index];
    if (!rule.enabled || words.includes("")) return {};
    const legacy = rule.kind.startsWith("legacy_");
    const veto = excluded.find(term => words.some(word => word.includes(term)));
    if (veto) return { message: "命中排除词「" + veto + "」，此规则不会生效" };
    const cover = active.find(i => terms[i].every(term => words.some(word => word.includes(term))));
    if (!legacy) active.push(index);
    if (cover !== undefined) {
      const same = words.every(term => terms[cover].some(word => word.includes(term)));
      const conflict = rows[cover].kind !== rule.kind && !legacy ? "，分类不同" : "";
      return { cover: same ? null : cover, message: "被第 " + (cover + 1) + " 条" + (same ? "重复匹配，建议合并" : "完全覆盖") + conflict };
    }
    return {};
  });
}

const IMAGE_SECTIONS = [
  { key: "general", label: "基础", fields: ["base_url", "image_retention_days", "image_api_partial", "image_task_partial", "remove_conversation_after_result"] },
  { key: "queue", label: "并发与排队", fields: ["image_account_concurrency", "image_account_daily_limit", "request_concurrency", "request_queue_size", "request_queue_timeout_secs"] },
  { key: "budget", label: "时间预算", fields: ["image_api_budget_secs", "image_task_budget_secs", "image_result_reserve_secs", "image_retry_min_secs"] },
  { key: "poll", label: "轮询", fields: ["image_poll_initial_wait_secs", "image_poll_interval_secs", "image_poll_timeout_secs", "image_adaptive_poll_enabled", "image_active_poll_extend_secs", "image_retry_poll_extend_secs", "image_async_4_quick_confirm", "image_poll_recheck", "image_recheck_wait_secs"] },
  { key: "retry", label: "重试", fields: ["image_account_retries", "image_poll_retries", "image_shared_retries", "image_multi_retries", "image_download_retries", "image_save_retries"] },
];

const SETTING_TABS = [
  { key: "global", label: "全局设置", fields: ["image_model_name", "default_upstream_model_name", "default_thinking_effort", "image_codex_model", "image_codex_image_model", "global_system_prompt", "image_generation_prompt", "image_edit_prompt"] },
  { key: "account", label: "账号维护", fields: ["refresh_account_interval_minute", "auto_remove_invalid_accounts"] },
  { key: "image", label: "图片生成", fields: IMAGE_SECTIONS.flatMap(section => section.fields) },
  { key: "errors", label: "错误响应", fields: ["image_error_mode", "image_model_explanation", "image_policy_hint", "image_error_max_chars", "image_log_replies"] },
  { key: "storage", label: "图片存储", fields: ["image_storage", "image_cleanup_mb"] },
  { key: "proxy", label: "网络代理", fields: ["proxy"] },
  { key: "clearance", label: "FlareSolverr", fields: ["proxy_runtime"] },
  { key: "policy", label: "回复规则管理", fields: ["image_reply_rules", "image_policy_exclusions", "image_block_reply_rules"] },
  { key: "mapping", label: "模型映射", fields: ["model_aliases"] },
];

Alpine.data("settings", () => ({
  tabs: SETTING_TABS,
  imageSections: IMAGE_SECTIONS,
  imageSection: "general",
  get imageFields() {
    return this.imageSections.find(section => section.key === this.imageSection).fields;
  },
  imageChanged(section) {
    return section.fields.some(key => this.config[key] !== this.saved[key]);
  },
  tab: "global",
  config: null,
  saved: null,
  busy: "",
  targetUrl: "https://chatgpt.com",
  aliasDraft: { original: "", name: "" },
  get mappingTarget() {
    return this.config?.image_model_name || "gpt-image-2.6";
  },
  get mappingRows() {
    return Object.entries(this.config?.model_aliases || {}).map(([alias, target]) => ({
      alias, target: target === this.saved?.image_model_name ? this.mappingTarget : target,
    }));
  },
  get aliasProblem() {
    const name = this.aliasDraft.name.trim();
    if (!name) return "请输入对外别名";
    if (name === "auto" || name === this.mappingTarget) return "别名不能使用 auto 或与主模型同名";
    if (/[\s\p{Cc}]/u.test(name) || [...name].length > 255) return "别名不能包含空白或控制字符，最多 255 个字符";
    if (name !== this.aliasDraft.original && Object.hasOwn(this.config.model_aliases, name)) return "该别名已存在";
    return "";
  },
  editAlias(alias = "") {
    this.aliasDraft = { original: alias, name: alias };
    this.$refs.aliasDialog.showModal();
    this.$nextTick(() => this.$refs.aliasName.select());
  },
  applyAlias() {
    if (this.aliasProblem || this.busy) return;
    const { original, name } = this.aliasDraft;
    const aliases = { ...this.config.model_aliases, [name.trim()]: this.mappingTarget };
    if (original && original !== name.trim()) delete aliases[original];
    this.config.model_aliases = aliases;
    this.$refs.aliasDialog.close();
  },
  async removeAlias(alias) {
    if (!await confirmDialog({ title: "删除模型映射", text: "保存后将移除别名「" + alias + "」，不影响其他映射。", ok: "删除" })) return;
    delete this.config.model_aliases[alias];
  },
  policySample: "",
  policySection: "rules",
  replyKinds: REPLY_KINDS,
  replyLimit: REPLY_LIMIT,
  ruleSize: 10,
  rulePage: 1,
  batchOpen: false,
  batchKind: "unavailable",
  batchText: "",
  get visibleReplyRules() {
    const start = (this.rulePage - 1) * this.ruleSize;
    return this.config.image_reply_rules.slice(start, start + this.ruleSize)
      .map((rule, i) => ({ rule, index: start + i, warning: this.ruleWarnings[start + i] || {} }));
  },
  ruleWarnings: [],
  get ruleConflicts() {
    return this.ruleWarnings.flatMap((item, index) => item.message ? [index] : []);
  },
  usage: null,
  usageRequest: null,
  async loadUsage() {
    this.usageRequest?.abort();
    const version = this.saved?.image_reply_rule_version;
    if (!version || this.tab !== "policy") return;
    const request = new AbortController();
    this.usageRequest = request;
    try {
      const data = await api("/api/logs/reply-rules?version=" + encodeURIComponent(version), { signal: request.signal });
      if (!request.signal.aborted && data.version === version) this.usage = data;
    } catch (error) {
      if (!request.signal.aborted) toast(error.message, "error");
    } finally {
      if (!request.signal.aborted) this.usageRequest = null;
    }
  },
  get showUsage() {
    return !!this.usage && this.usage.version === this.saved?.image_reply_rule_version && !this.isDirty("policy");
  },
  usageLabel(index) {
    const stats = this.usage?.items[index + 1];
    if (!stats) return "采用 0 次";
    const parts = ["采用 " + fmtNumber(stats.count) + " 次"];
    if (stats.requests) parts.push("涉及 " + fmtNumber(stats.requests) + " 个请求");
    for (const [status, meta] of Object.entries(LOG_STATUS)) {
      if (stats.outcomes?.[status]) parts.push(meta.label + " " + fmtNumber(stats.outcomes[status]));
    }
    parts.push("最近请求 " + fmtTime(stats.last));
    return parts.join(" · ");
  },
  get replyRows() {
    return this.config?.image_reply_rules || [];
  },
  get exclusionInfo() {
    return replyExclusions(this.config?.image_policy_exclusions);
  },
  get policyProblem() {
    return replyRuleProblem(this.replyRows) || this.exclusionInfo.problem;
  },
  showRule(index) {
    this.rulePage = Math.floor(Math.max(0, index) / this.ruleSize) + 1;
    this.policySection = "rules";
  },
  appendRules(batch = false) {
    const additions = batch ? this.batchText.split("\n").map(line => line.trim()).filter(Boolean) : [""];
    if (!additions.length) return toast("请输入命中词", "error");
    const rows = additions.map(pattern => ({ kind: batch ? this.batchKind : "unavailable", pattern, enabled: true }));
    const first = this.replyRows.length;
    if (first + rows.length > REPLY_LIMIT) return toast("分类规则最多保存 " + REPLY_LIMIT + " 条", "error");
    if (batch) {
      const problem = replyRuleProblem([...this.replyRows, ...rows]);
      if (problem) return toast(problem, "error");
      this.batchText = "";
      this.batchOpen = false;
    }
    this.replyRows.push(...rows);
    this.showRule(first);
    this.$nextTick(() => this.$root.querySelector('[data-rule-index="' + first + '"]')?.focus());
  },
  moveReplyRule(index, target) {
    const rows = this.replyRows;
    if (target < 0 || target >= rows.length) return;
    const [row] = rows.splice(index, 1);
    rows.splice(target, 0, row);
    this.showRule(target);
  },
  async removeReplyRule(index) {
    if (await confirmDialog({ title: "删除分类规则", text: "保存后将移除第 " + (index + 1) + " 条规则。", ok: "删除" })) {
      this.replyRows.splice(index, 1);
      this.showRule(Math.min(index, this.replyRows.length - 1));
    }
  },
  policyPreview: null,
  policyPending: false,
  policyTimer: null,
  policyRequest: null,
  get policyInput() {
    if (this.tab !== "policy" || !this.config || !this.policySample.trim() || this.policyProblem) return null;
    return {
      text: this.policySample, image_reply_rules: writeReplyRules(this.replyRows),
      image_block_reply_rules: this.config.image_block_reply_rules,
      image_policy_exclusions: this.config.image_policy_exclusions || "",
    };
  },
  cancelPreview() {
    clearTimeout(this.policyTimer);
    this.policyRequest?.abort();
    this.policyPending = false;
    this.policyPreview = null;
  },
  previewPolicy(body) {
    this.cancelPreview();
    if (!body) return;
    const request = new AbortController();
    this.policyRequest = request;
    this.policyPending = true;
    this.policyTimer = setTimeout(async () => {
      try {
        const result = await api("/api/settings/policy/preview", { method: "POST", body, signal: request.signal });
        if (!request.signal.aborted) this.policyPreview = result;
      } catch (error) {
        if (!request.signal.aborted) toast(error.message, "error");
      } finally {
        if (!request.signal.aborted) this.policyPending = false;
      }
    }, 300);
  },
  hitReason(hit) {
    const result = this.policyPreview;
    if (result.excluded) return "排除词优先";
    if (hit.ignored) return "忽略 · " + hit.ignored;
    if (hit.index === result.selected) return "已采用";
    return result.selected ? "优先级较低" : "内置判断优先";
  },
  results: {},
  onOff: [[true, "开启"], [false, "关闭"]],
  policyHints: [["standard", "标准提示"], ["reason", "拒绝原因"], ["advice", "原因与建议"]],
  errorModes: [["standard", "标准提示"], ["smart", "智能分类"], ["redacted", "脱敏原文"]],
  thinking: [["auto", "自动"], ["standard", "标准"], ["extended", "扩展"], ["max", "最大"]],
  storageModes: [["local", "仅本机"], ["webdav", "仅 WebDAV"], ["both", "本机和 WebDAV"]],
  egressModes: [["direct", "直连"], ["single_proxy", "单代理 / WARP"]],
  clearanceModes: [["none", "不启用"], ["manual", "手动 Cookie"], ["flaresolverr", "FlareSolverr"]],
  imageSwitches: [
    ["image_async_4_quick_confirm", "状态 4 快速确认", "状态从 3 变为 4 且生图工具已结束、未发现图片时，5 秒后再次确认。仍无图则按轮询超时结束本轮，不再额外复查。"],
    ["image_poll_recheck", "超时后原会话复查", "未延长的超时轮次复查一次。开启智能轮询时，临时查询故障也可复查一次。"],
    ["image_shared_retries", "多图共享重试限制", "同一请求的多张图共享重试额度。开启状态 4 快速确认后，多张持续无图时先重试一张，验证仍无图则停止同类重试。独立任务分别计算。"],
    ["image_api_partial", "API 允许部分成功"],
    ["image_task_partial", "创作台允许部分成功"],
  ],
  adaptiveNumbers: [
    { key: "image_active_poll_extend_secs", label: "首轮延长上限", desc: "仅在上游仍在处理时延长，取得图片后立即结束。0 为不延长。", max: 60 },
    { key: "image_retry_poll_extend_secs", label: "重试轮延长上限", desc: "每次重新生成后的延长上限。0 为不延长。", max: 60 },
  ],
  imageNumbers: [
    { key: "image_retention_days", label: "图片保存时长", desc: "超过该天数的本机、WebDAV 及上传参考图会自动清理。", unit: "天" },
    { key: "image_api_budget_secs", label: "API 图片总预算", desc: "含排队、生成与结果处理，仅对新请求生效。", unit: "秒" },
    { key: "image_task_budget_secs", label: "创作台任务总预算", desc: "按后台任务独立计时，包含排队。", unit: "秒" },
    { key: "image_result_reserve_secs", label: "结果处理预留", desc: "从总预算中预留给下载、保存和返回。", unit: "秒" },
    { key: "image_poll_initial_wait_secs", label: "首次轮询等待", desc: "上游提交完成至首次查询的等待时间。", unit: "秒", step: "any" },
    { key: "image_poll_interval_secs", label: "轮询间隔", desc: "相邻两次查询之间的等待时间。", unit: "秒", step: "any" },
    { key: "image_poll_timeout_secs", label: "图片轮询超时", desc: "不含首次等待、延长轮询和单次复查。", unit: "秒" },
    { key: "image_account_concurrency", label: "单账号图片并发", desc: "同一账号同时进行的图片任务数量上限。", unit: "个" },
    { key: "image_account_retries", label: "单图重试总上限", desc: "重新生成、下载和保存共用次数。0 为禁用普通重试；账号限流或失效时的切换单独计数。", unit: "次" },
    { key: "image_retry_min_secs", label: "重试最小剩余时间", desc: "扣除预留后低于此值，不再重新生成。", unit: "秒" },
    { key: "image_poll_retries", label: "轮询超时重试", desc: "单张图片因轮询超时重新生成的次数上限。", unit: "次" },
    { key: "image_recheck_wait_secs", label: "原会话复查等待", desc: "超时后等待 0 至 30 秒再查询一次，预算不足时跳过。", unit: "秒", enabledBy: "image_poll_recheck", max: 30 },
    { key: "image_multi_retries", label: "多图额外重试额度", desc: "0 为按请求张数自动分配。仅限制重新生成，不含首次生成、下载和保存。", unit: "次", enabledBy: "image_shared_retries", max: 100 },
    { key: "image_download_retries", label: "下载重试", desc: "只重试下载，不重新生成。", unit: "次" },
    { key: "image_save_retries", label: "保存重试", desc: "只重试保存，复用同一文件路径。", unit: "次" },
    { key: "image_account_daily_limit", label: "单号每日生图软上限", desc: "按北京时间自然日统计的保护上限，0 表示不限制（推荐，由上游真实反馈动态冷却）。", unit: "张" },
  ],
  clearanceNumbers: [
    { key: "timeout_sec", label: "获取超时", desc: "单次获取通行凭证允许等待的最长时间。" },
    { key: "refresh_interval", label: "刷新间隔", desc: "通行凭证自动重新获取的间隔。" },
  ],

  init() {
    this.$watch("replyRows", rows => { this.ruleWarnings = replyRuleWarnings(rows, this.config?.image_policy_exclusions || ""); });
    this.$watch("config?.image_policy_exclusions", value => { this.ruleWarnings = replyRuleWarnings(this.replyRows, value || ""); });
    this.$watch("tab", tab => { if (tab === "policy") this.loadUsage(); });
    this.$watch("policyInput", body => this.previewPolicy(body));
    if (this.$store.app.openImageSettings) {
      this.tab = "image";
      this.imageSection = "queue";
      this.$store.app.openImageSettings = false;
    }
    this.load();
  },

  destroy() {
    this.cancelPreview();
    this.usageRequest?.abort();
  },

  async load() {
    try {
      const { config } = await api("/api/settings");
      config.model_aliases ??= {};
      config.image_reply_rules = readReplyRules(config);
      config.image_storage ??= { mode: "local", enabled: false };
      config.image_cleanup_mb ??= 0;
      // Minimal installations may start with only an admin key and no proxy block.
      config.proxy_runtime ??= { enabled: false, egress_mode: "direct" };
      config.proxy_runtime.clearance ??= { mode: "none" };
      this.config = config;
      this.saved = JSON.parse(JSON.stringify(config));
      if (this.tab === "policy") this.loadUsage();
      this.results = {};
    } catch (error) {
      toast(error.message);
    }
  },

  async run(name, task) {
    this.busy = name;
    try {
      await task();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  isDirty(tab) {
    if (!this.config || !this.saved) return false;
    return SETTING_TABS.find((item) => item.key === tab).fields.some((key) => JSON.stringify(this.config[key]) !== JSON.stringify(this.saved[key]));
  },

  get dirty() {
    return SETTING_TABS.some((item) => this.isDirty(item.key));
  },

  undo() {
    this.config = JSON.parse(JSON.stringify(this.saved));
    this.rulePage = 1;
    this.batchOpen = false;
    this.batchText = "";
    this.results = {};
  },

  async save() {
    const fields = SETTING_TABS.flatMap((item) => item.fields).filter((key) => JSON.stringify(this.config[key]) !== JSON.stringify(this.saved[key]));
    if (!fields.length) return;
    if (this.isDirty("policy") && this.policyProblem) throw new Error(this.policyProblem);
    const errorLimit = this.config.image_error_max_chars;
    if (fields.includes("image_error_max_chars") && (!Number.isSafeInteger(errorLimit) || errorLimit < 64 || errorLimit > 2048)) {
      throw new Error("调用者提示长度须为 64 至 2048 之间的整数");
    }
    for (const [key, label] of [["request_concurrency", "项目请求总并发"], ["request_queue_size", "最大排队数量"], ["image_account_daily_limit", "单号每日生图软上限"], ["image_cleanup_mb", "本机图片清理阈值"]]) {
      if (fields.includes(key) && (!Number.isSafeInteger(this.config[key]) || this.config[key] < 0)) throw new Error(label + "必须是非负整数");
    }
    for (const { key, label, max } of [...this.imageNumbers, ...this.adaptiveNumbers]) {
      if (max != null && fields.includes(key) && (!Number.isSafeInteger(this.config[key]) || this.config[key] < 0 || this.config[key] > max)) {
        throw new Error(`${label}必须是 0 至 ${max} 之间的整数`);
      }
    }
    const timeout = this.config.request_queue_timeout_secs;
    if (fields.includes("request_queue_timeout_secs") && (!Number.isInteger(timeout) || timeout < 1 || timeout > 3600)) {
      throw new Error("排队超时时间必须是 1 至 3600 之间的整数秒");
    }
    const body = Object.fromEntries(fields.map(key => [key, this.config[key]]));
    if (fields.includes("image_reply_rules")) {
      body.image_reply_rules = writeReplyRules(body.image_reply_rules);
      body.image_policy_keywords = "";
      body.image_policy_groups = "";
    }
    const { config } = await api("/api/settings", { method: "POST", body });
    config.image_reply_rules = readReplyRules(config);
    if (this.isDirty("policy")) {
      fields.push("image_reply_rule_version");
    }
    // A rename also moves aliases that pointed to the previous primary.
    if (fields.includes("image_model_name") && !fields.includes("model_aliases")) fields.push("model_aliases");
    fields.forEach((key) => {
      this.config[key] = config[key];
      this.saved[key] = JSON.parse(JSON.stringify(config[key]));
    });
    if (fields.includes("image_reply_rule_version")) this.loadUsage();
  },

  testProxy() {
    this.run("test-proxy", async () => {
      const { result } = await api("/api/proxy/test", { method: "POST", body: { url: this.config.proxy } });
      this.results.proxy = { ok: result.ok, text: result.ok ? `连接正常：HTTP ${result.status}，${result.latency_ms} ms` : `连接失败：${result.error}` };
    });
  },

  testStorage() {
    this.run("test-storage", async () => {
      await this.save();
      const { result } = await api("/api/image-storage/test", { method: "POST", body: {} });
      this.results.storage = { ok: result.ok, text: result.ok ? `连接可用：HTTP ${result.status}` : `连接失败：${result.error ?? `HTTP ${result.status}`}` };
    });
  },

  syncStorage() {
    this.run("sync", async () => {
      await this.save();
      const { result } = await api("/api/image-storage/sync", { method: "POST", body: {} });
      this.results.storage = { ok: !result.failed, text: `同步完成：上传 ${result.uploaded}，跳过 ${result.skipped}，失败 ${result.failed}` };
    });
  },

  testRuntimeProxy() {
    this.run("test-runtime", async () => {
      await this.save();
      const { result } = await api("/api/proxy/test", { method: "POST", body: { url: "" } });
      this.results.runtime = { ok: result.ok, text: result.ok ? `代理可用：HTTP ${result.status}，${result.latency_ms} ms，来源 ${result.proxy_source}` : `代理不可用：${result.error}（${result.latency_ms} ms）` };
    });
  },

  testClearance() {
    this.run("test-clearance", async () => {
      await this.save();
      const { result } = await api("/api/proxy/clearance/test", { method: "POST", body: { target_url: this.targetUrl } });
      this.results.clearance = { ok: result.ok, text: result.ok ? `获取成功：${result.has_cookies ? "已取得 Cookie" : "未取得 Cookie"}，${result.latency_ms} ms` : `获取失败：${result.error ?? result.status}（${result.latency_ms} ms）` };
    });
  },
}));

/* ---------- 页面：docs ---------- */
const docs = [
  {
    title: "模型列表", method: "GET", path: "/v1/models",
    input: [["Authorization", "header", "Bearer <auth-key>。"]],
    output: [["data", "array", "id 和 root 为对外名称。生图模型的 type 为 image，is_alias 为 true 表示兼容别名。多个别名可共用同一生图服务，响应中的 model 回显请求名称。"]],
    example: (base, key) => `curl ${base}/v1/models \\
  -H "Authorization: Bearer ${key}"`,
  },
  {
    title: "聊天补全", method: "POST", path: "/v1/chat/completions",
    input: [["model", "string", "模型名，例如 gpt-6-mini，也可用于图片兼容场景。"], ["messages", "array", "OpenAI 兼容消息数组。"], ["stream", "boolean", "可选，是否流式返回。"], ["n", "number", "可选，图片兼容场景会解析为生成数量。"]],
    output: [["id", "string", "响应 ID。"], ["choices", "array", "OpenAI 兼容 choices。"], ["usage", "object", "可选，token 使用信息。"]],
    example: (base, key) => `curl ${base}/v1/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-6-mini","messages":[{"role":"user","content":"你好"}]}'`,
  },
  {
    title: "Responses", method: "POST", path: "/v1/responses",
    input: [["model", "string", "模型名。"], ["input", "string | array | object", "用户输入，图片生成会从中解析提示词。"], ["tools", "array", "可选，传入 web_search 可开启联网搜索。"], ["stream", "boolean", "可选，是否流式返回。"]],
    output: [["id", "string", "响应 ID。"], ["output", "array", "Responses 兼容输出。"], ["status", "string", "响应状态。"]],
    example: (base, key) => `curl ${base}/v1/responses \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-6-mini","input":"搜索 ChatGPT 最新动态","tools":[{"type":"web_search"}]}'`,
  },
  {
    title: "图片生成", method: "POST", path: "/v1/images/generations",
    input: [["prompt", "string", "图片生成提示词。"], ["model", "string", "可选，默认为生图模型。"], ["n", "integer", "可选，1–10 张，默认 1 张。兼容整数字符串，0 和空值按 1 张处理。每次最多并行 4 张，共享时间预算；指定 SVG 时限 1 张。"], ["size", "string", "可选，图片尺寸。"], ["quality", "string", "可选，默认 auto。"], ["response_format", "string", "可选，默认 b64_json。"]],
    output: [["data", "array", "图片结果列表。"], ["data[].b64_json", "string", "base64 图片内容。"], ["data[].url", "string", "部分配置下返回图片 URL。"]],
    example: (base, key) => `curl ${base}/v1/images/generations \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-image-2.6","prompt":"一张极简产品海报","n":1}'`,
  },
  {
    title: "图片编辑", method: "POST", path: "/v1/images/edits",
    input: [["image", "file | file[] | URL", "参考图，支持 multipart 上传，也支持 JSON 图片链接。"], ["prompt", "string", "编辑提示词。"], ["model", "string", "可选，默认为生图模型。"], ["n", "integer", "可选，1–10 张，默认 1 张。兼容整数字符串，0 和空值按 1 张处理。每次最多并行 4 张，共享时间预算；指定 SVG 时限 1 张。"], ["size", "string", "可选，图片尺寸。"], ["quality", "string", "可选，默认 auto。"]],
    output: [["data", "array", "编辑后的图片结果列表。"], ["data[].b64_json", "string", "base64 图片内容。"], ["data[].url", "string", "部分配置下返回图片 URL。"]],
    example: (base, key) => `curl ${base}/v1/images/edits \\
  -H "Authorization: Bearer ${key}" \\
  -F "model=gpt-image-2.6" \\
  -F "prompt=改成赛博朋克夜景" \\
  -F "image=@./input.png"`,
  },
  {
    title: "语音合成", method: "POST", path: "/v1/audio/speech",
    input: [["input", "string", "要合成的文本，必填。"], ["voice", "string", "可选，官网音色 juniper/maple/cove/breeze/orbit/glimmer/ember/fathom/vale，也兼容 alloy/ash/coral 等 OpenAI 音色名。"], ["response_format", "string", "可选，音频格式，默认 mp3。"], ["model", "string", "可选，仅回显用途。"]],
    output: [["binary", "audio", "音频二进制内容，Content-Type 形如 audio/mpeg。"], ["error", "object", "失败时返回 { detail: { error } }。"]],
    example: (base, key) => `curl ${base}/v1/audio/speech \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"gpt-tts","input":"你好，这是一段语音合成的测试。","voice":"alloy"}' \\
  --output speech.mp3`,
  },
  {
    title: "语音转写", method: "POST", path: "/v1/audio/transcriptions",
    input: [["file", "file", "音频文件，必填，multipart 上传。"], ["response_format", "string", "可选，传 text 时返回纯文本。"], ["model", "string", "可选，仅回显用途。"]],
    output: [["text", "string", "转写出的文本内容。"]],
    example: (base, key) => `curl ${base}/v1/audio/transcriptions \\
  -H "Authorization: Bearer ${key}" \\
  -F "file=@speech.mp3" \\
  -F "model=gpt-transcribe"`,
  },
  {
    title: "任务状态查询", method: "GET", path: "/api/tasks?type={type}&ids={taskId1,taskId2}",
    input: [["type", "string", "可选，逗号分隔任务类型：image_generation、image_edit。"], ["ids", "string", "可选，逗号分隔数据库任务 ID；不传则返回当前用户任务。"]],
    output: [["items", "array", "任务列表，每个任务的 results 是关系化产物列表。"], ["missing_ids", "string[]", "查询指定 ids 时，返回未找到的任务 ID。"], ["items[].results[].url", "string", "图片或文件下载地址。"]],
    example: (base, key) => `curl "${base}/api/tasks?type=image_generation&ids=<task_id>" \\
  -H "Authorization: Bearer ${key}"`,
  },
  {
    title: "继续查询超时图片", method: "POST", path: "/api/tasks/{id}/resume-poll",
    input: [["id", "integer", "仅限当前用户 can_resume_poll 为 true 的单图任务。超时后 10 分钟内、resume_until 前可用一次。"]],
    output: [["id", "integer", "原任务 ID。继续查询最多 30 秒，不重新生成。通过任务状态查询获取结果。"]],
    example: (base, key) => `curl -X POST "${base}/api/tasks/<task_id>/resume-poll" -H "Authorization: Bearer ${key}"`,
  },
];

Alpine.data("docs", () => ({
  docs,
  base: location.origin,
  key: session.get().key,
  showKey: false,
  get displayKey() { return this.showKey ? this.key : "<API_KEY>"; },
  models: [],
  guides: [["overview", "接入说明"], ["authentication", "身份认证"], ["models", "可用模型"]],
  active: "overview",

  init() {
    api("/v1/models").then((result) => this.models = result.data.map((model) => model.id)).catch((error) => toast(error.message));
  },

  jump(id) {
    this.active = id;
    document.getElementById(id).scrollIntoView({ behavior: "smooth" });
  },
}));

/* ---------- 路由与全局状态 ---------- */
const ADMIN = "admin";

/** 路由表：page 对应 index.html 中的 <template id="page-<page>"> 与同名 Alpine 组件，role 为可访问角色，bare 表示不显示侧栏。 */
const routes = {
  "/login": { page: "login", bare: true },
  "/overview": { page: "overview", role: ADMIN },
  "/chat": { page: "chat" },
  "/accounts": { page: "accounts", role: ADMIN },
  "/quota": { page: "quota", role: ADMIN },
  "/a6": { page: "a6", role: ADMIN },
  "/keys": { page: "keys", role: ADMIN },
  "/gallery": { page: "gallery", role: ADMIN },
  "/monitor": { page: "monitor", role: ADMIN },
  "/logs": { page: "logs", role: ADMIN },
  "/settings": { page: "settings", role: ADMIN },
  "/docs": { page: "docs", role: ADMIN },
};

const adminNav = [
  { group: "运行中心" },
  { path: "/overview", label: "概览", icon: "layout-dashboard" },
  { path: "/monitor", label: "请求监控", icon: "activity" },
  { path: "/logs", label: "调用日志", icon: "scroll-text" },
  { group: "资源管理" },
  { path: "/accounts", label: "号池", icon: "users-round" },
  { path: "/quota", label: "额度监控", icon: "coins" },
  { path: "/keys", label: "访问密钥", icon: "key-round" },
  { path: "/a6", label: "A6 商户", icon: "plug-zap" },
  { group: "创作空间" },
  { path: "/chat", label: "创作台", icon: "message-circle" },
  { path: "/gallery", label: "图库", icon: "images" },
  { group: "系统" },
  { path: "/settings", label: "设置", icon: "settings-2" },
  { path: "/docs", label: "API 文档", icon: "book-open" },
];

const homeOf = (role) => role === ADMIN ? "/overview" : "/chat";

function parseChangelog(content) {
  return content.split(/^## /m).slice(1).map((block) => {
    const [title, ...lines] = block.split("\n");
    const [version, date = ""] = title.split(" - ");
    const items = lines.flatMap((line) => {
      const match = line.match(/^\+ \[(.+?)\] (.+)$/);
      return match ? [{ type: match[1], content: match[2] }] : [];
    });
    return { version, date, items };
  }).filter((release) => release.items.length);
}

Alpine.store("app", {
  session: session.get(),
  path: "",
  bare: true,
  navOpen: false,
  appearance: document.documentElement.dataset.appearance || "ivory",
  saveAppearance() {
    try {
      localStorage.setItem("chatgpt2api_appearance", this.appearance);
    } catch (error) {
      toast(`外观已切换，但无法保存：${error.message}`);
    }
  },
  queueCount: 0,
  queueFull: false,
  monitorAuto: true,
  openImageSettings: false,
  openLog: null,
  logFilter: null,
  setQueueCount(waiting, capacity) {
    this.queueCount = waiting;
    this.queueFull = capacity > 0 && waiting >= capacity;
  },
  version: "",
  latest: "",
  releases: [],
  releasesOpen: false,
  checking: false,
  get admin() {
    return this.session?.role === ADMIN;
  },
  get nav() {
    return !this.bare && this.admin;
  },
  get navItems() {
    return adminNav;
  },
  get hasUpdate() {
    const [latest, current] = [this.latest, this.version].map((value) => value.split(".").map(Number));
    const index = latest.findIndex((value, position) => value !== current[position]);
    return Boolean(this.latest) && index >= 0 && latest[index] > current[index];
  },
  async openReleases() {
    this.releasesOpen = true;
    this.checking = true;
    const base = "https://raw.githubusercontent.com/basketikun/chatgpt2api/main";
    const [version, changelog] = await Promise.all([fetch(`${base}/VERSION`).then((r) => r.text()), fetch(`${base}/CHANGELOG.md`).then((r) => r.text())]).finally(() => this.checking = false);
    this.latest = version.split("\n")[0];
    this.releases = parseChangelog(changelog);
  },
  logout() {
    session.clear();
    this.session = null;
    navigate("/login");
  },
});

const initialThemeMode = readThemeMode();
Alpine.store("theme", {
  mode: initialThemeMode,
  resolved: applyTheme(initialThemeMode),
  options: THEME_OPTIONS,
  set(mode) {
    if (!THEME_MODES.includes(mode)) return;
    this.mode = mode;
    try {
      localStorage.setItem(THEME_KEY, mode);
    } catch {}
    this.resolved = applyTheme(mode);
  },
  sync() {
    this.resolved = applyTheme(this.mode);
  },
});

colorSchemeQuery.addEventListener("change", () => {
  const store = Alpine.store("theme");
  if (store.mode === "system") store.sync();
});

addEventListener("storage", (event) => {
  if (event.key !== THEME_KEY) return;
  const store = Alpine.store("theme");
  store.mode = readThemeMode();
  store.sync();
});

Alpine.effect(() => {
  const root = document.documentElement;
  root.dataset.appearance = Alpine.store("app").appearance;
  document.querySelector('meta[name="theme-color"]').content = getComputedStyle(root).getPropertyValue("--color-surface").trim();
});

addEventListener("storage", (event) => {
  if (event.key === "chatgpt2api_appearance" || event.key === null) {
    Alpine.store("app").appearance = event.newValue === "white" ? "white" : "ivory";
  }
});

Alpine.store("toast", { items: [] });

Alpine.store("confirm", {
  open: false,
  title: "",
  text: "",
  ok: "",
  danger: true,
  resolve: null,
  done(result) {
    this.open = false;
    this.resolve(result);
  },
});

Alpine.store("lightbox", {
  open: false,
  images: [],
  index: 0,
  zoom: false,
  copied: false,
  _copyTimer: 0,
  get current() {
    return this.images[this.index] || null;
  },
  step(delta) {
    const next = this.index + delta;
    if (next < 0 || next >= this.images.length) return;
    this.index = next;
    this.zoom = false;
    this.copied = false;
    clearTimeout(this._copyTimer);
  },
  close() {
    this.open = false;
    this.zoom = false;
    this.copied = false;
    clearTimeout(this._copyTimer);
  },
  async copyPrompt() {
    const prompt = this.current?.prompt;
    if (!prompt) return;
    try {
      await writeClipboard(prompt);
      this.copied = true;
      clearTimeout(this._copyTimer);
      this._copyTimer = setTimeout(() => { this.copied = false; }, 1500);
    } catch (error) {
      toast(error.message);
    }
  },
});

Alpine.magic("time", () => fmtTime);
Alpine.magic("retryTime", () => fmtRetryTime);
Alpine.magic("short", () => fmtShort);
Alpine.magic("num", () => fmtNumber);
Alpine.magic("bytes", () => fmtBytes);
Alpine.magic("duration", () => fmtDuration);
Alpine.magic("md", () => markdown);
Alpine.magic("copy", (el) => (text) => copyText(text, el));
Alpine.magic("go", () => navigate);

/** 切换页面：校验登录与角色后加载页面模板和脚本，渲染进主内容区。 */
function navigate(target, replace = false) {
  const app = Alpine.store("app");
  app.session = session.get();
  let path = target;
  const route = routes[path];
  if (!app.session) path = "/login";
  else if (!route || path === "/login" || (route.role && route.role !== app.session.role)) path = homeOf(app.session.role);
  history[replace || path !== target ? "replaceState" : "pushState"](null, "", path);
  app.path = path;
  app.navOpen = false;
  document.title = (adminNav.find(item => item.path === path)?.label || "登录") + " · ChatGPT2API";
  const { page, bare = false } = routes[path];
  app.bare = bare;
  document.getElementById("view").innerHTML = document.getElementById(`page-${page}`).innerHTML;
  document.getElementById("view").scrollTop = 0;
}

document.addEventListener("click", (event) => {
  const link = event.target.closest("a[href^='/']");
  if (!link || link.target || link.hasAttribute("download") || event.metaKey || event.ctrlKey) return;
  event.preventDefault();
  navigate(link.getAttribute("href"));
});

addEventListener("popstate", () => location.pathname !== Alpine.store("app").path && navigate(location.pathname, true));

window.Alpine = Alpine;
Alpine.start();
fetch("/version").then((response) => response.json()).then((data) => Alpine.store("app").version = data.version);
navigate(location.pathname, true);

