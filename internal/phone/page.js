'use strict';
const words = document.body.dataset;
const $ = id => document.getElementById(id);
const pack = data => btoa(String.fromCharCode(...new Uint8Array(data))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const unpack = text => Uint8Array.from(atob(text.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));
let busy = false;
let turns = 0; // How often run has begun.
let calm = 0; // Until this time, a tap counts for nothing.

// moved is called when buttons get another place on the page. For a moment after it,
// the owner could hit another button than the one he saw.
const moved = () => { calm = performance.now() + 700; };

function add(parent, name, text, className) {
  const node = document.createElement(name);
  if (text) node.textContent = text; // Never as HTML: Gemini wrote it.
  if (className) node.className = className;
  parent.append(node);
  return node;
}

async function call(path, body) {
  const options = body ? {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)} : {signal: AbortSignal.timeout(8000)};
  let response;
  try {
    response = await fetch(path, options);
  } catch {
    throw new Error(words.offline);
  }
  if (!response.ok) throw new Error((await response.text()).trim() || words.offline);
  return response.json();
}

// Safari and other browsers give a name for "canceled" and also for "no passkey".
const readable = error => ['NotAllowedError', 'AbortError', 'InvalidStateError', 'SecurityError'].includes(error.name) ? words.canceled : error.message;

async function decide(item, action) {
  const answer = {id: item.id, action, hash: item.hash};
  if (action === 'approve' && item.check) {
    if (!window.PublicKeyCredential) throw new Error(words.unsupported);
    // Only this one request may be between the tap and Face ID: Safari allows
    // Face ID only shortly after a tap.
    const ask = await call('/challenge', answer);
    const key = await navigator.credentials.get({publicKey: {
      challenge: unpack(ask.challenge), rpId: ask.host, userVerification: 'required', timeout: 100000,
      allowCredentials: ask.credentials.map(id => ({type: 'public-key', id: unpack(id)})),
    }});
    Object.assign(answer, {
      challenge: ask.challenge, credential: pack(key.rawId), clientData: pack(key.response.clientDataJSON),
      authData: pack(key.response.authenticatorData), signature: pack(key.response.signature),
    });
  }
  return (await call('/decide', answer)).text;
}

// run lets one thing happen at a time and shows an error next to its buttons.
async function run(buttons, place, work) {
  if (busy || performance.now() < calm) return;
  busy = true;
  turns++;
  place.textContent = '';
  buttons.forEach(b => { b.disabled = true; });
  try {
    await work();
  } catch (error) {
    place.textContent = readable(error);
  }
  buttons.forEach(b => { b.disabled = false; });
  busy = false;
}

// The requests on the page by their ID: the card, the hash of its text, the place of
// the time that is left, and the time of the decision.
const cards = new Map();

function card(item) {
  const box = document.createElement('article');
  box.className = 'card';
  add(box, 'h2', item.kind);
  if (item.why) add(box, 'p', item.why, 'why');
  const facts = add(box, 'dl');
  let left;
  for (const fact of [item.before, item.reason, item.folder, item.left, item.length]) {
    if (!fact) continue;
    const line = add(facts, 'dd', fact);
    if (fact === item.left) left = line;
  }
  add(box, 'pre', item.text);
  const error = add(box, 'p', '', 'error');
  error.setAttribute('role', 'alert');
  const pair = add(box, 'div', '', 'pair');
  const buttons = [add(pair, 'button', words.approve, 'main'), add(pair, 'button', words.deny)];
  ['approve', 'deny'].forEach((action, i) => {
    buttons[i].onclick = () => run(buttons, error, async () => {
      const text = await decide(item, action);
      box.replaceChildren();
      add(box, 'p', text, 'result');
      cards.get(item.id).done = performance.now();
      moved();
    });
  });
  return {box, left, hash: item.hash};
}

// showRequests changes only what is new, because the owner can be reading or about
// to tap. A new card comes after the others, and a result stays for a minute.
function showRequests(requests) {
  let changed = false;
  for (const [id, old] of cards) {
    const item = requests.find(request => request.id === id);
    if (old.done ? performance.now() - old.done < 60000 : item && item.hash === old.hash) {
      if (item && old.left) old.left.textContent = item.left;
      continue;
    }
    old.box.remove();
    cards.delete(id);
    changed = true;
  }
  for (const item of requests) {
    if (cards.has(item.id)) continue;
    cards.set(item.id, card(item));
    $('requests').append(cards.get(item.id).box);
    changed = true;
  }
  $('empty').hidden = cards.size > 0;
  return changed;
}

let levels = '';

function showLevels(state) {
  $('level').hidden = false;
  $('now').textContent = state.level;
  $('stops').textContent = state.stops || '';
  const text = JSON.stringify(state.levels);
  if (text === levels) return false;
  levels = text;
  $('levels').replaceChildren();
  const buttons = state.levels.map(level => {
    const button = add($('levels'), 'button', level.text);
    if (level.check) add(button, 'small', words.check);
    return button;
  });
  buttons.forEach((button, i) => {
    button.onclick = () => run(buttons, $('message'), async () => {
      let text;
      try {
        text = await decide(state.levels[i], 'approve');
      } catch (error) {
        text = readable(error); // The level can be new all the same: a program did not end.
      }
      await load();
      $('message').textContent = text;
    });
  });
  return true;
}

// showSteps is at the end of the page, so no button moves.
let steps = '';

function showSteps(list) {
  const text = JSON.stringify(list || []);
  if (text === steps) return;
  steps = text;
  $('live').hidden = !list;
  $('steps').replaceChildren();
  for (const step of list || []) add($('steps'), 'li', step);
}

async function load() {
  const state = await call('/state');
  cards.clear();
  $('requests').replaceChildren();
  showRequests(state.requests);
  showLevels(state);
  showSteps(state.steps);
}

// look asks for news without a tap.
let offline = false;

async function look() {
  const turn = turns;
  if (busy) return;
  let state;
  try {
    state = await call('/state');
  } catch (error) {
    if (turn !== turns) return;
    offline = true;
    $('message').textContent = error.message;
    return;
  }
  if (turn !== turns) return; // He has decided something since then, so this is old.
  if (offline) $('message').textContent = '';
  offline = false;
  const news = showRequests(state.requests);
  if (showLevels(state) || news) moved();
  showSteps(state.steps);
}

// watch looks every 3 seconds, but only while the page is visible.
let timer;

function watch() {
  clearTimeout(timer);
  if (document.visibilityState === 'visible') timer = setTimeout(() => look().finally(watch), 3000);
}

function refresh() {
  run([$('refresh')], $('message'), load);
}

if (words.view === 'approvals') {
  $('refresh').onclick = refresh;
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') refresh();
    watch();
  });
  refresh();
  watch();
} else {
  // The QR code on the Mac has the code after the #. It only fills in the field:
  // Safari allows Face ID only after a tap.
  const fill = () => {
    const code = location.hash.slice(1);
    if (!/^\d{8}$/.test(code)) return;
    $('code').value = code.slice(0, 4) + ' ' + code.slice(4);
    $('hint').textContent = words.ready;
    history.replaceState(null, '', location.pathname);
  };
  fill();
  window.addEventListener('hashchange', fill);
  $('enroll').onsubmit = event => {
    event.preventDefault();
    const button = $('enroll').querySelector('button');
    run([button], $('message'), async () => {
      if (!window.PublicKeyCredential) throw new Error(words.unsupported);
      const ask = await call('/enroll/challenge', {code: $('code').value});
      const key = await navigator.credentials.create({publicKey: {
        challenge: unpack(ask.challenge), rp: {id: ask.host, name: 'GemFingers'},
        user: {id: new TextEncoder().encode(ask.name), name: ask.name, displayName: 'GemFingers: ' + ask.name},
        pubKeyCredParams: [{type: 'public-key', alg: -7}], attestation: 'none', timeout: 100000,
        authenticatorSelection: {authenticatorAttachment: 'platform', userVerification: 'required'},
      }});
      const made = key.response;
      const done = await call('/enroll/finish', {
        challenge: ask.challenge, credential: pack(key.rawId), clientData: pack(made.clientDataJSON),
        authData: pack(made.getAuthenticatorData()), publicKey: pack(made.getPublicKey()),
      });
      $('enroll').hidden = true;
      $('message').textContent = done.text;
      $('next').hidden = false;
    });
  };
}
