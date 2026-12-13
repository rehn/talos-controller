import { test } from "node:test";
import assert from "node:assert/strict";
import { base64UrlToBytes, deviceName, pushUnsupportedReason } from "./push.ts";

test("base64UrlToBytes", () => {
  assert.deepEqual([...base64UrlToBytes("AQID_-8")], [1, 2, 3, 255, 239]);
  assert.equal(base64UrlToBytes("BAAA").length, 3);
});

test("deviceName", () => {
  assert.equal(
    deviceName("Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"),
    "iPhone",
  );
  assert.equal(
    deviceName("Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"),
    "Chrome on Android",
  );
  assert.equal(
    deviceName("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15"),
    "Safari on Mac",
  );
  assert.equal(deviceName(""), "Browser");
});

test("pushUnsupportedReason", () => {
  const ok = { secure: true, serviceWorker: true, pushManager: true, ios: false, standalone: false };
  assert.equal(pushUnsupportedReason(ok), null);
  assert.match(pushUnsupportedReason({ ...ok, secure: false }) ?? "", /HTTPS/);
  assert.match(pushUnsupportedReason({ ...ok, ios: true, pushManager: false }) ?? "", /home screen/);
  assert.equal(pushUnsupportedReason({ ...ok, ios: true, standalone: true }), null);
  assert.match(pushUnsupportedReason({ ...ok, pushManager: false }) ?? "", /doesn't support/);
});
