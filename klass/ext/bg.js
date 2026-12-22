// Правила вычисляет служба, расширение только исполняет их и подтверждает.
const BASE = 'http://127.0.0.1:47901';
const post = async (path, body) => {
  const r = await fetch(BASE + path, { method: 'POST', body: JSON.stringify(body), signal: AbortSignal.timeout(25000) });
  if (!r.ok) throw new Error(r.status);
  return r.json();
};
const wait = ms => new Promise(r => setTimeout(r, ms));
const page = r => 'blocked.html?' + new URLSearchParams({ rule: r.rule, reason: r.reason, until: r.until });

let ver = '', left = 0, host = '', rules = [], max = 0, running = false;

function toDNR(rs) {
  return rs.flatMap((r, i) => {
    const base = { priority: r.prio, condition: { regexFilter: r.regex, isUrlFilterCaseSensitive: true } };
    const on = (id, action, resourceTypes) => ({ ...base, id, action, condition: { ...base.condition, resourceTypes } });
    if (!r.block) return [on(2 * i + 1, { type: 'allow' }, ['main_frame', 'sub_frame'])];
    return [
      // Хэш остаётся внутри браузера, на сайт адрес не уходит.
      on(2 * i + 1, { type: 'redirect', redirect: { regexSubstitution: chrome.runtime.getURL(page(r)) + '#\\0' } }, ['main_frame']),
      on(2 * i + 2, { type: 'block' }, ['sub_frame']),
    ];
  });
}

async function setRules(rs) {
  const old = await chrome.declarativeNetRequest.getSessionRules();
  await chrome.declarativeNetRequest.updateSessionRules({ removeRuleIds: old.map(r => r.id), addRules: toDNR(rs) });
  rules = rs;
}

// Открытые вкладки: сначала правило уже действует, затем заменяем совпавшие.
async function sweep(tabs) {
  tabs = tabs.filter(t => /^https?:/.test(t.url || ''));
  if (!tabs.length) return 0;
  const verdicts = await post('/decide', tabs.map(t => t.url));
  const bad = tabs.map((t, i) => [t, verdicts[i]]).filter(([, v]) => v);
  await Promise.all(bad.map(([t, v]) =>
    chrome.tabs.update(t.id, { url: chrome.runtime.getURL(page(v)) + '#' + new URL(t.url).origin }).catch(() => {})));
  return bad.length;
}

async function countLeft() {
  const tabs = (await chrome.tabs.query({})).filter(t => /^https?:/.test(t.url || ''));
  left = tabs.length ? (await post('/decide', tabs.map(t => t.url))).filter(Boolean).length : 0;
}

async function command(c) {
  const done = (status, reason = '', data) => post('/result', { id: c.id, status, reason, data });
  try {
    if (c.type === 'listTabs') {
      const tabs = await chrome.tabs.query({});
      return done('Применено', '', tabs.filter(t => /^https?:/.test(t.url || '')).map(t =>
        ({ id: t.id, host: new URL(t.url).hostname, title: (t.title || '').slice(0, 60), active: t.active })));
    }
    if (c.type === 'closeTab') {
      const id = Number(c.args.tab);
      await chrome.tabs.remove(id);
      await wait(700);
      const still = await chrome.tabs.get(id).then(() => true, () => false);
      return done(still ? 'Частично' : 'Применено', still ? 'вкладка просит подтвердить закрытие: есть несохранённые данные' : '');
    }
    if (c.type === 'closeOthers') { // остаются вкладки задания
      const keep = (c.args.keep || '').split(',').filter(Boolean), tabs = await chrome.tabs.query({});
      const bad = tabs.filter(t => /^https?:/.test(t.url || '') && !keep.some(k => { const h = new URL(t.url).hostname; return h === k || h.endsWith('.' + k); }));
      if (bad.length === tabs.length) await chrome.tabs.create({});
      await chrome.tabs.remove(bad.map(t => t.id));
      return done('Применено');
    }
    if (c.type === 'openURL') {
      await chrome.tabs.create({ url: c.args.url });
      return done('Применено');
    }
    return done('Отклонено', 'неизвестная команда');
  } catch (e) {
    return done('Отклонено', /No tab/.test(e.message) ? 'вкладка уже закрыта' : 'ошибка браузера');
  }
}

async function loop() {
  if (running) return;
  running = true;
  for (;;) {
    try {
      const m = await post('/poll', { ver, left, host, tabs: (await chrome.tabs.query({})).length });
      if (m.ver !== ver) {
        await setRules(m.rules); max = m.max || 0;
        if (await sweep(await chrome.tabs.query({}))) await wait(1500);
        await countLeft();
        ver = m.ver;
        await chrome.storage.session.set({ rules });
      } else if (left) await countLeft();
      for (const c of m.cmds || []) command(c).catch(() => {});
      await chrome.storage.session.get('rules'); // обращение к API не даёт Edge усыпить расширение
    } catch {
      // Служба недоступна: действуем по последним правилам, но не дольше срока.
      if (!rules.length) rules = (await chrome.storage.session.get('rules')).rules || [];
      const live = rules.filter(r => !r.until || r.until > Date.now());
      if (live.length !== rules.length) await setRules(live).catch(() => {});
      if (!live.length) max = 0;
      ver = '';
      await wait(2000);
    }
  }
}

async function active() {
  const [t] = await chrome.tabs.query({ active: true, lastFocusedWindow: true });
  const h = /^https?:/.test(t?.url || '') ? new URL(t.url).hostname : '';
  if (h !== host) { host = h; post('/status', { left, host }).catch(() => {}); }
}

// url меняется и при переходах внутри страницы без перезагрузки.
chrome.tabs.onUpdated.addListener((id, info, tab) => {
  if (info.url && rules.length) sweep([tab]).catch(() => {});
  if (info.url) active();
});
// Предел вкладок закрывает только новую: открытые раньше вкладки с работой не трогаем.
chrome.tabs.onCreated.addListener(async t => {
  if (!max || (await chrome.tabs.query({})).length <= max) return;
  await chrome.tabs.remove(t.id).catch(() => {});
  post('/toomany', {}).catch(() => {});
});
chrome.tabs.onActivated.addListener(active);
chrome.windows.onFocusChanged.addListener(active);
chrome.runtime.onMessage.addListener((m, from, reply) => {
  const act = m.type === 'ask' ? post('/ask', m.host) : m.type === 'check' ? post('/decide', [m.url]).then(v => !v[0]) : null;
  if (!act) return;
  act.then(reply, () => reply(null));
  return true;
});
chrome.alarms.create('loop', { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener(loop);
chrome.runtime.onStartup.addListener(loop);
chrome.runtime.onInstalled.addListener(loop);
loop();
