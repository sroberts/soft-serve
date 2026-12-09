// The way home to Outpost's portal (outpost-service-spec.md §18, "Linking
// back to the portal"). Behind the gateway the page carries a hidden link
// at the start of the site bar; this reads /.outpost/frame.json and, when
// it names a portal, points the link there and shows it. Outside Outpost
// the file isn't there and the link stays hidden: there's no portal to go
// back to, and none is guessed.
//
// The signed-in user and Sign out are already rendered by the server, from
// the identity the gateway sends. Sign out posts to the place frame.json
// names, if that is on this host.
(() => {
  "use strict";
  const home = document.querySelector("a[data-frame-home]");
  if (!home || !window.fetch) return;
  const text = (v) => (typeof v === "string" ? v.trim() : "");
  fetch("/.outpost/frame.json", { credentials: "same-origin", cache: "no-store", headers: { Accept: "application/json" } })
    .then((r) => (r.ok ? r.json() : null))
    .then((frame) => {
      if (!frame || typeof frame !== "object") return;
      const portal = frame.portal || {};
      let url;
      try {
        url = new URL(text(portal.url));
      } catch {
        return;
      }
      if (url.protocol !== "https:" && url.protocol !== "http:") return;
      home.href = url.href;
      const name = text(portal.name);
      if (name) home.querySelector(".portal").textContent = name;
      home.hidden = false;

      const out = frame.sign_out;
      if (!out || typeof out !== "object") return;
      let to;
      try {
        to = new URL(text(out.url), location.href);
      } catch {
        return;
      }
      if (to.origin !== location.origin) return;
      for (const form of document.querySelectorAll("form[data-frame-signout]")) {
        form.action = to.pathname + to.search;
      }
    })
    .catch(() => {
      // No frame: the page is as it would be outside Outpost.
    });
})();
