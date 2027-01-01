// push.js subscribes this browser to forge's notifications.
import { getJSON, sendJSON } from "./api.js";

export const pushSupported = () => "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;

// currentSubscription is this browser's subscription, or null.
export async function currentSubscription() {
  const reg = await navigator.serviceWorker.ready;
  return reg.pushManager.getSubscription();
}

function keyBytes(base64url) {
  const raw = atob(base64url.replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(raw, (c) => c.charCodeAt(0));
}

// enablePush asks for permission, subscribes and tells the server.
export async function enablePush(csrf) {
  if ((await Notification.requestPermission()) !== "granted") {
    throw new Error("This browser blocked notifications. Allow them in its site settings.");
  }
  const { key } = await getJSON("/api/push/key");
  const reg = await navigator.serviceWorker.ready;
  const sub =
    (await reg.pushManager.getSubscription()) ||
    (await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(key) }));
  const label = navigator.userAgentData?.platform || navigator.platform || "browser";
  await sendJSON("POST", "/api/push/subscriptions", { ...sub.toJSON(), label }, csrf);
}
