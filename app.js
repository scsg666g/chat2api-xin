const get = (id) => document.getElementById(id);
const timeFormat = new Intl.DateTimeFormat("zh-CN", { timeZone: "Asia/Shanghai", dateStyle: "short", timeStyle: "medium" });
let editing = false;
let writing = false;
let signedIn = false;

function announce(message, error = false) {
  const node = get("notice");
  node.textContent = message;
  node.dataset.error = String(error);
  node.hidden = !message;
}

function page(admin) {
  signedIn = admin;
  get("login").hidden = admin;
  get("dashboard").hidden = !admin;
  get("logout").hidden = !admin;
}

async function api(path, body) {
  const res = await fetch("/api/" + path, body === undefined ? {} : {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  const result = await res.json();
  if (res.status === 401 && path !== "login") page(false);
  if (!res.ok) throw new Error(result.error || "请求失败");
  return result;
}

function render(data) {
  page(true);
  if (!editing) get("interval").value = data.interval;
  get("schedule").textContent = data.running ? "正在处理……" : data.interval
    ? "下次同步约 " + data.next_seconds + " 秒后" : "定时同步已关闭";
  get("compare").disabled = get("sync").disabled = data.running || writing;
  const last = data.last;
  const metric = [
    ["CPA 文件", "files"], ["已在 8001", "matched"], ["待导入", "missing"],
    ["CPA 未提供邮箱", "unknown"], ["匹配账号正常", "normal"], ["匹配账号限流", "limited"],
    ["匹配账号异常", "abnormal"], ["8001 号池总数", "target_total"],
  ];
  get("metrics").replaceChildren(...metric.map(([label, key]) => {
    const box = document.createElement("div");
    box.className = "metric";
    const value = document.createElement("strong");
    value.textContent = last?.comparison?.[key] ?? "—";
    box.append(label, value);
    return box;
  }));
  get("comparison-time").textContent = last?.at
    ? (last.mode === "compare" ? "最近对比 " : "最近同步 ") + timeFormat.format(new Date(last.at)) + "（北京时间）" : "";
  get("outcomes").textContent = last && last.mode !== "compare" && typeof last.added === "number"
    ? "新增 " + last.added + " · 更新 " + last.updated + " · 跳过 " + last.unchanged
      + (last.protected ? " · 保留已有账号 " + last.protected : "") + " · 失败 " + last.failed + (last.deferred ? " · 待下轮 " + last.deferred : "") : "";
  const errors = get("errors");
  errors.replaceChildren(...(last?.errors ?? []).map(message => {
    const item = document.createElement("li");
    item.textContent = message;
    return item;
  }));
  errors.hidden = !errors.children.length;
}

async function poll() {
  if (!signedIn || writing || document.hidden) return;
  try { render(await api("status")); }
  catch (error) { if (signedIn) announce(error.message, true); }
}

async function action(work) {
  if (writing) return;
  writing = true;
  get("save").disabled = get("compare").disabled = get("sync").disabled = true;
  announce("");
  try { await work(); }
  catch (error) { announce(error.message, true); }
  finally {
    writing = false;
    get("save").disabled = false;
    get("compare").disabled = get("sync").disabled = false;
    await poll();
  }
}

get("login").addEventListener("submit", (event) => {
  event.preventDefault();
  action(async () => {
    await api("login", { password: get("password").value });
    get("password").value = "";
    render(await api("status"));
  });
});
get("interval").addEventListener("input", () => { editing = true; });
get("settings").addEventListener("submit", (event) => {
  event.preventDefault();
  action(async () => {
    const data = await api("settings", { interval: get("interval").valueAsNumber });
    editing = false;
    render(data);
    announce("同步间隔已保存");
  });
});
get("compare").onclick = () => action(async () => render(await api("compare", {})));
get("sync").onclick = () => action(async () => render(await api("sync", {})));
get("logout").onclick = () => action(async () => { await api("logout", {}); page(false); });
api("status").then(render).catch(() => page(false));
setInterval(poll, 3000);
