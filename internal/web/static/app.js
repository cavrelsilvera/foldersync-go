'use strict';
const $ = id => document.getElementById(id);
let state = null, lastSeq = 0, logs = [], pin = '', allowExpired = false, srvDirty = false, sftpDirty = false, editing = null, browse = null;
let savedWebDAV = null, netLoaded = false;

function el(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const k in (props || {})) {
    if (k === 'class') e.className = props[k];
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), props[k]);
    else if (props[k] !== false && props[k] != null) e.setAttribute(k, props[k]);
  }
  for (const kid of kids) if (kid != null) e.append(kid);
  return e;
}

async function api(path, body) {
  const opt = body === undefined ? {} : {
    method: 'POST', body: JSON.stringify(body),
    headers: { 'Content-Type': 'application/json', 'X-FolderSync': '1' } };
  const r = await fetch(path, opt);
  if (r.status === 401) { location.reload(); throw new Error('signed out'); }
  const j = await r.json();
  if (!r.ok) throw Object.assign(new Error(j.error || 'request failed'), { data: j });
  return j;
}

function msg(id, text, kind) { const m = $(id); m.textContent = text || ''; m.className = 'msg ' + (kind || ''); }

function ago(t) {
  const s = (Date.now() - new Date(t).getTime()) / 1000;
  if (s < 10) return 'just now';
  if (s < 90) return Math.round(s) + ' seconds ago';
  if (s < 5400) return Math.round(s / 60) + ' minutes ago';
  if (s < 129600) return Math.round(s / 3600) + ' hours ago';
  return new Date(t).toLocaleString([], { hour12: true });
}

const plural = (n, w) => n + ' ' + w + (n === 1 ? '' : 's');
const arrows = { 'two-way': '⇄', upload: '→', download: '←' };
const conflictNames = { 'keep-both': 'keep both', newest: 'newest wins', local: 'this machine wins', remote: 'Server copy wins', skip: 'skip and report' };

function pairCard(p) {
  const st = p.status, sum = st.summary;
  let stat, cls = 'stat muted';
  if (p.disabled) stat = 'Inactive: this pair does not sync until you set it to Active.';
  else if (st.running) stat = 'Syncing…';
  else if (st.queued) stat = 'Queued…';
  else if (retrying(st)) { stat = 'Server unavailable: ' + retryText(st); cls = 'stat warn'; }
  else if (st.lastError) { stat = st.errorText || st.lastError; cls = 'stat err'; }
  else if (st.lastEnd && !st.lastEnd.startsWith('0001')) {
    stat = 'Last checked ' + ago(st.lastEnd) + '. ' + plural(sum.files, 'file') + '. Last run: ' + sum.uploaded + ' up, ' +
      sum.downloaded + ' down, ' + (sum.deletedLocal + sum.deletedRemote) + ' deleted' +
      (sum.conflicts ? ', ' + plural(sum.conflicts, 'conflict') : '') + (sum.warnings ? ', ' + plural(sum.warnings, 'warning') : '') + '.';
  } else stat = 'Waiting for the first sync';
  const tag = p.direction === 'two-way' ? conflictNames[p.conflict]
    : p.moveSource ? 'move' : { 'upload-once': 'copy each version once' }[p.oneWayMode] || p.oneWayMode;
  return el('div', { class: p.disabled ? 'card pair inactive' : 'card pair' },
    el('div', { class: 'top' },
      el('div', null,
        el('div', { class: 'name' }, p.name, el('span', { class: 'tag' }, tag),
          p.followLinks ? el('span', { class: 'tag' }, 'follows links') : null,
          p.disabled ? el('span', { class: 'tag inactive' }, 'Inactive') : null),
        el('div', { class: 'paths' }, el('code', null, p.local), el('span', { class: 'arrow' }, arrows[p.direction]), el('code', null, profileName(p) + ' ' + p.remote))),
      el('div', { class: 'actions' },
        st.needsConfirm ? el('button', { class: 'danger', disabled: p.disabled || st.running || st.queued, onclick: () => act('sync', { id: p.id, allowDeletes: true }) }, 'Sync and allow deletes') : null,
        el('button', { disabled: p.disabled || st.running || st.queued, title: p.disabled ? 'Set this pair to Active to sync it' : '',
          onclick: () => act('sync', { id: p.id }) }, 'Sync now'),
        retrying(st) && !p.disabled ? el('button', { title: 'Check the server again now instead of waiting for the next retry.',
          onclick: () => act('retry', { id: p.id }) }, 'Retry now') : null,
        el('button', { onclick: () => toggleDisabled(p) }, p.disabled ? 'Set active' : 'Set inactive'),
        el('button', { onclick: () => act('pause', { id: p.id, paused: !p.paused }) }, p.paused ? 'Include in Sync all' : 'Skip in Sync all'),
        el('button', { onclick: () => openPair(p) }, 'Edit'),
        el('button', { class: 'danger', onclick: () => removePair(p) }, 'Remove'))),
    el('div', { class: cls, title: st.lastError ? 'Details: ' + st.lastError : '' }, stat));
}

// retrying: the last run found the server unavailable and FolderSync checks again later.
function retrying(st) { return st.retryAt && !st.retryAt.startsWith('0001'); }
function retryText(st) {
  const wait = (new Date(st.retryAt) - Date.now()) / 1000;
  const when = wait >= 90 ? 'retrying in ' + Math.round(wait / 60) + ' min' : wait > 1 ? 'retrying in ' + Math.round(wait) + ' s' : 'retrying now';
  return when + ' (last tried ' + new Date(st.retryTried).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', hour12: true }) + ')';
}

async function act(what, body) {
  try { await api('/api/pairs/' + what, body); refresh(); } catch (e) { alertMsg(e.message); }
}
function alertMsg(t) { $('offline').textContent = t; $('offline').hidden = false; setTimeout(() => { $('offline').hidden = true; }, 6000); }

async function toggleDisabled(p) {
  if (!p.disabled && (p.status.running || p.status.queued) &&
      !confirm(p.name + ' is syncing or waiting to sync. Setting it inactive stops that sync; partly transferred files continue when you set it to Active and sync again.')) return;
  act('disable', { id: p.id, disabled: !p.disabled });
}

async function removePair(p) {
  if (!confirm('Remove the folder pair "' + p.name + '"?\nFiles on this machine and on the server stay where they are.')) return;
  act('delete', { id: p.id });
}

function render() {
  const s = state;
  $('machine').textContent = s.machine;
  $('ver').textContent = 'FolderSync ' + s.version;
  $('dataDir').textContent = s.dataDir;
  const box = $('pairs');
  box.replaceChildren();
  if (!s.pairs.length) {
    box.append(el('div', { class: 'card empty' }, s.connections.some(c => c.address)
      ? 'No folder pairs yet. Add one to start syncing.'
      : 'Set up the server connection below, then add a folder pair.'));
  }
  for (const p of s.pairs) box.append(pairCard(p));
  $('addPair').disabled = !s.connections.some(c => c.address);
  $('syncAll').disabled = !s.pairs.some(p => !p.paused && !p.disabled && !p.status.running && !p.status.queued && !p.status.needsConfirm && !p.status.authFailed);

  const busy = s.pairs.some(p => p.status.running), bad = s.pairs.some(p => p.status.lastError);
  const c = $('conn');
  c.textContent = busy ? 'syncing' : bad ? 'needs attention' : 'ready';
  c.className = 'pill ' + (bad ? 'err' : 'ok');

  renderProfileOptions('srvProfile', 'webdav');
  renderProfileOptions('sftpProfile', 'sftp');
  if (!srvDirty && !$('srvProfile').value) displayWebDAV(s.server);
  if (!sftpDirty && !$('sftpProfile').value) displaySFTP(s.sftp);
  renderProfileOptions('netProfile', 'network');
  if (!netLoaded) {
    netLoaded = true;
    selectNetwork($('netProfile').value);
  }
}

function renderProfileOptions(control, protocol) {
  const select = $(control);
  const profiles = state.connections.filter(profile => profile.protocol === protocol);
  const items = profiles.map(p => [p.id, profileLabel(p)]).concat([['new', 'New connection…']]);
  const key = JSON.stringify(items);
  if (select.dataset.profiles !== key) {
    fillSelect(select, items);
    select.dataset.profiles = key;
  }
}

function profileLabel(profile) {
  return profile.address ? profile.name + ' (' + profile.address + ')' : profile.name;
}

function profileName(pair) {
  const protocol = pair.transport || 'webdav';
  const selected = state.connections.find(p => p.protocol === protocol && p.id === (pair.connectionId || ''));
  if (selected) return selected.name;
  return protocol === 'sftp' ? 'SFTP' : protocol === 'network' ? 'Network folder' : 'WebDAV';
}

function displayWebDAV(s) {
  savedWebDAV = s;
  $('srvUrl').value = s.url;
  $('srvUser').value = s.username;
  $('srvPass').placeholder = s.hasPassword ? 'Saved for this connection' : '';
  $('srvLimit').value = s.limitKBps ? s.limitKBps / 1024 : '';
  const proxy = s.proxy || {};
  $('srvProxy').value = proxy.mode || '';
  $('srvProxyHost').value = proxy.host || '';
  $('srvProxyPort').value = proxy.port || '';
  $('srvProxyUser').value = proxy.username || '';
  $('srvProxyPass').value = '';
  $('srvProxyPass').placeholder = s.hasProxyPassword ? 'Saved' : '';
  $('srvProxyManual').hidden = $('srvProxy').value !== 'manual';
  pin = s.pinned;
  allowExpired = s.allowExpired;
  showPin();
  $('certWarn').textContent = s.certWarning;
  $('certWarn').hidden = !s.certWarning;
  $('srvState').textContent = s.url ? (s.hasPassword ? '' : 'Password missing') : 'Connection setup';
  $('srvName').disabled = !$('srvProfile').value;
  if (!$('srvProfile').value) $('srvName').value = 'Default WebDAV';
}

function displaySFTP(s) {
  $('sftpAddress').value = s.address;
  $('sftpUser').value = s.username;
  $('sftpFingerprint').value = s.fingerprint;
  $('sftpLimit').value = s.limitKBps ? s.limitKBps / 1024 : '';
  $('sftpPassword').placeholder = s.hasPassword ? 'Saved for this connection' : '';
  $('sftpName').disabled = !$('sftpProfile').value;
  if (!$('sftpProfile').value) $('sftpName').value = 'Default SFTP';
}

async function selectProfile(protocol, id) {
  const webdav = protocol === 'webdav';
  const select = $(webdav ? 'srvProfile' : 'sftpProfile');
  const name = $(webdav ? 'srvName' : 'sftpName');
  const message = webdav ? 'srvMsg' : 'sftpMsg';
  const fields = webdav
    ? ['srvProfile', 'srvName', 'srvUrl', 'srvUser', 'srvPass', 'srvProxy', 'srvProxyHost', 'srvProxyPort', 'srvProxyUser', 'srvProxyPass', 'srvTest', 'srvSave', 'pinClear']
    : ['sftpProfile', 'sftpName', 'sftpAddress', 'sftpUser', 'sftpPassword', 'sftpFingerprint', 'sftpTest', 'sftpSave'];
  if (webdav) {
    srvDirty = true;
    $('certBox').hidden = true;
    $('srvSteps').hidden = true;
    $('srvPass').value = '';
  } else {
    sftpDirty = true;
    $('sftpOffered').hidden = true;
    $('sftpPassword').value = '';
  }
  select.value = id;
  if (id !== '' && select.value !== id) {
    msg(message, 'The saved connection list could not be loaded. Refresh the page.', 'err');
    return;
  }
  for (const field of fields) $(field).disabled = true;
  try {
    const settings = await api('/api/connection?' + new URLSearchParams({ transport: protocol, id }));
    const profile = state.connections.find(p => p.id === id && p.protocol === protocol);
    name.value = profile ? profile.name : '';
    if (webdav) displayWebDAV(settings);
    else displaySFTP(settings);
    msg(message, '');
  } catch (e) {
    msg(message, e.message, 'err');
  } finally {
    for (const field of fields) $(field).disabled = false;
    name.disabled = !id;
  }
}

function showPin() {
  $('pinRow').hidden = !pin;
  $('pinVal').textContent = pin ? 'SHA-256 ' + pin.match(/.{1,2}/g).join(':').toUpperCase() : '';
  const info = $('pinInfo'), rec = savedWebDAV && savedWebDAV.pinnedCert;
  info.replaceChildren();
  if (!pin) return;
  if (!rec || !rec.subject || savedWebDAV.pinned !== pin) {
    info.textContent = savedWebDAV && savedWebDAV.pinned === pin ? 'FolderSync accepts only this certificate.' : 'Not saved yet.';
    return;
  }
  const expired = new Date(rec.notAfter) < new Date();
  info.append(rec.subject + ', issued by ' + rec.issuer + '. Valid until ',
    el('span', { class: expired ? 'msg err' : '' }, fmtDate(rec.notAfter) + (expired ? ' (expired)' : '')),
    '.' + (rec.approvedAt.startsWith('0001') ? '' : ' Approved on ' + fmtDate(rec.approvedAt)) + (rec.reasons && rec.reasons.length ? ', needed because: ' + rec.reasons.join(', ') + '.' : '') +
    ' FolderSync accepts only this certificate; after you renew the certificate on the server, remove this approval and test again.');
}

function renderLog() {
  const only = $('logFilter').checked, box = $('log');
  const rows = logs.filter(l => !only || l.level !== 'info').slice(-400).reverse();
  box.replaceChildren();
  if (!rows.length) { box.append(el('div', { class: 'muted pad' }, 'No activity yet.')); return; }
  for (const l of rows) {
    box.append(el('div', { class: 'line ' + l.level },
      el('span', { class: 'muted' }, new Date(l.time).toLocaleTimeString([], { hour12: true })),
      el('span', { class: 'muted p' }, l.pair), el('span', { class: 'm' }, l.msg)));
  }
}

async function refresh() {
  try {
    state = await api('/api/state');
    $('offline').hidden = true;
    render();
    refreshLogInfo().catch(() => {});
    const fresh = await api('/api/log?after=' + lastSeq);
    if (fresh.length) {
      if (fresh[0].seq < lastSeq) logs = [];
      logs = logs.concat(fresh).slice(-2000);
      lastSeq = fresh[fresh.length - 1].seq;
      renderLog();
    }
  } catch (e) {
    $('offline').textContent = 'The engine does not answer. The page reconnects when it runs again.';
    $('offline').hidden = false;
    $('conn').textContent = 'offline'; $('conn').className = 'pill err';
    lastSeq = 0; logs = [];
  }
}

// ---- server connection ----
function srvInput() {
  const pw = $('srvPass').value;
  const proxyPw = $('srvProxyPass').value;
  const proxy = { mode: $('srvProxy').value };
  if (proxy.mode === 'manual') Object.assign(proxy, { host: $('srvProxyHost').value.trim(), port: Number($('srvProxyPort').value) || 0, username: $('srvProxyUser').value.trim() });
  return { connectionId: $('srvProfile').value, name: $('srvName').value.trim(), url: $('srvUrl').value.trim(), username: $('srvUser').value.trim(), password: pw ? pw : null, pinned: pin, allowExpired: allowExpired && !!pin,
    proxy, proxyPassword: proxyPw ? proxyPw : null, limitKBps: Math.round((Number($('srvLimit').value) || 0) * 1024) };
}

const allSteps = ['Address', 'DNS lookup', 'TCP connection', 'TLS handshake', 'Certificate', 'WebDAV sign-in'];

function showSteps(r) {
  const box = $('srvSteps');
  box.replaceChildren();
  const done = new Map(r.steps.map(st => [st.name, st]));
  const failed = r.steps.some(st => !st.ok);
  for (const name of allSteps.concat(r.steps.map(st => st.name).filter(n => !allSteps.includes(n)))) {
    const st = done.get(name);
    const later = allSteps.slice(allSteps.indexOf(name) + 1).some(n => done.has(n));
    if (!st && (later || !failed)) continue; // skipped on purpose, e.g. DNS for an IP address
    box.append(el('div', { class: 'step ' + (st ? (st.ok ? 'ok' : 'bad') : 'skip') },
      el('span', { class: 'mark' }, st ? (st.ok ? '\u2713' : '\u2717') : '\u2013'),
      el('span', null, name),
      el('span', { class: 'd' }, st ? st.detail : 'not reached')));
  }
  box.hidden = false;
}

async function testServer(input = srvInput()) {
  msg('srvMsg', 'Testing\u2026'); $('certBox').hidden = true; $('srvSteps').hidden = true;
  try {
    const r = await api('/api/server/test', input);
    showSteps(r);
    if (r.ok) { msg('srvMsg', 'Connection works.', 'ok'); return true; }
    if (r.cert && r.needsApproval) showCert(r.cert);
    const failed = r.steps.find(st => !st.ok);
    msg('srvMsg', 'The test stopped at: ' + (failed ? failed.name : 'unknown') + '.', 'err');
  } catch (e) { msg('srvMsg', e.message, 'err'); }
  return false;
}

const fmtDate = t => new Date(t).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });

function showCert(c) {
  const box = $('certBox');
  const dateBad = c.problems.some(p => p.code === 'expired' || p.code === 'not-yet-valid');
  const expired = c.problems.some(p => p.code === 'expired');
  const approve = async () => { pin = c.fingerprint; allowExpired = dateBad; srvDirty = true; showPin(); box.hidden = true; await testServer(); };
  const left = c.daysLeft < 0 ? ' (expired)' : ' (' + c.daysLeft + ' days left)';
  let action;
  if (dateBad) {
    const btn = el('button', { class: 'danger', disabled: true, onclick: approve },
      expired ? 'Use the expired certificate anyway' : 'Use this certificate anyway');
    const chk = el('input', { type: 'checkbox', onchange: ev => { btn.disabled = !ev.target.checked; } });
    action = el('div', null,
      el('div', null, expired
        ? 'Fix: renew the certificate on the server (DSM: Control Panel, Security, Certificate), then test again.'
        : 'Fix: correct the date and time on this machine and on the server, then test again.'),
      el('label', { class: 'check' }, chk,
        'I checked the SHA-256 fingerprint against DSM and accept a certificate that is outside its validity dates.'),
      btn);
  } else {
    action = el('div', null,
      el('div', null, 'Compare the fingerprint with the one in DSM under Control Panel, Security, Certificate. Approve it only when both match.'),
      el('button', { onclick: approve }, 'Approve this certificate'));
  }
  box.className = 'banner ' + (dateBad ? 'error' : 'warn');
  box.replaceChildren(
    el('strong', null, dateBad ? (expired ? 'The server certificate has expired.' : 'The server certificate is not valid yet.')
      : 'This machine does not trust the server certificate.'),
    el('ul', null, ...c.problems.map(p => el('li', { class: (p.code === 'expired' || p.code === 'not-yet-valid') ? 'date' : '' }, p.text))),
    el('dl', null,
      el('dt', null, 'Issued to'), el('dd', null, c.subject),
      el('dt', null, 'Issued by'), el('dd', null, c.issuer + (c.selfSigned ? ' (self-signed)' : '')),
      el('dt', null, 'Host names'), el('dd', null, c.names.length ? c.names.join(', ') : 'none'),
      el('dt', null, 'Valid from'), el('dd', null, fmtDate(c.notBefore)),
      el('dt', null, 'Valid until'), el('dd', null, fmtDate(c.notAfter) + left),
      el('dt', null, 'SHA-256'), el('dd', null, el('code', null, c.fingerprint.match(/.{1,2}/g).join(':').toUpperCase())),
      el('dt', null, 'Chain sent'), el('dd', null, ...c.chain.map((x, i) => el('div', { class: (x.expired || x.notYet) ? 'msg err' : '' },
        (i + 1) + '. ' + x.role + ': ' + x.subject + ', valid ' + fmtDate(x.notBefore) + ' to ' + fmtDate(x.notAfter) +
        (x.expired ? ' (expired)' : x.notYet ? ' (not valid yet)' : ''))))),
    action);
  box.hidden = false;
}

async function saveServer() {
  const input = srvInput();
  if (!(await testServer(input))) { msg('srvMsg', $('srvMsg').textContent + ' Not saved.', 'err'); return; }
  try {
    const result = await api('/api/server', input);
    await refresh();
    await selectProfile('webdav', result.connectionId);
    msg('srvMsg', 'WebDAV connection saved.', 'ok');
  } catch (e) { msg('srvMsg', e.message, 'err'); }
}

const netFields = ['netProfile', 'netName', 'netPath', 'netTest', 'netSave'];

// Network folders have only named connections and no sign-in.
async function selectNetwork(id) {
  $('netProfile').value = id;
  for (const field of netFields) $(field).disabled = true;
  try {
    const settings = await api('/api/connection?' + new URLSearchParams({ transport: 'network', id }));
    const profile = state.connections.find(p => p.id === id && p.protocol === 'network');
    $('netName').value = profile ? profile.name : '';
    $('netPath').value = settings.path || '';
    msg('netMsg', '');
  } catch (e) {
    msg('netMsg', e.message, 'err');
  } finally {
    for (const field of netFields) $(field).disabled = false;
  }
}

async function networkAction(save) {
  const body = { connectionId: $('netProfile').value, name: $('netName').value.trim(), path: $('netPath').value.trim() };
  msg('netMsg', 'Opening the network folder…');
  for (const field of netFields) $(field).disabled = true;
  try {
    if (save) {
      const result = await api('/api/network', body);
      await refresh();
      await selectNetwork(result.connectionId);
      msg('netMsg', 'Network folder saved. Select it in the folder pair you want to use.', 'ok');
    } else {
      const result = await api('/api/network/test', body);
      msg('netMsg', result.message + (result.detail ? ' (' + result.detail + ')' : ''), result.ok ? 'ok' : 'err');
    }
  } catch (e) {
    msg('netMsg', e.message, 'err');
  } finally {
    for (const field of netFields) $(field).disabled = false;
  }
}

async function sftpAction(save) {
  const body = {
    connectionId: $('sftpProfile').value, name: $('sftpName').value.trim(),
    address: $('sftpAddress').value.trim(),
    username: $('sftpUser').value.trim(),
    fingerprint: $('sftpFingerprint').value.trim(),
    limitKBps: Math.round((Number($('sftpLimit').value) || 0) * 1024),
    password: $('sftpPassword').value || null,
  };
  const offered = $('sftpOffered');
  offered.hidden = true;
  msg('sftpMsg', 'Connecting to the SFTP server…');
  for (const id of ['sftpProfile', 'sftpName', 'sftpAddress', 'sftpUser', 'sftpFingerprint', 'sftpPassword', 'sftpTest', 'sftpSave']) $(id).disabled = true;
  try {
    if (save) {
      const result = await api('/api/sftp', body);
      await refresh();
      await selectProfile('sftp', result.connectionId);
      msg('sftpMsg', 'SFTP connection saved.', 'ok');
    } else {
      const result = await api('/api/sftp/test', body);
      msg('sftpMsg', result.ok ? 'SFTP sign-in succeeded. Select Save connection to apply.' + (result.resumeText ? ' ' + result.resumeText : '') : result.error, result.ok ? 'ok' : 'err');
      if (!result.ok && result.fingerprint) {
        offered.textContent = result.fingerprint;
        offered.hidden = false;
      }
    }
  } catch (e) {
    msg('sftpMsg', e.message, 'err');
  } finally {
    for (const id of ['sftpProfile', 'sftpName', 'sftpAddress', 'sftpUser', 'sftpFingerprint', 'sftpPassword', 'sftpTest', 'sftpSave']) $(id).disabled = false;
    $('sftpName').disabled = !$('sftpProfile').value;
  }
}

// ---- folder pair dialog ----
function pairVisibility() {
  const direction = $('pDirection').value;
  const two = direction === 'two-way';
  $('pModeWrap').hidden = two; $('pConflictWrap').hidden = !two;
  const once = $('pUploadOnce');
  once.hidden = once.disabled = direction !== 'upload';
  if (once.disabled && $('pMode').value === once.value) $('pMode').value = 'copy';
  moveVisibility();
}

// Move is Copy plus the pair's move-source option; the config keeps the
// fields older builds read.
const modeTips = {
  copy: 'Copies new and changed files. Files that exist only on the destination stay there.',
  'upload-once': "New or changed source files get one delivery. Moving or deleting the delivered copy won't resend it.",
  move: 'Copies each file, checks it arrived, then moves the original to .fsync-trash.',
  mirror: 'Matches the source. If a file exists only on the destination, it moves to trash.',
};
function moveVisibility() {
  const direction = $('pDirection').value;
  const move = direction !== 'two-way' && $('pMode').value === 'move';
  $('pModeNote').textContent = direction === 'two-way' ? '' : modeTips[$('pMode').value] || '';
  $('pMoveWrap').hidden = !move;
  $('pMoveOnceWrap').hidden = direction !== 'upload';
  $('pTrashNote').hidden = $('pMovePermanent').checked;
  $('pDeletePermanentWrap').hidden = move;
}

function modeChanged() {
  if ($('pMode').value === 'move' && !editing?.moveSource) {
    const side = $('pDirection').value === 'download' ? 'the server' : 'this computer';
    if (!confirm('Each file this pair sends from now on is removed from ' + side +
        ' once its copy is checked on the other side. It goes to the .fsync-trash folder there unless you also choose to delete permanently.\n\n' +
        'Files that are already on both sides, files that fail, and files that change during the transfer stay where they are.')) {
      $('pMode').value = 'copy';
    } else if (Number($('pTrashDays').value) === 0) $('pTrashDays').value = 7;
  }
  moveVisibility();
}

// ---- folder tree: one level at a time, unticked folders are excluded ----
let tree = { roots: [], exclude: [], gen: 0 };
// The sides the tree lists, as core.TreeSides: the source, plus the other
// side when the sync can delete there.
function treeSides() {
  const dir = $('pDirection').value, mirror = $('pMode').value === 'mirror';
  return (dir !== 'download' || mirror ? 'L' : '') + (dir !== 'upload' || mirror ? 'S' : '');
}

function treeSource() {
  const local = $('pLocal').value.trim(), remote = $('pRemote').value.trim();
  const server = $('pConnection').selectedIndex >= 0 ? remote : '';
  return tree.sides.includes('L') && local ? local : tree.sides.includes('S') ? server : '';
}

const treeUses = side => (tree.sides || '').includes(side);

async function loadTree() {
  tree.sides = treeSides();
  const gen = ++tree.gen, root = treeSource();
  tree.roots = [];
  $('pTreeTitle').textContent = root ? 'Subfolders of ' + root : 'Subfolders';
  if (!root) {
    renderTree('Choose the folder first.');
    return;
  }
  renderTree('Loading folders…');
  try {
    const rows = await api('/api/pairs/subfolders', { pair: formPair(), rel: '' });
    if (gen !== tree.gen) return;
    tree.roots = rows.map(row => ({ row, depth: 0, children: [], open: false, loaded: false }));
    renderTree('This folder has no subfolders.');
  } catch (e) {
    if (gen === tree.gen) renderTree('Could not read the folder: ' + e.message);
  }
}

function treeNodes(nodes = tree.roots, out = []) {
  for (const n of nodes) { out.push(n); treeNodes(n.children, out); }
  return out;
}

async function toggleOpen(node) {
  node.open = !node.open;
  if (node.open && !node.loaded) {
    const gen = tree.gen;
    try {
      const rows = await api('/api/pairs/subfolders', { pair: formPair(), rel: node.row.rel });
      if (gen !== tree.gen) return;
      node.children = rows.map(row => ({ row, depth: node.depth + 1, children: [], open: false, loaded: false }));
      node.loaded = true;
      await restate();
    } catch (e) { node.open = false; msg('pairMsg', e.message, 'err'); }
  }
  renderTree();
}

const tickable = n => $('pSubfolders').checked && !n.row.inherited && n.row.state !== 'byPattern' && n.row.state !== 'alwaysSkipped';

async function toggleTick(node) {
  if (!tickable(node)) return;
  try {
    tree.exclude = await api('/api/pairs/exclude', { list: tree.exclude, rel: node.row.rel, exclude: node.row.state !== 'excluded' });
    await restate();
  } catch (e) { msg('pairMsg', e.message, 'err'); }
  renderTree();
}

// restate works out the loaded rows' states again, after a tick or a
// pattern change.
async function restate() {
  const nodes = treeNodes();
  if (!nodes.length) return;
  try {
    const rows = await api('/api/pairs/folder-states', { pair: formPair(), rows: nodes.map(n => n.row) });
    rows.forEach((row, i) => { nodes[i].row = row; });
  } catch { /* a bad pattern; its note says so */ }
}

function renderTree(empty) {
  if (empty !== undefined) tree.empty = empty;
  const box = $('pTreeRows'), on = $('pSubfolders').checked;
  $('pTree').classList.toggle('off', !on);
  box.replaceChildren();
  const add = nodes => {
    for (const n of nodes) {
      const r = n.row, state = r.state;
      const check = el('input', { type: 'checkbox', 'aria-label': r.name, disabled: !tickable(n) });
      check.checked = state === 'included' || state === 'partial';
      check.indeterminate = state === 'partial';
      check.onclick = ev => { ev.preventDefault(); toggleTick(n); };
      let tag = null;
      if (!r.inherited) {
        if (state === 'excluded') tag = 'excluded';
        else if (state === 'byPattern') tag = 'by pattern ' + (r.pattern || '');
        else if (state === 'alwaysSkipped') tag = 'always skipped';
      }
      const canOpen = state !== 'alwaysSkipped' && !(n.loaded && !n.children.length);
      const exp = el('button', { type: 'button', class: 'exp', 'aria-label': (n.open ? 'Fold ' : 'Open ') + r.name, tabindex: '-1' }, canOpen ? (n.open ? '▾' : '▸') : '');
      if (canOpen) exp.onclick = () => toggleOpen(n);
      if (state === 'byPattern') check.title = 'Left out by a pattern. Change it in Ignore below.';
      box.append(el('div', { class: 'frow ' + (r.inherited && state === 'excluded' ? 'excluded inherited' : state), role: 'treeitem',
        style: 'padding-left:' + (8 + n.depth * 18) + 'px' }, exp, check, el('span', { class: 'name' }, r.name), tag && el('span', { class: 'tag' }, tag)));
      if (n.open) add(n.children);
    }
  };
  add(tree.roots);
  if (!tree.roots.length) box.append(el('div', { class: 'empty' }, tree.empty || ''));
  renderChips();
}

function renderChips() {
  const box = $('pChips');
  box.replaceChildren(...(tree.exclude.length ? tree.exclude.map(f => el('span', { class: 'tag' }, f))
    : [el('span', { class: 'muted' }, 'None. Every subfolder syncs.')]));
  tryName();
}

let tryGen = 0;
async function tryName() {
  const name = $('pTry').value.trim(), chip = $('pTryChip'), gen = ++tryGen;
  if (!name) { chip.hidden = true; return; }
  try {
    const r = await api('/api/pairs/why', { pair: formPair(), name });
    if (gen !== tryGen) return;
    chip.textContent = r.reason ? 'Left out: ' + r.reason : 'Synced';
    chip.className = 'chip ' + (r.reason ? 'out' : 'ok');
  } catch {
    if (gen !== tryGen) return;
    chip.textContent = 'Fix the pattern error first'; chip.className = 'chip out';
  }
  chip.hidden = false;
}

let patternTimer = 0;
function patternsChanged() {
  clearTimeout(patternTimer);
  patternTimer = setTimeout(async () => { await restate(); renderTree(); }, 300);
}

function pairConnections(id) {
  const profiles = state.connections.filter(c => c.protocol === $('pTransport').value && c.address);
  const select = $('pConnection');
  select.replaceChildren();
  for (const profile of profiles) {
    select.append(el('option', { value: profile.id }, profileLabel(profile)));
  }
  if (profiles.some(profile => profile.id === id)) select.value = id;
  $('pRemoteBrowse').disabled = !profiles.length;
}

function openPair(p) {
  editing = p || null;
  $('pairTitle').textContent = p ? 'Edit folder pair' : 'Add folder pair';
  $('pName').value = p ? p.name : '';
  $('pLocal').value = p ? p.local : '';
  $('pRemote').value = p ? p.remote : '';
  $('pTransport').value = p ? (p.transport || 'webdav') : (state.connections.find(c => c.address)?.protocol || 'webdav');
  pairConnections(p ? p.connectionId || '' : '');
  $('pDirection').value = p ? p.direction : 'upload';
  $('pMode').value = p?.moveSource ? 'move' : p ? p.oneWayMode : 'copy';
  $('pMoveOnce').checked = !!p?.moveSource && p.oneWayMode === 'upload-once';
  $('pConflict').value = p ? p.conflict : 'keep-both';
  $('pFollow').checked = p ? p.followLinks : false;
  $('pHard').checked = p ? p.preserveHardlinks : false;
  $('pSubfolders').checked = !p?.skipSubfolders;
  $('pRootFiles').checked = !p?.skipRootFiles;
  $('pSystem').checked = !p?.syncTempFiles;
  $('pMovePermanent').checked = !!p?.deleteSourcePermanently;
  $('pDeletePermanent').checked = !!p?.deletePermanently;
  $('pTrashDays').value = p?.trashDays || 0;
  $('pInclude').value = (p?.include || []).join('\n');
  $('pIgnore').value = (p?.ignore || []).join('\n');
  $('pTry').value = '';
  tree.exclude = [...(p?.excludeFolders || [])];
  checkFilters();
  msg('pairMsg', ''); pairVisibility();
  $('pairDlg').showModal();
  loadTree();
}

// formPair is the pair as the form shows it now.
function formPair() {
  let mode = $('pMode').value, move = false;
  if (mode === 'move') {
    move = true;
    mode = $('pDirection').value === 'upload' && $('pMoveOnce').checked ? 'upload-once' : 'copy';
  }
  return { ...(editing || {}),
    id: editing ? editing.id : '', paused: editing ? editing.paused : false,
    uploadFiles: editing?.uploadFiles ?? 0, downloadFiles: editing?.downloadFiles ?? 0,
    transport: $('pTransport').value, connectionId: $('pConnection').value,
    name: $('pName').value.trim(), local: $('pLocal').value.trim(), remote: $('pRemote').value.trim(),
    direction: $('pDirection').value, oneWayMode: mode, conflict: $('pConflict').value,
    followLinks: $('pFollow').checked, preserveHardlinks: $('pHard').checked,
    skipSubfolders: !$('pSubfolders').checked, skipRootFiles: !$('pRootFiles').checked, syncTempFiles: !$('pSystem').checked,
    moveSource: move, deleteSourcePermanently: move && $('pMovePermanent').checked,
    deletePermanently: move ? $('pMovePermanent').checked : $('pDeletePermanent').checked,
    trashDays: Math.max(0, Math.round(Number($('pTrashDays').value) || 0)),
    include: filterLines($('pInclude').value), ignore: filterLines($('pIgnore').value),
    excludeFolders: [...tree.exclude] };
}

async function savePair(ev) {
  ev.preventDefault();
  if ($('pConnection').selectedIndex < 0) {
    msg('pairMsg', 'Save a connection for this protocol first.', 'err');
    return;
  }
  const p = formPair();
  if (!checkFilters()) return;
  if (p.direction !== 'two-way' && p.oneWayMode === 'mirror' && !(editing && editing.oneWayMode === 'mirror' && editing.direction === p.direction) &&
      !confirm(p.deletePermanently
        ? 'Mirror mode permanently deletes files on the destination when the source does not have them. They do not go to .fsync-trash. Continue?'
        : 'Mirror mode moves files to trash on the destination when the source does not have them. Continue?')) return;
  try {
    if (editing) {
      msg('pairMsg', 'Checking\u2026');
      const pv = await api('/api/pairs/preview-change', p);
      msg('pairMsg', '');
      if (pv.localChanged || pv.remoteChanged || pv.protocolChanged || pv.connectionChanged) { askMove(p, pv); return; }
    }
    await savePairCreating(p); $('pairDlg').close(); refresh();
  } catch (e) { msg('pairMsg', e.message, 'err'); }
}

// savePairCreating saves a pair and offers to create a local folder that
// does not exist yet. Cancelling leaves the dialog open.
async function savePairCreating(body) {
  try {
    return await api('/api/pairs', body);
  } catch (e) {
    const dir = e.data && e.data.missingLocal;
    if (!dir) throw e;
    if (!confirm(dir + " doesn't exist. Create it?")) throw new Error('The local folder does not exist yet.');
    return await api('/api/pairs', { ...body, createLocal: true });
  }
}

// ---- a changed folder location: move, re-scan or cancel ----
function askMove(p, pv) {
  $('moveTitle').textContent = (pv.protocolChanged || pv.connectionChanged) ? 'The connection changed' : 'The folder location changed';
  const what = $('moveWhat');
  what.replaceChildren();
  const line = (label, from, to) => el('p', null, label + ': ', el('code', null, from), ' \u2192 ', el('code', null, to));
  if (pv.localChanged) what.append(line('Folder on this machine', pv.oldLocal, pv.newLocal));
  if (pv.remoteChanged) what.append(line('Folder on the server', pv.oldRemote, pv.newRemote));
  what.append(el('p', null, 'This pair has ' + plural(pv.tracked, 'synced file') + '.'));
  $('moveHow').textContent = pv.canMove ? pv.moveHow : (pv.moveHow || '');
  $('moveBlocked').textContent = pv.canMove ? '' : 'Not available: ' + pv.moveBlocked + '.';
  $('moveRescan').textContent = pv.rescanEffect;
  $('moveRunning').hidden = !pv.running;
  $('moveGo').disabled = !pv.canMove; $('moveRescanBtn').disabled = false;
  msg('moveMsg', '');
  const go = async how => {
    $('moveGo').disabled = true; $('moveRescanBtn').disabled = true;
    msg('moveMsg', how === 'move' ? 'Moving\u2026 Keep this page open.' : 'Saving\u2026');
    try {
      await savePairCreating(Object.assign({ onPathChange: how }, p));
      $('moveDlg').close(); $('pairDlg').close(); refresh();
    } catch (e) { msg('moveMsg', e.message, 'err'); $('moveGo').disabled = !pv.canMove; $('moveRescanBtn').disabled = false; }
  };
  $('moveGo').onclick = () => go('move');
  $('moveRescanBtn').onclick = () => go('rescan');
  $('moveCancel').onclick = () => $('moveDlg').close();
  $('moveDlg').showModal();
}

// ---- full log ----
let logInfoAt = 0;
function logLinks() {
  const q = new URLSearchParams();
  if ($('logDay').value) q.set('day', $('logDay').value);
  if ($('logPair').value) q.set('pair', $('logPair').value);
  if ($('logLevel').value) q.set('problems', '1');
  $('logOpen').href = '/logfile?' + q.toString();
  q.set('download', '1');
  $('logDown').href = '/logfile?' + q.toString();
}
function fillSelect(sel, items) {
  const cur = sel.value;
  sel.replaceChildren(...items.map(([v, t]) => el('option', { value: v }, t)));
  if (items.some(([v]) => v === cur)) sel.value = cur;
}
async function refreshLogInfo() {
  if (Date.now() - logInfoAt < 30000) return;
  logInfoAt = Date.now();
  const li = await api('/api/logs');
  fillSelect($('logDay'), [['', 'Today (' + li.today + ')']].concat(li.days.map(d => [d, d])));
  fillSelect($('logPair'), [['', 'All pairs']].concat(state.pairs.map(p => [p.name, p.name])));
  $('logFile').textContent = li.file; $('logArchive').textContent = li.archive;
  $('logNote').textContent = li.note || '';
  $('ignored').textContent = li.ignored.join(', ');
  if (document.activeElement !== $('logKeep')) $('logKeep').value = li.keepDays;
  logLinks();
}

// ---- folder picker ----
async function openBrowse(kind) {
  browse = { kind, path: '', transport: $('pTransport').value, connectionId: $('pConnection').value };
  $('browseTitle').textContent = kind === 'local' ? 'Choose a folder on this machine' : 'Choose a folder on the server';
  $('browseNewRow').hidden = true; $('browseNew').disabled = false;
  $('browseDlg').showModal();
  loadBrowse(kind === 'local' ? $('pLocal').value.trim() : ($('pRemote').value.trim() || '/'), true);
}

async function loadBrowse(path, fallback) {
  msg('browseMsg', 'Loading…');
  try {
    const q = new URLSearchParams({ path, transport: browse.transport, connectionId: browse.connectionId });
    const l = await api('/api/browse/' + browse.kind + '?' + q);
    browse.path = l.path; browse.parent = l.parent; browse.dirs = l.dirs;
    $('browseNew').hidden = browse.kind !== 'remote';
    $('browsePath').textContent = l.path || 'This machine';
    $('browseUp').disabled = !l.path || (browse.kind === 'remote' && l.path === '/');
    $('browseSelect').disabled = !l.path;
    const list = $('browseList');
    list.replaceChildren();
    if (!l.dirs.length) list.append(el('div', { class: 'muted pad' }, 'No folders inside.'));
    for (const d of l.dirs) {
      const name = l.path ? d.replace(/[\\/]+$/, '').split(/[\\/]/).pop() : d;
      const b = el('button', { type: 'button', onclick: () => loadBrowse(d) }, name);
      if (d === browse.reveal) { b.classList.add('sel'); setTimeout(() => b.scrollIntoView({ block: 'nearest' })); }
      list.append(b);
    }
    msg('browseMsg', '');
  } catch (e) {
    if (fallback) return loadBrowse(browse.kind === 'local' ? '' : '/');
    msg('browseMsg', e.message, 'err');
  }
}

// ---- wiring ----
$('addPair').onclick = () => openPair(null);
$('syncAll').onclick = () => act('sync-all', {});
$('pairCancel').onclick = () => $('pairDlg').close();
$('pairForm').addEventListener('submit', savePair);
$('pDirection').onchange = () => {
  pairVisibility();
  if (tree.sides !== treeSides()) loadTree();
};
$('pMode').onchange = () => { modeChanged(); if (tree.sides !== treeSides()) loadTree(); };
$('pMovePermanent').onchange = moveVisibility;
$('pTransport').onchange = () => { pairConnections(''); if (treeUses('S')) loadTree(); };
$('pConnection').onchange = () => { if (treeUses('S')) loadTree(); };
$('pLocal').addEventListener('change', () => { if (treeUses('L')) loadTree(); });
$('pRemote').addEventListener('change', () => { if (treeUses('S')) loadTree(); });
$('pSubfolders').onchange = async () => { await restate(); renderTree(); };
$('pSystem').addEventListener('change', patternsChanged);
$('pTry').addEventListener('input', tryName);
$('pLocalBrowse').onclick = () => openBrowse('local');
$('pRemoteBrowse').onclick = () => openBrowse('remote');
for (const id of ['logDay', 'logPair', 'logLevel']) $(id).addEventListener('change', logLinks);
$('logKeepSave').onclick = async () => {
  try { await api('/api/logs/keep', { days: Math.max(0, Math.round(parseFloat($('logKeep').value || '0'))) }); logInfoAt = 0; msg('logMsg', 'Saved.', 'ok'); }
  catch (e) { msg('logMsg', e.message, 'err'); }
};
function useFont(name) { document.documentElement.style.setProperty('--ui-font', JSON.stringify(name)); }
// clockMinutes reads 15:04 as minutes after midnight.
function clockMinutes(clock) { const [h, m] = clock.split(':').map(Number); return h * 60 + m; }
// scheduleDark mirrors config.ThemeIsDark for the schedule theme.
function scheduleDark(lightFrom, darkFrom, now = new Date()) {
  const m = now.getHours() * 60 + now.getMinutes(), light = clockMinutes(lightFrom), dark = clockMinutes(darkFrom);
  if (light < dark) return m < light || m >= dark;
  if (dark < light) return m >= dark && m < light;
  return false;
}
function useTheme(theme) {
  $('uiTimes').hidden = theme !== 'schedule';
  if (theme === 'schedule') theme = scheduleDark($('uiLightFrom').value, $('uiDarkFrom').value) ? 'dark' : '';
  document.documentElement.dataset.theme = theme;
}
api('/api/appearance').then(a => {
  fillSelect($('uiFont'), a.fonts.map(f => [f, f]));
  $('uiFont').value = a.font;
  $('uiTheme').value = a.theme;
  $('uiLightFrom').value = a.lightFrom;
  $('uiDarkFrom').value = a.darkFrom;
  useFont(a.font);
  useTheme(a.theme);
}).catch(() => {});
setInterval(() => useTheme($('uiTheme').value), 30000);
async function saveAppearance() {
  try {
    await api('/api/appearance', { font: $('uiFont').value, theme: $('uiTheme').value,
      lightFrom: $('uiLightFrom').value, darkFrom: $('uiDarkFrom').value });
    useFont($('uiFont').value); useTheme($('uiTheme').value); msg('uiFontMsg', 'Saved.', 'ok');
  } catch (e) { msg('uiFontMsg', e.message, 'err'); }
}
for (const id of ['uiFont', 'uiTheme', 'uiLightFrom', 'uiDarkFrom']) $(id).onchange = saveAppearance;
$('browseCancel').onclick = () => $('browseDlg').close();
$('browseUp').onclick = () => loadBrowse(browse.kind === 'local' ? (browse.parent || '') : (browse.parent || '/'));
$('browseSelect').onclick = () => {
  $(browse.kind === 'local' ? 'pLocal' : 'pRemote').value = browse.path;
  if (browse.kind === 'local' && !$('pName').value) $('pName').value = browse.path.replace(/[\\/]+$/, '').split(/[\\/]/).pop();
  $('browseDlg').close();
  if (treeUses(browse.kind === 'remote' ? 'S' : 'L')) loadTree();
};
for (const id of ['srvUrl', 'srvUser', 'srvPass', 'srvLimit', 'srvProxy', 'srvProxyHost', 'srvProxyPort', 'srvProxyUser', 'srvProxyPass']) $(id).addEventListener('input', () => { srvDirty = true; });
$('srvProxy').addEventListener('change', () => { $('srvProxyManual').hidden = $('srvProxy').value !== 'manual'; });
$('srvUrl').addEventListener('input', () => { pin = ''; allowExpired = false; showPin(); $('certBox').hidden = true; $('srvSteps').hidden = true; });
$('pinClear').onclick = () => { pin = ''; allowExpired = false; srvDirty = true; showPin(); };
$('srvTest').onclick = testServer;
$('srvSave').onclick = saveServer;
$('srvProfile').onchange = ev => selectProfile('webdav', ev.target.value);
$('sftpProfile').onchange = ev => selectProfile('sftp', ev.target.value);
for (const id of ['sftpAddress', 'sftpUser', 'sftpPassword', 'sftpFingerprint']) $(id).addEventListener('input', () => { sftpDirty = true; });
$('sftpTest').onclick = () => sftpAction(false);
$('sftpSave').onclick = () => sftpAction(true);
$('netProfile').onchange = ev => selectNetwork(ev.target.value);
$('netTest').onclick = () => networkAction(false);
$('netSave').onclick = () => networkAction(true);
$('logFilter').onchange = renderLog;
refresh();
setInterval(refresh, 2000);

// ---- new remote folder ----
const reservedPrefix = '.fsync-';
function folderNameProblem(name, existing) {
  if (!name) return 'Enter a name for the new folder.';
  if (name === '.' || name === '..') return 'Choose a name other than . or ..';
  if (/[\/\\]/.test(name)) return 'A folder name cannot contain / or \\.';
  if (/[\u0000-\u001f\u007f-\u009f]/.test(name)) return 'The name contains a control character.';
  if (name.toLowerCase().startsWith(reservedPrefix)) return 'Names starting with ' + reservedPrefix + ' are reserved for FolderSync.';
  if (new TextEncoder().encode(name).length > 255) return 'The name is too long: keep it under 256 bytes.';
  const lower = name.toLowerCase();
  const taken = existing.map(d => d.split('/').pop()).find(n => n.toLowerCase() === lower);
  if (taken) return 'A folder named ' + taken + ' is already here.';
  return '';
}
function showNewFolder(show) {
  $('browseNewRow').hidden = !show; $('browseNew').disabled = show; $('browseNewName').value = '';
  msg('browseMsg', show ? 'Type a name for the new folder in ' + browse.path + '.' : '');
  if (show) $('browseNewName').focus();
}
async function createFolder() {
  const name = $('browseNewName').value.trim();
  const problem = folderNameProblem(name, browse.dirs || []);
  if (problem) { msg('browseMsg', problem, 'err'); $('browseNewName').focus(); return; }
  $('browseCreate').disabled = true;
  msg('browseMsg', 'Creating ' + name + '…');
  try {
    const r = await api('/api/browse/remote/mkdir', { path: browse.path, name, transport: browse.transport,
      connectionId: browse.connectionId, existing: browse.dirs || [] });
    showNewFolder(false);
    browse.reveal = r.path;
    await loadBrowse(browse.path);
    browse.reveal = '';
    msg('browseMsg', 'Created ' + name + '.', 'ok');
  } catch (e) {
    const t = e.message || 'request failed';
    msg('browseMsg', t.charAt(0).toUpperCase() + t.slice(1) + '.', 'err');
  } finally { $('browseCreate').disabled = false; }
}
$('browseNew').onclick = () => showNewFolder(true);
$('browseNewCancel').onclick = () => showNewFolder(false);
$('browseCreate').onclick = createFolder;
$('browseNewName').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); createFolder(); } });

// ---- pair filters: one pattern per line; re: starts a regular expression ----
const filterLines = text => text.split(/\r?\n/).map(s => s.trim()).filter(s => s && !s.startsWith('#'));
const filterHints = {};
function checkFilters() {
  let ok = true;
  for (const [box, note] of [['pInclude', 'pIncludeNote'], ['pIgnore', 'pIgnoreNote']]) {
    filterHints[note] ??= $(note).textContent;
    let problem = '';
    for (const line of filterLines($(box).value)) {
      if (!line.startsWith('re:')) continue;
      try { new RegExp(line.slice(3).trim()); } catch (e) { problem = '"' + line + '" is not a valid regular expression.'; break; }
    }
    $(note).textContent = problem || filterHints[note];
    $(note).classList.toggle('err', !!problem);
    ok = ok && !problem;
  }
  $('pairForm').querySelector('button[type=submit]').disabled = !ok;
  return ok;
}
$('pInclude').addEventListener('input', checkFilters);
$('pIgnore').addEventListener('input', checkFilters);
$('pInclude').addEventListener('input', patternsChanged);
$('pIgnore').addEventListener('input', patternsChanged);
