// Helpers for Web Push subscriptions on the alerts page.
// Kept dependency-free so they can be tested with `node --test`.

// applicationServerKey wants the VAPID public key as bytes; the server sends
// it base64url-encoded.
export function base64UrlToBytes(s: string): Uint8Array<ArrayBuffer> {
  const b64 = (s + "=".repeat((4 - (s.length % 4)) % 4)).replace(/-/g, "+").replace(/_/g, "/");
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

// A name that tells devices apart in the list, e.g. "iPhone" or "Chrome on Android".
export function deviceName(ua: string): string {
  const os = /iPhone/.test(ua)
    ? "iPhone"
    : /iPad/.test(ua)
      ? "iPad"
      : /Android/.test(ua)
        ? "Android"
        : /Mac OS X/.test(ua)
          ? "Mac"
          : /Windows/.test(ua)
            ? "Windows"
            : /Linux/.test(ua)
              ? "Linux"
              : "";
  // iOS only supports push for home screen apps, which all run WebKit.
  if (os === "iPhone" || os === "iPad") return os;
  const browser = /Edg\//.test(ua)
    ? "Edge"
    : /Firefox\//.test(ua)
      ? "Firefox"
      : /Chrome\//.test(ua)
        ? "Chrome"
        : /Safari\//.test(ua)
          ? "Safari"
          : "Browser";
  return os ? `${browser} on ${os}` : browser;
}

// Why push can't be enabled here, or null when it can.
export function pushUnsupportedReason(env: {
  secure: boolean;
  serviceWorker: boolean;
  pushManager: boolean;
  ios: boolean;
  standalone: boolean;
}): string | null {
  if (!env.secure) return "Push notifications need the app to be opened over HTTPS.";
  if (env.ios && !env.standalone)
    return "On iPhone and iPad, add the app to the home screen first (Share → Add to Home Screen) and open it from there.";
  if (!env.serviceWorker || !env.pushManager) return "This browser doesn't support push notifications.";
  return null;
}
