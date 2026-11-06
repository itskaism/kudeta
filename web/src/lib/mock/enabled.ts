// SPDX-License-Identifier: AGPL-3.0-or-later
// Build-time public flag; only NEXT_PUBLIC_* variables reach the browser.
export const MOCK = process.env.NEXT_PUBLIC_MOCK === "1";
