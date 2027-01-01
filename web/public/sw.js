// forge's service worker: shows pushed notifications and opens them. It caches
// nothing, so pages are always the server's current ones.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));

self.addEventListener("push", (event) => {
  let msg = {};
  try {
    msg = event.data.json();
  } catch {
    // A push must still show something.
  }
  event.waitUntil(
    self.registration.showNotification(msg.title || "forge", {
      body: msg.body || "",
      icon: "/icon-192.png",
      // A retried message replaces itself instead of showing twice.
      tag: msg.id ? String(msg.id) : undefined,
      data: { url: msg.url || "/notifications" },
    }),
  );
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const url = new URL(event.notification.data.url, self.location.origin).href;
  event.waitUntil(self.clients.openWindow(url));
});
