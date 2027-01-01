// Comebye, what a streamed agent asks: claude's permission, question (or several) or plan to approve, and the question of
// an extension of pi's (internal/server/requests.go). Each is data with an id. The agent's chat and its To do item draw the same form here,
// and an answer from either goes to that id. One of the app's plain scripts, loaded in web.Shell's order; see the top
// of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: api esc escAttr hubBlocked patchHTML pathFor renderMarkdown toast
//   chat: refreshDialog
//   todo: loadTodos todos
"use strict";
const reqSeen = new Map();  // request id -> the request as last drawn
const reqLocal = new Map(); // request id -> what the user picked and typed, and how sending it went
const reqTodos = new Set();  // To do items this page answered
const REQ_KEEP = 200;

function reqState(id) {
  let s = reqLocal.get(id);
  if (!s) {
    s = { picks: {}, texts: {}, note: "", busy: "", sent: "", over: "", err: "" };
    reqLocal.set(id, s);
    if (reqLocal.size > REQ_KEEP) { const old = reqLocal.keys().next().value; reqLocal.delete(old); reqSeen.delete(old); }
  }
  return s;
}

const reqIsQuestion = (d) => !!(d.parts && d.parts.length);
// One question with one choice: a tap on an option is the answer.
const reqOneTap = (d) => d.parts.length === 1 && !d.parts[0].multi && !reqTextOnly(d.parts[0]);
// A part with no options takes a text: it may come with one to change, and with several lines.
const reqTextOnly = (p) => !(p.options && p.options.length);
const reqText = (d, s, i) => s.texts[i] ?? d.parts[i].text ?? "";

// reqHtml is the form. at says where an answer goes: {todo: item id} or {pane: agent id}. ro: closed, nothing to press.
function reqHtml(d, at, ro = false) {
  reqSeen.set(d.request, d);
  return `<div class="rq" data-key="rq:${escAttr(d.request)}" data-rq="${escAttr(d.request)}" data-todo="${escAttr(at.todo || "")}" data-pane="${escAttr(at.pane || "")}"${ro ? " data-ro" : ""}>${reqInner(d, ro)}</div>`;
}

function reqInner(d, ro) {
  const s = reqState(d.request), off = ro || s.busy || s.sent || s.over;
  let html = d.asker ? `<div class="rq-asker">${esc(d.asker)} asks</div>` : "";
  if (reqIsQuestion(d)) {
    html += d.parts.map((p, i) => reqPartHtml(d, p, i, s, off, ro)).join("");
    if (d.note) html += `<div class="rq-cut">${esc(d.note)}</div>`;
    if (!ro) {
      const left = reqMissing(d, s);
      html += '<div class="rq-acts">' +
        (reqOneTap(d) && !reqText(d, s, 0).trim() ? "" : `<button type="button" class="rq-send"${off || left ? " disabled" : ""}>${left && d.parts.length > 1 ? `Send (${left} to answer)` : "Send"}</button>`) +
        `<button type="button" class="rq-no"${off ? " disabled" : ""}>${esc(d.cancel_label || "Decline")}</button></div>`;
    }
  } else {
    html += `<div class="rq-title">${esc(d.title)}</div>`;
    if (d.question) html += `<div class="rq-q">${esc(d.question)}</div>`;
    if (d.detail) html += `<pre class="rq-detail" tabindex="0">${esc(d.detail)}</pre>`;
    if (d.plan) html += `<div class="rq-plan md" tabindex="0">${renderMarkdown(d.plan, "rq:" + d.request)}</div>`;
    if (d.note) html += `<div class="rq-cut">${esc(d.note)}</div>`;
    if (!ro && d.agent === "pi") { // the extension's own options, in its order; it takes no words with them
      html += '<div class="rq-opts">' + (d.options || []).map((o, i) => reqOptHtml(o, "data-opt", i, s.busy === "opt" + i, off)).join("") + "</div>" +
        (d.kind === "pi-stream-select" ? `<div class="rq-acts"><button type="button" class="rq-no"${off ? " disabled" : ""}>${esc(d.cancel_label || "Cancel")}</button></div>` : "");
    } else if (!ro) {
      // The options keep their numbers; the standing yes is drawn between yes and no.
      const opts = (d.options || []).map((o, i) => ({ o, i })), no = opts.filter((x) => x.i === 1);
      html += '<div class="rq-opts">' + opts.filter((x) => x.i !== 1).concat(no).map(({ o, i }) => reqOptHtml(o, "data-opt", i, s.busy === "opt" + i, off)).join("") + "</div>" +
        `<input type="text" class="rq-note" maxlength="4000" autocomplete="off" placeholder="With a no: what to do instead (optional)" aria-label="With a no: what to do instead" value="${escAttr(s.note)}"${off ? " disabled" : ""}>`;
    }
  }
  if (s.sent) html += `<div class="rq-done" role="status">Sent: ${esc(s.sent)}</div>`;
  else if (s.over && !ro) html += `<div class="rq-err" role="alert">${esc(s.over)}</div>`;
  else if (s.err) html += `<div class="rq-err" role="alert">${esc(s.err)}</div>`;
  return html;
}

function reqOptHtml(o, attr, i, on, off, role = "") {
  return `<button type="button" class="rq-opt${on ? " on" : ""}" ${attr}="${i}"${role ? ` role="${role}" aria-checked="${on}"` : ""}${off ? " disabled" : ""}><span class="rq-ol">${esc(o.label)}</span>${o.description ? `<span class="rq-od">${esc(o.description)}</span>` : ""}</button>`;
}

function reqPartHtml(d, p, i, s, off, ro) {
  if (ro) return `<div class="rq-part"><div class="rq-q">${esc(p.question)}</div><div class="rq-hint">${esc((p.options || []).map((o) => o.label).join(" · "))}</div></div>`;
  if (reqTextOnly(p)) {
    const attrs = `class="rq-text" maxlength="8000" placeholder="${escAttr(p.hint || "")}" aria-label="${escAttr(p.question)}"${off ? " disabled" : ""}`, text = reqText(d, s, i);
    return `<div class="rq-part" data-part="${i}"><div class="rq-q">${esc(p.question)}</div>
    ${p.long ? `<textarea ${attrs} rows="6">${esc(text)}</textarea>` : `<input type="text" ${attrs} autocomplete="off" value="${escAttr(text)}">`}</div>`;
  }
  const picks = s.picks[i] || [], role = p.multi ? "checkbox" : "radio";
  return `<div class="rq-part" data-part="${i}">${p.header ? `<div class="rq-head">${esc(p.header)}</div>` : ""}<div class="rq-q">${esc(p.question)}</div>
    ${p.multi ? '<div class="rq-hint">Pick one or more.</div>' : ""}
    <div class="rq-opts" role="${p.multi ? "group" : "radiogroup"}" aria-label="${escAttr(p.question)}">${(p.options || []).map((o, j) => reqOptHtml(o, "data-pick", j, picks.includes(j), off, role)).join("")}</div>
    <input type="text" class="rq-text" maxlength="4000" autocomplete="off" placeholder="${p.multi ? "Anything else, in your own words" : "Or your own words"}" aria-label="${escAttr("Your own words: " + p.question)}" value="${escAttr(s.texts[i] || "")}"${off ? " disabled" : ""}></div>`;
}

function reqAnswers(d, s) {
  return d.parts.map((_, i) => ({ picks: s.picks[i] || [], text: reqTextOnly(d.parts[i]) ? reqText(d, s, i) : (s.texts[i] || "").trim() }));
}
function reqMissing(d, s) { return reqAnswers(d, s).filter((a) => !a.picks.length && !a.text.trim()).length; }

// reqWords is an answer as the user reads it back.
function reqWords(d, r) {
  if (r.action === "cancel") return d.cancel_label || "No";
  if (r.action !== "answers") return d.options[r.index].label + (r.text ? ": " + r.text : "");
  return r.answers.map((a, i) => a.picks.map((j) => d.parts[i].options[j].label).concat(a.text || []).join(", ")).join(" · ");
}

// reqDraw redraws every form of a request in place; what has the focus keeps it.
function reqDraw(id) {
  const d = reqSeen.get(id);
  if (!d) return;
  for (const el of document.querySelectorAll(`.rq[data-rq="${CSS.escape(id)}"]`)) patchHTML(el, reqInner(d, el.hasAttribute("data-ro")));
}

// reqSend sends one answer to request id, once: the form is locked while it is out, and stays so when it went through or
// when the agent has stopped waiting. After any other failure it is as it was, with the reason.
async function reqSend(el, r, mark) {
  const id = el.dataset.rq, d = reqSeen.get(id), s = reqState(id);
  if (!d || s.busy || s.sent || s.over || hubBlocked()) return;
  const { todo, pane } = el.dataset;
  const reply = { request: id, ...r };
  s.busy = mark; s.err = "";
  reqDraw(id);
  try {
    reqTodos.add(todo);
    if (todo) await api(`/api/todos/${encodeURIComponent(todo)}/answer`, { method: "POST", timeout: 30000, body: JSON.stringify({ reply }) });
    else await api(`${pathFor(pane)}/answer`, { method: "POST", timeout: 30000, body: JSON.stringify({ ...reply, fingerprint: d.fingerprint }) });
    s.sent = reqWords(d, r);
    toast("Sent: " + s.sent);
  } catch (e) {
    if (["already_answered", "request_gone", "no_dialog"].includes(e.code)) s.over = e.message;
    else { s.err = "Not sent: " + e.message; reqTodos.delete(todo); }
    toast("Not sent: " + e.message, true);
  }
  s.busy = "";
  reqDraw(id);
  todos.loadedAt = 0;
  loadTodos();
  setTimeout(refreshDialog, 300);
}

function reqAnswer(el) {
  const d = reqSeen.get(el.dataset.rq), s = reqState(el.dataset.rq);
  if (d && reqIsQuestion(d) && !reqMissing(d, s)) reqSend(el, { action: "answers", answers: reqAnswers(d, s) }, "send");
}

document.addEventListener("click", (ev) => {
  const el = ev.target.closest && ev.target.closest(".rq");
  const b = el && ev.target.closest("button");
  if (!b || b.disabled) return;
  const id = el.dataset.rq, d = reqSeen.get(id), s = reqState(id);
  if (!d) return;
  if (b.classList.contains("rq-send")) { reqAnswer(el); return; }
  if (b.classList.contains("rq-no")) { reqSend(el, { action: "cancel" }, "no"); return; }
  if (b.dataset.pick !== undefined) {
    const i = Number(b.closest(".rq-part").dataset.part), j = Number(b.dataset.pick), cur = s.picks[i] || [];
    if (d.parts[i].multi) s.picks[i] = cur.includes(j) ? cur.filter((x) => x !== j) : cur.concat(j).sort((x, y) => x - y);
    else { s.picks[i] = [j]; s.texts[i] = ""; } // one answer: the pick takes the place of typed words
    s.err = "";
    reqDraw(id);
    if (reqOneTap(d)) reqAnswer(el);
    return;
  }
  if (b.dataset.opt !== undefined) {
    const index = Number(b.dataset.opt), note = s.note.trim();
    if (index !== 1 && note) { s.err = "Your note only goes with a no. Clear it to say yes."; reqDraw(id); return; }
    reqSend(el, { action: "select", index, ...(note ? { text: note } : {}) }, "opt" + index);
  }
});

document.addEventListener("input", (ev) => {
  const el = ev.target.closest && ev.target.closest(".rq");
  if (!el) return;
  const s = reqState(el.dataset.rq), d = reqSeen.get(el.dataset.rq);
  if (ev.target.classList.contains("rq-note")) { s.note = ev.target.value; if (s.err) { s.err = ""; reqDraw(el.dataset.rq); } return; }
  if (!ev.target.classList.contains("rq-text") || !d) return;
  const i = Number(ev.target.closest(".rq-part").dataset.part);
  s.texts[i] = ev.target.value;
  if (!d.parts[i].multi && ev.target.value.trim()) s.picks[i] = [];
  reqDraw(el.dataset.rq);
});

// Enter in a box sends: the answers once all are there, or a no with its note.
document.addEventListener("keydown", (ev) => {
  const t = ev.target, el = t.closest && t.closest(".rq");
  if (!el || ev.key !== "Enter" || ev.isComposing || t.tagName !== "INPUT") return;
  ev.preventDefault();
  if (t.classList.contains("rq-text")) reqAnswer(el);
  else if (t.value.trim()) reqSend(el, { action: "select", index: 1, text: t.value.trim() }, "opt1");
});
