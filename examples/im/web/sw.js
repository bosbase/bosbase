// Service worker of the web chat: shows the offline push notifications (Web Push) of BosBase chat.
// Register it with navigator.serviceWorker.register("sw.js") and call im.enableWebPush(registration).
// The payload is {type: "message" | "call" | "test", title, body, conversation, call, urgent, tag}.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("push", (event) => {
  let p = {};
  try { p = event.data ? event.data.json() : {}; } catch { p = { title: "BosBase", body: event.data ? event.data.text() : "" }; }
  event.waitUntil((async () => {
    // a page that is visible has the message already (websocket): no notification on top of it
    const pages = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    if (p.type !== "call" && pages.some((c) => c.visibilityState === "visible")) return;
    await self.registration.showNotification(p.title || "BosBase", {
      body: p.body || "",
      tag: p.tag || p.conversation || undefined, // a newer notification of the same chat replaces the old one
      renotify: true,
      requireInteraction: p.type === "call",
      data: p,
    });
  })());
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const p = event.notification.data || {};
  const hash = p.conversation ? "#" + p.conversation : "";
  event.waitUntil((async () => {
    const pages = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    for (const c of pages) { if ("focus" in c) { await c.focus(); c.postMessage({ type: "open", conversation: p.conversation, call: p.call }); return; } }
    await self.clients.openWindow("./" + hash);
  })());
});
