// SPDX-License-Identifier: AGPL-3.0-only

// The crash report dialog (Sentry.showReportDialog), wrapped by feedback.go as (function(o){...})(opts).
// Built with DOM calls only: user-supplied values never go through innerHTML.
var src = document.currentScript && document.currentScript.src;
if (!src || !o.eventId) return;
var el = function (tag, props, kids) {
  var n = document.createElement(tag);
  for (var k in props) if (k === "style") n.style.cssText = props[k]; else n[k] = props[k];
  (kids || []).forEach(function (c) { n.appendChild(typeof c === "string" ? document.createTextNode(c) : c); });
  return n;
};
var field = "display:block;width:100%;box-sizing:border-box;margin:4px 0 12px;padding:8px;border:1px solid #888;border-radius:6px;font:inherit;color:inherit;background:transparent";
var close = function () {
  overlay.remove();
  window.postMessage("__sentry_reportdialog_closed__", "*");
};
var name = el("input", { name: "name", value: o.name, required: true, autocomplete: "name", style: field });
var email = el("input", { name: "email", type: "email", value: o.email, required: true, autocomplete: "email", style: field });
var comments = el("textarea", { name: "comments", required: true, rows: 4, style: field });
var status = el("p", { role: "status", style: "margin:0 0 12px" });
var send = el("button", { type: "submit", style: "padding:8px 16px;border-radius:6px;border:0;background:#222;color:#fff;font:inherit;cursor:pointer" }, ["Submit crash report"]);
var cancel = el("button", { type: "button", onclick: close, style: "padding:8px 16px;margin-left:8px;border-radius:6px;border:1px solid #888;background:transparent;color:inherit;font:inherit;cursor:pointer" }, ["Close"]);
var form = el("form", { style: "background:Canvas;color:CanvasText;max-width:480px;width:calc(100% - 32px);padding:24px;border-radius:12px;font:15px/1.4 system-ui,sans-serif" }, [
  el("h2", { style: "margin:0 0 4px;font-size:20px" }, [o.title || "It looks like we're having issues."]),
  el("p", { style: "margin:0 0 16px" }, [o.subtitle || "Our team has been notified. If you'd like to help, tell us what happened below."]),
  el("label", {}, ["Name", name]),
  el("label", {}, ["Email", email]),
  el("label", {}, ["What happened?", comments]),
  status,
  el("div", {}, [send, cancel]),
]);
form.onsubmit = function (ev) {
  ev.preventDefault();
  send.disabled = true;
  status.textContent = "Sending...";
  fetch(src, { method: "POST", body: new URLSearchParams(new FormData(form)) }).then(function (res) {
    if (!res.ok) throw new Error(String(res.status));
    form.replaceChildren(el("p", { role: "status", style: "margin:0 0 16px" }, ["Your feedback has been sent. Thank you!"]), el("button", { type: "button", onclick: close, style: cancel.style.cssText + ";margin-left:0" }, ["Close"]));
  }).catch(function () {
    send.disabled = false;
    status.textContent = "Sending failed. Please try again.";
  });
};
var overlay = el("div", { style: "position:fixed;inset:0;z-index:2147483647;display:grid;place-items:center;background:rgba(0,0,0,.5)" }, [form]);
overlay.addEventListener("click", function (ev) { if (ev.target === overlay) close(); });
document.body.appendChild(overlay);
name.value ? comments.focus() : name.focus();
