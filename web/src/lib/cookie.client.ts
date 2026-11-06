// SPDX-License-Identifier: AGPL-3.0-or-later
// Browser-only cookie helpers. Server actions own server-side cookie changes.

function writeCookie(serialized: string) {
  // biome-ignore lint/suspicious/noDocumentCookie: document.cookie is the broadest browser fallback.
  document.cookie = serialized;
}

export function setClientCookie(key: string, value: string, days = 7) {
  const expires = new Date(Date.now() + days * 864e5).toUTCString();
  writeCookie(`${key}=${value}; expires=${expires}; path=/`);
}

export function getClientCookie(key: string) {
  return document.cookie
    .split("; ")
    .find((row) => row.startsWith(`${key}=`))
    ?.split("=")[1];
}

export function deleteClientCookie(key: string) {
  writeCookie(`${key}=; expires=Thu, 01 Jan 1970 00:00:00 UTC; path=/`);
}
