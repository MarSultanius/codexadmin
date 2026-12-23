const $ = id => document.getElementById(id);
const q = new URLSearchParams(location.search);
let url = null;
try { const u = new URL(location.hash.slice(1)); if (/^https?:$/.test(u.protocol)) url = u; } catch {}
$('host').textContent = url ? url.hostname : '';
$('reason').textContent = q.get('reason') || 'Решение преподавателя';
const until = Number(q.get('until'));
$('until').textContent = until ? 'в ' + new Date(until).toLocaleTimeString('ru', { hour: '2-digit', minute: '2-digit' }) : 'когда разрешит преподаватель';
let open = false;
$('ask').onclick = async () => {
  if (open) return location.replace(url.href);
  $('ask').disabled = true;
  const ok = await chrome.runtime.sendMessage({ type: 'ask', host: url.hostname });
  $('status').textContent = ok ? 'Просьба отправлена преподавателю.' : 'Не удалось отправить. Поднимите руку.';
};
if (url) setInterval(async () => {
  if (open || !(await chrome.runtime.sendMessage({ type: 'check', url: url.href }))) return;
  open = true;
  $('ask').disabled = false;
  $('ask').textContent = 'Открыть сайт';
  $('status').textContent = 'Доступ открыт.';
}, 3000);
else $('ask').hidden = true;
