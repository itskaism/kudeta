// SPDX-License-Identifier: AGPL-3.0-or-later
import packageJson from "../../package.json";

// Build-time product identity. The calendar year is evaluated when the module is
// bundled, so the exported footer line always reflects the running build.
export const APP_CONFIG = {
  name: "KUDETA",
  version: packageJson.version,
  copyright: `© ${new Date().getFullYear()}, KUDETA.`,
  meta: {
    title: "KUDETA — Autonomous Penetration Testing Console",
    description: "Console for the LLM-driven autonomous penetration testing system",
  },
};
