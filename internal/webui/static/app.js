/* aswap serve setup UI. No build step; the sidebar switches
   sections by URL hash: reads /api/state and
   writes through the /api endpoints. */
"use strict";

var state = null;

function $(id) { return document.getElementById(id); }

function esc(s) {
  return String(s == null ? "" : s).replace(/[&<>"']/g, function (c) {
    return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
  });
}

var noteTimer = null;
function note(text, bad) {
  var el = $("note");
  el.textContent = text;
  el.classList.toggle("bad", !!bad);
  el.hidden = false;
  clearTimeout(noteTimer);
  noteTimer = setTimeout(function () { el.hidden = true; }, bad ? 10000 : 5000);
}

function api(path, body) {
  return fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Requested-With": "aswap-ui" },
    body: JSON.stringify(body || {}),
  }).then(function (r) {
    return r.json().catch(function () { return {}; }).then(function (data) {
      if (!r.ok) { throw new Error(data.error || ("HTTP " + r.status)); }
      return data;
    });
  });
}

function comma(v) {
  return String(v || "").split(",").map(function (s) { return s.trim(); })
    .filter(function (s) { return s !== ""; });
}

function td(label, html) {
  return '<td data-label="' + esc(label) + '">' + html + "</td>";
}

function tdactions(html) { return '<td class="actions" data-label="">' + html + "</td>"; }

function actionButtons(kind, name) {
  return '<button type="button" class="linkbtn" data-act="edit" data-kind="' + kind +
    '" data-name="' + esc(name) + '">Edit</button> ' +
    '<button type="button" class="linkbtn" data-act="delete" data-kind="' + kind +
    '" data-name="' + esc(name) + '">Remove</button>';
}

function render() {
  $("load-state").hidden = true;
  var v = String(state.version || "");
  $("hdr-version").textContent = v === "" ? "" : v === "dev" ? "dev" : "v" + v.replace(/^v/, "");
  document.title = "aswap serve on " + state.addr;
  $("btn-restart").hidden = !state.can_restart;

  $("ov-lines").innerHTML =
    "Listening on <b>" + esc(state.addr) + "</b>, up " + esc(state.uptime) +
    ". Point an agent at it with <code>aswap set claude</code>.";

  var logins = state.logins || [];
  var tbl = "";
  logins.forEach(function (l) {
    var status = l.signed_in
      ? '<span class="ok">signed in</span>' + (l.expires_at ? ", token until " + esc(l.expires_at) : "")
      : '<span class="no">not signed in</span>';
    tbl += "<tr>" + td("Config dir", "<code>" + esc(l.dir) + "</code>") + td("Status", status) + "</tr>";
  });
  $("tbl-logins").innerHTML = logins.length
    ? "<thead><tr><th>Config dir</th><th>Status</th></tr></thead><tbody>" + tbl + "</tbody>"
    : '<tbody><tr><td class="hint">No Claude Code login on this machine yet. Run <code>aswap add</code> in a terminal, then <code>aswap login</code>.</td></tr></tbody>';

  var providers = state.providers || [];
  var p = "";
  providers.forEach(function (pr) {
    var key;
    if (pr.auth === "claude_oauth") {
      key = "Claude Code login";
    } else {
      key = pr.api_key || (pr.api_key_envs || []).map(function (e) { return "env " + esc(e); }).join(", ");
      if (!key) { key = '<span class="no">no key</span>'; }
    }
    var models = (pr.models || []).join(", ");
    p += "<tr>" +
      td("Name", "<b>" + esc(pr.name) + "</b>") +
      td("Type", esc(pr.type)) +
      td("Base URL", '<span class="mono small">' + esc(pr.base_url) + "</span>") +
      td("Key", '<span class="mono small">' + key + "</span>") +
      td("Models", '<span class="small">' + (models ? esc(models) : '<span class="dim">on request only</span>') + "</span>") +
      td("Tier", esc(pr.tier)) +
      tdactions(actionButtons("provider", pr.name)) +
      "</tr>";
  });
  if (providers.length) {
    $("tbl-providers").innerHTML =
      "<thead><tr><th>Name</th><th>Type</th><th>Base URL</th><th>Key</th><th>Models</th><th>Tier</th><th></th></tr></thead><tbody>" +
      p + "</tbody>";
  } else {
    $("tbl-providers").innerHTML =
      '<p class="hint">No providers yet. The <code>claude</code> provider works from the Claude logins page; ' +
      "add an API-key provider below.</p>";
  }

  var aliases = state.aliases || {};
  var names = Object.keys(aliases);
  var a = "";
  names.forEach(function (n) {
    a += "<tr>" + td("Name", "<b>" + esc(n) + "</b>") +
      td("Targets", '<span class="mono small">' + esc((aliases[n] || []).join(", ")) + "</span>") +
      tdactions(actionButtons("alias", n)) + "</tr>";
  });
  if (names.length) {
    $("tbl-aliases").innerHTML = "<thead><tr><th>Name</th><th>Targets</th><th></th></tr></thead><tbody>" + a + "</tbody>";
  } else {
    $("tbl-aliases").innerHTML =
      '<tbody><tr><td class="hint">No alias yet. <code>round-robin</code> is built in; add a name below to send it to fixed targets.</td></tr></tbody>';
  }

  var s = state.settings || {};
  var f = $("frm-settings");
  f.proxy_addr.value = s.proxy_addr || "";
  f.quota_fallback.value = s.quota_fallback || "";
  f.resume_prompt.value = s.resume_prompt || "";
  f.telemetry.checked = s.telemetry !== false;
  route();
}

var pages = ["overview", "logins", "providers", "aliases", "settings"];

// route shows the section named by the URL hash and marks its sidebar link.
function route() {
  if (!state) { return; }
  var page = location.hash.replace(/^#/, "");
  if (pages.indexOf(page) < 0) { page = pages[0]; }
  pages.forEach(function (p) {
    $("sec-" + p).hidden = p !== page;
    var link = document.querySelector('.side a[data-page="' + p + '"]');
    if (p === page) { link.setAttribute("aria-current", "page"); } else { link.removeAttribute("aria-current"); }
  });
}

window.addEventListener("hashchange", route);

function fillProvider(name) {
  var pr = (state.providers || []).filter(function (x) { return x.name === name; })[0];
  if (!pr) { return; }
  var f = $("frm-provider");
  f.name.value = pr.name;
  f.type.value = pr.type;
  f.base_url.value = pr.base_url;
  f.api_key.value = "";
  f.api_key.placeholder = pr.api_key ? "stored " + pr.api_key + " (empty keeps it)" : "no key stored";
  f.key_envs.value = (pr.api_key_envs || []).join(", ");
  f.models.value = (pr.models || []).join(", ");
  f.default_model.value = pr.default_model || "";
  f.priority.value = pr.priority || 0;
  $("frm-provider").closest("details").open = true;
  f.name.focus();
}

document.addEventListener("click", function (e) {
  var btn = e.target.closest("button[data-act]");
  if (!btn) { return; }
  var kind = btn.dataset.kind, name = btn.dataset.name;
  if (btn.dataset.act === "edit") {
    if (kind === "provider") { fillProvider(name); }
    return;
  }
  if (!window.confirm("Remove " + kind + " “" + name + "”?")) { return; }
  var plural = kind === "provider" ? "providers" : "aliases";
  api("/api/" + plural + "/delete", { name: name })
    .then(function (d) { note(d.message || "removed"); return refresh(); })
    .catch(function (err) { note(err.message, true); });
});

$("frm-provider").addEventListener("submit", function (e) {
  e.preventDefault();
  var f = e.target;
  var body = {
    name: f.name.value.trim(),
    type: f.type.value,
    base_url: f.base_url.value.trim(),
    api_key: f.api_key.value,
    api_key_envs: comma(f.key_envs.value),
    models: comma(f.models.value),
    default_model: f.default_model.value.trim(),
    priority: parseInt(f.priority.value, 10) || 0,
  };
  api("/api/providers", body)
    .then(function (d) {
      note(d.message || "saved");
      f.reset();
      f.priority.value = "0";
      return refresh();
    })
    .catch(function (err) { note(err.message, true); });
});

$("btn-provider-clear").addEventListener("click", function () {
  var f = $("frm-provider");
  f.reset();
  f.priority.value = "0";
  f.api_key.placeholder = "";
});

$("frm-alias").addEventListener("submit", function (e) {
  e.preventDefault();
  var f = e.target;
  api("/api/aliases", { name: f.name.value.trim(), targets: comma(f.targets.value) })
    .then(function (d) {
      note(d.message || "saved");
      f.reset();
      return refresh();
    })
    .catch(function (err) { note(err.message, true); });
});

$("frm-settings").addEventListener("submit", function (e) {
  e.preventDefault();
  var f = e.target;
  api("/api/settings", {
    proxy_addr: f.proxy_addr.value,
    quota_fallback: f.quota_fallback.value,
    resume_prompt: f.resume_prompt.value,
    telemetry: f.telemetry.checked,
  })
    .then(function (d) { note(d.message || "saved"); return refresh(); })
    .catch(function (err) { note(err.message, true); });
});

$("btn-restart").addEventListener("click", function () {
  api("/api/restart", {})
    .then(function (d) {
      note((d.message || "restarting") + ". You will be signed out in a moment.", false);
    })
    .catch(function (err) { note(err.message, true); });
});

function refresh() {
  return fetch("/api/state").then(function (r) {
    if (r.status === 401) { window.location.href = "/login"; throw new Error("signed out"); }
    return r.json();
  }).then(function (data) { state = data; render(); })
    .catch(function (err) {
      if (err.message !== "signed out") { $("load-state").textContent = "Could not load the state: " + err.message; }
    });
}

refresh();
