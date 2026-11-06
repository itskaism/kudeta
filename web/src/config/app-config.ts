// SPDX-License-Identifier: AGPL-3.0-or-later
import packageJson from "../../package.json";

// Build-time product identity, also used as the single source for links.
export const APP_CONFIG = {
  name: "Kudeta",
  version: packageJson.version,
  repo: "https://github.com/itskaism/kudeta",
  meta: {
    title: "Kudeta | Autonomous penetration testing console",
    description: "Operator console for the autonomous penetration testing system.",
  },
};
